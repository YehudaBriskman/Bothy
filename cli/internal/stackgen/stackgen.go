// Package stackgen turns stack/modes.yml and the repo's own compose files into
// the stack definition embedded in the binary (internal/install/stack/). It is a
// package, not only a main, so a test can regenerate in memory and compare with
// the committed copy: that is the drift check, and it needs no git.
//
// The transform is generic. Nothing here names a service or a module: which
// modules exist, what each costs and needs, which ports a mode publishes and
// what may be bind-mounted are data in stack/modes.yml. What the generator does
// to every selected service:
//
//   - build:, pull_policy: and container_name: are removed; the image becomes
//     ${BOTHY_IMAGE_<NAME>}, which the installer fills from the release manifest
//     (a digest, always);
//   - published ports are replaced by exactly the ones modes.yml lists, bound to
//     ${BOTHY_BIND};
//   - a bind mount must be an allow-listed absolute path or a relative path, which
//     becomes ./<service>/<path> under the install root; anything else is an error;
//   - networks used by fewer than two selected services are dropped, and the
//     kept ones stop being `external` and get a `bothy-` name.
//
// A stack is generated for a SET of modules (GenSet). `go generate` renders each
// mode's default set, and ALSO proves that every module can be added to every
// mode; the binary embeds the sources (stack/_source) so an installed box can
// generate the set it actually runs, with `bothy module add|remove`, at run time.
package stackgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Modes is stack/modes.yml (schema 2): the modes, and the catalogue of modules
// they are made of. A mode is only a name, a project and a default set; a
// module is the unit that is added to or removed from an installed box.
type Modes struct {
	Schema  int               `yaml:"schema"`
	Modes   map[string]Mode   `yaml:"modes"`
	Modules map[string]Module `yaml:"modules"`
}

type Mode struct {
	Title      string       `yaml:"title"`
	Project    string       `yaml:"project"`
	ReserveMiB int          `yaml:"reserve_mib"`
	Publish    []PublishRow `yaml:"publish"`
	AllowBinds []string     `yaml:"allow_binds"`
	Verify     ModeVerify   `yaml:"verify"`
	// Edge names the service that is the Traefik edge. When set, the generated
	// stack has NO docker provider and no socket: the routes every selected
	// service declares in its compose labels are rendered into a file-provider
	// config instead (edge.go), and the result is linted (no Host(), exact Path()
	// routers plus a priority-1 catch-all, no dashboard, nothing listening on an
	// unpublished port except loopback).
	Edge *EdgeSpec `yaml:"edge"`
	// Networks adjusts how a kept network is named. By default a network two
	// selected services share becomes `bothy-<name>`; keep_name keeps the repo's
	// own name (`devnet`), so a box that already runs the dev stack adopts its
	// network instead of growing a second one beside it.
	Networks map[string]NetworkSpec `yaml:"networks"`
}

type NetworkSpec struct {
	KeepName bool `yaml:"keep_name"`
}

// ModeVerify is the part of the bytes check that belongs to the mode: the
// release commit the edge must report.
type ModeVerify struct {
	VersionPath string `yaml:"version_path"`
	VersionKey  string `yaml:"version_key"`
}

type EdgeSpec struct {
	Service string `yaml:"service"` // the Traefik service
	Dir     string `yaml:"dir"`     // under the stack dir; the service's bound dynamic dir
	File    string `yaml:"file"`    // name of the generated file (default routes.yml)
}

// Module is one entry of the catalogue. Everything a module is, is data here
// and in its compose file: adding one needs no Go.
type Module struct {
	Name        string   `yaml:"-"` // the map key
	Description string   `yaml:"description"`
	Compose     string   `yaml:"compose"`
	Services    []string `yaml:"services"`
	// MemoryMiB is the declared memory cost. It must equal the sum of the
	// services' compose limits (checked at generate time), so the number a
	// person is shown is the number the budget gate uses.
	MemoryMiB int `yaml:"memory_mib"`
	// Requires lists module names or capabilities some module Provides.
	Requires []string `yaml:"requires"`
	Provides []string `yaml:"provides"`
	// Core modules are in every set and cannot be removed.
	Core bool `yaml:"core"`
	// Modes lists the modes that install this module by default. A module in no
	// mode is opt-in: added with `bothy module add`.
	Modes []string `yaml:"modes"`
	// Files are copied from the repo into <install root>/stack/<to>. A `from`
	// that is a directory is copied whole (a provisioning tree, a realm export).
	Files []FileRow `yaml:"files"`
	// Publish lists the host ports this module's services publish, like the
	// mode's own rows. `--port` moves only the mode's first row (the edge).
	Publish []PublishRow `yaml:"publish"`
	// EdgeFiles are static Traefik dynamic files (forward-auth middlewares, gates)
	// copied into the mode's edge directory and linted with the generated routes.
	EdgeFiles []EdgeFileRow `yaml:"edge_files"`
	// Volumes declares the named volumes the module's services use. A named
	// volume a service mounts must be declared here, or generation fails.
	Volumes map[string]VolumeSpec `yaml:"volumes"`
	// HostAccess is the reviewed exception to "nothing gets the host": a service
	// that binds a host path (the Docker socket, /sys, /) or runs privileged.
	// Shown by `bothy install` and `bothy module add`; refused when undeclared.
	HostAccess []HostAccessRow `yaml:"host_access"`
	// Health is the module's contract beyond the containers' own healthchecks.
	Health Health `yaml:"health"`
	// Overrides adjusts a repo service for an installed box (override.go). Data
	// only: a module's compose file is the repo's, written for a checkout.
	Overrides map[string]Override `yaml:"overrides"`
	// Secrets the module's services read from the stack's .env (secrets.go).
	Secrets []SecretRow `yaml:"secrets"`
	// Backup names the module's data a host backup must read: some of its
	// declared volumes, and directories its services bind-mount under the stack
	// dir (as stack.json lists them in mkdirs). Data, not how to copy it: the
	// host half (a timer and a script) is installed by the binary separately.
	Backup BackupSpec `yaml:"backup"`
	// UnauthenticatedRead marks a module whose edge routes serve data (logs,
	// metrics) to anyone who reaches the port: this install has no login. The
	// installer refuses such a set on a non-loopback bind unless the person opts
	// in (--expose-unauthenticated), so the default fails closed.
	UnauthenticatedRead bool `yaml:"unauthenticated_read"`
	// Gate puts a login in front of every router of the module's services when
	// the set satisfies `when` (a login module is there): each such router gets
	// the gate's middlewares appended. A read route behind a gate is no longer
	// unauthenticated, so the bind guard stops counting the module.
	Gate *GateSpec `yaml:"gate"`
	// Inputs are box-specific values with no default (inputs.go).
	Inputs []InputRow `yaml:"inputs"`
	// Overlays adjust services OTHER modules run, with the same vocabulary as
	// Overrides, while this module is in the set (#561): the cluster tier joins
	// VictoriaMetrics, bothy-ops and Headlamp to the cluster's network and mounts
	// their credentials. A row whose service is not in the set is skipped (its
	// module is optional); one that names a service no module runs is an error.
	// A volume an overlay adds belongs to this module (its mkdirs, its files).
	Overlays map[string]Override `yaml:"overlays"`
	// Networks are EXTERNAL networks this module's overlays join, each named by
	// one of its inputs (kind docker-network): the network belongs to something
	// outside the stack (minikube's), so compose never creates or removes it,
	// and its name comes from the box, never from the release.
	Networks map[string]ModuleNetwork `yaml:"networks"`
}

