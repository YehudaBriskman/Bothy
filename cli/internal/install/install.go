package install

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BothyBox/bothy/cli/internal/stackgen"
)

// PinnedManifestSHA is stamped at release build time
// (-ldflags "-X github.com/BothyBox/bothy/cli/internal/install.PinnedManifestSHA=<hex>").
// Empty means the checksums.txt check alone applies.
var PinnedManifestSHA = ""

// Options is the whole input of `bothy install`.
type Options struct {
	Mode           string
	Bind           string
	Port           int
	DataDir        string // the install root: stack/, receipt.json
	ConfigDir      string // secrets/ (0700)
	ManifestSrc    string
	ChecksumsSrc   string
	BinaryVersion  string
	DryRun         bool
	AllowDowngrade bool
	// RequireAttestation makes a SKIPPED attestation check fatal (a verdict of
	// "not attested" is fatal either way).
	RequireAttestation bool
	// AttestFailClosed is `bothy install`'s and `bothy migrate`'s default
	// (#542 decision 5): a release download whose attestation cannot be
	// verified is refused, unless SkipAttestation (--skip-attestation).
	AttestFailClosed bool
	SkipAttestation  bool
	WaitTimeout      int // seconds `compose up --wait` may take; 0 means 180
	// ImportEnv is a KEY=value file (a checkout box's .env) whose declared
	// secrets are taken verbatim instead of generated (`--import-env`, for
	// `bothy migrate`). Install only; a held secret is never replaced by it.
	ImportEnv string
	// ExposeUnauthenticated is the opt-in (--expose-unauthenticated) to run a
	// set with unauthenticated_read modules on a non-loopback bind. Recorded in
	// the receipt, so update and module changes keep the person's choice.
	ExposeUnauthenticated bool
	// Inputs are the box-specific values given as --<flag> (inputs.go); after
	// resolveInputs, every input of the set that has a value.
	Inputs map[string]string
	// Modules is `--modules a,b,c` of `--mode custom`: the set the person names
	// (what it requires is added, shown and confirmed). Nil: the mode's preset.
	Modules []string
	// Yes accepts the shown closure (or a mode change) without asking; In is
	// where the question is read from otherwise.
	Yes      bool
	In       io.Reader
	imported map[string]string // the declared secrets ImportEnv carries and this machine lacks
	// importExtra: more KEY=value files read like ImportEnv, after it (migrate
	// carries the checkout's monitoring/oci-auth.env this way, #596). A key
	// two files both carry must agree.
	importExtra []string
	// addModules: a FIRST install runs the mode's preset plus these (`bothy
	// migrate` carries a checkout's cluster overlay as the cluster module).
	addModules []string
	previous   *Previous
	pending    *PendingOp // set by the module verbs: recorded in the in-progress receipt
	// HTTPGet is the verify probe; nil means net/http.
	HTTPGet func(url string) (int, []byte, error)
}

// Action is one step of a plan. Done means the machine already is in the state
// the step produces, so a re-run skips it.
type Action struct {
	ID   string
	Desc string
	Done bool
	Run  func(ctx context.Context) error
}

// Receipt is what `bothy uninstall` and a re-run read: what is installed and
// what this tool created.
type Receipt struct {
	Schema         int               `json:"schema"`
	Status         string            `json:"status"` // in-progress | complete
	Mode           string            `json:"mode"`
	Version        string            `json:"version"`
	Commit         string            `json:"commit"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Bind           string            `json:"bind"`
	Port           int               `json:"port"`
	DataDir        string            `json:"data_dir"`
	ConfigDir      string            `json:"config_dir"`
	Project        string            `json:"project"`
	Images         map[string]string `json:"images"` // compose variable -> digest ref
	Created        []string          `json:"created"`
	LastError      string            `json:"last_error,omitempty"`
	// Modules is the module set this box runs (sorted, core modules included).
	// Absent in a schema-1 receipt: that box runs its mode's default set.
	Modules []string `json:"modules,omitempty"`
	// Pending is set while a `bothy module add|remove` is between its first write
	// and its last: what was being done, and the set before it. A re-run of the
	// same verb resumes; `bothy module rollback` returns to the previous generation.
	Pending         *PendingOp `json:"pending,omitempty"`
	LastModuleError string     `json:"last_module_error,omitempty"`
	// Previous is the release this one replaced (set by `bothy update`): its
	// digests are what a failed update rolls back to, not "whatever is running".
	Previous        *Previous `json:"previous,omitempty"`
	LastUpdateError string    `json:"last_update_error,omitempty"`
	UpdatedAt       string    `json:"updated_at"`
	// ExposeUnauthenticated: the person opted in to unauthenticated read routes
	// on a non-loopback bind (see Options).
	ExposeUnauthenticated bool `json:"expose_unauthenticated,omitempty"`
	// Inputs are the set's box-specific values (an address, an e-mail, a kube
	// context): not secret, kept so update and module changes render them again.
	Inputs map[string]string `json:"inputs,omitempty"`
	// MigratedFrom is the checkout `bothy migrate` adopted this box from (#539).
	MigratedFrom string `json:"migrated_from,omitempty"`
}

// PendingOp is an unfinished module change.
type PendingOp struct {
	Op     string   `json:"op"`     // add | remove | mode
	Module string   `json:"module"` // the module (add, remove) or the target mode (mode)
	From   []string `json:"from"`   // the set before
	To     []string `json:"to"`     // the set it is moving to
	// FromMode is the mode before a mode change (the receipt's mode is already
	// the target's while it is pending); empty for add and remove.
	FromMode string `json:"from_mode,omitempty"`
}

// ReceiptSchema is the receipt format this binary reads and writes. Schema 2
// added Modules and Pending. A newer receipt is refused rather than half read:
// an older reader that ignored Modules would "update" a box back to its mode's
// defaults and remove what was added.
const ReceiptSchema = 2

// Previous records the release an update replaced.
type Previous struct {
	Version        string            `json:"version"`
	Commit         string            `json:"commit"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Images         map[string]string `json:"images"`
}

