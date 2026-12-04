package install

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BothyBox/bothy/cli/internal/stackgen"
)

// The secrets a module set declares (modes.yml `secrets:`), held on this machine.
//
// Each one is a file $CONF/secrets/<NAME> (0600, in the 0700 directory that also
// holds master.key) whose bytes are the value, no newline. It is created once,
// crash-safely and without ever overwriting (createExclusive), and from then on
// only read: a re-run, `bothy update` and `bothy module add|remove` render the
// same bytes into the stack's .env (0600). A Postgres password is baked into its
// volume at initdb time, so a regenerated one would lock the box out of its own
// data. `bothy uninstall` keeps the directory; `--purge` deletes it.
//
// A value is never printed, logged, put in an error or in receipt.json: every
// message here names the secret, never its bytes.
//
// The settings store (apps/bothy-settings) is the eventual home of these values;
// there is no Go writer for it yet, so the config directory is the store until
// that hand-off (see docs/plans/settings-store.md).

func (o Options) secretPath(name string) string { return filepath.Join(o.secretsDir(), name) }

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// GenerateSecret makes a fresh value of a kind (stackgen.SecretKinds). The
// formats match scripts/bootstrap.sh, so a checkout box's .env imports as is.
func GenerateSecret(kind string) (string, error) {
	switch kind {
	case "password":
		var b strings.Builder
		for i := 0; i < 24; i++ {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alnum))))
			if err != nil {
				return "", err
			}
			b.WriteByte(alnum[n.Int64()])
		}
		return b.String(), nil
	case "hex32", "cookie":
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return "", err
		}
		if kind == "hex32" {
			return hex.EncodeToString(k), nil
		}
		return base64.URLEncoding.EncodeToString(k), nil
	}
	return "", fmt.Errorf("unknown secret kind %q", kind)
}

// envSafe: characters a value may carry unquoted in a compose .env.
func envSafe(v string) bool {
	for _, c := range v {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("-_+/=.:@,%", c)) {
			return false
		}
	}
	return true
}

// checkValue says what is wrong with a value without repeating it.
func checkValue(v string) error {
	switch {
	case v == "":
		return errors.New("is empty")
	case strings.ContainsAny(v, "\n\r\x00"):
		return errors.New("contains a line break or NUL")
	case !envSafe(v) && strings.Contains(v, "'"):
		return errors.New("contains a single quote and other characters that need quoting; a compose .env cannot carry it literally")
	}
	return nil
}

// The imported-only kinds (stackgen.ImportedKinds, #596): a credential somebody
// else issued, taken from --import-env and never generated. Each has a shape,
// checked on import so a wrong file is refused without echoing it.
var (
	tokenRe = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)
	// one or more PEM blocks on ONE line, each line break written as \n (how an
	// env file carries a certificate, scripts/gen-oci-grafana-token.sh)
	pemRe = regexp.MustCompile(`^(-----BEGIN [A-Z0-9 ]{1,40}-----(\\n[A-Za-z0-9+/=]{1,128})+\\n-----END [A-Z0-9 ]{1,40}-----(\\n)?)+$`)
)

// checkKind says what is wrong with a value for its kind, without repeating it.
func checkKind(kind, v string) error {
	switch {
	case kind == "token" && (len(v) < 16 || len(v) > 8192 || !tokenRe.MatchString(v)):
		return errors.New("is not a bearer token (16 to 8192 of A-Z a-z 0-9 . _ ~ + / = -)")
	case kind == "pem" && !pemRe.MatchString(v):
		return errors.New(`is not a PEM certificate on one line with its line breaks written \n`)
	}
	return nil
}

// envLine renders NAME=value so compose reads the value literally: unquoted
// when every character is safe, otherwise in single quotes (no interpolation of
// `$`, no comment at `#`).
func envLine(name, v string) string {
	if envSafe(v) {
		return name + "=" + v + "\n"
	}
	return name + "='" + v + "'\n"
}

// readSecret reads a held secret. A trailing newline (a file somebody wrote by
// hand with echo) is not part of the value.
func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := strings.TrimSuffix(string(b), "\n")
	if err := checkValue(v); err != nil {
		return "", &CodedError{ExitCorrupt, fmt.Sprintf("%s %v (corrupt). Nothing was changed and it will not be replaced, because a service's data may be locked with it. Restore it from your copy", path, err)}
	}
	return v, nil
}

// secretState is what the "secrets" step finds: the values already held, the
// names it must create, and whether a held file has the wrong mode.
type secretState struct {
	held      map[string]string
	missing   []stackgen.SecretRow
	unset     []string // imported-only secrets neither held nor imported
	loosePerm bool
	err       error
}

