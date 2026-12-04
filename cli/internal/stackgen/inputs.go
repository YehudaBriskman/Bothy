package stackgen

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// InputRow is one box-specific value a module needs that is NOT a secret and
// has NO default (modes.yml `inputs:`, #323): the address browsers use to reach
// this box (an OIDC issuer is built from it), the first login's e-mail, a kube
// context. A default taken from the machine that built the release would be
// wrong on every other machine, so the installer asks: `--<flag> VALUE` (or the
// same NAME in an --import-env file). The value is written to the stack's .env
// as NAME=value and recorded in the receipt (it is not secret), so update and
// module changes keep it.
type InputRow struct {
	Name        string `yaml:"name" json:"name"`
	Flag        string `yaml:"flag" json:"flag"`
	Kind        string `yaml:"kind" json:"kind"`
	Required    bool   `yaml:"required" json:"required,omitempty"`
	Description string `yaml:"description" json:"description"`
}

// InputKinds are the checks the installer applies (install/inputs.go):
//
//	address       an IP address or a host name, no scheme and no port
//	email         an e-mail address (Keycloak logs in by e-mail)
//	kube-context  a context of the person's kubeconfig; the installer writes
//	              that context alone (kubectl config view --minify --flatten)
//	              to <config dir>/kube/kubeconfig, 0600
//	docker-network  the name of an existing Docker network (a cluster's) that
//	              a module's services join as an external network
//	directory     an absolute path to an existing directory on the host, bound
//	              READ-ONLY in place of a module's own folder: a volume written
//	              ${NAME:-./rel}:/target:ro (bothy migrate binds the checkout's
//	              notes this way, so there is one copy of them). Only another
//	              module's overlay may re-mount that same folder :rw (files-write
//	              in a set with a login, #580); the installer also refuses the
//	              install root or config dir, anything inside or above them
//	namespaces    a comma list of Kubernetes namespace names (#576), at most 16,
//	              none repeated and none of Kubernetes' or Bothy's own
//	k8s-name      one Kubernetes object name (#582: the editable ConfigMap),
//	              lower-case letters, digits and '-', at most 63
var InputKinds = map[string]bool{"address": true, "email": true, "kube-context": true, "docker-network": true, "directory": true, "namespaces": true, "k8s-name": true}

var flagNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

// ReservedFlags are the installer's own flags; an input may not take one.
var ReservedFlags = map[string]bool{
	"mode": true, "modules": true, "bind": true, "port": true, "root": true, "config-dir": true, "manifest": true,
	"checksums": true, "dry-run": true, "yes": true, "allow-downgrade": true, "require-attestation": true,
	"import-env": true, "expose-unauthenticated": true, "wait-timeout": true, "purge": true, "check": true,
	"to": true, "this-release": true, "help": true, "json": true, "url": true, "context": true, "token": true, "local": true, "host": true,
}

// validateInputs: names are env keys the installer does not own and no secret
// takes; flags are unique and not the installer's; a name shared by two modules
// is one value (same flag, same kind).
func (ms *Modes) validateInputs() error {
	secret := map[string]bool{}
	reserved := map[string]bool{}
	for _, m := range ms.Modes {
		for _, p := range m.Publish {
			reserved[p.Env] = true
		}
	}
	for _, n := range ms.ModuleNames() {
		for _, s := range ms.Modules[n].Secrets {
			secret[s.Name] = true
		}
		for _, p := range ms.Modules[n].Publish {
			reserved[p.Env] = true
		}
	}
	byName := map[string]InputRow{}
	flagOwner := map[string]string{}
	for _, n := range ms.ModuleNames() {
		seen := map[string]bool{}
		for _, in := range ms.Modules[n].Inputs {
			who := fmt.Sprintf("module %s: input %s", n, in.Name)
			switch {
			case !secretNameRe.MatchString(in.Name):
				return fmt.Errorf("%s: an env name (A-Z, 0-9, '_', starting with a letter)", who)
			case strings.HasPrefix(in.Name, "BOTHY_") || in.Name == "PUID" || in.Name == "PGID" || reserved[in.Name]:
				return fmt.Errorf("%s: BOTHY_*, PUID, PGID and the publish variables are the installer's own", who)
			case secret[in.Name]:
				return fmt.Errorf("%s is also declared as a secret: a value is one or the other", who)
			case !InputKinds[in.Kind]:
				return fmt.Errorf("%s: kind %q is not one of address, email, kube-context, docker-network, directory, namespaces, k8s-name", who, in.Kind)
			case !flagNameRe.MatchString(in.Flag) || ReservedFlags[in.Flag]:
				return fmt.Errorf("%s: flag %q must be lower-case words joined by '-' and not one of the installer's own flags", who, in.Flag)
			case strings.TrimSpace(in.Description) == "":
				return fmt.Errorf("%s needs a description (it is what a person reads when it is missing)", who)
			case seen[in.Name]:
				return fmt.Errorf("module %s declares input %s twice", n, in.Name)
			}
			seen[in.Name] = true
			if o, ok := byName[in.Name]; ok && (o.Flag != in.Flag || o.Kind != in.Kind) {
				return fmt.Errorf("%s: declared by two modules with a different flag or kind: a shared input is one value", who)
			}
			if o, ok := flagOwner[in.Flag]; ok && o != in.Name {
				return fmt.Errorf("%s: flag --%s is also input %s's", who, in.Flag, o)
			}
			byName[in.Name], flagOwner[in.Flag] = in, in.Name
		}
	}
	return nil
}

// setInputs is the inputs of a module set, by name, sorted. An input is
// required when any module of the set requires it.
func (ms *Modes) setInputs(set []string) []InputRow {
	by := map[string]InputRow{}
	for _, mn := range set {
		for _, in := range ms.Modules[mn].Inputs {
			if o, ok := by[in.Name]; ok && o.Required {
				in.Required = true
			}
			by[in.Name] = in
		}
	}
	out := make([]InputRow, 0, len(by))
	for _, in := range by {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) == 0 {
		return nil // omitted from stack.json: a set without inputs generates the same bytes as before
	}
	return out
}

// AllInputs is every input the catalogue declares, by flag: what the CLI
// accepts as `--<flag> VALUE`.
func (ms *Modes) AllInputs() []InputRow {
	var all []string
	all = append(all, ms.ModuleNames()...)
	return ms.setInputs(all)
}

// inputFlag is the flag of a declared input (for the message compose prints
// when the stack's .env lacks it).
func (ms *Modes) inputFlag(name string) string {
	for _, in := range ms.AllInputs() {
		if in.Name == name {
			return in.Flag
		}
	}
	return name
}