func (o Options) waitTimeout() string {
	if o.WaitTimeout > 0 {
		return fmt.Sprint(o.WaitTimeout)
	}
	return "180"
}

// ErrPreflight is returned when a preflight check failed (nothing was changed).
var ErrPreflight = errors.New("preflight failed: nothing was changed")

func (o Options) stackDir() string    { return filepath.Join(o.DataDir, "stack") }
func (o Options) receiptPath() string { return filepath.Join(o.DataDir, "receipt.json") }
func (o Options) secretsDir() string  { return filepath.Join(o.ConfigDir, "secrets") }

func readReceipt(path string) (*Receipt, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Receipt
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, &CodedError{ExitCorrupt, fmt.Sprintf("receipt %s does not parse (corrupt: %v). Nothing was changed. Your data is not in it; move it aside to start over", path, err)}
	}
	if r.Schema < 1 {
		return nil, &CodedError{ExitCorrupt, fmt.Sprintf("receipt %s has no valid schema number (corrupt). Nothing was changed. Your data is not in it; move it aside to start over", path)}
	}
	if r.Schema > ReceiptSchema {
		return nil, &CodedError{ExitVersion, fmt.Sprintf("receipt %s is schema %d, written by a newer bothy than this one (understands %d; too new). Nothing was changed. Use that bothy or run the newer release, or this box would lose what the newer receipt records", path, r.Schema, ReceiptSchema)}
	}
	return &r, nil
}

func writeReceipt(path string, r *Receipt) error {
	r.Schema = ReceiptSchema
	r.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.MarshalIndent(r, "", "  ")
	return atomicWrite(path, append(b, '\n'), 0o600)
}

func sameFile(path string, want []byte) bool {
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(got, want)
}

// EnvFile renders the stack's .env: the digest refs, the published port and the
// module set's secrets (held: name -> value, from secrets.go). It is the only
// file a secret value is written to besides its own.
func EnvFile(st *Stack, o Options, images map[string]string, held map[string]string) []byte {
	var b strings.Builder
	b.WriteString("# Written by `bothy install`. Rewritten on every run: do not edit.\n")
	fmt.Fprintf(&b, "BOTHY_BIND=%s\n", o.Bind)
	// The config dir, for a bind a mode allow-lists (the settings store reads the
	// master key there), and the installing user, whom services that write under
	// the install root run as (user: ${PUID}:${PGID}): the installer created those
	// directories as this user, so the container can write them on any uid.
	if o.ConfigDir != "" {
		b.WriteString(envLine("BOTHY_CONFIG_DIR", o.ConfigDir))
	}
	fmt.Fprintf(&b, "PUID=%d\nPGID=%d\n", os.Getuid(), os.Getgid())
	for i, p := range st.Meta.Publish {
		fmt.Fprintf(&b, "%s=%d\n", p.Env, rowPort(o.Port, i, p))
	}
	keys := sortedKeys(images)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, images[k])
	}
	b.WriteString(inputEnv(st, o.Inputs))
	b.WriteString(secretEnv(st, held))
	return []byte(b.String())
}

// rowPort is the host port of publish row i. `--port` moves only the first row,
// the mode's own (the edge); a module's row always publishes its default.
func rowPort(port, i int, p stackgen.PublishRow) int {
	if i == 0 && port != 0 {
		return port
	}
	return p.Default
}