func scanSecrets(o Options, st *Stack) secretState {
	s := secretState{held: map[string]string{}}
	for _, row := range st.Meta.Secrets {
		p := o.secretPath(row.Name)
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			if _, imp := o.imported[row.Name]; stackgen.ImportedKinds[row.Kind] && !imp {
				// never generated: without an import it stays unset (#596)
				s.unset = append(s.unset, row.Name)
				continue
			}
			s.missing = append(s.missing, row)
			continue
		}
		if err != nil {
			s.err = err
			return s
		}
		if fi.Mode().Perm() != 0o600 {
			s.loosePerm = true
		}
		v, err := readSecret(p)
		if err != nil {
			s.err = err
			return s
		}
		s.held[row.Name] = v
	}
	return s
}

// ensureSecrets creates every missing secret (imported value first, else a
// fresh one) and tightens a held file's mode. It never rewrites a value.
func ensureSecrets(o Options, st *Stack) error {
	s := scanSecrets(o, st)
	if s.err != nil {
		return s.err
	}
	for _, row := range st.Meta.Secrets {
		if _, ok := s.held[row.Name]; ok {
			if err := os.Chmod(o.secretPath(row.Name), 0o600); err != nil {
				return err
			}
		}
	}
	for _, row := range s.missing {
		v, ok := o.imported[row.Name]
		if !ok && stackgen.ImportedKinds[row.Kind] {
			continue // never generated
		}
		if !ok {
			var err error
			if v, err = GenerateSecret(row.Kind); err != nil {
				return fmt.Errorf("generate %s: %w", row.Name, err)
			}
		}
		if err := createExclusive(o.secretPath(row.Name), []byte(v), 0o600); err != nil {
			return fmt.Errorf("write secret %s: %w", row.Name, err)
		}
	}
	return nil
}

// ParseEnvFile reads KEY=value lines (`export ` allowed, blank lines and
// comments skipped). A value wrapped in one matching pair of quotes loses them;
// otherwise it is taken verbatim, with no interpolation and no escapes. Errors
// name the line, never its value.
func ParseEnvFile(b []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		ln := strings.TrimSuffix(sc.Text(), "\r")
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		t = strings.TrimPrefix(t, "export ")
		k, v, ok := strings.Cut(t, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("line %d is not KEY=value", n)
		}
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out, sc.Err()
}

// loadImport reads --import-env and keeps the declared secrets it carries. A
// value that conflicts with one this machine already holds is refused: a held
// secret is never overwritten, not even by an import.
func loadImport(o Options, st *Stack) (map[string]string, []string, error) {
	if o.ImportEnv == "" {
		return nil, nil, nil
	}
	all := map[string]string{}
	for _, f := range append([]string{o.ImportEnv}, o.importExtra...) {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, fmt.Errorf("--import-env: %w", err)
		}
		one, err := ParseEnvFile(b)
		if err != nil {
			return nil, nil, fmt.Errorf("--import-env %s: %w", f, err)
		}
		for k, v := range one {
			if w, ok := all[k]; ok && w != "" && v != "" && w != v {
				return nil, nil, fmt.Errorf("--import-env %s: %s differs from the value %s carries", f, k, o.ImportEnv)
			}
			if v != "" || all[k] == "" {
				all[k] = v
			}
		}
	}
	held := scanSecrets(o, st)
	if held.err != nil {
		return nil, nil, held.err
	}
	got := map[string]string{}
	var names []string
	for _, row := range st.Meta.Secrets {
		v, ok := all[row.Name]
		if !ok || v == "" {
			continue
		}
		if err := checkValue(v); err != nil {
			return nil, nil, fmt.Errorf("--import-env %s: %s %v", o.ImportEnv, row.Name, err)
		}
		if err := checkKind(row.Kind, v); err != nil {
			return nil, nil, fmt.Errorf("--import-env %s: %s %v", o.ImportEnv, row.Name, err)
		}
		if h, ok := held.held[row.Name]; ok {
			if h != v {
				return nil, nil, fmt.Errorf("--import-env %s: %s differs from the value this machine already holds in %s. Nothing was changed: a secret is never overwritten. Move that file aside first if the import is the one to keep", o.ImportEnv, row.Name, o.secretPath(row.Name))
			}
			continue
		}
		got[row.Name] = v
		names = append(names, row.Name)
	}
	return got, names, nil
}

// secretEnv is the NAME=value block of the stack's .env, from what is held.
func secretEnv(st *Stack, held map[string]string) string {
	var b strings.Builder
	for _, row := range st.Meta.Secrets {
		v, ok := held[row.Name]
		switch {
		case !ok:
		case row.Kind == "pem" && checkKind("pem", v) == nil:
			// double quotes: compose turns each \n back into a line break, and
			// the shape check leaves nothing else to expand (no $, no quote)
			b.WriteString(row.Name + "=\"" + v + "\"\n")
		default:
			b.WriteString(envLine(row.Name, v))
		}
	}
	return b.String()
}