// ModuleNetwork is an external network a module's overlays join (see
// Module.Networks). Input names the module input that holds its Docker name.
type ModuleNetwork struct {
	Input string `yaml:"input"`
}

// GateSpec is a module's login gate (see Module.Gate).
type GateSpec struct {
	When        []string `yaml:"when"`        // module names or capabilities the set must satisfy
	Middlewares []string `yaml:"middlewares"` // appended, in order, to each of the module's routers
}

type BackupSpec struct {
	Volumes []string `yaml:"volumes"` // keys of the module's volumes
	Dirs    []string `yaml:"dirs"`    // stack-dir paths, each one of the module's mkdirs
}

// BackupRow is one thing a host backup reads, in stack.json.
type BackupRow struct {
	Module string `json:"module"`
	Volume string `json:"volume,omitempty"` // the Docker volume name
	Dir    string `json:"dir,omitempty"`    // under the stack dir
	// Input names the directory input that may put Dir elsewhere: the dir is
	// mounted ${INPUT:-./<dir>}, so when the stack's .env sets INPUT the data is
	// in THAT folder and the backup reads it there (#580; bothy migrate binds
	// the checkout's notes this way). Derived from the mount, never declared.
	Input string `json:"input,omitempty"`
}

// Health: what must be true, read as BYTES (not a status code), after an apply.
type Health struct {
	Bytes []BytesRow `yaml:"bytes"` // a path served through the edge equals a file inside a service
	HTTP  []HTTPRow  `yaml:"http"`  // a path served through the edge contains this text
}

type HTTPRow struct {
	Path     string `yaml:"path" json:"path"`
	Contains string `yaml:"contains" json:"contains"`
	// BehindLogin is computed: every router matching the path is gated. The
	// installer then proves the gate (the edge answers 401 without a login)
	// instead of the bytes, which only a signed-in browser can read; the
	// containers' healthchecks cover the backend.
	BehindLogin bool `yaml:"-" json:"behind_login,omitempty"`
}

type PublishRow struct {
	Service   string `yaml:"service" json:"service"`
	Container int    `yaml:"container" json:"container"`
	Env       string `yaml:"env" json:"env"`
	Default   int    `yaml:"default" json:"default"`
	// Loopback publishes the port on 127.0.0.1 ONLY, whatever --bind says: a
	// port for tools on this machine (psql, an MCP server), never for the
	// network (#596). Never 0.0.0.0, never the box's address.
	Loopback bool `yaml:"loopback" json:"loopback,omitempty"`
}

// LoopbackAddr is where a loopback publish row binds.
const LoopbackAddr = "127.0.0.1"

// Bind is the host address the row publishes on: 127.0.0.1 for a loopback row,
// else the install's --bind.
func (p PublishRow) Bind(bind string) string {
	if p.Loopback {
		return LoopbackAddr
	}
	return bind
}

type FileRow struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

// EdgeFileRow is one static file for the edge's dynamic directory. To is the
// file name there (default: the base name of From).
type EdgeFileRow struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
	// When lists modules or capabilities the set must satisfy for the file to be
	// part of the edge (a route file whose routers use a login's gates).
	When []string `yaml:"when"`
}

// VolumeSpec is one named volume of a module. The volume is `bothy-<name>`
// unless external_name is set: then that exact name is used, so a box that
// already has the volume (the dev stack's) adopts it, and a box that does not
// gets it created under that name. It is never `external: true`, which would
// make a fresh box fail.
type VolumeSpec struct {
	ExternalName string `yaml:"external_name"`
}

// HostAccessRow is one service's declared host access.
type HostAccessRow struct {
	Module     string   `yaml:"-" json:"module"`
	Service    string   `yaml:"service" json:"service"`
	Binds      []string `yaml:"binds" json:"binds,omitempty"` // host paths, each mounted read-only
	Privileged bool     `yaml:"privileged" json:"privileged,omitempty"`
	Reason     string   `yaml:"reason" json:"reason"`
}

// VolumeMeta is a named volume of the generated set.
type VolumeMeta struct {
	Name    string `json:"name"`    // the Docker volume name
	Module  string `json:"module"`  // its owner
	Adopted bool   `json:"adopted"` // external_name: may hold data the install did not create
}

// VerifySpec is what the installer checks after `up`, for the whole set.
type VerifySpec struct {
	VersionPath string     `json:"version_path"`
	VersionKey  string     `json:"version_key"`
	Bytes       []BytesRow `json:"bytes"`
	HTTP        []HTTPRow  `json:"http,omitempty"`
}

type BytesRow struct {
	Path    string `yaml:"path" json:"path"`
	Service string `yaml:"service" json:"service"`
	File    string `yaml:"file" json:"file"`
}

// SchemaVersion is the modes.yml and stack.json schema this code reads and writes.
const SchemaVersion = 2

// Meta is stack.json: what the installer needs to know about a generated stack
// without parsing compose.
type Meta struct {
	Schema     int          `json:"schema"`
	Mode       string       `json:"mode"`
	Title      string       `json:"title"`
	Project    string       `json:"project"`
	ReserveMiB int          `json:"reserve_mib"`
	Modules    []ModuleMeta `json:"modules"`
	Services   []Service    `json:"services"`
	Publish    []PublishRow `json:"publish"`
	Mkdirs     []string     `json:"mkdirs"`
	Files      []string     `json:"files"`
	Networks   []string     `json:"networks"`
	Verify     VerifySpec   `json:"verify"`
	Secrets    []SecretRow  `json:"secrets,omitempty"` // names and kinds only; values never leave the machine
	// Volumes and HostAccess are omitted when empty, so a set with neither has
	// the stack.json it had before they existed.
	Volumes    []VolumeMeta    `json:"volumes,omitempty"`
	HostAccess []HostAccessRow `json:"host_access,omitempty"`
	// Backup is what a host backup reads (omitted when nothing is declared).
	Backup []BackupRow `json:"backup,omitempty"`
	// Inputs are the set's box-specific values (omitted when none).
	Inputs []InputRow `json:"inputs,omitempty"`
	// KeptNetworks keep the repo's name (a mode's keep_name). They are external
	// to the compose project: the installer creates one that is missing, and
	// `compose down` never removes one other containers may share.
	KeptNetworks []string `json:"kept_networks,omitempty"`
}

