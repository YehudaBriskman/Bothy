package install

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"
)

// `bothy host install|status|remove` (#537): the systemd units that run the
// host half of an installed box - the nightly backup, the portal's collector,
// and opt-in groups - rendered from templates embedded in this binary with the
// install root, the state root and the user, and pointing ONLY at
// <root>/host/current (the release's host asset, hostasset.go). No unit refers
// to a checkout.
//
// User units where possible: every core unit is a USER unit, written to
// ~/.config/systemd/user and enabled with `systemctl --user` - no root at all.
// (They run with nobody logged in only with `loginctl enable-linger`; status
// says when it is off.) Two units need root (I4: bothy never runs sudo), and for
// those the binary writes the file under <root>/host/units/ and PRINTS the
// commands. It prints `sudo install` into /etc/systemd/system rather than
// `systemctl link`: a linked unit file stays where its user can edit it, so the
// user could rewrite what root runs. The same holds for the one root-run
// program (wsl-fix-mtu): a root-owned copy in /usr/local/sbin.

//go:embed hostunits/*.tmpl
var hostUnitFS embed.FS

// Host unit groups. core is always installed; the others are opt-in (--with).
const (
	HostCore        = "core"
	HostUpdater     = "updater"      // the box updater and discovery: the release, through `bothy update` (#538)
	HostCluster     = "cluster"      // start a minikube profile with the machine
	HostWindowsHost = "windows-host" // WSL's eth0 MTU fix
)

// HostGroups lists every group, core first.
func HostGroups() []string { return []string{HostCore, HostUpdater, HostCluster, HostWindowsHost} }

type hostUnitSpec struct {
	Name   string
	Group  string
	System bool // needs root: written under <root>/host/units, installed by a printed sudo command
	Enable bool // enabled and started (timers, path units, the system oneshots)
}

var hostUnits = []hostUnitSpec{
	{"bothy-backup.service", HostCore, false, false},
	{"bothy-backup.timer", HostCore, false, true},
	{"bothy-collector.service", HostCore, false, false},
	{"bothy-collector.timer", HostCore, false, true},
	{"bothy-inventory.service", HostCore, false, false}, // core since #596: Settings > Credentials and Backups
	{"bothy-inventory.timer", HostCore, false, true},
	{"bothy-updater.path", HostUpdater, false, true},
	{"bothy-updater.service", HostUpdater, false, false},
	{"bothy-updater-auto.service", HostUpdater, false, false},
	{"bothy-updater-auto.timer", HostUpdater, false, true},
	{"bothy-updates-discover.service", HostUpdater, false, false},
	{"bothy-updates-discover.timer", HostUpdater, false, true},
	{"bothy-minikube.service", HostCluster, true, true},
	{"bothy-cluster-auth.service", HostCluster, false, false},
	{"bothy-cluster-auth.timer", HostCluster, false, true},
	{"bothy-wsl-fix-mtu.service", HostWindowsHost, true, true},
}

// HostParams is everything a template may use. Every path is absolute.
type HostParams struct {
	Root, Code, EnvFile, StateRoot string
	// UpdatesState is where the box's bothy-ops reads update state and writes
	// its spool: <stack>/bothy-ops/state/updates, as the generated compose file
	// mounts it (not $STATE_ROOT/bothy/updates, the checkout's place).
	UpdatesState            string
	User, Group, Home, Path string
	Python                  string
	ClusterProfile          string
}

// RenderedUnit is one unit file as written.
type RenderedUnit struct {
	Name    string
	Group   string
	System  bool
	Enable  bool
	Content []byte
}

// hostMarker is the first line of every unit bothy writes; a file without it
// is somebody else's and is never overwritten or removed.
const hostMarker = "# Written by `bothy host install`"

var (
	unitPathRe = regexp.MustCompile(`^/[A-Za-z0-9._/+@=,-]*$`) // no space, quote, %, $ or newline: systemd would read them
	unitNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	profileRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
)