// printHostAccess shows the reviewed host-access exceptions of a set, so a
// person sees what holds the machine before anything is applied.
func printHostAccess(p func(string, ...any), rows []stackgen.HostAccessRow) {
	if len(rows) == 0 {
		return
	}
	p("\nhost access (declared in stack/modes.yml host_access; nothing else in this stack reaches the host):")
	for _, r := range rows {
		var what []string
		for _, b := range r.Binds {
			what = append(what, b+" (read-only)")
		}
		if r.Privileged {
			what = append(what, "privileged")
		}
		p("  %s (module %s): %s", r.Service, r.Module, strings.Join(what, ", "))
		p("       why: %s", r.Reason)
	}
}

func portOr(o Options, def int) int {
	if o.Port != 0 {
		return o.Port
	}
	return def
}

func (o Options) composeArgs(st *Stack, more ...string) []string {
	a := []string{"compose", "--project-name", st.Meta.Project, "--project-directory", o.stackDir(),
		"--env-file", filepath.Join(o.stackDir(), ".env"), "-f", filepath.Join(o.stackDir(), "compose.yml")}
	return append(a, more...)
}

// Install is `bothy install`. out receives every line a person should see.
func Install(ctx context.Context, h Host, o Options, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	// One writer at a time, taken before the receipt is read. A dry run writes nothing and takes no lock.
	if !o.DryRun {
		release, err := lockInstall(o.DataDir)
		if err != nil {
			return err
		}
		defer release()
	}
	rec, err := readReceipt(o.receiptPath())
	if err != nil {
		return err
	}
	if rec != nil && rec.Pending != nil {
		return pendingError(rec)
	}
	if rec != nil && rec.Mode != o.Mode {
		return fmt.Errorf("this box has a %q install; `bothy install` never changes the mode: run `bothy mode set %s` (a module diff, rolled back on failure)", rec.Mode, o.Mode)
	}
	// A box that already has modules added keeps them: install never reduces a
	// box to its mode's defaults (that would remove what `bothy module add` put there).
	var names []string
	if rec != nil && rec.Mode == o.Mode {
		names = rec.Modules
	}
	if o.Modules != nil && o.Mode != "custom" {
		return &CodedError{ExitUsage, "--modules goes with --mode custom (a mode's preset is its set; add to it with `bothy module add`)"}
	}
	if o.Mode == "custom" && rec == nil && o.Modules == nil {
		return &CodedError{ExitUsage, "--mode custom needs --modules a,b,c (see `bothy module list`)"}
	}
	if o.Modules != nil {
		if rec != nil && rec.Mode == o.Mode {
			ms, err := Catalogue()
			if err != nil {
				return err
			}
			want, err := ms.Closure(o.Modules)
			if err != nil {
				return err
			}
			if have, _ := receiptSet(ms, rec); !sameStrings(want, have) {
				return fmt.Errorf("this box already runs %s; change its set with `bothy module add|remove` (a re-run of install never changes it)", strings.Join(have, ","))
			}
		}
		names = o.Modules
	}
	if rec == nil && len(o.addModules) > 0 {
		ms, err := Catalogue()
		if err != nil {
			return err
		}
		def, err := ms.DefaultSet(o.Mode)
		if err != nil {
			return err
		}
		if names, err = ms.Closure(append(append([]string{}, def...), o.addModules...)); err != nil {
			return err
		}
	}
	st, err := LoadStackSet(o.Mode, names)
	if err != nil {
		return err
	}
	if o.Inputs, err = resolveInputs(o, st, rec); err != nil {
		return err
	}
	if rec != nil && rec.ExposeUnauthenticated && rec.Bind == o.Bind {
		o.ExposeUnauthenticated = true // a re-run on the same address keeps the recorded choice
	}
	if err := checkExposure(st, o.Bind, o.ExposeUnauthenticated); err != nil {
		return err
	}
	if o.Modules != nil && rec == nil {
		if err := confirmClosure(o, st, out); err != nil {
			return err
		}
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	p("bothy install: mode %s (%s), Compose runtime, version %s", o.Mode, st.Meta.Title, o.BinaryVersion)

	// 1. the release manifest, verified before anything else is believed.
	mb, err := Fetch(o.ManifestSrc)
	if err != nil {
		return fmt.Errorf("fetch release manifest: %w", err)
	}
	cb, err := Fetch(o.ChecksumsSrc)
	if err != nil {
		return fmt.Errorf("fetch checksums.txt: %w", err)
	}
	m, msha, err := VerifyManifest(mb, cb, o.BinaryVersion, PinnedManifestSHA)
	if err != nil {
		return err
	}
	p("manifest: release-manifest.json sha256 %s matches checksums.txt; version %s commit %s", msha[:12], m.Version, m.Commit[:12])
	if err := checkAttestation(ctx, h, o.ChecksumsSrc, cb, out, o.attestPolicy()); err != nil {
		return err
	}

	if rec != nil && rec.Version != "" && cmpVersion(m.Version, rec.Version) < 0 && !o.AllowDowngrade {
		return fmt.Errorf("installed version %s is newer than %s: refusing a downgrade (pass --allow-downgrade to force it)", rec.Version, m.Version)
	}

	// 2. preflight.
	// Our own port: a complete install, or a half one whose containers are still
	// up (an interrupted run), is not a conflict with itself.
	sameAddr := rec != nil && rec.Bind == o.Bind && rec.Port == portOr(o, st.Meta.Publish[0].Default)
	// A re-run over this install's own running containers: their memory is spent already.
	var running map[string]bool
	if rec != nil {
		running = runningServices(ctx, h)
	}
	pf := Preflight(ctx, h, PreflightIn{Stack: st, Manifest: m, Bind: o.Bind, Port: o.Port, DataDir: nearest(o.DataDir),
		RealDataDir: o.DataDir, ConfigDir: o.ConfigDir, StackDir: o.stackDir(),
		OwnPortsOK: sameAddr && (rec.Status == "complete" || ownRunning(ctx, h, o, st)), Running: running})
	p("\npreflight:")
	for _, c := range pf {
		p("  %-4s %-10s %s", c.Level, c.ID, c.Msg)
		if c.Fix != "" && c.Level != OK {
			p("       fix: %s", c.Fix)
		}
	}
	if Failed(pf) {
		return ErrPreflight
	}

	printHostAccess(p, st.Meta.HostAccess)

	// 3. the plan.
	imported, importNames, err := loadImport(o, st)
	if err != nil {
		return err
	}
	o.imported = imported
	if o.ImportEnv != "" {
		p("import: %d secret(s) from %s taken verbatim (%s); values are not printed", len(importNames), o.ImportEnv, strings.Join(importNames, ", "))
	}
	images := map[string]string{}
	for _, s := range st.Meta.Services {
		ref, err := m.Lookup(s.ImageKey, s.Own)
		if err != nil {
			return err
		}
		images[s.ImageVar] = ref
	}
	acts := buildPlan(h, o, st, m, msha, rec, images)
	pending := 0
	p("\nplan (%s; needs root: nothing; sudo is never run):", map[bool]string{true: "dry run", false: "apply"}[o.DryRun])
	for _, a := range acts {
		mark := "do   "
		if a.Done {
			mark = "skip "
		} else {
			pending++
		}
		p("  %s %-9s %s", mark, a.ID, a.Desc)
	}
	if pending == 0 {
		p("\nnothing to do: this box already matches release %s.", m.Version)
		if o.DryRun {
			return nil
		}
		return verify(ctx, h, o, st, m, out)
	}
	if o.DryRun {
		p("\ndry run: nothing was changed.")
		return nil
	}

	// 4. apply, in order; stop at the first failure.
	p("")
	firstInstall := rec == nil || rec.Status != "complete"
	started := false
	for _, a := range acts {
		if a.Done {
			continue
		}
		t0 := time.Now()
		p("-> %s", a.Desc)
		if a.ID == "up" {
			started = true
		}
		if err := a.Run(ctx); err != nil {
			interrupted := ctx.Err() != nil
			if interrupted {
				p("   INTERRUPTED after %s (Ctrl-C or SIGTERM)", time.Since(t0).Round(time.Millisecond))
				err = fmt.Errorf("interrupted: %w", ctx.Err())
			} else {
				p("   FAILED after %s: %s", time.Since(t0).Round(time.Millisecond), withHint(err.Error()))
			}
			recordFailure(o, err)
			if started && firstInstall {
				// The run's own context may be cancelled (Ctrl-C): the cleanup must still run.
				p("   rolling back what this run started: docker compose down (data and files are kept)")
				cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
				if out, derr := h.Run(cctx, "docker", o.composeArgs(st, "down", "--remove-orphans")...); derr != nil {
					p("   compose down also failed: %v: %s", derr, firstLine(string(out)))
				}
				ccancel()
			}
			p("\nThe install is incomplete. Run `bothy install` again to resume (finished steps are skipped),")
			p("or `bothy uninstall` to remove what exists.")
			return fmt.Errorf("%s: %w", a.ID, err)
		}
		p("   ok (%s)", time.Since(t0).Round(time.Millisecond))
	}
	if err := verify(ctx, h, o, st, m, out); err != nil {
		recordFailure(o, err)
		if firstInstall {
			p("   rolling back what this run started: docker compose down")
			_, _ = h.Run(ctx, "docker", o.composeArgs(st, "down", "--remove-orphans")...)
		}
		return err
	}
	r2, _ := readReceipt(o.receiptPath())
	if r2 != nil {
		r2.Status, r2.LastError = "complete", ""
		if err := writeReceipt(o.receiptPath(), r2); err != nil {
			return err
		}
	}
	host := o.Bind
	if host == "0.0.0.0" {
		host = "<this machine's address>"
	}
	p("\n%s is up: http://%s:%d/  (release %s)", st.Meta.Title, host, portOr(o, st.Meta.Publish[0].Default), m.Version)
	return nil
}

// defaultGet is the verify probe on the real machine. Probing this machine's
// own address must never go through HTTP(S)_PROXY.
func defaultGet(u string) (int, []byte, error) {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	r, err := c.Get(u)
	if err != nil {
		return 0, nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	return r.StatusCode, b, err
}

func recordFailure(o Options, err error) {
	if r, _ := readReceipt(o.receiptPath()); r != nil {
		r.LastError = err.Error()
		_ = writeReceipt(o.receiptPath(), r)
	}
}

// nearest returns dir, or its closest existing parent, for measuring disk.
func nearest(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || d == filepath.Dir(d) {
			return d
		}
	}
}

func buildPlan(h Host, o Options, st *Stack, m *Manifest, msha string, rec *Receipt, images map[string]string) []Action {
	var acts []Action
	isDir := func(p string) bool { s, err := os.Stat(p); return err == nil && s.IsDir() }

	// dirs
	var dirs []string
	dirs = append(dirs, o.DataDir, o.stackDir())
	for _, d := range st.Meta.Mkdirs {
		dirs = append(dirs, filepath.Join(o.stackDir(), filepath.FromSlash(d)))
	}
	missing := []string{}
	for _, d := range dirs {
		if !isDir(d) {
			missing = append(missing, d)
		}
	}
	acts = append(acts, Action{"dirs", fmt.Sprintf("create %d directories under %s (0755; mkdir as your user so Docker never creates them as root)", len(dirs), o.DataDir), len(missing) == 0,
		func(context.Context) error {
			for _, d := range dirs {
				if err := os.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			return nil
		}})

	// secrets
	key := filepath.Join(o.secretsDir(), "master.key")
	ksState, kerr := keyState(key)
	keyOK := kerr == nil && ksState == "ok" // done only when it PARSES; legacy hex is converted, an empty file regenerated
	ss := scanSecrets(o, st)
	desc := fmt.Sprintf("generate %s (32 random bytes in the `bothy-master-key v1` format the settings store reads, 0600, in a 0700 directory, written crash-safely; never printed, never in the binary)", key)
	if len(ss.missing) > 0 {
		var gen, imp []string
		for _, r := range ss.missing {
			if _, ok := o.imported[r.Name]; ok {
				imp = append(imp, r.Name)
			} else {
				gen = append(gen, r.Name+" ("+r.Kind+")")
			}
		}
		desc += fmt.Sprintf("; and the module secrets, one 0600 file each in %s, created once and never regenerated or printed:", o.secretsDir())
		if len(gen) > 0 {
			desc += " generate " + strings.Join(gen, ", ")
		}
		if len(imp) > 0 {
			desc += " import " + strings.Join(imp, ", ")
		}
	}
	if len(ss.unset) > 0 {
		desc += fmt.Sprintf("; not set, because they are only ever imported (--import-env) and are not: %s", strings.Join(ss.unset, ", "))
	}
	secretsDone := keyOK && len(ss.missing) == 0 && !ss.loosePerm && ss.err == nil
	acts = append(acts, Action{"secrets", desc, secretsDone,
		func(context.Context) error {
			if err := os.MkdirAll(o.secretsDir(), 0o700); err != nil {
				return err
			}
			if err := os.Chmod(o.ConfigDir, 0o700); err != nil {
				return err
			}
			if err := os.Chmod(o.secretsDir(), 0o700); err != nil {
				return err
			}
			if err := ensureMasterKey(key); err != nil {
				return err
			}
			return ensureSecrets(o, st)
		}})

	// receipt (in-progress marker, written before anything is started)
	want := &Receipt{Status: "in-progress", Mode: o.Mode, Version: m.Version, Commit: m.Commit, ManifestSHA256: msha,
		Bind: o.Bind, Port: portOr(o, st.Meta.Publish[0].Default), DataDir: o.DataDir, ConfigDir: o.ConfigDir,
		Project: st.Meta.Project, Images: images, Previous: o.previous, Modules: moduleNames(st), Pending: o.pending,
		ExposeUnauthenticated: o.ExposeUnauthenticated, Inputs: nilIfEmpty(o.Inputs)}
	if rec != nil {
		want.MigratedFrom = rec.MigratedFrom // a migrated box stays one through updates and set changes
	}
	recDone := rec != nil && rec.Status == "complete" && rec.Version == m.Version && rec.ManifestSHA256 == msha &&
		rec.Bind == want.Bind && rec.Port == want.Port && rec.Pending == nil && sameStrings(rec.Modules, want.Modules) &&
		rec.ExposeUnauthenticated == want.ExposeUnauthenticated && sameMap(rec.Inputs, want.Inputs) && rec.Mode == want.Mode
	acts = append(acts, Action{"receipt", fmt.Sprintf("record the install in %s (what was created, which release; uninstall reads it)", o.receiptPath()), recDone,
		func(context.Context) error {
			if err := os.MkdirAll(o.DataDir, 0o755); err != nil {
				return err
			}
			want.Created = []string{o.stackDir(), key}
			if rec != nil {
				want.Created = rec.Created
			}
			if cur, _ := readReceipt(o.receiptPath()); cur != nil {
				want.Created = cur.Created // a network an interrupted run created stays recorded
			}
			return writeReceipt(o.receiptPath(), want)
		}})

	// stack files
	// .env carries the secrets: a missing one makes it stale now, and it is
	// rendered again from what is held once the secrets step has run.
	envB := EnvFile(st, o, images, ss.held)
	files := map[string][]byte{"compose.yml": st.Compose, ".env": envB}
	for n, b := range st.Files {
		files[n] = b
	}
	names := sortedKeys(files)
	var stale []string
	for _, n := range names {
		if n == ".env" && (len(ss.missing) > 0 || ss.err != nil) {
			stale = append(stale, n)
			continue
		}
		if !sameFile(filepath.Join(o.stackDir(), filepath.FromSlash(n)), files[n]) {
			stale = append(stale, n)
		}
	}
	acts = append(acts, Action{"files", fmt.Sprintf("write %s (embedded stack for %s; .env carries the digest refs and the module secrets, 0600)", strings.Join(names, ", "), o.Mode), len(stale) == 0,
		func(context.Context) error {
			now := scanSecrets(o, st)
			if now.err != nil {
				return now.err
			}
			if len(now.missing) > 0 {
				return fmt.Errorf("secret %s is not on this machine yet: the secrets step must run first", now.missing[0].Name)
			}
			files[".env"] = EnvFile(st, o, images, now.held)
			for _, n := range names {
				perm := os.FileMode(0o644)
				if n == ".env" {
					perm = 0o600
				}
				dst := filepath.Join(o.stackDir(), filepath.FromSlash(n))
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return err
				}
				if err := atomicWrite(dst, files[n], perm); err != nil {
					return err
				}
			}
			return nil
		}})

	if ka := kubeAction(h, o, st); ka != nil {
		acts = append(acts, *ka)
	}
	// kept networks: external to the project, created here when missing (and
	// recorded, so uninstall knows it may remove it once nothing else uses it)
	for _, n := range st.Meta.KeptNetworks {
		n := n
		_, err := h.Run(context.Background(), "docker", "network", "inspect", "--format", "{{.Name}}", n)
		acts = append(acts, Action{"network", "docker network create " + n + " (a kept network: other projects on this machine may share it)", err == nil,
			func(ctx context.Context) error {
				if _, err := h.Run(ctx, "docker", "network", "inspect", "--format", "{{.Name}}", n); err == nil {
					return nil // created meanwhile, or adopted: not ours
				}
				if out, err := h.Run(ctx, "docker", "network", "create", n); err != nil {
					return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
				}
				r, err := readReceipt(o.receiptPath())
				if err != nil || r == nil {
					return fmt.Errorf("record network %s: no receipt (%v)", n, err)
				}
				if !contains(r.Created, createdNetwork(n)) {
					r.Created = append(r.Created, createdNetwork(n))
				}
				return writeReceipt(o.receiptPath(), r)
			}})
	}

	// images, by digest, one pull each
	var vars []string
	for v := range images {
		vars = append(vars, v)
	}
	sort.Strings(vars)
	for _, v := range vars {
		ref := images[v]
		have := false
		if o.DryRun || true {
			out, err := h.Run(context.Background(), "docker", "image", "inspect", "--format", "{{.Id}}", ref)
			have = err == nil && strings.TrimSpace(string(out)) != ""
		}
		wantDigest := ref[strings.Index(ref, "@")+1:]
		acts = append(acts, Action{"pull", "docker pull " + ref, have,
			func(ctx context.Context) error {
				if out, err := h.Run(ctx, "docker", "pull", "--quiet", ref); err != nil {
					return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
				}
				out, err := h.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", ref)
				if err != nil || !strings.Contains(string(out), wantDigest) {
					return fmt.Errorf("pulled image does not carry the digest %s", wantDigest)
				}
				return nil
			}})
	}

	// up
	upDone := rec != nil && rec.Status == "complete" && len(stale) == 0 && recDone && servicesHealthy(h, o, st)
	acts = append(acts, Action{"up", "docker compose up -d --wait --pull never  (project " + st.Meta.Project + ", stack " + o.stackDir() + ")", upDone,
		func(ctx context.Context) error {
			out, err := h.Run(ctx, "docker", o.composeArgs(st, "up", "-d", "--wait", "--wait-timeout", o.waitTimeout(), "--pull", "never", "--remove-orphans")...)
			if err == nil {
				return nil
			}
			return upFailure(ctx, h, o, st, string(out), err)
		}})
	acts = append(acts, Action{"verify", "fetch the portal through the edge and compare its bytes with the container's, and /version.json with the release commit", upDone, nil})
	// The last action has no Run: Install runs verify itself after the loop.
	for i := range acts {
		if acts[i].Run == nil {
			acts[i].Run = func(context.Context) error { return nil }
		}
	}
	return acts
}

func servicesHealthy(h Host, o Options, st *Stack) bool {
	jobs := false
	for _, s := range st.Meta.Services {
		jobs = jobs || s.Job
	}
	args := []string{"ps", "--format", "json"}
	if jobs {
		args = []string{"ps", "--all", "--format", "json"} // a finished job is listed only with --all
	}
	out, err := h.Run(context.Background(), "docker", o.composeArgs(st, args...)...)
	if err != nil {
		return false
	}
	running, done := map[string]bool{}, map[string]bool{}
	for _, ln := range bytes.Split(out, []byte("\n")) {
		ln = bytes.TrimSpace(ln)
		if len(ln) == 0 || ln[0] != '{' {
			continue
		}
		var c struct {
			Service, State, Health string
			ExitCode               int
		}
		if json.Unmarshal(ln, &c) != nil {
			continue
		}
		if c.State == "running" && (c.Health == "" || c.Health == "healthy") {
			running[c.Service] = true
		}
		if c.State == "exited" && c.ExitCode == 0 {
			done[c.Service] = true
		}
	}
	for _, s := range st.Meta.Services {
		if s.Job && done[s.Name] {
			continue // a job that finished cleanly is what a job should be
		}
		if !running[s.Name] {
			return false
		}
	}
	return true
}

func createdNetwork(n string) string { return "docker-network:" + n }

func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// confirmClosure shows what `--modules` implies (core and required modules
// added) and asks, unless --yes or a dry run.
func confirmClosure(o Options, st *Stack, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	named := map[string]bool{}
	for _, n := range o.Modules {
		named[n] = true
	}
	mem := 0
	p("modules: %s", strings.Join(o.Modules, ", "))
	for _, m := range st.Meta.Modules {
		mem += m.MemMiB
		why := "named"
		switch {
		case named[m.Name]:
		case m.Core:
			why = "core (every set has it)"
		default:
			why = "required by the set"
		}
		p("  %-14s %5d MiB  %s", m.Name, m.MemMiB, why)
	}
	p("  %-14s %5d MiB of limits, + %d MiB reserve", "total", mem, st.Meta.ReserveMiB)
	if o.Yes || o.DryRun {
		return nil
	}
	p("Install this set? [y/N]")
	line, _ := bufio.NewReader(orEmpty(o.In)).ReadString('\n')
	if l := strings.ToLower(strings.TrimSpace(line)); l != "y" && l != "yes" {
		return fmt.Errorf("not confirmed: nothing was changed (pass --yes to accept the set as shown)")
	}
	return nil
}

// verifyRetries is how many times (a second apart) a gated route is asked
// before its answer counts; a test shortens it.
var verifyRetries = 30

// verify proves bytes, not a status code. The edge's catch-all answers 200 for
// anything, so: (1) /version.json must name the release commit; (2) each
// declared path must be byte-identical to the file inside the service that
// owns it.
func verify(ctx context.Context, h Host, o Options, st *Stack, m *Manifest, out io.Writer) error {
	get := o.HTTPGet
	if get == nil {
		get = defaultGet
	}
	probe := o.Bind
	if probe == "0.0.0.0" || probe == "" {
		probe = "127.0.0.1"
	}
	base := fmt.Sprintf("http://%s:%d", probe, portOr(o, st.Meta.Publish[0].Default))
	fetchRetry := func(path string) ([]byte, error) {
		var last error
		for i := 0; i < 30; i++ {
			code, b, err := get(base + path)
			if err == nil && code == 200 {
				return b, nil
			}
			if err == nil {
				err = fmt.Errorf("HTTP %d", code)
			}
			last = err
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		return nil, fmt.Errorf("GET %s%s: %v", base, path, last)
	}
	v := st.Meta.Verify
	b, err := fetchRetry(v.VersionPath)
	if err != nil {
		return err
	}
	var kv map[string]any
	if err := json.Unmarshal(b, &kv); err != nil {
		return fmt.Errorf("%s did not return JSON (the catch-all answering for an unrouted path?): %.60q", v.VersionPath, b)
	}
	if got, _ := kv[v.VersionKey].(string); got != m.Commit {
		return fmt.Errorf("%s says %s=%q, the release commit is %s", v.VersionPath, v.VersionKey, got, m.Commit)
	}
	fmt.Fprintf(out, "verify: %s%s reports %s=%s\n", base, v.VersionPath, v.VersionKey, m.Commit[:12])
	for _, br := range v.Bytes {
		served, err := fetchRetry(br.Path)
		if err != nil {
			return err
		}
		inside, err := h.Run(ctx, "docker", o.composeArgs(st, "exec", "-T", br.Service, "cat", br.File)...)
		if err != nil {
			return fmt.Errorf("read %s in %s: %v", br.File, br.Service, err)
		}
		if !bytes.Equal(served, inside) {
			return fmt.Errorf("GET %s%s (%d bytes) differs from %s in %s (%d bytes)", base, br.Path, len(served), br.File, br.Service, len(inside))
		}
		fmt.Fprintf(out, "verify: GET %s is byte-identical to %s in %s (%d bytes)\n", br.Path, br.File, br.Service, len(served))
	}
	for _, hr := range v.HTTP {
		if hr.BehindLogin {
			// Only a signed-in browser reads these bytes. What a machine can prove
			// is the gate itself: without a login the edge refuses (401), so the
			// route exists, its login holds, and it is not the catch-all's 200.
			var code int
			for i := 0; i < verifyRetries; i++ {
				c, _, err := get(base + hr.Path)
				if err == nil {
					code = c
				}
				if code == http.StatusUnauthorized {
					break
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
				}
			}
			if code != http.StatusUnauthorized {
				return fmt.Errorf("GET %s%s without a login answered %d, not 401: the route is not behind its login (or the login is down)", base, hr.Path, code)
			}
			fmt.Fprintf(out, "verify: GET %s without a login is refused (401): it is behind the login\n", hr.Path)
			continue
		}
		served, err := fetchRetry(hr.Path)
		if err != nil {
			return err
		}
		if !bytes.Contains(served, []byte(hr.Contains)) {
			return fmt.Errorf("GET %s%s (%d bytes) does not contain %q (the catch-all answering for an unrouted path?)", base, hr.Path, len(served), hr.Contains)
		}
		fmt.Fprintf(out, "verify: GET %s contains %q (%d bytes)\n", hr.Path, hr.Contains, len(served))
	}
	return nil
}

// composeFailRe: the forms compose reports a service that stopped `up --wait`
// (v2.2x-2.40): a job that exited non-zero, a container that is unhealthy or
// exited, and a dependency that did not start.
var composeFailRe = []*regexp.Regexp{
	regexp.MustCompile(`service "([^"]+)" didn't complete successfully: exit (\d+)`),
	regexp.MustCompile(`container ([A-Za-z0-9_.-]+) (is unhealthy|exited \(\d+\))`),
}

// upFailure names the service compose reported (#590): the rehearsal's
// failure read `up: docker compose --project-name: exit status 1`, and that
// keycloak-init had exited 1 was only in the long output. The first named
// service leads the message, with the last lines of its own log; the full
// compose output follows as before.
func upFailure(ctx context.Context, h Host, o Options, st *Stack, out string, err error) error {
	svc, what := "", ""
	for _, re := range composeFailRe {
		if g := re.FindStringSubmatch(out); g != nil {
			svc, what = g[1], g[2]
			if strings.HasPrefix(re.String(), "service") {
				what = "exit " + what
			}
			break
		}
	}
	if svc == "" {
		return fmt.Errorf("docker compose up: %v\n%s", err, strings.TrimSpace(out))
	}
	// a container name (bothy-keycloak-init-1) -> its service
	name := strings.TrimSuffix(strings.TrimPrefix(svc, st.Meta.Project+"-"), "-1")
	for _, s := range st.Meta.Services {
		if s.Name == name {
			svc = name
		}
	}
	msg := fmt.Sprintf("docker compose up: service %s %s", svc, what)
	if svc == "keycloak-init" {
		msg += " (it signs in to Keycloak's master realm as KEYCLOAK_ADMIN_USER with DEV_LOGIN_PASSWORD: a password changed in Keycloak since its first boot fails it)"
	}
	if lb, lerr := h.Run(ctx, "docker", o.composeArgs(st, "logs", "--no-color", "--tail", "8", svc)...); lerr == nil && len(strings.TrimSpace(string(lb))) > 0 {
		msg += "\n   its last log lines:\n" + tail(string(lb), 8)
	}
	return fmt.Errorf("%s\n%s", msg, strings.TrimSpace(out))
}