// ModuleMeta is one member of the generated set.
type ModuleMeta struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	MemMiB      int          `json:"mem_mib"`
	Core        bool         `json:"core,omitempty"`
	Requires    []string     `json:"requires"` // as declared
	Provides    []string     `json:"provides"`
	Services    []string     `json:"services"`
	Files       []string     `json:"files"`  // files this module owns, under the stack dir
	Mkdirs      []string     `json:"mkdirs"` // directories its services bind-mount (kept on remove: they may hold data)
	Publish     []PublishRow `json:"publish,omitempty"`
	// Secrets names the secrets it declares (kept on remove, like data).
	Secrets []string `json:"secrets,omitempty"`
	// UnauthenticatedRead: its routes serve data with no login (see Module).
	UnauthenticatedRead bool `json:"unauthenticated_read,omitempty"`
	// LoginGated: declared unauthenticated_read, but every router to its
	// services is behind a forwardAuth gate in this set, so it is not.
	LoginGated bool     `json:"login_gated,omitempty"`
	Inputs     []string `json:"inputs,omitempty"`
	// Overlays names the services of other modules it adjusts in this set.
	Overlays []string `json:"overlays,omitempty"`
}

type Service struct {
	Name     string `json:"name"`
	Module   string `json:"module"`
	ImageKey string `json:"image_key"` // the key in the release manifest
	ImageVar string `json:"image_var"` // the compose variable the installer sets
	Own      bool   `json:"own"`       // true: manifest.images; false: manifest.third_party
	MemMiB   int    `json:"mem_mib"`
	// Job: the service runs to completion (compose `restart: "no"`), a one-shot
	// that prepares another (a database role, a realm). Healthy = exited 0.
	Job bool `json:"job,omitempty"`
}

var memRe = regexp.MustCompile(`^(\d+)([kKmMgG]?)[bB]?$`)

// MemMiB parses a compose memory limit ("64m", "1g") into MiB (rounded up).
func MemMiB(s string) (int, error) {
	m := memRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("cannot read memory limit %q", s)
	}
	n, _ := strconv.Atoi(m[1])
	switch strings.ToLower(m[2]) {
	case "k":
		return (n + 1023) / 1024, nil
	case "g":
		return n * 1024, nil
	case "m":
		return n, nil
	}
	return (n + 1<<20 - 1) >> 20, nil
}

// ImageKey is the release-manifest name of an image reference in a compose file:
// the last path segment without tag or digest.
func ImageKey(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	seg := ref[strings.LastIndex(ref, "/")+1:]
	if i := strings.Index(seg, ":"); i >= 0 {
		seg = seg[:i]
	}
	return seg
}

// ImageVar is the compose variable for an image key.
func ImageVar(key string) string {
	return "BOTHY_IMAGE_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(key))
}

// SourceDir is where Generate puts the sources the binary needs to generate a
// set at run time, under the embed root. It has the repo's layout, so it is
// itself a valid fs.FS for Load and GenSet.
const SourceDir = "stack/_source"

// Generate renders every mode's default set under repo/stack/modes.yml, and the
// sources for run-time generation. The result maps a path (relative to the embed
// root, slash-separated) to its bytes. It also proves, so a bad module fails at
// generate time and never on someone's box, that every module can be added to
// every mode's default set.
func Generate(repo string) (map[string][]byte, error) {
	fsys := os.DirFS(repo)
	ms, err := Load(fsys)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	modes := make([]string, 0, len(ms.Modes))
	for n := range ms.Modes {
		modes = append(modes, n)
	}
	sort.Strings(modes)
	mods := ms.ModuleNames()
	need := ImagesFile{Schema: 1, Modes: map[string]ModeImages{}}
	for _, mode := range modes {
		def, err := ms.DefaultSet(mode)
		if err != nil {
			return nil, fmt.Errorf("mode %s: %w", mode, err)
		}
		set, err := GenSet(fsys, ms, mode, def)
		if err != nil {
			return nil, fmt.Errorf("mode %s: %w", mode, err)
		}
		base := "stack/" + mode + "/"
		out[base+"compose.yml.tmpl"] = set.Compose
		mj, err := json.MarshalIndent(set.Meta, "", "  ")
		if err != nil {
			return nil, err
		}
		out[base+"stack.json"] = append(mj, '\n')
		for p, b := range set.Files {
			out[base+"files/"+p] = b
		}
		mi := ModeImages{Default: needs(set.Meta.Services, nil), Addable: []ImageNeed{}}
		inDefault := map[string]bool{}
		for _, s := range set.Meta.Services {
			inDefault[s.Name] = true
		}
		for _, m := range mods {
			added, err := GenSet(fsys, ms, mode, append(append([]string{}, def...), m))
			if err != nil {
				return nil, fmt.Errorf("mode %s: adding module %s: %w", mode, m, err)
			}
			for _, n := range needs(added.Meta.Services, inDefault) {
				if !inDefault[n.Service] {
					inDefault[n.Service] = true
					mi.Addable = append(mi.Addable, n)
				}
			}
		}
		sort.Slice(mi.Addable, func(i, j int) bool { return mi.Addable[i].Service < mi.Addable[j].Service })
		need.Modes[mode] = mi
		if _, err := GenSet(fsys, ms, mode, nil); err != nil {
			return nil, fmt.Errorf("mode %s: the core modules alone: %w", mode, err)
		}
	}
	nj, err := json.MarshalIndent(need, "", "  ")
	if err != nil {
		return nil, err
	}
	out[ImagesPath] = append(nj, '\n')
	// the sources, for run-time generation
	raw, err := fs.ReadFile(fsys, "stack/modes.yml")
	if err != nil {
		return nil, err
	}
	out[SourceDir+"/stack/modes.yml"] = raw
	// A compose file is bundled PRUNED to the services some module selects, with
	// the two things the generator reads only for their presence normalised: the
	// image (its key is all that is used, so a Dependabot pin bump does not make
	// the embedded copy stale; the installer takes the digest from the release
	// manifest) and `build`. Everything else the generator uses is kept as is.
	wanted := map[string]map[string]bool{}
	for _, m := range mods {
		mod := ms.Modules[m]
		// a module with no compose runs no service of its own (only overlays)
		if mod.Compose != "" && wanted[mod.Compose] == nil {
			wanted[mod.Compose] = map[string]bool{}
		}
		for _, s := range mod.Services {
			wanted[mod.Compose][s] = true
		}
		var srcs []string
		for _, f := range mod.Files {
			pairs, err := expandFile(fsys, f)
			if err != nil {
				return nil, fmt.Errorf("module %s: %w", m, err)
			}
			for _, pr := range pairs {
				srcs = append(srcs, pr.from)
			}
		}
		for _, ef := range mod.EdgeFiles {
			srcs = append(srcs, path.Clean(ef.From))
		}
		for _, src := range srcs {
			b, err := fs.ReadFile(fsys, src)
			if err != nil {
				return nil, err
			}
			out[SourceDir+"/"+src] = b
		}
	}
	for p, svcs := range wanted {
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		all, _ := doc["services"].(map[string]any)
		keep := map[string]any{}
		for s := range svcs {
			def, ok := all[s].(map[string]any)
			if !ok {
				continue // GenSet names the missing service
			}
			nd := map[string]any{}
			for k, v := range def {
				nd[k] = v
			}
			if img, ok := nd["image"].(string); ok {
				nd["image"] = ImageKey(img)
			}
			if _, ok := nd["build"]; ok {
				nd["build"] = true
			}
			keep[s] = nd
		}
		var buf bytes.Buffer
		buf.WriteString("# GENERATED by cli/cmd/stackgen: " + p + " pruned to the services stack/modes.yml selects.\n")
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(map[string]any{"services": keep}); err != nil {
			return nil, err
		}
		out[SourceDir+"/"+path.Clean(p)+".src"] = buf.Bytes() // not compose*.yml: release tooling scans repo trees for those
	}
	return out, nil
}

