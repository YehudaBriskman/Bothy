package stackgen

import (
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// Parse reads and validates the bytes of a modes.yml. A schema this binary does
// not know is refused in BOTH directions: an older file has no module catalogue,
// and a newer one may mean something these rules do not.
func Parse(raw []byte) (*Modes, error) {
	var head struct {
		Schema int `yaml:"schema"`
	}
	if err := yaml.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("stack/modes.yml: %w", err)
	}
	switch {
	case head.Schema > SchemaVersion:
		return nil, fmt.Errorf("stack/modes.yml: schema %d is newer than this bothy understands (%d): use a newer bothy", head.Schema, SchemaVersion)
	case head.Schema != SchemaVersion:
		return nil, fmt.Errorf("stack/modes.yml: schema %d, want %d (schema 2 added the module catalogue)", head.Schema, SchemaVersion)
	}
	var ms Modes
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&ms); err != nil {
		return nil, fmt.Errorf("stack/modes.yml: %w", err)
	}
	for n, m := range ms.Modules {
		m.Name = n
		ms.Modules[n] = m
	}
	if err := ms.validate(); err != nil {
		return nil, fmt.Errorf("stack/modes.yml: %w", err)
	}
	return &ms, nil
}

// Load reads stack/modes.yml from a repo-shaped file system.
func Load(fsys fs.FS) (*Modes, error) {
	raw, err := fs.ReadFile(fsys, "stack/modes.yml")
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

func (ms *Modes) validate() error {
	if len(ms.Modes) == 0 || len(ms.Modules) == 0 {
		return fmt.Errorf("needs at least one mode and one module")
	}
	provider := map[string]string{} // capability -> module that provides it
	for _, n := range ms.ModuleNames() {
		m := ms.Modules[n]
		if !moduleNameRe.MatchString(n) {
			return fmt.Errorf("module name %q: lower case letters, digits and '-', starting with a letter", n)
		}
		switch {
		case len(m.Services) == 0 && len(m.Overlays) == 0 && len(m.Publish) == 0:
			return fmt.Errorf("module %s needs a compose file and at least one service (or overlays of other modules' services)", n)
		case len(m.Services) == 0:
			// an overlay-only module (#561): it runs nothing, so it costs nothing.
			// It may publish only on loopback, a port of a service a module it
			// requires runs (postgres-port, #596): opting out is removing it.
			if m.Compose != "" || m.MemoryMiB != 0 || len(m.HostAccess) > 0 || len(m.Overrides) > 0 {
				return fmt.Errorf("module %s runs no service: it takes no compose, memory_mib, host_access or overrides", n)
			}
		case m.Compose == "":
			return fmt.Errorf("module %s needs a compose file and at least one service", n)
		case m.MemoryMiB <= 0:
			return fmt.Errorf("module %s needs memory_mib (its declared memory cost)", n)
		}
		for _, mode := range m.Modes {
			if _, ok := ms.Modes[mode]; !ok {
				return fmt.Errorf("module %s: modes names %q, which is not a mode", n, mode)
			}
		}
		for _, c := range m.Provides {
			if _, isModule := ms.Modules[c]; isModule && c != n {
				return fmt.Errorf("module %s provides %q, which is the name of another module", n, c)
			}
			if o, dup := provider[c]; dup && o != n {
				// two providers of one capability are allowed (a choice), but not the same module twice
				continue
			}
			provider[c] = n
		}
	}
	// every requirement must name a module or a provided capability; no cycles
	for _, n := range ms.ModuleNames() {
		for _, r := range ms.Modules[n].Requires {
			if len(ms.candidates(r)) == 0 {
				return fmt.Errorf("module %s requires %q, which is neither a module nor provided by one", n, r)
			}
			if r == n {
				return fmt.Errorf("module %s requires itself", n)
			}
		}
	}
	for _, n := range ms.ModuleNames() {
		if cyc := ms.cycleFrom(n); cyc != "" {
			return fmt.Errorf("modules require each other in a cycle: %s", cyc)
		}
	}
	if err := ms.validateSecrets(); err != nil {
		return err
	}
	if err := ms.validateInputs(); err != nil {
		return err
	}
	if err := ms.validateOverlays(); err != nil {
		return err
	}
	// conditions (edge_files when, gate when) name modules or capabilities
	for _, n := range ms.ModuleNames() {
		m := ms.Modules[n]
		var conds []string
		for _, ef := range m.EdgeFiles {
			conds = append(conds, ef.When...)
		}
		if m.Gate != nil {
			if len(m.Gate.When) == 0 || len(m.Gate.Middlewares) == 0 {
				return fmt.Errorf("module %s: a gate needs when (what provides the login) and middlewares", n)
			}
			conds = append(conds, m.Gate.When...)
		}
		for _, c := range conds {
			if len(ms.candidates(c)) == 0 {
				return fmt.Errorf("module %s: when names %q, which is neither a module nor provided by one", n, c)
			}
		}
	}
	for mode, m := range ms.Modes {
		if m.Edge != nil && m.Edge.Service == "" {
			return fmt.Errorf("mode %s: edge needs a service", mode)
		}
	}
	return ms.validateVocabulary()
}

var (
	envNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	volNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// validateVocabulary checks the rows a module brings beyond its services:
// published ports, named volumes, edge files and host access. Every module can
// join every mode, so uniqueness is over the whole catalogue.
func (ms *Modes) validateVocabulary() error {
	envOwner := map[string]string{}
	portOwner := map[int]string{}
	checkPub := func(who string, p PublishRow) error {
		if !envNameRe.MatchString(p.Env) {
			return fmt.Errorf("%s: publish env %q: upper case letters, digits and '_'", who, p.Env)
		}
		if p.Container < 1 || p.Container > 65535 || p.Default < 1 || p.Default > 65535 {
			return fmt.Errorf("%s: publish %s: container and default must be ports", who, p.Env)
		}
		if o, dup := envOwner[p.Env]; dup {
			return fmt.Errorf("%s: publish env %s is also used by %s", who, p.Env, o)
		}
		if o, dup := portOwner[p.Default]; dup {
			return fmt.Errorf("%s: default host port %d is also used by %s", who, p.Default, o)
		}
		envOwner[p.Env], portOwner[p.Default] = who, who
		return nil
	}
	modes := make([]string, 0, len(ms.Modes))
	for n := range ms.Modes {
		modes = append(modes, n)
	}
	sort.Strings(modes)
	// The modes' rows may repeat across modes (each is a different box); a
	// module's row must not collide with any mode's or any other module's.
	modeEnv, modePort := map[string]string{}, map[int]string{}
	for _, mn := range modes {
		envOwner, portOwner = map[string]string{}, map[int]string{}
		for _, p := range ms.Modes[mn].Publish {
			if err := checkPub("mode "+mn, p); err != nil {
				return err
			}
			modeEnv[p.Env], modePort[p.Default] = "mode "+mn, "mode "+mn
		}
	}
	envOwner, portOwner = modeEnv, modePort
	volOwner := map[string]string{}
	for _, n := range ms.ModuleNames() {
		m := ms.Modules[n]
		who := "module " + n
		for _, p := range m.Publish {
			switch {
			case containsStr(m.Services, p.Service):
			case len(m.Services) > 0:
				return fmt.Errorf("%s: publish names %q, which it does not run", who, p.Service)
			case !p.Loopback:
				return fmt.Errorf("%s: runs no service, so it may publish only on loopback (loopback: true), not %q", who, p.Service)
			case !ms.requiredRuns(n, p.Service):
				return fmt.Errorf("%s: publish names %q, which no module it requires runs", who, p.Service)
			}
			if err := checkPub(who, p); err != nil {
				return err
			}
		}
		for _, v := range sortedVolKeys(m.Volumes) {
			name := "bothy-" + v
			if x := m.Volumes[v].ExternalName; x != "" {
				name = x
			}
			if !volNameRe.MatchString(v) || !volNameRe.MatchString(name) {
				return fmt.Errorf("%s: volume %q (docker name %q) is not a valid volume name", who, v, name)
			}
			if o, dup := volOwner[name]; dup {
				return fmt.Errorf("%s: volume %s is also declared by %s (a volume has one owner)", who, name, o)
			}
			volOwner[name] = who
		}
		for _, f := range m.EdgeFiles {
			if f.From == "" {
				return fmt.Errorf("%s: an edge_files row needs from", who)
			}
		}
		seen := map[string]bool{}
		for _, h := range m.HostAccess {
			switch {
			case !containsStr(m.Services, h.Service):
				return fmt.Errorf("%s: host_access names %q, which it does not run", who, h.Service)
			case seen[h.Service]:
				return fmt.Errorf("%s: two host_access rows for %s", who, h.Service)
			case strings.TrimSpace(h.Reason) == "":
				return fmt.Errorf("%s: host_access for %s needs a reason (it is shown at install time)", who, h.Service)
			case len(h.Binds) == 0 && !h.Privileged:
				return fmt.Errorf("%s: host_access for %s grants nothing", who, h.Service)
			}
			seen[h.Service] = true
			for _, b := range h.Binds {
				if !strings.HasPrefix(b, "/") || path.Clean(b) != b {
					return fmt.Errorf("%s: host_access bind %q: an absolute, clean host path", who, b)
				}
			}
		}
	}
	return nil
}

func sortedVolKeys(m map[string]VolumeSpec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (ms *Modes) cycleFrom(start string) string {
	var walk func(n string, path []string) string
	walk = func(n string, path []string) string {
		for _, p := range path {
			if p == n {
				return strings.Join(append(path, n), " -> ")
			}
		}
		for _, r := range ms.Modules[n].Requires {
			for _, c := range ms.candidates(r) {
				if s := walk(c, append(append([]string{}, path...), n)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	return walk(start, nil)
}

// ModuleNames is every module of the catalogue, sorted.
func (ms *Modes) ModuleNames() []string {
	out := make([]string, 0, len(ms.Modules))
	for n := range ms.Modules {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// candidates are the modules that can satisfy a requirement: the module of that
// name, or the modules that provide it.
func (ms *Modes) candidates(req string) []string {
	if _, ok := ms.Modules[req]; ok {
		return []string{req}
	}
	var out []string
	for _, n := range ms.ModuleNames() {
		for _, p := range ms.Modules[n].Provides {
			if p == req {
				out = append(out, n)
			}
		}
	}
	return out
}

// DefaultSet is what `bothy install --mode` installs: the modules that list the
// mode, with the core modules and everything required.
func (ms *Modes) DefaultSet(mode string) ([]string, error) {
	if _, ok := ms.Modes[mode]; !ok {
		return nil, fmt.Errorf("no mode %q", mode)
	}
	var names []string
	for _, n := range ms.ModuleNames() {
		for _, m := range ms.Modules[n].Modes {
			if m == mode {
				names = append(names, n)
			}
		}
	}
	return ms.Closure(names)
}

// Closure returns the set `names` implies: the core modules, the named modules
// and everything they require, sorted by name. A requirement that several
// modules could satisfy is satisfied by one already in the set; otherwise it is
// an error (the caller must name which one).
func (ms *Modes) Closure(names []string) ([]string, error) {
	in := map[string]bool{}
	for _, n := range ms.ModuleNames() {
		if ms.Modules[n].Core {
			in[n] = true
		}
	}
	for _, n := range names {
		if _, ok := ms.Modules[n]; !ok {
			return nil, fmt.Errorf("no module %q (have: %s)", n, strings.Join(ms.ModuleNames(), ", "))
		}
		in[n] = true
	}
	for changed := true; changed; {
		changed = false
		for _, n := range sortedKeys(in) {
			for _, r := range ms.Modules[n].Requires {
				cs := ms.candidates(r)
				if anyIn(cs, in) {
					continue
				}
				if len(cs) != 1 {
					return nil, fmt.Errorf("module %s requires %q, which %s could each provide: name one of them", n, r, strings.Join(cs, ", "))
				}
				in[cs[0]] = true
				changed = true
			}
		}
	}
	return sortedKeys(in), nil
}

func anyIn(cs []string, in map[string]bool) bool {
	for _, c := range cs {
		if in[c] {
			return true
		}
	}
	return false
}

// Unsatisfied lists "module needs requirement" for every requirement of a member
// of set that no member of set provides. A set that is not closed cannot run.
func (ms *Modes) Unsatisfied(set []string) []string {
	in := map[string]bool{}
	for _, n := range set {
		in[n] = true
	}
	var out []string
	for _, n := range sortedKeys(in) {
		for _, r := range ms.Modules[n].Requires {
			if !anyIn(ms.candidates(r), in) {
				out = append(out, n+" needs "+r)
			}
		}
	}
	return out
}

// Dependants are the members of set (other than name) that stop being satisfied
// when name leaves it.
func (ms *Modes) Dependants(set []string, name string) []string {
	var rest []string
	for _, n := range set {
		if n != name {
			rest = append(rest, n)
		}
	}
	in := map[string]bool{}
	for _, n := range rest {
		in[n] = true
	}
	var out []string
	for _, n := range sortedKeys(in) {
		for _, r := range ms.Modules[n].Requires {
			if !anyIn(ms.candidates(r), in) {
				out = append(out, n)
				break
			}
		}
	}
	return out
}

var netKeyRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// runsService: some module of the catalogue runs this service.
func (ms *Modes) runsService(s string) bool {
	for _, n := range ms.ModuleNames() {
		if containsStr(ms.Modules[n].Services, s) {
			return true
		}
	}
	return false
}

// validateOverlays: an overlay names a service ANOTHER module runs (a stale
// name is an error, like a stale override), and a module's external network is
// named by one of its own inputs of kind docker-network.
func (ms *Modes) validateOverlays() error {
	runner := map[string]string{} // service -> module
	for _, n := range ms.ModuleNames() {
		for _, s := range ms.Modules[n].Services {
			runner[s] = n
		}
	}
	for _, n := range ms.ModuleNames() {
		m := ms.Modules[n]
		for _, s := range sortedOverlayKeys(m.Overlays) {
			switch o, ok := runner[s]; {
			case !ok:
				return fmt.Errorf("module %s: overlay names %q, which no module runs (stale?)", n, s)
			case o == n:
				return fmt.Errorf("module %s: overlay names its own service %q (use overrides)", n, s)
			}
		}
		for k, net := range m.Networks {
			if !netKeyRe.MatchString(k) {
				return fmt.Errorf("module %s: network %q: lower case letters, digits and '-'", n, k)
			}
			found := false
			for _, in := range m.Inputs {
				found = found || (in.Name == net.Input && in.Kind == "docker-network" && in.Required)
			}
			if !found {
				return fmt.Errorf("module %s: network %s must be named by one of its required inputs of kind docker-network (got %q)", n, k, net.Input)
			}
			used := false
			for _, ov := range m.Overlays {
				used = used || containsStr(ov.NetworksAdd, k)
			}
			if !used {
				return fmt.Errorf("module %s: network %s is joined by none of its overlays (stale?)", n, k)
			}
		}
	}
	return nil
}

// requiredRuns: a module that n requires (by name, or a capability's provider)
// runs service s.
func (ms *Modes) requiredRuns(n, s string) bool {
	for _, r := range ms.Modules[n].Requires {
		for _, c := range ms.candidates(r) {
			if containsStr(ms.Modules[c].Services, s) {
				return true
			}
		}
	}
	return false
}
