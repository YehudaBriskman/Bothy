package stackgen

import (
	"fmt"
	"sort"
	"strings"
)

// Override is how stack/modes.yml adjusts one repo service for an installed
// box. The repo's compose files are written for a checkout (a docker socket,
// ../.. bind mounts, a Prometheus on the same network); an installed box has
// none of that, and the fix belongs in data, not in Go.
//
// Every "remove" must match something: an override that does nothing means the
// repo's compose file moved and the override is stale, which is a generate-time
// error rather than a silent leak.
type Override struct {
	CommandRemove []string     `yaml:"command_remove"` // drop command items with these prefixes
	CommandAdd    []string     `yaml:"command_add"`
	Replace       []ReplaceRow `yaml:"replace"`        // exact item -> item, in command and healthcheck.test
	VolumesRemove []string     `yaml:"volumes_remove"` // by container path (the target)
	VolumesAdd    []string     `yaml:"volumes_add"`
	TmpfsAdd      []string     `yaml:"tmpfs_add"`
	// TmpfsRemove drops tmpfs mounts by container path: an overlay that puts a
	// real directory where the owner keeps a scratch tmpfs (a snapshot net that
	// must outlive the container) removes the tmpfs first, since one target
	// cannot be both.
	TmpfsRemove  []string `yaml:"tmpfs_remove"`
	EnvRemove    []string `yaml:"env_remove"`
	EnvSet       []string `yaml:"env_set"`       // KEY=value; replaces the key, or adds it
	DropKeys     []string `yaml:"drop_keys"`     // whole compose keys (extra_hosts, ...)
	LabelsRemove []string `yaml:"labels_remove"` // by key prefix
	LabelsSet    []string `yaml:"labels_set"`    // key=value; replaces the key, or adds it
	// NetworksRemove detaches the service from repo networks it must not join on
	// an installed box (a socket proxy the edge must not be able to reach).
	NetworksRemove []string `yaml:"networks_remove"`
	// NetworksAdd attaches the service to more of the repo's networks (a second
	// OIDC client that must reach the identity provider by service name). Adding
	// one the service already has is an error, like a stale remove.
	NetworksAdd []string `yaml:"networks_add"`
	// Healthcheck sets the service's compose healthcheck (replacing any). For a
	// service whose IMAGE carries the check: the generator reads only compose,
	// and a module's health contract must be visible in the stack it ships.
	Healthcheck map[string]any `yaml:"healthcheck"`
	// User runs the service as the installing user (the only value allowed is
	// InstallingUser): a job that writes a file another service of the stack
	// reads, under a directory the installer made as that user (#596).
	User string `yaml:"user"`
	// Entrypoint replaces the service's entrypoint. The repo's command stays
	// and becomes the new entrypoint's arguments, so a wrapper can run the
	// repo's own step unchanged and then one more (#596).
	Entrypoint []string `yaml:"entrypoint"`
}

// InstallingUser is the one `user` an override may set: the uid and gid the
// installer wrote into the stack's .env (PUID/PGID), never root.
const InstallingUser = "${PUID:-1000}:${PGID:-1000}"

type ReplaceRow struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

func strList(v any) []string {
	var out []string
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, t...)
	}
	return out
}

func toAny(ss []string) []any {
	out := make([]any, 0, len(ss))
	for _, s := range ss {
		out = append(out, s)
	}
	return out
}

// labelList reads compose labels in either form, as sorted-stable "k=v" strings.
func labelList(v any) []string {
	switch t := v.(type) {
	case []any:
		return strList(t)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			out = append(out, fmt.Sprintf("%s=%v", k, t[k]))
		}
		return out
	}
	return nil
}

func labelKey(l string) string {
	if i := strings.Index(l, "="); i >= 0 {
		return l[:i]
	}
	return l
}

// volTarget is the container path of a short-form volume. The SOURCE may itself
// contain colons (`${NOTES_ROOT:-${HOME}/notes}:/repos/notes:rw`), so it reads
// from the right: an optional trailing mode, then the target.
func volTarget(v string) string {
	f := strings.Split(v, ":")
	if n := len(f); n >= 3 {
		switch f[n-1] {
		case "ro", "rw", "z", "Z", "nocopy":
			f = f[:n-1]
		}
	}
	return f[len(f)-1]
}