// ImagesPath is where Generate writes ImagesFile, under the embed root.
const ImagesPath = "stack/images.json"

// ImagesFile is every image each mode can need from a release manifest: the
// services of its default set, and those any module adds (`bothy module add`).
// scripts/checks/release-modes.sh reads it, with no Go, and fails CI and the
// release when the manifest a release publishes cannot satisfy a mode (#536).
type ImagesFile struct {
	Schema int                   `json:"schema"`
	Modes  map[string]ModeImages `json:"modes"`
}

// ModeImages is one mode's row of ImagesFile.
type ModeImages struct {
	Default []ImageNeed `json:"default"`
	Addable []ImageNeed `json:"addable"`
}

// ImageNeed is one service's image, by the key and section of the manifest the
// installer looks it up in (Manifest.Lookup): own -> images, else third_party.
type ImageNeed struct {
	Service  string `json:"service"`
	Module   string `json:"module"`
	ImageKey string `json:"image_key"`
	Own      bool   `json:"own"`
}

func needs(svcs []Service, skip map[string]bool) []ImageNeed {
	out := []ImageNeed{}
	for _, s := range svcs {
		if !skip[s.Name] {
			out = append(out, ImageNeed{Service: s.Name, Module: s.Module, ImageKey: s.ImageKey, Own: s.Own})
		}
	}
	return out
}

// SetOut is one generated stack.
type SetOut struct {
	Compose []byte
	Meta    Meta
	Files   map[string][]byte // path under the stack dir -> content
}

