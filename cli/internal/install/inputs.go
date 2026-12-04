package install

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BothyBox/bothy/cli/internal/stackgen"
)

// The box-specific values a module set needs (modes.yml `inputs:`): an address,
// the first login's e-mail, a kube context. They have NO default (#323): a value
// the release builder's machine would supply is wrong on every other one. They
// come from `--<flag> VALUE`, else from the receipt (what an earlier run was
// given), else from an --import-env file. They are not secret: the receipt keeps
// them and the stack's .env carries them.

// ExitUsage is EX_USAGE: the command line lacks what the set needs.
const ExitUsage = 64

var (
	hostNameRe  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?)*$`)
	emailRe     = regexp.MustCompile(`^[^@\s'"$\x60\\]+@[^@\s'"$\x60\\]+$`)
	kubeCtxRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:/-]{0,252}$`)
	dockerNetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	k8sNameRe   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// The `namespaces` kind (#576): the same rule as bothy-ops' guard.parse_namespaces,
// which re-checks what compose hands it.
const maxNamespaces = 16

// neverNamespaces are Kubernetes' own and Bothy's own: bothy-ops never acts there.
var neverNamespaces = map[string]bool{"kube-system": true, "kube-public": true, "kube-node-lease": true, "bothy": true, "monitoring": true}

func checkNamespaces(v string) error {
	seen := map[string]bool{}
	parts := strings.Split(v, ",")
	if len(parts) > maxNamespaces {
		return fmt.Errorf("names more than %d namespaces", maxNamespaces)
	}
	for i, p := range parts {
		switch {
		case !k8sNameRe.MatchString(p):
			return fmt.Errorf("entry %d is not a Kubernetes namespace name (lower-case letters, digits and '-'; comma-separated, no spaces)", i+1)
		case neverNamespaces[p]:
			return fmt.Errorf("names %s, which is Kubernetes' or Bothy's own", p)
		case seen[p]:
			return fmt.Errorf("names %s twice", p)
		}
		seen[p] = true
	}
	return nil
}

// CheckInput says what is wrong with a value of a kind, without repeating it
// (an address is not a secret, but a typo'd password pasted into the wrong flag
// would be).
func CheckInput(kind, v string) error {
	switch kind {
	case "address":
		if net.ParseIP(v) != nil {
			if ip := net.ParseIP(v); ip.IsUnspecified() {
				return fmt.Errorf("is the unspecified address: give the address browsers use")
			}
			return nil
		}
		if !hostNameRe.MatchString(v) {
			return fmt.Errorf("is not an IP address or a host name (no scheme, no port)")
		}
	case "email":
		if !emailRe.MatchString(v) {
			return fmt.Errorf("is not an e-mail address")
		}
	case "kube-context":
		if !kubeCtxRe.MatchString(v) {
			return fmt.Errorf("is not a kubeconfig context name")
		}
	case "docker-network":
		if !dockerNetRe.MatchString(v) {
			return fmt.Errorf("is not a Docker network name")
		}
	case "directory":
		// bound into a container (${NAME:-./rel}:/target:ro): absolute and
		// clean, nothing Compose would read as syntax, and it must exist -
		// Docker would otherwise create it, as root, empty.
		if !filepath.IsAbs(v) || filepath.Clean(v) != v || v == "/" {
			return fmt.Errorf("is not a clean absolute path to a directory")
		}
		if strings.ContainsAny(v, ":,$'\"`\\\n\r\t") {
			return fmt.Errorf("has a character a Compose bind cannot carry (: , $ quotes, backslash, control)")
		}
		if fi, err := os.Stat(v); err != nil || !fi.IsDir() {
			return fmt.Errorf("is not an existing directory")
		}
	case "namespaces":
		return checkNamespaces(v)
	case "k8s-name":
		// guard.configmaps_from_env and scripts/cluster-auth.sh (a sed
		// replacement) re-check the same rule
		if !k8sNameRe.MatchString(v) {
			return fmt.Errorf("is not a Kubernetes name (lower-case letters, digits and '-', at most 63)")
		}
	default:
		return fmt.Errorf("has an unknown kind %q", kind)
	}
	return nil
}