func applyOverride(in map[string]any, ov Override) (map[string]any, error) {
	def := map[string]any{}
	for k, v := range in {
		def[k] = v
	}
	// command
	if len(ov.CommandRemove)+len(ov.CommandAdd)+len(ov.Replace) > 0 {
		cmd := strList(def["command"])
		var nc []string
		for _, pre := range ov.CommandRemove {
			hit := false
			for _, c := range cmd {
				hit = hit || strings.HasPrefix(c, pre)
			}
			if !hit {
				return nil, fmt.Errorf("command_remove %q matches nothing (the repo's compose file moved?)", pre)
			}
		}
	next:
		for _, c := range cmd {
			for _, pre := range ov.CommandRemove {
				if strings.HasPrefix(c, pre) {
					continue next
				}
			}
			nc = append(nc, c)
		}
		for _, r := range ov.Replace {
			hit := false
			for i := range nc {
				if nc[i] == r.From {
					nc[i], hit = r.To, true
				}
			}
			if hc, ok := def["healthcheck"].(map[string]any); ok {
				ht := strList(hc["test"])
				hh := false
				for i := range ht {
					if ht[i] == r.From {
						ht[i], hh = r.To, true
					}
				}
				if hh {
					nh := map[string]any{}
					for k, v := range hc {
						nh[k] = v
					}
					nh["test"] = toAny(ht)
					def["healthcheck"] = nh
					hit = true
				}
			}
			if !hit {
				return nil, fmt.Errorf("replace %q matches nothing", r.From)
			}
		}
		nc = append(nc, ov.CommandAdd...)
		if len(nc) == 0 {
			delete(def, "command") // nothing left to say: the image's own CMD
		} else {
			def["command"] = toAny(nc)
		}
	}
	// volumes
	if len(ov.VolumesRemove)+len(ov.VolumesAdd) > 0 {
		var nv []any
		removed := map[string]bool{}
		if vols, ok := def["volumes"].([]any); ok {
		vl:
			for _, v := range vols {
				tgt, have := "", false
				switch x := v.(type) {
				case string:
					tgt, have = volTarget(x), true
				case map[string]any: // long form: matched by its target
					tgt, have = fmt.Sprint(x["target"]), x["target"] != nil
				}
				if have {
					for _, t := range ov.VolumesRemove {
						if tgt == t {
							removed[t] = true
							continue vl
						}
					}
				}
				nv = append(nv, v)
			}
		}
		for _, t := range ov.VolumesRemove {
			if !removed[t] {
				return nil, fmt.Errorf("volumes_remove %q matches no mount", t)
			}
		}
		for _, a := range ov.VolumesAdd {
			nv = append(nv, a)
		}
		def["volumes"] = nv
	}
	if len(ov.TmpfsRemove) > 0 {
		var nt []string
		removed := map[string]bool{}
	tl:
		for _, t := range strList(def["tmpfs"]) {
			for _, r := range ov.TmpfsRemove {
				if t == r || strings.HasPrefix(t, r+":") { // a tmpfs entry may carry options (/run:size=64m)
					removed[r] = true
					continue tl
				}
			}
			nt = append(nt, t)
		}
		for _, r := range ov.TmpfsRemove {
			if !removed[r] {
				return nil, fmt.Errorf("tmpfs_remove %q matches no tmpfs mount", r)
			}
		}
		if len(nt) == 0 {
			delete(def, "tmpfs")
		} else {
			def["tmpfs"] = toAny(nt)
		}
	}
	if len(ov.TmpfsAdd) > 0 {
		def["tmpfs"] = toAny(append(strList(def["tmpfs"]), ov.TmpfsAdd...))
	}
	// environment (map or list form)
	if len(ov.EnvRemove) > 0 {
		for _, k := range ov.EnvRemove {
			switch e := def["environment"].(type) {
			case map[string]any:
				if _, ok := e[k]; !ok {
					return nil, fmt.Errorf("env_remove %q matches nothing", k)
				}
				ne := map[string]any{}
				for kk, vv := range e {
					if kk != k {
						ne[kk] = vv
					}
				}
				if len(ne) == 0 {
					delete(def, "environment")
				} else {
					def["environment"] = ne
				}
			case []any:
				var ne []any
				hit := false
				for _, x := range e {
					if s, _ := x.(string); labelKey(s) == k {
						hit = true
						continue
					}
					ne = append(ne, x)
				}
				if !hit {
					return nil, fmt.Errorf("env_remove %q matches nothing", k)
				}
				def["environment"] = ne
			default:
				return nil, fmt.Errorf("env_remove %q: the service has no environment", k)
			}
		}
	}
	for _, kv := range ov.EnvSet {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("env_set %q: write KEY=value", kv)
		}
		switch e := def["environment"].(type) {
		case nil:
			def["environment"] = map[string]any{k: v}
		case map[string]any:
			ne := map[string]any{}
			for kk, vv := range e {
				ne[kk] = vv
			}
			ne[k] = v
			def["environment"] = ne
		case []any:
			var ne []any
			for _, x := range e {
				if s, _ := x.(string); labelKey(s) != k {
					ne = append(ne, x)
				}
			}
			def["environment"] = append(ne, kv)
		default:
			return nil, fmt.Errorf("env_set %q: the service's environment is neither a map nor a list", kv)
		}
	}
	for _, k := range ov.DropKeys {
		if _, ok := def[k]; !ok {
			return nil, fmt.Errorf("drop_keys %q matches nothing", k)
		}
		delete(def, k)
	}
	if len(ov.NetworksRemove) > 0 {
		var err error
		if def["networks"], err = removeNetworks(def["networks"], ov.NetworksRemove); err != nil {
			return nil, err
		}
	}
	if len(ov.NetworksAdd) > 0 {
		var err error
		if def["networks"], err = addNetworks(def["networks"], ov.NetworksAdd); err != nil {
			return nil, err
		}
	}
	if ov.Healthcheck != nil {
		if _, ok := ov.Healthcheck["test"]; !ok {
			return nil, fmt.Errorf("healthcheck needs a test")
		}
		if d, _ := ov.Healthcheck["disable"].(bool); d {
			return nil, fmt.Errorf("healthcheck: an override may set a check, never disable one")
		}
		def["healthcheck"] = ov.Healthcheck
	}
	if ov.User != "" {
		if ov.User != InstallingUser {
			return nil, fmt.Errorf("user %q: an override may only run a service as the installing user (%s)", ov.User, InstallingUser)
		}
		def["user"] = ov.User
	}
	if len(ov.Entrypoint) > 0 {
		def["entrypoint"] = toAny(ov.Entrypoint)
	}
	// labels
	if len(ov.LabelsRemove)+len(ov.LabelsSet) > 0 {
		ls := labelList(def["labels"])
		for _, pre := range ov.LabelsRemove {
			var nl []string
			hit := false
			for _, l := range ls {
				if strings.HasPrefix(l, pre) {
					hit = true
					continue
				}
				nl = append(nl, l)
			}
			if !hit {
				return nil, fmt.Errorf("labels_remove %q matches nothing", pre)
			}
			ls = nl
		}
		for _, set := range ov.LabelsSet {
			k := labelKey(set)
			var nl []string
			for _, l := range ls {
				if labelKey(l) != k {
					nl = append(nl, l)
				}
			}
			ls = append(nl, set)
		}
		def["labels"] = toAny(ls)
	}
	return def, nil
}