// GenSet generates the stack of `mode` for the module set `names` (core modules
// and everything they require are added). It is pure: the same inputs give the
// same bytes.
func GenSet(fsys fs.FS, ms *Modes, mode string, names []string) (*SetOut, error) {
	m, ok := ms.Modes[mode]
	if !ok {
		return nil, fmt.Errorf("no mode %q", mode)
	}
	if m.Project == "" {
		return nil, fmt.Errorf("mode %s needs a project", mode)
	}
	set, err := ms.Closure(names)
	if err != nil {
		return nil, err
	}
	inSet := map[string]bool{}
	for _, n := range set {
		inSet[n] = true
	}
	satisfied := func(reqs []string) bool {
		for _, r := range reqs {
			if !anyIn(ms.candidates(r), inSet) {
				return false
			}
		}
		return true
	}
	// the published ports: the mode's rows first (the first is the one --port
	// moves), then each module's, in set order
	publish := append([]PublishRow{}, m.Publish...)
	hostAccess := map[string]HostAccessRow{} // service -> its declared exception
	var hostRows []HostAccessRow
	for _, mn := range set {
		mod := ms.Modules[mn]
		publish = append(publish, mod.Publish...)
		for _, h := range mod.HostAccess {
			h.Module = mn
			if m.Edge != nil && h.Service == m.Edge.Service {
				return nil, fmt.Errorf("module %s: the edge (%s) never gets host access", mn, h.Service)
			}
			hostAccess[h.Service] = h
			hostRows = append(hostRows, h)
		}
	}
	netName := func(n string) string {
		if m.Networks[n].KeepName {
			return n
		}
		return "bothy-" + n
	}
	type sel struct {
		module string
		dir    string // repo-relative dir of the compose file
		def    map[string]any
	}
	selected := map[string]sel{}
	owner := map[string]string{} // service -> module
	var order []string
	docs := map[string]map[string]any{}
	for _, mn := range set {
		mod := ms.Modules[mn]
		if len(mod.Services) == 0 {
			continue // overlays only (applied below)
		}
		doc, ok := docs[mod.Compose]
		if !ok {
			b, err := readCompose(fsys, mod.Compose)
			if err != nil {
				return nil, fmt.Errorf("module %s: %w", mn, err)
			}
			if err := yaml.Unmarshal(b, &doc); err != nil {
				return nil, fmt.Errorf("%s: %w", mod.Compose, err)
			}
			docs[mod.Compose] = doc
		}
		svcs, _ := doc["services"].(map[string]any)
		for _, s := range mod.Services {
			def, ok := svcs[s].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s has no service %q", mod.Compose, s)
			}
			if _, dup := selected[s]; dup {
				return nil, fmt.Errorf("service %q selected twice", s)
			}
			if ov, ok := mod.Overrides[s]; ok {
				var oerr error
				if def, oerr = applyOverride(def, ov); oerr != nil {
					return nil, fmt.Errorf("module %s: override of %s: %w", mn, s, oerr)
				}
			}
			selected[s] = sel{mn, path.Dir(mod.Compose), def}
			owner[s] = mn
			order = append(order, s)
		}
	}
	sort.Strings(order)
	for _, mn := range set {
		for s := range ms.Modules[mn].Overrides {
			if sv, ok := selected[s]; !ok || sv.module != mn {
				return nil, fmt.Errorf("module %s: override names %q, which it does not select", mn, s)
			}
		}
	}
	// Overlays: a module adjusting a service another module of the set runs,
	// after that module's own override and before its gate (so a route an
	// overlay adds is gated like the rest). A volume the overlay adds is the
	// overlaying module's: its mkdirs, and it must declare a named one.
	ovVol := map[string]map[string]string{} // service -> volume entry -> overlaying module
	overlaid := map[string][]string{}       // module -> services it overlays in this set
	dirInput := map[string]string{}         // stack dir -> the directory input that can relocate it
	ovSame := map[string]bool{}             // service\x00volume entry: an overlay's replacement of an owner's mount
	for _, mn := range set {
		mod := ms.Modules[mn]
		for _, s := range sortedOverlayKeys(mod.Overlays) {
			sv, ok := selected[s]
			if !ok {
				continue // its module is not in the set: nothing to adjust
			}
			if sv.module == mn {
				return nil, fmt.Errorf("module %s: overlay names its own service %q (use overrides)", mn, s)
			}
			before, beforeSrc := map[string]bool{}, map[string]string{} // target -> source
			for _, v := range strList(sv.def["volumes"]) {
				before[v], beforeSrc[volTarget(v)] = true, volSource(v)
			}
			def, err := applyOverride(sv.def, mod.Overlays[s])
			if err != nil {
				return nil, fmt.Errorf("module %s: overlay of %s: %w", mn, s, err)
			}
			for _, v := range strList(def["volumes"]) {
				if !before[v] {
					if ovVol[s] == nil {
						ovVol[s] = map[string]string{}
					}
					ovVol[s][v] = mn
					if src, ok := beforeSrc[volTarget(v)]; ok && src == volSource(v) {
						// the owner's folder at the same target, mounted differently
						// (a :ro bind made :rw, or made the person's choice through a
						// path input): still the owner's data - its mkdir, its backup row
						ovSame[s+"\x00"+v] = true
					}
				}
			}
			sv.def = def
			selected[s] = sv
			overlaid[mn] = append(overlaid[mn], s)
		}
	}
	for _, s := range order {
		sv := selected[s]
		if g := ms.Modules[sv.module].Gate; g != nil && satisfied(g.When) {
			sv.def = gateRouters(sv.def, g.Middlewares)
			selected[s] = sv
		}
	}
	// external networks the set's modules declare (named by an input)
	extNet := map[string]string{} // network key -> input name
	for _, mn := range set {
		for n, mnet := range ms.Modules[mn].Networks {
			extNet[n] = mnet.Input
		}
	}

	// A network is kept only when two selected services attach to it.
	netUse := map[string]int{}
	for _, s := range order {
		for _, n := range netNames(selected[s].def["networks"]) {
			netUse[n]++
		}
	}
	keep := map[string]bool{}
	var kept []string
	for n, c := range netUse {
		if c >= 2 || extNet[n] != "" {
			keep[n] = true
			kept = append(kept, n)
		}
	}
	sort.Strings(kept)

	allow := map[string]bool{}
	for _, a := range m.AllowBinds {
		allow[a] = true
	}
	meta := Meta{Schema: SchemaVersion, Mode: mode, Title: m.Title, Project: m.Project, ReserveMiB: m.ReserveMiB,
		Publish: m.Publish, Mkdirs: []string{}, Files: []string{}, Networks: []string{},
		Verify: VerifySpec{VersionPath: m.Verify.VersionPath, VersionKey: m.Verify.VersionKey, Bytes: []BytesRow{}}}
	meta.Publish = publish
	meta.HostAccess = hostRows
	for _, n := range kept {
		if extNet[n] == "" {
			meta.Networks = append(meta.Networks, netName(n))
		}
	}
	services := map[string]any{}
	mkdirs := map[string]bool{}
	modMkdirs := map[string]map[string]bool{}
	modMem := map[string]int{}
	volumes := map[string]VolumeMeta{}       // docker volume name -> meta
	volUsed := map[string]map[string]bool{}  // module -> declared volume keys some service mounts
	hostUsed := map[string]map[string]bool{} // service -> host_access binds it mounts
	healthy := map[string]bool{}             // module -> some service carries a healthcheck
	for _, s := range order {
		d := selected[s]
		def := map[string]any{}
		for k, v := range d.def {
			def[k] = v
		}
		_, own := def["build"]
		img, _ := def["image"].(string)
		if img == "" {
			return nil, fmt.Errorf("service %s has no image", s)
		}
		key := ImageKey(img)
		ivar := ImageVar(key)
		for _, k := range []string{"build", "container_name", "pull_policy", "ports", "networks", "volumes"} {
			delete(def, k)
		}
		job := fmt.Sprint(def["restart"]) == "no"
		def["image"] = "${" + ivar + ":?not set: run bothy install}"
		def["pull_policy"] = "never" // the installer pulls by digest first; compose never decides what to fetch
		if hc, ok := def["healthcheck"].(map[string]any); ok && hc["disable"] != true {
			healthy[d.module] = true // a disabled check is no contract
		}

		// ports
		var ports []any
		for _, p := range publish {
			if p.Service == s && p.Loopback {
				ports = append(ports, fmt.Sprintf("%s:${%s:-%d}:%d", LoopbackAddr, p.Env, p.Default, p.Container))
			} else if p.Service == s {
				ports = append(ports, fmt.Sprintf("${BOTHY_BIND:-127.0.0.1}:${%s:-%d}:%d", p.Env, p.Default, p.Container))
			}
		}
		if len(ports) > 0 {
			def["ports"] = ports
		}
		// networks
		var nets []any
		for _, n := range netNames(d.def["networks"]) {
			if keep[n] {
				nets = append(nets, netName(n))
			}
		}
		if len(nets) > 0 {
			def["networks"] = nets
		}
		// volumes
		if vols, ok := d.def["volumes"].([]any); ok {
			var nv []any
			for _, v := range vols {
				vs, ok := v.(string)
				if !ok {
					return nil, fmt.Errorf("service %s: only short-form volumes are supported", s)
				}
				vm := d.module                 // whose mount this is: the owner's, or an overlay's
				remount := ovSame[s+"\x00"+vs] // an overlay re-mounting the owner's own folder
				om := ovVol[s][vs]
				if om != "" && !remount {
					vm = om
				}
				// A checkout live-state path is written ${BOTHY_X:-./rel} (scripts/lib/
				// paths.tsv, #531). The installed layout is the installer's to decide,
				// so its default is taken as the source and the variable dropped:
				// the generated stack is what it was before the variable existed.
				vs = stripLiveVar(vs)
				// ${INPUT:-./rel}:/target:ro - a directory input of the mount's
				// module replaces its own folder; read-only, except (#580) when
				// ANOTHER module's overlay re-mounts that same folder :rw (the
				// owner's input, the owner's default): the write grant is then a
				// reviewed module of its own (files-write, which requires a
				// login), never the input's.
				if m := inputBindRe.FindStringSubmatch(vs); m != nil {
					if !ms.moduleHasInput(vm, m[1], "directory") {
						return nil, fmt.Errorf("service %s: volume %q: %s is not a directory input of module %s", s, vs, m[1], vm)
					}
					if strings.Contains(m[2], "..") || (m[4] != "ro" && !(m[4] == "rw" && remount)) {
						return nil, fmt.Errorf("service %s: volume %q: a bind chosen by an input must be ./relative by default and mounted read-only (:ro); only another module's overlay of the same folder may make it :rw", s, vs)
					}
					rel := path.Join(s, strings.TrimPrefix(m[2], "./"))
					mkdirs[rel] = true
					if modMkdirs[vm] == nil {
						modMkdirs[vm] = map[string]bool{}
					}
					modMkdirs[vm][rel] = true
					dirInput[rel] = m[1]
					nv = append(nv, "${"+m[1]+":-./"+rel+"}"+m[3])
					continue
				}
				parts := strings.SplitN(vs, ":", 3)
				if len(parts) < 2 {
					return nil, fmt.Errorf("service %s: volume %q has no target", s, vs)
				}
				src := parts[0]
				ha, hasHA := hostAccess[s]
				switch {
				case allow[src]:
				case hasHA && containsStr(ha.Binds, src):
					if len(parts) != 3 || parts[2] != "ro" {
						return nil, fmt.Errorf("service %s: host_access bind %q must be mounted read-only (:ro)", s, vs)
					}
					if hostUsed[s] == nil {
						hostUsed[s] = map[string]bool{}
					}
					hostUsed[s][src] = true
				case strings.HasPrefix(src, "../"):
					// ../<service>/<path>: another service's directory (#576), from an
					// overlay only and read-only only. Dropped when that service is not
					// in the set; made by the installer like any mkdir.
					rel := strings.TrimPrefix(src, "../")
					other, sub, _ := strings.Cut(rel, "/")
					switch {
					case om == "":
						return nil, fmt.Errorf("service %s mounts %q: only an overlay may name another service's directory", s, src)
					case sub == "" || path.Clean(rel) != rel || strings.Contains(rel, "..") || other == s:
						return nil, fmt.Errorf("module %s: overlay of %s mounts %q: write ../<another service>/<path>", om, s, src)
					case len(parts) != 3 || parts[2] != "ro":
						return nil, fmt.Errorf("module %s: overlay of %s mounts %q: another service's directory is mounted read-only (:ro)", om, s, src)
					}
					if _, ok := selected[other]; !ok {
						if !ms.runsService(other) {
							return nil, fmt.Errorf("module %s: overlay of %s mounts %q, but no module runs a service %q", om, s, src, other)
						}
						continue // that service is not in the set: nothing to mount
					}
					mkdirs[rel] = true
					if modMkdirs[vm] == nil {
						modMkdirs[vm] = map[string]bool{}
					}
					modMkdirs[vm][rel] = true
					parts[0] = "./" + rel
				case strings.HasPrefix(src, "./") && !strings.Contains(src, ".."):
					rel := path.Join(s, strings.TrimPrefix(src, "./"))
					mkdirs[rel] = true
					if modMkdirs[vm] == nil {
						modMkdirs[vm] = map[string]bool{}
					}
					modMkdirs[vm][rel] = true
					parts[0] = "./" + rel
				case !strings.ContainsAny(src, "/.$"):
					spec, ok := ms.Modules[vm].Volumes[src]
					if !ok {
						return nil, fmt.Errorf("service %s: named volume %q is not declared under module %s's volumes in stack/modes.yml", s, src, vm)
					}
					name := "bothy-" + src
					if spec.ExternalName != "" {
						name = spec.ExternalName
					}
					volumes[name] = VolumeMeta{Name: name, Module: vm, Adopted: spec.ExternalName != ""}
					if volUsed[vm] == nil {
						volUsed[vm] = map[string]bool{}
					}
					volUsed[vm][src] = true
					parts[0] = name
				default:
					return nil, fmt.Errorf("service %s mounts %q, which an installed box does not have; allow it in stack/modes.yml or drop the service from this mode", s, src)
				}
				nv = append(nv, strings.Join(parts, ":"))
			}
			if len(nv) > 0 {
				def["volumes"] = nv
			}
		}
		// network names inside commands (traefik's --providers.docker.network=devnet)
		if cmd, ok := def["command"].([]any); ok {
			var nc []any
			for _, c := range cmd {
				cs, _ := c.(string)
				for n := range keep {
					if strings.HasSuffix(cs, "="+n) {
						cs = strings.TrimSuffix(cs, n) + netName(n)
					}
				}
				nc = append(nc, cs)
			}
			def["command"] = nc
		}
		mem := 0
		if dep, ok := def["deploy"].(map[string]any); ok {
			if r, ok := dep["resources"].(map[string]any); ok {
				if l, ok := r["limits"].(map[string]any); ok {
					if ms, ok := l["memory"].(string); ok {
						v, err := MemMiB(ms)
						if err != nil {
							return nil, fmt.Errorf("service %s: %w", s, err)
						}
						mem = v
					}
				}
			}
		}
		if mem == 0 {
			return nil, fmt.Errorf("service %s has no memory limit; every BothyBox container must have one", s)
		}
		modMem[d.module] += mem
		services[s] = def
		meta.Services = append(meta.Services, Service{Name: s, Module: d.module, ImageKey: key, ImageVar: ivar, Own: own, MemMiB: mem, Job: job})
	}
	for _, p := range publish {
		if _, ok := services[p.Service]; !ok {
			return nil, fmt.Errorf("publish names unknown service %q", p.Service)
		}
		if _, ok := hostAccess[p.Service]; ok {
			return nil, fmt.Errorf("service %s has host access and publishes a port: a service that holds the host is never reachable from outside", p.Service)
		}
	}
	for _, mn := range set {
		for v := range ms.Modules[mn].Volumes {
			if !volUsed[mn][v] {
				return nil, fmt.Errorf("module %s declares volume %q, which none of its services mounts (stale?)", mn, v)
			}
		}
	}
	for _, h := range hostRows {
		for _, b := range h.Binds {
			if !hostUsed[h.Service][b] {
				return nil, fmt.Errorf("module %s: host_access bind %q matches no mount of %s (stale?)", h.Module, b, h.Service)
			}
		}
		for _, l := range labelList(selected[h.Service].def["labels"]) {
			if strings.EqualFold(l, "traefik.enable=true") {
				return nil, fmt.Errorf("service %s has host access and an edge route: a service that holds the host is never reachable from outside", h.Service)
			}
		}
	}
	files := map[string][]byte{}
	modFiles := map[string][]string{}
	var view *edgeView
	// the generated edge: file-provider routes from the services' labels
	if m.Edge != nil {
		defs := map[string]map[string]any{}
		for _, s := range order {
			defs[s] = selected[s].def
		}
		var static []edgeStatic
		for _, mn := range set {
			for _, ef := range ms.Modules[mn].EdgeFiles {
				if !satisfied(ef.When) {
					continue
				}
				b, err := fs.ReadFile(fsys, ef.From)
				if err != nil {
					return nil, fmt.Errorf("module %s: edge file: %w", mn, err)
				}
				static = append(static, edgeStatic{module: mn, name: edgeFileName(ef), body: b})
			}
		}
		routes, v, err := genEdge(m, publish, defs, services, static)
		if err != nil {
			return nil, err
		}
		view = v
		for _, st := range static {
			to := path.Join(m.Edge.Dir, st.name)
			if _, dup := files[to]; dup || st.name == edgeFile(m.Edge) {
				return nil, fmt.Errorf("module %s: edge file %s collides with another file in %s", st.module, st.name, m.Edge.Dir)
			}
			files[to] = st.body
			meta.Files = append(meta.Files, to)
			modFiles[st.module] = append(modFiles[st.module], to)
			if modMkdirs[st.module] == nil {
				modMkdirs[st.module] = map[string]bool{}
			}
			modMkdirs[st.module][m.Edge.Dir] = true
		}
		to := path.Join(m.Edge.Dir, edgeFile(m.Edge))
		files[to] = routes
		meta.Files = append(meta.Files, to)
		mkdirs[m.Edge.Dir] = true
		eo := owner[m.Edge.Service]
		modFiles[eo] = append(modFiles[eo], to)
		if modMkdirs[eo] == nil {
			modMkdirs[eo] = map[string]bool{}
		}
		modMkdirs[eo][m.Edge.Dir] = true
	}
	for _, mn := range set {
		if len(ms.Modules[mn].EdgeFiles) > 0 && m.Edge == nil {
			return nil, fmt.Errorf("module %s has edge_files but mode %s has no edge", mn, mode)
		}
	}
	if err := lintStack(services, hostAccess); err != nil {
		return nil, err
	}
	// static files
	for _, mn := range set {
		for _, f := range ms.Modules[mn].Files {
			if to := path.Clean(f.To); strings.HasPrefix(to, "..") || path.IsAbs(to) {
				return nil, fmt.Errorf("module %s: file target %q escapes the stack directory", mn, f.To)
			}
			pairs, err := expandFile(fsys, f)
			if err != nil {
				return nil, fmt.Errorf("module %s: %w", mn, err)
			}
			for _, pr := range pairs {
				to := pr.to
				if _, dup := files[to]; dup {
					return nil, fmt.Errorf("module %s: file %s is written twice", mn, to)
				}
				b, err := fs.ReadFile(fsys, pr.from)
				if err != nil {
					return nil, err
				}
				files[to] = b
				meta.Files = append(meta.Files, to)
				mkdirs[path.Dir(to)] = true
				modFiles[mn] = append(modFiles[mn], to)
				if modMkdirs[mn] == nil {
					modMkdirs[mn] = map[string]bool{}
				}
				modMkdirs[mn][path.Dir(to)] = true
			}
		}
	}
	// per-module meta, and the set's bytes contract
	for _, mn := range set {
		mod := ms.Modules[mn]
		if modMem[mn] != mod.MemoryMiB {
			return nil, fmt.Errorf("module %s declares memory_mib %d but its services' limits add up to %d: the number shown to a person must be the one the budget gate uses", mn, mod.MemoryMiB, modMem[mn])
		}
		// a module that runs nothing (only overlays) has its targets' contract
		if len(mod.Services) > 0 && !healthy[mn] && len(mod.Health.Bytes) == 0 && len(mod.Health.HTTP) == 0 {
			return nil, fmt.Errorf("module %s has no health contract: give one of its services a healthcheck, or declare health.http / health.bytes", mn)
		}
		mm := ModuleMeta{Name: mn, Description: mod.Description, MemMiB: mod.MemoryMiB, Core: mod.Core, UnauthenticatedRead: mod.UnauthenticatedRead,
			Requires: nz(mod.Requires), Provides: nz(mod.Provides), Services: nz(mod.Services)}
		// "Unauthenticated" is a property of the routes, not of the module: when
		// every router to its services is behind a login in THIS set, it is not.
		if mod.UnauthenticatedRead && view != nil {
			open := false
			for _, s := range mod.Services {
				open = open || view.open[s]
			}
			mm.UnauthenticatedRead, mm.LoginGated = open, !open
		}
		for _, in := range mod.Inputs {
			mm.Inputs = append(mm.Inputs, in.Name)
		}
		mm.Overlays = overlaid[mn]
		sort.Strings(modFiles[mn])
		mm.Files = nz(modFiles[mn])
		mm.Mkdirs = sortedKeys(modMkdirs[mn])
		for _, sr := range mod.Secrets {
			mm.Secrets = append(mm.Secrets, sr.Name)
		}
		mm.Publish = mod.Publish
		meta.Modules = append(meta.Modules, mm)
		for _, v := range mod.Backup.Volumes {
			spec, ok := mod.Volumes[v]
			if !ok {
				return nil, fmt.Errorf("module %s: backup names volume %q, which it does not declare", mn, v)
			}
			name := "bothy-" + v
			if spec.ExternalName != "" {
				name = spec.ExternalName
			}
			meta.Backup = append(meta.Backup, BackupRow{Module: mn, Volume: name})
		}
		for _, d := range mod.Backup.Dirs {
			if !modMkdirs[mn][d] {
				return nil, fmt.Errorf("module %s: backup names dir %q, which none of its services mounts (have: %s)", mn, d, strings.Join(sortedKeys(modMkdirs[mn]), ", "))
			}
			meta.Backup = append(meta.Backup, BackupRow{Module: mn, Dir: d, Input: dirInput[d]})
		}
		for _, br := range mod.Health.Bytes {
			if view.behindLogin(br.Path) {
				return nil, fmt.Errorf("module %s: health bytes row %s is behind a login in this set; only an http row can be (its gate is what gets proved)", mn, br.Path)
			}
		}
		meta.Verify.Bytes = append(meta.Verify.Bytes, mod.Health.Bytes...)
		for _, hr := range mod.Health.HTTP {
			p := hr.Path
			if i := strings.IndexByte(p, '?'); i >= 0 {
				p = p[:i]
			}
			hr.BehindLogin = view.behindLogin(p)
			meta.Verify.HTTP = append(meta.Verify.HTTP, hr)
		}
	}
	for d := range mkdirs {
		if d != "." {
			meta.Mkdirs = append(meta.Mkdirs, d)
		}
	}
	sort.Strings(meta.Mkdirs)
	sort.Strings(meta.Files)
	meta.Secrets = ms.setSecrets(set)
	meta.Inputs = ms.setInputs(set)

	networks := map[string]any{}
	for _, n := range kept {
		if in := extNet[n]; in != "" {
			// external and named by the box (an input): it belongs to the
			// cluster, so compose neither creates nor removes it
			networks[netName(n)] = map[string]any{"name": "${" + in + ":?set it with bothy install --" + ms.inputFlag(in) + "}", "external": true}
			continue
		}
		if m.Networks[n].KeepName {
			// external: compose never creates or removes it; the installer creates
			// it when missing, uninstall leaves it to whoever else uses it
			networks[netName(n)] = map[string]any{"name": netName(n), "external": true}
			meta.KeptNetworks = append(meta.KeptNetworks, netName(n))
			continue
		}
		networks[netName(n)] = map[string]any{"name": netName(n)}
	}
	doc := map[string]any{"name": m.Project, "services": services}
	if len(networks) > 0 {
		doc["networks"] = networks
	}
	if len(volumes) > 0 {
		vd := map[string]any{}
		for _, n := range sortedKeysV(volumes) {
			vd[n] = map[string]any{"name": n}
			meta.Volumes = append(meta.Volumes, volumes[n])
		}
		doc["volumes"] = vd
	}
	var buf bytes.Buffer
	buf.WriteString("# GENERATED by cli/cmd/stackgen from stack/modes.yml and the repo's compose files.\n")
	buf.WriteString("# Do not edit: run `go generate ./...` in cli/. Mode: " + mode + ". Modules: " + strings.Join(set, ", ") + ".\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return &SetOut{Compose: buf.Bytes(), Meta: meta, Files: files}, nil
}