func checkHostParams(p HostParams, groups map[string]bool) error {
	for _, kv := range [][2]string{{"install root", p.Root}, {"host code", p.Code}, {"environment file", p.EnvFile},
		{"STATE_ROOT", p.StateRoot}, {"update state", p.UpdatesState}, {"HOME", p.Home}, {"python", p.Python}} {
		if !unitPathRe.MatchString(kv[1]) {
			return fmt.Errorf("%s %q cannot go into a unit file: it must be an absolute path without spaces, quotes, %%, $ or newlines", kv[0], kv[1])
		}
	}
	for _, d := range strings.Split(p.Path, ":") {
		if !unitPathRe.MatchString(d) {
			return fmt.Errorf("PATH entry %q cannot go into a unit file", d)
		}
	}
	if !unitNameRe.MatchString(p.User) || !unitNameRe.MatchString(p.Group) {
		return fmt.Errorf("user %q / group %q are not plain names", p.User, p.Group)
	}
	if groups[HostCluster] && !profileRe.MatchString(p.ClusterProfile) {
		return fmt.Errorf("the cluster group needs --cluster-profile NAME (the minikube profile to start; there is no default, because `minikube start` without one builds a new, empty cluster)")
	}
	return nil
}

// RenderHostUnits renders the units of the given groups (core is always included).
func RenderHostUnits(p HostParams, groups []string) ([]RenderedUnit, error) {
	want := map[string]bool{HostCore: true}
	for _, g := range groups {
		known := false
		for _, k := range HostGroups() {
			known = known || k == g
		}
		if !known {
			return nil, fmt.Errorf("unknown host group %q (have: %s)", g, strings.Join(HostGroups(), ", "))
		}
		want[g] = true
	}
	if err := checkHostParams(p, want); err != nil {
		return nil, err
	}
	var out []RenderedUnit
	for _, u := range hostUnits {
		if !want[u.Group] {
			continue
		}
		src, err := hostUnitFS.ReadFile("hostunits/" + u.Name + ".tmpl")
		if err != nil {
			return nil, err
		}
		t, err := template.New(u.Name).Option("missingkey=error").Parse(string(src))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u.Name, err)
		}
		var b bytes.Buffer
		fmt.Fprintf(&b, "%s (group %s) for %s - edits are overwritten.\n", hostMarker, u.Group, p.Root)
		if err := t.Execute(&b, p); err != nil {
			return nil, fmt.Errorf("%s: %w", u.Name, err)
		}
		out = append(out, RenderedUnit{Name: u.Name, Group: u.Group, System: u.System, Enable: u.Enable, Content: b.Bytes()})
	}
	return out, nil
}

// HostOptions is `bothy host ...`.
type HostOptions struct {
	Options
	Groups         []string // opt-in groups for install
	ClusterProfile string
	AssetSrc       string // --host-asset: where the asset is, instead of beside checksums.txt
	UserUnitDir    string // default $XDG_CONFIG_HOME/systemd/user
	StateRoot      string
	BackupRoot     string
	User, Group    string
	Home, Path     string
	Python         string
	Binary         string // this bothy binary (host.env BOTHY_BIN): what the updater runs `bothy update` with
	// BackupMirror is the backup's second copy (#588): BOTHY_BACKUP_MIRROR in
	// host.env, a directory on another device. BackupMirrorSet says it was
	// given (--backup-mirror DIR, or none to clear it); otherwise the value
	// host.json remembers is kept.
	BackupMirror    string
	BackupMirrorSet bool
}

// hostState is <root>/host/host.json: what `host install` chose, so status,
// remove and update render the same set.
type hostState struct {
	Groups         []string `json:"groups"`
	ClusterProfile string   `json:"cluster_profile,omitempty"`
	User           string   `json:"user"`
	UserUnitDir    string   `json:"user_unit_dir"`
	// Modules is the module set backup.tsv was last written for: by `host
	// install`, `bothy update`, and `module add|remove` / `mode set` (#563).
	Modules []string `json:"modules,omitempty"`
	// BackupMirror is host.env's BOTHY_BACKUP_MIRROR (#588), so a re-run
	// (and `bothy install --host`, `migrate`) keeps the second copy.
	BackupMirror string `json:"backup_mirror,omitempty"`
}

func (ho HostOptions) params() HostParams {
	return HostParams{Root: ho.DataDir, Code: filepath.Join(ho.hostDir(), "current"), EnvFile: filepath.Join(ho.hostDir(), "host.env"),
		StateRoot: ho.StateRoot, UpdatesState: ho.updatesState(), User: ho.User, Group: ho.Group, Home: ho.Home, Path: ho.Path, Python: ho.Python, ClusterProfile: ho.ClusterProfile}
}

// updatesState is the update state directory the generated compose file
// mounts into bothy-ops (stack/full/compose.yml.tmpl: ./bothy-ops/state/updates).
func (ho HostOptions) updatesState() string {
	return filepath.Join(ho.stackDir(), "bothy-ops", "state", "updates")
}