// resolveInputs fills every input the set declares: the flag first, then what
// the receipt recorded, then the import file. A required one that is still
// missing is refused before anything is planned, with the flags to pass.
//
// The receipt's values for inputs the set does NOT declare are carried along
// (#569): a module that leaves keeps its secrets and its data (a Keycloak user
// named by DEV_LOGIN_USER), so it keeps its inputs too, and coming back finds
// them as defaults instead of asking again - or, worse, taking a different
// address that the kept database does not know. Only the set's inputs reach .env.
func resolveInputs(o Options, st *Stack, rec *Receipt) (map[string]string, error) {
	var imported map[string]string
	if o.ImportEnv != "" {
		if b, err := os.ReadFile(o.ImportEnv); err == nil {
			imported, _ = ParseEnvFile(b) // loadImport reports a bad file
		}
	}
	out := map[string]string{}
	var missing []string
	for _, in := range st.Meta.Inputs {
		v, from := o.Inputs[in.Name], "--"+in.Flag
		if v == "" && rec != nil {
			v, from = rec.Inputs[in.Name], "the receipt"
		}
		if v == "" {
			v, from = imported[in.Name], o.ImportEnv
		}
		if v == "" {
			if in.Required {
				missing = append(missing, fmt.Sprintf("  --%s VALUE   %s", in.Flag, in.Description))
			}
			continue
		}
		if err := CheckInput(in.Kind, v); err != nil {
			return nil, &CodedError{ExitUsage, fmt.Sprintf("%s (from %s) %v", in.Name, from, err)}
		}
		if in.Kind == "directory" {
			if err := pathOutsideInstall(v, o.DataDir, o.ConfigDir); err != nil {
				return nil, &CodedError{ExitUsage, fmt.Sprintf("%s (from %s) %v", in.Name, from, err)}
			}
		}
		out[in.Name] = v
	}
	if len(missing) > 0 {
		return nil, &CodedError{ExitUsage, fmt.Sprintf("this module set needs values that have no default (nothing was changed):\n%s", strings.Join(missing, "\n"))}
	}
	if rec != nil {
		declared := map[string]bool{}
		for _, in := range st.Meta.Inputs {
			declared[in.Name] = true
		}
		for k, v := range rec.Inputs {
			if !declared[k] && v != "" {
				out[k] = v
			}
		}
	}
	return out, nil
}

// pathOutsideInstall refuses a path input that would hand a container the
// install itself: the install root or the config dir, anything inside them
// (the stack's .env, the secrets, another module's state) or anything above
// them (which contains them). Leaving the input unset is how the stack dir's own
// folder is chosen. Symlinks are resolved on both sides first.
func pathOutsideInstall(v string, dirs ...string) error {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	within := func(a, b string) bool { // a is b or below it
		rel, err := filepath.Rel(b, a)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
	}
	p := real(v)
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if d = real(d); within(p, d) || within(d, p) {
			return fmt.Errorf("is %s or holds it, or is inside it: a folder outside the install is needed (leave it unset to use the stack's own)", d)
		}
	}
	return nil
}

// inputEnv is the NAME=value block of the stack's .env.
func inputEnv(st *Stack, vals map[string]string) string {
	var b strings.Builder
	for _, in := range st.Meta.Inputs {
		if v, ok := vals[in.Name]; ok {
			b.WriteString(envLine(in.Name, v))
		}
	}
	return b.String()
}

func (o Options) kubeDir() string { return filepath.Join(o.ConfigDir, "kube") }

// emptyKubeconfig is what Headlamp-class consumers read when no context was
// given: a valid kubeconfig with no cluster.
const emptyKubeconfig = "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n"

// kubeAction writes <config dir>/kube/kubeconfig for a set that declares a
// kube-context input: the named context alone, flattened (its credentials
// inlined), 0600 in a 0700 directory; or a kubeconfig with no cluster. It is
// regenerated on every apply while a context is set, so a rotated credential
// reaches the box with `bothy update`.
func kubeAction(h Host, o Options, st *Stack) *Action {
	var kin *stackgen.InputRow
	for i, in := range st.Meta.Inputs {
		if in.Kind == "kube-context" {
			kin = &st.Meta.Inputs[i]
		}
	}
	if kin == nil {
		return nil
	}
	ctxName := o.Inputs[kin.Name]
	kc := filepath.Join(o.kubeDir(), "kubeconfig")
	desc := fmt.Sprintf("write %s (0600): a kubeconfig with no cluster (no --%s given)", kc, kin.Flag)
	body, kerr := []byte(emptyKubeconfig), error(nil)
	if ctxName != "" {
		desc = fmt.Sprintf("write %s (0600): kube context %q alone, from `kubectl config view --minify --flatten`", kc, ctxName)
		// read-only, at plan time, so a re-run with nothing new is "nothing to do"
		b, err := h.Run(context.Background(), "kubectl", "config", "view", "--minify", "--flatten", "--raw", "--context", ctxName)
		if err != nil {
			kerr = fmt.Errorf("kubectl config view --context %s: %v: %s (is kubectl installed, and is the context in your kubeconfig?)", ctxName, err, firstLine(string(b)))
		}
		body = b
	}
	fi, serr := os.Stat(o.kubeDir())
	done := kerr == nil && sameFile(kc, body) && serr == nil && fi.Mode().Perm() == 0o700
	if ctxName == "" && kerr == nil {
		_, err := os.Stat(kc)
		done = err == nil && serr == nil // a kubeconfig already there (written by hand) is the person's
	}
	return &Action{"kube", desc, done, func(ctx context.Context) error {
		if kerr != nil {
			return kerr
		}
		if err := os.MkdirAll(o.kubeDir(), 0o700); err != nil {
			return err
		}
		if err := os.Chmod(o.kubeDir(), 0o700); err != nil {
			return err
		}
		if ctxName == "" {
			if _, err := os.Stat(kc); err == nil {
				return nil
			}
		}
		return atomicWrite(kc, body, 0o600)
	}}
}