// readCompose reads a module's compose file from the repo, or, in the embedded
// sources, its pruned copy (named <path>.src so repo-wide compose scanners skip it).
func readCompose(fsys fs.FS, p string) ([]byte, error) {
	if b, err := fs.ReadFile(fsys, p); err == nil {
		return b, nil
	}
	return fs.ReadFile(fsys, p+".src")
}

func containsStr(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeysV(m map[string]VolumeMeta) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type filePair struct{ from, to string }

// expandFile turns a files row into source -> target pairs. A file is itself; a
// directory is every regular file under it, at the same relative path under
// `to`. Anything else (a symlink, a device) and an empty directory are refused:
// what ships must be exactly what a reviewer sees in the repo.
func expandFile(fsys fs.FS, f FileRow) ([]filePair, error) {
	from, to := path.Clean(f.From), path.Clean(f.To)
	fi, err := fs.Stat(fsys, from)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return []filePair{{from, to}}, nil
	}
	var out []filePair
	err = fs.WalkDir(fsys, from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("files: %s is not a regular file", p)
		}
		out = append(out, filePair{p, path.Join(to, strings.TrimPrefix(p, from+"/"))})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("files: directory %s is empty", from)
	}
	return out, nil
}

func nz(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func sortedKeys(m map[string]bool) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func netNames(v any) []string {
	var out []string
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case map[string]any:
		for k := range t {
			out = append(out, k)
		}
		sort.Strings(out)
	}
	return out
}