// removeNetworks drops names from a service's networks (list or map form).
// Every name must be there: a stale override is an error, not a no-op.
func removeNetworks(v any, names []string) (any, error) {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	hit := map[string]bool{}
	var out any
	switch t := v.(type) {
	case []any:
		var nl []any
		for _, x := range t {
			if s, _ := x.(string); drop[s] {
				hit[s] = true
				continue
			}
			nl = append(nl, x)
		}
		out = nl
	case map[string]any:
		nm := map[string]any{}
		for k, x := range t {
			if drop[k] {
				hit[k] = true
				continue
			}
			nm[k] = x
		}
		out = nm
	}
	for _, n := range names {
		if !hit[n] {
			return nil, fmt.Errorf("networks_remove %q matches no network of the service", n)
		}
	}
	return out, nil
}

// addNetworks attaches names to a service's networks (list or map form).
func addNetworks(v any, names []string) (any, error) {
	have := map[string]bool{}
	for _, n := range netNames(v) {
		have[n] = true
	}
	for _, n := range names {
		if have[n] {
			return nil, fmt.Errorf("networks_add %q: the service is already on it", n)
		}
		have[n] = true
	}
	switch t := v.(type) {
	case map[string]any:
		nm := map[string]any{}
		for k, x := range t {
			nm[k] = x
		}
		for _, n := range names {
			nm[n] = nil
		}
		return nm, nil
	case nil, []any:
		nl, _ := t.([]any)
		out := append([]any{}, nl...)
		for _, n := range names {
			out = append(out, n)
		}
		return out, nil
	}
	return nil, fmt.Errorf("networks_add: the service's networks are neither a list nor a map")
}
