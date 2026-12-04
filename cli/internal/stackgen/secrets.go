package stackgen

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// SecretRow is one secret a module needs (modes.yml `secrets:`). The installer
// generates it once on the user's machine, keeps it under the config directory
// and renders it into the stack's .env as NAME=value; it is never in the binary,
// the release, the receipt or any output.
type SecretRow struct {
	Name string `yaml:"name" json:"name"`
	Kind string `yaml:"kind" json:"kind"`
}

// SecretKinds are the generators the installer knows (install/secrets.go):
//
//	password  24 characters [A-Za-z0-9] (~143 bits): safe in a URL, a DSN and a login form
//	hex32     32 random bytes as 64 lower-case hex characters
//	cookie    32 random bytes, URL-safe base64 with padding (what oauth2-proxy's cookie secret needs)
//
// and two kinds that are never generated, because a credential somebody else
// issued cannot be (#596). They are taken from `--import-env` only; without
// one the secret stays unset, nothing is written and the service reads empty:
//
//	token     a bearer token (a Kubernetes ServiceAccount JWT): [A-Za-z0-9._~+/=-]
//	pem       a PEM certificate on one line, its line breaks written as \n (as
//	          an env file carries it); rendered so compose restores them
var SecretKinds = map[string]bool{"password": true, "hex32": true, "cookie": true, "token": true, "pem": true}

// ImportedKinds are the kinds the installer never generates.
var ImportedKinds = map[string]bool{"token": true, "pem": true}

var secretNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// validateSecrets: names are env keys, kinds are known, a name is declared once
// per module, and two modules that share a secret agree on its kind (it is one
// value, generated once). BOTHY_* and every mode's publish variable belong to
// the installer.
func (ms *Modes) validateSecrets() error {
	kindOf := map[string]string{}
	owner := map[string]string{}
	reserved := map[string]bool{}
	for _, m := range ms.Modes {
		for _, p := range m.Publish {
			reserved[p.Env] = true
		}
	}
	for _, n := range ms.ModuleNames() {
		seen := map[string]bool{}
		for _, s := range ms.Modules[n].Secrets {
			if !secretNameRe.MatchString(s.Name) {
				return fmt.Errorf("module %s: secret %q: an env name (A-Z, 0-9, '_', starting with a letter)", n, s.Name)
			}
			if strings.HasPrefix(s.Name, "BOTHY_") || s.Name == "PUID" || s.Name == "PGID" || reserved[s.Name] {
				return fmt.Errorf("module %s: secret %s: BOTHY_*, PUID, PGID and the publish variables are the installer's own", n, s.Name)
			}
			if !SecretKinds[s.Kind] {
				return fmt.Errorf("module %s: secret %s: kind %q is not one of password, hex32, cookie, token, pem", n, s.Name, s.Kind)
			}
			if seen[s.Name] {
				return fmt.Errorf("module %s declares secret %s twice", n, s.Name)
			}
			seen[s.Name] = true
			if k, ok := kindOf[s.Name]; ok && k != s.Kind {
				return fmt.Errorf("secret %s is %s in module %s but %s in module %s: a shared secret is one value", s.Name, k, owner[s.Name], s.Kind, n)
			}
			kindOf[s.Name], owner[s.Name] = s.Kind, n
		}
	}
	return nil
}

// setSecrets is the secrets of a module set, by name, sorted.
func (ms *Modes) setSecrets(set []string) []SecretRow {
	by := map[string]SecretRow{}
	for _, mn := range set {
		for _, s := range ms.Modules[mn].Secrets {
			by[s.Name] = s
		}
	}
	out := make([]SecretRow, 0, len(by))
	for _, s := range by {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) == 0 {
		return nil // omitted from stack.json: a set without secrets generates the same bytes as before
	}
	return out
}