// volSource is the host side of a short-form volume, with a path input's
// ${NAME:-./rel} read as its stack-dir default.
func volSource(v string) string {
	if m := inputBindRe.FindStringSubmatch(v); m != nil {
		return m[2]
	}
	if i := strings.LastIndex(v, ":"+volTarget(v)); i >= 0 {
		return v[:i]
	}
	return v
}

// liveVarRe matches a leading ${BOTHY_NAME:-default} mount source.
var liveVarRe = regexp.MustCompile(`^\$\{BOTHY_[A-Z0-9_]+:-([^}$]*)\}`)

// stripLiveVar replaces a leading ${BOTHY_X:-default} with its default.
var inputBindRe = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*):-(\./[^}$:]*)\}(:/[^:]+:(ro|rw))$`)

func (ms *Modes) moduleHasInput(module, name, kind string) bool {
	for _, in := range ms.Modules[module].Inputs {
		if in.Name == name && in.Kind == kind {
			return true
		}
	}
	return false
}

func stripLiveVar(vs string) string {
	if m := liveVarRe.FindStringSubmatchIndex(vs); m != nil {
		return vs[m[2]:m[3]] + vs[m[1]:]
	}
	return vs
}

// gateRouters appends middlewares to every router a service's (enabled) traefik
// labels declare. Labels come back as a list.
func gateRouters(def map[string]any, mws []string) map[string]any {
	ls := labelList(def["labels"])
	enabled := false
	for _, l := range ls {
		enabled = enabled || strings.EqualFold(l, "traefik.enable=true")
	}
	if !enabled {
		return def
	}
	routers := map[string]bool{}
	for _, l := range ls {
		parts := strings.Split(labelKey(l), ".")
		if len(parts) == 5 && parts[0] == "traefik" && parts[1] == "http" && parts[2] == "routers" {
			routers[parts[3]] = true
		}
	}
	out := map[string]any{}
	for k, v := range def {
		out[k] = v
	}
	for _, r := range sortedKeys(routers) {
		key := "traefik.http.routers." + r + ".middlewares"
		var nl []string
		val := ""
		for _, l := range ls {
			if strings.EqualFold(labelKey(l), key) {
				val = strings.TrimPrefix(l, labelKey(l)+"=")
				continue
			}
			nl = append(nl, l)
		}
		all := strings.Join(mws, ",")
		if val != "" {
			all = val + "," + all
		}
		ls = append(nl, key+"="+all)
	}
	out["labels"] = toAny(ls)
	return out
}

func sortedOverlayKeys(m map[string]Override) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