func (ho HostOptions) unitPath(u RenderedUnit) string {
	if u.System {
		return filepath.Join(ho.hostDir(), "units", u.Name)
	}
	return filepath.Join(ho.UserUnitDir, u.Name)
}

// hostEnv is the EnvironmentFile every unit reads: where this installed box
// keeps things. scripts/backup.sh switches to the installed layout on
// BOTHY_LAYOUT=installed.
func hostEnv(ho HostOptions) []byte {
	stack := ho.stackDir()
	rows := [][2]string{
		{"BOTHY_LAYOUT", "installed"},
		{"BOTHY_INSTALL_ROOT", ho.DataDir},
		{"BOTHY_STACK_DIR", stack},
		{"BOTHY_ENV_FILE", filepath.Join(stack, ".env")},
		{"BOTHY_BACKUP_TSV", filepath.Join(ho.hostDir(), "backup.tsv")},
		{"HOME", ho.Home},
		{"STATE_ROOT", ho.StateRoot},
		{"BACKUP_ROOT", ho.BackupRoot},
		// scripts/lib/paths.tsv rows whose installed place is known: in the
		// stack dir, where the modules mount them. The rest keep their checkout
		// defaults, which inside the host copy name nothing.
		{"BOTHY_OPS_AUDIT", filepath.Join(stack, "bothy-ops", "audit")},
		{"BOTHY_WEB_DATA", filepath.Join(stack, "bothy-web", "data")},
		{"BOTHY_COLLECTOR_SECRETS", filepath.Join(ho.secretsDir(), "collector")},
		// The updater (#538): where bothy-ops reads update state and the
		// inventory, as the generated compose file mounts them.
		{"BOTHY_UPDATES_STATE", ho.updatesState()},
		{"INVENTORY_OUT", filepath.Join(ho.stackDir(), "bothy-ops", "state", "inventory", "inventory.json")},
	}
	if ho.ClusterProfile != "" && contains(ho.Groups, HostCluster) {
		// the cluster group (#576): the context the collector names on every
		// kubectl call, as scripts/cluster-auth.sh names its kubeconfig's
		rows = append(rows, [2]string{"BOTHY_COLLECTOR_K8S_CONTEXT", ho.ClusterProfile})
	}
	if ho.BackupMirror != "" {
		// the backup's second copy (#588): scripts/backup.sh copies the small
		// sets there; checked by checkMirror before it is written
		rows = append(rows, [2]string{"BOTHY_BACKUP_MIRROR", ho.BackupMirror})
	}
	if ho.Binary != "" && unitPathRe.MatchString(ho.Binary) {
		// the binary `bothy update` runs as, when the updater asks it to
		rows = append(rows, [2]string{"BOTHY_BIN", ho.Binary})
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Written by `bothy host install` for %s - edits are overwritten.\n", ho.DataDir)
	for _, r := range rows {
		fmt.Fprintf(&b, "%s=%s\n", r[0], r[1])
	}
	return b.Bytes()
}

// backupTSV is the declared backup set of the box's module set (stack.json
// `backup`), one row per volume or directory: module, kind, name.
func backupTSV(st *Stack) []byte {
	var b bytes.Buffer
	b.WriteString("# module\tkind\tname[\tinput] - written by `bothy host install` / `bothy update` from the receipt's module set\n")
	for _, r := range st.Meta.Backup {
		if r.Volume != "" {
			fmt.Fprintf(&b, "%s\tvolume\t%s\n", r.Module, r.Volume)
		}
		if r.Dir != "" && r.Input != "" {
			// a 4th column: the input whose value (in the stack's .env) is the
			// folder this dir really is, when set (scripts/backup.sh reads it there)
			fmt.Fprintf(&b, "%s\tdir\t%s\t%s\n", r.Module, r.Dir, r.Input)
		} else if r.Dir != "" {
			fmt.Fprintf(&b, "%s\tdir\t%s\n", r.Module, r.Dir)
		}
	}
	return b.Bytes()
}

// refreshHostSet keeps an installed host layer in step with the box's module
// set: backup.tsv is rewritten for st, and host.json records the set. A box
// without a host layer is left alone. It reports whether anything was written.
func refreshHostSet(o Options, st *Stack) (bool, error) {
	if !o.HostInstalled() {
		return false, nil
	}
	changed := false
	bt := filepath.Join(o.hostDir(), "backup.tsv")
	if want := backupTSV(st); !sameFile(bt, want) {
		if err := atomicWrite(bt, want, 0o644); err != nil {
			return changed, err
		}
		changed = true
	}
	hs, err := readHostState(HostOptions{Options: o})
	if err != nil || hs == nil {
		return changed, err
	}
	if mods := moduleNames(st); !sameStrings(hs.Modules, mods) {
		hs.Modules = mods
		b, _ := json.MarshalIndent(hs, "", "  ")
		if err := atomicWrite(filepath.Join(o.hostDir(), "host.json"), append(b, '\n'), 0o644); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

func readHostState(ho HostOptions) (*hostState, error) {
	b, err := os.ReadFile(filepath.Join(ho.hostDir(), "host.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s hostState
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(ho.hostDir(), "host.json"), err)
	}
	return &s, nil
}

func ours(path string) (exists, mine bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return true, bytes.HasPrefix(b, []byte(hostMarker))
}

// oursFor: the file is a unit bothy wrote for THIS install root (the marker
// line names the root). Remove and purge take nothing else: not a unit somebody
// else wrote, and not one another install root's host layer wrote.
func oursFor(path, root string) (exists, mine bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	first, _, _ := bytes.Cut(b, []byte("\n"))
	return true, bytes.HasPrefix(first, []byte(hostMarker)) && bytes.HasSuffix(first, []byte(" for "+root+" - edits are overwritten."))
}

// installedHostUnits finds what a host layer left on this machine: the user
// units bothy wrote for this root (removable without root), the system units
// still installed in /etc (only root can remove them: the commands are
// printed), and same-named files that are not ours (kept, and said so).
func installedHostUnits(ctx context.Context, h Host, ho HostOptions) (user, sys []RenderedUnit, foreign []string, err error) {
	all, err := RenderHostUnits(HostParams{Root: "/x", Code: "/x", EnvFile: "/x", StateRoot: "/x", UpdatesState: "/x", User: "x", Group: "x", Home: "/x", Path: "/x", Python: "/x", ClusterProfile: "x"}, HostGroups()[1:])
	if err != nil {
		return nil, nil, nil, err
	}
	for _, u := range all {
		if u.System {
			// still installed in /etc? (a read-only query)
			o, err := h.Run(ctx, "systemctl", "is-enabled", u.Name)
			if err == nil || (firstWord(o) != "-" && firstWord(o) != "not-found" && !strings.Contains(string(o), "No such file")) {
				sys = append(sys, u)
			}
			continue
		}
		switch ex, mine := oursFor(ho.unitPath(u), ho.DataDir); {
		case ex && mine:
			user = append(user, u)
		case ex:
			foreign = append(foreign, ho.unitPath(u))
		}
	}
	return user, sys, foreign, nil
}

// removeUserUnits disables and deletes user units found by installedHostUnits.
func removeUserUnits(ctx context.Context, h Host, ho HostOptions, units []RenderedUnit, p func(string, ...any)) error {
	for _, u := range units {
		if u.Enable {
			if o, err := h.Run(ctx, "systemctl", "--user", "disable", "--now", u.Name); err != nil {
				p("  note: systemctl --user disable --now %s: %s", u.Name, strings.TrimSpace(string(o)))
			}
		}
		if err := os.Remove(ho.unitPath(u)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(units) > 0 {
		_, _ = h.Run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return nil
}

func hostReceipt(ho HostOptions) (*Receipt, *Stack, error) {
	rec, err := readReceipt(ho.receiptPath())
	if err != nil {
		return nil, nil, err
	}
	if rec == nil {
		return nil, nil, fmt.Errorf("nothing is installed here (no receipt at %s): run `bothy install` first", ho.receiptPath())
	}
	if rec.Status != "complete" {
		return nil, nil, fmt.Errorf("the last install or update did not finish (receipt says %q): finish it first", rec.Status)
	}
	st, err := LoadStackSet(rec.Mode, rec.Modules)
	if err != nil {
		return nil, nil, err
	}
	return rec, st, nil
}

// HostInstall writes the host layer: the asset (if current is not the
// receipt's release), host.env, backup.tsv, the units; enables the user units
// and prints the sudo commands for the system ones. Re-running converges.
func HostInstall(ctx context.Context, h Host, ho HostOptions, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	rec, st, err := hostReceipt(ho)
	if err != nil {
		return err
	}
	if !ho.BackupMirrorSet {
		if prev, _ := readHostState(ho); prev != nil {
			ho.BackupMirror = prev.BackupMirror
		}
	}
	if err := checkMirror(ho); err != nil {
		return err
	}
	units, err := RenderHostUnits(ho.params(), ho.Groups)
	if err != nil {
		return err
	}
	// a unit with our name that we did not write is somebody else's
	for _, u := range units {
		if ex, mine := ours(ho.unitPath(u)); ex && !mine {
			return fmt.Errorf("%s exists and was not written by bothy: move it away first (on a checkout box, the checkout's units are retired by the cutover, #542)", ho.unitPath(u))
		}
	}
	cur := ho.hostLink("current")
	needAsset := cur != strings.TrimPrefix(rec.Version, "v")
	var checksums []byte
	if needAsset {
		if strings.TrimPrefix(ho.BinaryVersion, "v") != strings.TrimPrefix(rec.Version, "v") {
			return fmt.Errorf("this box runs release %s and this binary is %s: run `bothy update` first (or the %s binary), so the host code and the stack are one release", rec.Version, ho.BinaryVersion, rec.Version)
		}
		if checksums, err = Fetch(ho.ChecksumsSrc); err != nil {
			return fmt.Errorf("fetch checksums.txt: %w", err)
		}
		if err := checkAttestation(ctx, h, ho.ChecksumsSrc, checksums, out, ho.attestPolicy()); err != nil {
			return err
		}
		if _, err := ChecksumFor(checksums, HostAssetName(rec.Version)); err != nil {
			return fmt.Errorf("host layer: %w (release %s has no host asset)", err, rec.Version)
		}
	}
	files := map[string][]byte{
		filepath.Join(ho.hostDir(), "host.env"):   hostEnv(ho),
		filepath.Join(ho.hostDir(), "backup.tsv"): backupTSV(st),
	}
	opt := dedupe(optGroups(ho.Groups))
	sort.Strings(opt)
	stb, _ := json.MarshalIndent(hostState{Groups: append([]string{HostCore}, opt...), ClusterProfile: ho.ClusterProfile, User: ho.User, UserUnitDir: ho.UserUnitDir, Modules: moduleNames(st), BackupMirror: ho.BackupMirror}, "", "  ")
	files[filepath.Join(ho.hostDir(), "host.json")] = append(stb, '\n')
	for _, u := range units {
		files[ho.unitPath(u)] = u.Content
	}
	// units of groups no longer selected: removed (user) or reported (system)
	prev, _ := readHostState(ho)
	var drop []RenderedUnit
	if prev != nil {
		old, _ := RenderHostUnits(HostParams{Root: "/x", Code: "/x", EnvFile: "/x", StateRoot: "/x", UpdatesState: "/x", User: "x", Group: "x", Home: "/x", Path: "/x", Python: "/x", ClusterProfile: "x"}, optGroups(prev.Groups))
		keep := map[string]bool{}
		for _, u := range units {
			keep[u.Name] = true
		}
		for _, u := range old {
			if !keep[u.Name] {
				drop = append(drop, u)
			}
		}
	}

	mode := map[bool]string{true: "dry run", false: "apply"}[ho.DryRun]
	p("bothy host install: release %s, install root %s (%s; user units for %s; sudo is never run)", rec.Version, ho.DataDir, mode, ho.User)
	p("\nplan:")
	mark := func(done bool) string {
		if done {
			return "skip "
		}
		return "do   "
	}
	p("  %s host-code  %s -> %s from %s (verified against checksums.txt), current -> %s, previous kept",
		mark(!needAsset), filepath.Join(ho.hostDir(), strings.TrimPrefix(rec.Version, "v")), HostAssetName(rec.Version), ho.hostAssetSrc(ho.AssetSrc, rec.Version), strings.TrimPrefix(rec.Version, "v"))
	for _, n := range sortedKeys(files) {
		p("  %s write      %s", mark(sameFile(n, files[n])), n)
	}
	for _, u := range drop {
		if !u.System {
			p("  do    remove     %s (group %s is no longer selected)", filepath.Join(ho.UserUnitDir, u.Name), u.Group)
		}
	}
	var enable []string
	for _, u := range units {
		if !u.System && u.Enable {
			enable = append(enable, u.Name)
		}
	}
	p("  do    run        systemctl --user daemon-reload")
	if len(enable) > 0 {
		p("  do    run        systemctl --user enable --now %s", strings.Join(enable, " "))
	}
	if ho.DryRun {
		p("\nunits (as they would be written):")
		for _, u := range units {
			p("\n--- %s (%s)", ho.unitPath(u), map[bool]string{true: "system: needs root", false: "user"}[u.System])
			p("%s", strings.TrimRight(string(u.Content), "\n"))
		}
		printSudo(p, ho, units, drop)
		p("\nDry run: nothing was written or run.")
		return nil
	}

	if needAsset {
		p("\n-> host code")
		if err := stageHost(ho.Options, rec.Version, ho.AssetSrc, checksums, p); err != nil {
			return err
		}
		prevV, err := switchHost(ho.Options, strings.TrimPrefix(rec.Version, "v"))
		if err != nil {
			return err
		}
		p("   current -> %s%s", strings.TrimPrefix(rec.Version, "v"), map[bool]string{true: "", false: " (previous -> " + prevV + ")"}[prevV == ""])
		pruneHost(ho.Options)
	}
	p("-> files")
	for _, n := range sortedKeys(files) {
		if sameFile(n, files[n]) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(n), 0o755); err != nil {
			return err
		}
		if err := atomicWrite(n, files[n], 0o644); err != nil {
			return err
		}
		p("   wrote %s", n)
	}
	for _, u := range drop {
		if u.System {
			continue
		}
		path := filepath.Join(ho.UserUnitDir, u.Name)
		if _, mine := ours(path); mine {
			if u.Enable {
				_, _ = h.Run(ctx, "systemctl", "--user", "disable", "--now", u.Name)
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			p("   removed %s", path)
		}
	}
	p("-> systemd (user manager)")
	if o, err := h.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl --user daemon-reload: %v: %s (is a user manager running? `loginctl enable-linger %s`, then log in again)", err, strings.TrimSpace(string(o)), ho.User)
	}
	if len(enable) > 0 {
		args := append([]string{"--user", "enable", "--now"}, enable...)
		if o, err := h.Run(ctx, "systemctl", args...); err != nil {
			return fmt.Errorf("systemctl --user enable --now: %v: %s", err, strings.TrimSpace(string(o)))
		}
		p("   enabled and started %s", strings.Join(enable, ", "))
	}
	if !lingerOn(ctx, h, ho.User) {
		p("\nnote: linger is off for %s, so these timers run only while you are logged in. Turn it on (no sudo needed for your own user on most systems):\n  loginctl enable-linger %s", ho.User, ho.User)
	}
	mirrorNote(p, ho)
	printSudo(p, ho, units, drop)
	p("\nhost layer installed: units run %s (release %s). `bothy host status` shows them.", filepath.Join(ho.hostDir(), "current"), strings.TrimPrefix(rec.Version, "v"))
	return nil
}

// InstallWithHost is `bothy install --host` (#563, opt-in): the install, and
// when it is complete, `bothy host install` for the same root. The groups are
// core plus whatever an earlier `host install` chose (host.json), so a re-run
// never drops an opt-in group. A dry run plans the host step only when a
// complete receipt already exists (it needs one to know the release).
func InstallWithHost(ctx context.Context, h Host, ho HostOptions, out io.Writer) error {
	if err := Install(ctx, h, ho.Options, out); err != nil {
		return err
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	if ho.DryRun {
		if rec, _ := readReceipt(ho.receiptPath()); rec == nil || rec.Status != "complete" {
			p("\nthen (--host): bothy host install - the core units (bothy-backup.timer, bothy-collector.timer) from the release's host asset; planned once the install exists.")
			return nil
		}
	}
	if prev, err := readHostState(ho); err != nil {
		return err
	} else if prev != nil && len(ho.Groups) == 0 {
		ho.Groups, ho.ClusterProfile = optGroups(prev.Groups), prev.ClusterProfile
		if ho.UserUnitDir == "" {
			ho.UserUnitDir = prev.UserUnitDir
		}
	}
	p("\n-> the host layer (--host): bothy host install")
	if err := HostInstall(ctx, h, ho, out); err != nil {
		if ho.DryRun {
			return err
		}
		return fmt.Errorf("the install is complete, but its host layer is not: %w (fix that, then run `bothy host install`)", err)
	}
	return nil
}

// HostLayerRecorded: this install root has had `bothy host install` (its
// host.json exists). A re-run of `bothy install` then converges the host layer
// as well, which is how a reinstall after a plain uninstall enables the units
// that uninstall stopped (#574).
func HostLayerRecorded(root string) bool {
	st, err := os.Stat(filepath.Join(root, "host", "host.json"))
	return err == nil && st.Mode().IsRegular()
}

// optGroups drops core (always installed) from a recorded group list.
func optGroups(in []string) []string {
	var out []string
	for _, g := range in {
		if g != HostCore {
			out = append(out, g)
		}
	}
	return out
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func lingerOn(ctx context.Context, h Host, user string) bool {
	o, err := h.Run(ctx, "loginctl", "show-user", user, "--property=Linger")
	return err == nil && strings.TrimSpace(string(o)) == "Linger=yes"
}

// printSudo prints, never runs, what root must do for the system units.
func printSudo(p func(string, ...any), ho HostOptions, units, drop []RenderedUnit) {
	var sys []RenderedUnit
	for _, u := range units {
		if u.System {
			sys = append(sys, u)
		}
	}
	var gone []string
	for _, u := range drop {
		if u.System {
			gone = append(gone, u.Name)
		}
	}
	if len(sys) == 0 && len(gone) == 0 {
		return
	}
	p("\nroot is needed for these; bothy does not run sudo. Run them yourself:")
	for _, u := range sys {
		if u.Name == "bothy-wsl-fix-mtu.service" {
			p("  sudo install -o root -g root -m 0755 %s /usr/local/sbin/wsl-fix-mtu", filepath.Join(ho.hostDir(), "current", "host", "wsl", "sbin", "wsl-fix-mtu"))
		}
		p("  sudo install -o root -g root -m 0644 %s /etc/systemd/system/%s", ho.unitPath(u), u.Name)
	}
	if len(gone) > 0 {
		p("  sudo systemctl disable --now %s", strings.Join(gone, " "))
		for _, n := range gone {
			p("  sudo rm /etc/systemd/system/%s", n)
		}
	}
	p("  sudo systemctl daemon-reload")
	var en []string
	for _, u := range sys {
		if u.Enable {
			en = append(en, u.Name)
		}
	}
	if len(en) > 0 {
		p("  sudo systemctl enable --now %s", strings.Join(en, " "))
	}
	p("(A copy, not `systemctl link`: a linked file stays where your user can edit what root runs.)")
}

// HostStatus prints the host layer: the code links, each unit's file and state.
// It returns an error when something needs doing (a stale or missing file, a
// release mismatch), so it can gate a script.
func HostStatus(ctx context.Context, h Host, ho HostOptions, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	s, err := readHostState(ho)
	if err != nil {
		return err
	}
	if s == nil {
		p("host layer: not installed in %s (run `bothy host install`)", ho.DataDir)
		return nil
	}
	ho.Groups, ho.ClusterProfile, ho.BackupMirror = optGroups(s.Groups), s.ClusterProfile, s.BackupMirror
	if s.UserUnitDir != "" {
		ho.UserUnitDir = s.UserUnitDir
	}
	problems := 0
	cur, prev := ho.hostLink("current"), ho.hostLink("previous")
	p("host code: current -> %s, previous -> %s  (%s)", versionOrNone(cur), versionOrNone(prev), ho.hostDir())
	if rec, st, err := hostReceipt(ho); err != nil {
		p("  receipt: %v", err)
		problems++
	} else {
		if cur != strings.TrimPrefix(rec.Version, "v") {
			p("  STALE    the stack runs release %s but the host code is %s: run `bothy host install`", rec.Version, versionOrNone(cur))
			problems++
		}
		if !sameFile(filepath.Join(ho.hostDir(), "backup.tsv"), backupTSV(st)) {
			p("  STALE    %s does not match the module set (%s): run `bothy host install`", filepath.Join(ho.hostDir(), "backup.tsv"), strings.Join(rec.Modules, ", "))
			problems++
		}
	}
	if !sameFile(filepath.Join(ho.hostDir(), "host.env"), hostEnv(ho)) {
		p("  STALE    %s: run `bothy host install`", filepath.Join(ho.hostDir(), "host.env"))
		problems++
	}
	units, err := RenderHostUnits(ho.params(), ho.Groups)
	if err != nil {
		return err
	}
	p("\nunits (groups: %s):", strings.Join(s.Groups, ", "))
	for _, u := range units {
		path := ho.unitPath(u)
		file := "ok"
		switch ex, mine := ours(path); {
		case !ex:
			file, problems = "MISSING", problems+1
		case !mine:
			file, problems = "NOT OURS", problems+1
		case !sameFile(path, u.Content):
			file, problems = "STALE", problems+1
		}
		args := []string{"is-enabled", u.Name}
		if !u.System {
			args = append([]string{"--user"}, args...)
		}
		en, _ := h.Run(ctx, "systemctl", args...)
		args[len(args)-2] = "is-active"
		ac, _ := h.Run(ctx, "systemctl", args...)
		scope := "user"
		if u.System {
			scope = "system"
		}
		p("  %-32s %-6s file %-8s enabled %-9s active %s", u.Name, scope, file, firstWord(en), firstWord(ac))
	}
	if !lingerOn(ctx, h, ho.User) {
		p("\nnote: linger is off for %s: the user timers run only while you are logged in (`loginctl enable-linger %s`)", ho.User, ho.User)
	}
	mirrorNote(p, ho)
	if problems > 0 {
		return fmt.Errorf("host layer: %d thing(s) need `bothy host install`", problems)
	}
	return nil
}

// checkMirror: the mirror goes into host.env, an EnvironmentFile, so it must
// be a plain absolute path; and backup.sh copies secrets there, so it is never
// inside the install root.
func checkMirror(ho HostOptions) error {
	m := ho.BackupMirror
	if m == "" {
		return nil
	}
	if !unitPathRe.MatchString(m) {
		return fmt.Errorf("backup mirror %q cannot go into host.env: it must be an absolute path without spaces, quotes, %%, $ or newlines", m)
	}
	if rel, err := filepath.Rel(ho.DataDir, m); err == nil && !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("backup mirror %s is inside the install root %s: a second copy belongs on another device", m, ho.DataDir)
	}
	return nil
}

// mirrorNote is the checkout's `just doctor` rule on an installed box (#588):
// no mirror means every backup shares a device with the data. A warning, not
// a problem status counts: it is a choice, not a stale file.
func mirrorNote(p func(string, ...any), ho HostOptions) {
	if ho.BackupMirror == "" {
		p("\nwarning: no backup mirror: the backups share a device with the data. Set a second copy on another device with `bothy host install --backup-mirror DIR` (BOTHY_BACKUP_MIRROR; docs/guide/backups.md).")
		return
	}
	p("\nbackup mirror: %s (the small sets are copied there on every backup)", ho.BackupMirror)
}

func versionOrNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func firstWord(b []byte) string {
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return "-"
	}
	return f[0]
}

// HostRemove disables and deletes every unit bothy wrote (user units itself;
// system units by printed commands) and the rendered files. The host code
// (<root>/host/<version>) and every backup stay: remove takes units away, never data.
func HostRemove(ctx context.Context, h Host, ho HostOptions, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	s, err := readHostState(ho)
	if err != nil {
		return err
	}
	if s != nil && s.UserUnitDir != "" {
		ho.UserUnitDir = s.UserUnitDir
	}
	// every group: a unit left from an older choice goes too
	userUnits, sysLeft, foreign, err := installedHostUnits(ctx, h, ho)
	if err != nil {
		return err
	}
	for _, f := range foreign {
		p("  keep  %s (not written by bothy for %s)", f, ho.DataDir)
	}
	rendered := []string{filepath.Join(ho.hostDir(), "host.env"), filepath.Join(ho.hostDir(), "backup.tsv"), filepath.Join(ho.hostDir(), "host.json"), filepath.Join(ho.hostDir(), "units")}
	p("bothy host remove: %s (%s; the host code and all data are kept)", ho.DataDir, map[bool]string{true: "dry run", false: "apply"}[ho.DryRun])
	for _, u := range userUnits {
		if u.Enable {
			p("  do    systemctl --user disable --now %s", u.Name)
		}
		p("  do    remove %s", ho.unitPath(u))
	}
	for _, f := range rendered {
		if _, err := os.Lstat(f); err == nil {
			p("  do    remove %s", f)
		}
	}
	if ho.DryRun {
		if len(sysLeft) > 0 {
			printRemoveSudo(p, sysLeft)
		}
		p("\nDry run: nothing was removed or run.")
		return nil
	}
	if err := removeUserUnits(ctx, h, ho, userUnits, p); err != nil {
		return err
	}
	for _, f := range rendered {
		if err := os.RemoveAll(f); err != nil {
			return err
		}
	}
	p("removed %d user unit(s) and the rendered files; %s and the backups are kept", len(userUnits), filepath.Join(ho.hostDir(), "<version>"))
	if len(sysLeft) > 0 {
		printRemoveSudo(p, sysLeft)
		return fmt.Errorf("%d system unit(s) are still installed: run the commands above (bothy does not run sudo)", len(sysLeft))
	}
	return nil
}

func printRemoveSudo(p func(string, ...any), units []RenderedUnit) {
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	p("\nsystem units still installed; root is needed, bothy does not run sudo:")
	p("  sudo systemctl disable --now %s", strings.Join(names, " "))
	for _, n := range names {
		p("  sudo rm /etc/systemd/system/%s", n)
	}
	p("  sudo systemctl daemon-reload")
}
