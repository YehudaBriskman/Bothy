package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// `bothy migrate` (#539): adopt a box that runs from a git checkout (`just up`
// in ~/stacks) into an installed `full` box, and back.
//
// What it never does: delete or edit the checkout (its files, its .env, its
// live-state directories are read and copied, never moved); remove a volume
// (the installed stack ADOPTS the checkout's volumes by name, decision 5 of
// #530, so no data is copied for them); run sudo (system units get printed
// commands); print a secret (names only).
//
// The way back is the checkout itself: migrate STOPS the checkout's containers
// (`docker stop`, not `down`), so `--back` starts the very same containers
// again. The one exception is the checkout's apps project: it is also called
// `bothy` and has the same service names as the installed stack, so compose
// recreates those containers as the installed ones; they come back through the
// checkout's own recipe (`just up-apps`, with the images they ran: no build).

// MigrateOptions is `bothy migrate`.
type MigrateOptions struct {
	HostOptions           // the target: Mode (full), root, config dir, release; with WithHost, its host layer
	From           string // the checkout root
	Back           bool   // --back: return to the checkout-run box
	WithHost       bool   // --host: install the host layer, replacing the checkout's user units
	AllowDirty     bool   // --allow-dirty: migrate from a checkout with local changes
	WithoutCluster bool   // --without-cluster: migrate although the checkout runs its cluster overlay
	SystemUnitDir  string // default /etc/systemd/system (read only)
	// HTTPDo reaches Keycloak's admin API (the adopted realm); nil means net/http.
	HTTPDo func(*http.Request) (*http.Response, error)
	// Sleep and Now are the clock (tests replace them).
	Sleep func(time.Duration)
	Now   func() time.Time
}

func (mo MigrateOptions) dir() string        { return filepath.Join(mo.DataDir, "migration") }
func (mo MigrateOptions) recordPath() string { return filepath.Join(mo.dir(), "migration.json") }
func (mo MigrateOptions) asideReceipt() string {
	return filepath.Join(mo.dir(), "receipt.json")
}
func (mo MigrateOptions) now() time.Time {
	if mo.Now != nil {
		return mo.Now()
	}
	return time.Now()
}
func (mo MigrateOptions) sleep(d time.Duration) {
	if mo.Sleep != nil {
		mo.Sleep(d)
		return
	}
	time.Sleep(d)
}

// MigrationRecord is <root>/migration/migration.json: what migrate changed, so
// a failure and `--back` can undo exactly that. Names and paths only.
type MigrationRecord struct {
	Schema    int    `json:"schema"`
	From      string `json:"from"`
	Mode      string `json:"mode"`
	Status    string `json:"status"` // stopping | installing | migrated | restored | back
	StartedAt string `json:"started_at"`
	UpdatedAt string `json:"updated_at"`
	// Containers are the checkout's containers that were RUNNING: stopped by
	// migrate, started again (or recreated by their recipe) on the way back.
	Containers []CheckoutContainer `json:"containers"`
	// ImageTag is the tag the checkout's own images ran (bothy-web:<tag>), so
	// recreating the apps project runs them again instead of building.
	ImageTag    string       `json:"image_tag,omitempty"`
	UserUnits   []string     `json:"user_units,omitempty"`   // the checkout's user units migrate disabled
	MovedUnits  []string     `json:"moved_units,omitempty"`  // ...and moved into migration/units (same name as the host layer's)
	SystemUnits []string     `json:"system_units,omitempty"` // the checkout's system units (commands printed, never run)
	Portal      *PortalProof `json:"portal,omitempty"`
	Copies      []CopyRecord `json:"copies,omitempty"`
	Host        bool         `json:"host,omitempty"`
	Realm       *RealmChange `json:"realm,omitempty"` // what migrate changed in the adopted realm
	// NotesBound is the checkout's notes folder the installed reader binds
	// read-only (NOTES_DIR): never copied, never touched by --back.
	NotesBound string `json:"notes_bound,omitempty"`
	LastError  string `json:"last_error,omitempty"`
}

// CheckoutContainer is one container of a checkout compose project.
type CheckoutContainer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Image       string `json:"image"`
	Project     string `json:"project"`
	Service     string `json:"service"`
	WorkDir     string `json:"working_dir"`
	ConfigFiles string `json:"config_files"`
	Ports       string `json:"ports,omitempty"`
}

// PortalProof is the checkout portal's front page, by hash: the way back is
// verified by the same bytes.
type PortalProof struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

// CopyRecord is one live-state copy (source kept).
type CopyRecord struct {
	Name   string `json:"name"`
	From   string `json:"from"`
	To     string `json:"to"`
	SHA256 string `json:"sha256"`
	Files  int    `json:"files"`
	Aside  string `json:"aside,omitempty"` // an earlier copy at To was moved here first
}

const migrationSchema = 1

// restoreWait is how long the way back waits for the checkout's containers
// to be running (and healthy, where they have a healthcheck): tries x pause.
var (
	restoreTries = 120
	restorePause = 3 * time.Second
)

// checkoutRecipes: a checkout project is known by the directory of its first
// compose file; the order is `just up`'s (data before auth: keycloak-db-init
// needs postgres), and the recipe is what recreates a container that is gone.
var checkoutRecipes = []struct{ dir, recipe string }{
	{"edge/", "up-edge"},
	{"data/", "up-data"},
	{"auth/", "up-auth"},
	{"monitoring/", "up-monitoring"},
	{"apps/bothy/", "up-apps"},
	{"apps/headlamp/", "up-headlamp"},
}

// MigrateRecipes are the checkout recipes migrate may run: `backup` before it
// stops anything, and the bring-up recipes on the way back.
func MigrateRecipes() []string {
	out := []string{"backup"}
	for _, r := range checkoutRecipes {
		out = append(out, r.recipe)
	}
	return out
}

func (c CheckoutContainer) firstFile(from string) string {
	f, _, _ := strings.Cut(c.ConfigFiles, ",")
	if rel, err := filepath.Rel(from, f); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return f
}

func (c CheckoutContainer) rank(from string) (int, string) {
	f := c.firstFile(from)
	for i, r := range checkoutRecipes {
		if strings.HasPrefix(f, r.dir) {
			return i, r.recipe
		}
	}
	return len(checkoutRecipes), ""
}

func (c CheckoutContainer) cluster() bool {
	for _, f := range strings.Split(c.ConfigFiles, ",") {
		if strings.HasSuffix(f, "compose.cluster.yml") {
			return true
		}
	}
	return false
}

// liveStateDest maps scripts/lib/paths.tsv rows to their place on an installed
// box (relative to the stack dir, or under the config dir's secrets/), or to
// the reason they are not carried. A row this binary does not know is listed
// as unsupported, never guessed.
var liveStateDest = map[string]struct {
	stackRel, secretsRel, why, sub string
	skip                           map[string]bool
}{
	"BOTHY_OPS_AUDIT":          {stackRel: "bothy-ops/audit"},
	"BOTHY_WEB_DATA":           {stackRel: "bothy-web/data"},
	"BOTHY_COLLECTOR_SECRETS":  {secretsRel: "collector"},
	"BOTHY_OPS_SECRETS":        {why: "the kube token and CA go with the cluster tier (copied when the cluster overlay is carried); the Keycloak admin client's secret is not copied - keycloak-init reads it from the adopted realm (settings-admin)"},
	"BOTHY_HEADLAMP_SECRETS":   {why: "Headlamp on an installed box reads <config>/kube/kubeconfig, written from --kube-context (or the cluster tier's, copied when the overlay is carried)"},
	"BOTHY_MONITORING_SECRETS": {why: "the installed metrics have no login (kube-auth/ is copied when the cluster overlay is carried); oci-auth.env is imported by `bothy module add oci-sources --import-env`, never copied"},
	"BOTHY_FILES_AUDIT":        {why: "the checkout's write log stays where it is; an installed box that writes the notes (full's files-write) starts its own in <root>/stack/bothy-files/audit"},
}

// clusterStateDest: with the cluster overlay carried, the checkout's cluster
// credentials go where the cluster module mounts them (the same file names
// scripts/cluster-auth.sh writes), so the installed box reaches the cluster
// before the host layer's token unit first runs.
var clusterStateDest = map[string]struct {
	stackRel, secretsRel, why, sub string
	skip                           map[string]bool
}{
	"BOTHY_MONITORING_SECRETS": {stackRel: "victoriametrics/kube-auth", sub: "kube-auth"},
	"BOTHY_HEADLAMP_SECRETS":   {stackRel: "headlamp/kube"},
	"BOTHY_OPS_SECRETS":        {stackRel: "bothy-ops/kube", skip: map[string]bool{"keycloak-admin-client-secret": true}},
}

type stateRow struct {
	Name, Src, Dst, Why string
	File                bool            // a single file (the master key)
	Bind                bool            // not copied: bound in place (the notes)
	Skip                map[string]bool // names not copied anywhere in the tree
	Mode                os.FileMode     // the destination directory's mode
	exists              bool
	files               int
	bytes               int64
}

type unitRow struct {
	Name, Path  string
	System      bool
	State       string // is-enabled's answer
	Replacement string
}

type portRow struct {
	HostIP string
	Port   int
	Name   string
}

// migration is everything the dry run reads; the real run acts on it.
type migration struct {
	mo          MigrateOptions
	st          *Stack
	env         map[string]string // the checkout's .env (values stay in memory)
	containers  []CheckoutContainer
	running     []CheckoutContainer
	volumes     map[string]string // name -> compose project label
	dirty       []string
	pending     string
	backup      map[string]time.Time
	state       []stateRow
	unknown     []string // paths.tsv rows this binary does not know
	units       []unitRow
	ports       []portRow
	cluster     bool
	imported    []string // secret names taken from .env
	generated   []string
	inputs      map[string]string // input name -> where its value comes from
	otherKeys   []string
	refusals    []string
	warnings    []string // printed, not refused
	kcAdminOK   string   // the master admin sign-in check passed (#590)
	hostGroups  []string // --host: the opt-in groups the host layer gets (#587)
	hostProfile string
	hostWhy     map[string]string // group -> the checkout units it replaces
	mirror      string            // --host: BOTHY_BACKUP_MIRROR the host layer gets (#588)
	mirrorFrom  string
	notes       []string
	notesBind   string // the checkout's notes folder, bound as NOTES_DIR
	getenv      func(string) string
	rec         *MigrationRecord // an earlier migration of this root, if any
	receipt     *Receipt
	imageTag    string
	addModules  []string // beyond the mode's preset (the cluster overlay, carried)
	ociFile     string   // the checkout's oci-auth.env, carried as oci-sources (#596)
	ociSkip     string   // why an oci-auth.env that exists is not carried
	asideBefore []byte   // the receipt a --back put aside, as it was
	clusterFrom string
}

func (m *migration) refuse(f string, a ...any) { m.refusals = append(m.refusals, fmt.Sprintf(f, a...)) }

// Migrate is `bothy migrate` (dry run or real) and `bothy migrate --back`.
func Migrate(ctx context.Context, h Host, mo MigrateOptions, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	if mo.SystemUnitDir == "" {
		mo.SystemUnitDir = "/etc/systemd/system"
	}
	from, err := filepath.Abs(mo.From)
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(from); err == nil {
		from = r
	}
	mo.From = from
	if !isCheckoutRoot(from) {
		return &CodedError{ExitUsage, fmt.Sprintf("%s is not a BothyBox checkout (no .git next to apps/bothy-ops/updates.toml)", from)}
	}
	if mo.Back {
		return migrateBack(ctx, h, mo, out)
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	m, err := inventory(ctx, h, mo)
	if err != nil {
		return err
	}
	m.print(p)
	if len(m.refusals) > 0 {
		p("\nrefused (the real run stops here, before changing anything):")
		for _, r := range m.refusals {
			p("  - %s", r)
		}
		if mo.DryRun {
			p("\ndry run: nothing was changed.")
		}
		return &CodedError{ExitUsage, fmt.Sprintf("migrate: %d reason(s) to refuse; nothing was changed", len(m.refusals))}
	}
	if mo.DryRun {
		p("\ndry run: nothing was changed. Run it without --dry-run to migrate; `bothy migrate --back --from %s` returns.", mo.From)
		return nil
	}
	return m.apply(ctx, h, out)
}

// ---- inventory (read only) ---------------------------------------------------

func inventory(ctx context.Context, h Host, mo MigrateOptions) (*migration, error) {
	m := &migration{mo: mo, getenv: h.Getenv, volumes: map[string]string{}, inputs: map[string]string{}, backup: map[string]time.Time{}}
	var err error
	if m.st, err = LoadStackSet(mo.Mode, nil); err != nil {
		return nil, err
	}
	if m.rec, err = readMigration(mo.recordPath()); err != nil {
		return nil, err
	}
	if m.receipt, err = readReceipt(mo.receiptPath()); err != nil {
		return nil, err
	}
	switch {
	case m.rec != nil && m.rec.From != mo.From:
		m.refuse("%s was migrated from %s, not %s", mo.DataDir, m.rec.From, mo.From)
	case m.rec != nil && m.rec.Status == "migrated":
		m.refuse("this box is already migrated (%s): `bothy migrate --back --from %s` returns to the checkout", mo.recordPath(), mo.From)
	case m.rec != nil && m.rec.Status != "back" && m.rec.Status != "restored":
		m.refuse("an earlier migrate stopped half way (status %q in %s): run `bothy migrate --back --from %s` first", m.rec.Status, mo.recordPath(), mo.From)
	case m.rec == nil && m.receipt != nil:
		// a receipt AND a checkout: DetectKind's `ambiguous`
		m.refuse("%s already holds an install (%s) that no migrate of this checkout made: the box is ambiguous (a receipt and a checkout); a person decides which one owns it", mo.DataDir, mo.receiptPath())
	}
	if _, err := os.Stat(mo.asideReceipt()); err == nil && m.receipt != nil {
		m.refuse("%s and the receipt a --back put aside (%s) both exist: keep one", mo.receiptPath(), mo.asideReceipt())
	}

	// .env: names only ever leave this function
	if b, err := os.ReadFile(filepath.Join(mo.From, ".env")); err != nil {
		m.refuse("the checkout has no readable .env (%v)", err)
	} else if m.env, err = ParseEnvFile(b); err != nil {
		m.refuse("the checkout's .env: %v", err)
	}
	m.readOCI()

	// git: a dirty checkout is not the way back it looks like
	if o, err := h.Run(ctx, "git", "-C", mo.From, "status", "--porcelain"); err != nil {
		m.refuse("git status in %s failed: %s", mo.From, firstLine(string(o)))
	} else {
		for _, l := range strings.Split(strings.TrimRight(string(o), "\n"), "\n") {
			if strings.TrimSpace(l) != "" {
				m.dirty = append(m.dirty, strings.TrimSpace(l))
			}
		}
		if len(m.dirty) > 0 && !mo.AllowDirty {
			m.refuse("the checkout has %d local change(s) (git status): the way back runs what is on disk; commit or stash them, or pass --allow-dirty", len(m.dirty))
		}
	}

	m.readUpdater()
	m.readBackups()
	if err := m.readContainers(ctx, h); err != nil {
		return nil, err
	}
	if m.cluster && !mo.WithoutCluster {
		m.readCluster(ctx, h)
	}
	if len(m.addModules) > 0 {
		ms, err := Catalogue()
		if err != nil {
			return nil, err
		}
		def, err := ms.DefaultSet(mo.Mode)
		if err != nil {
			return nil, err
		}
		names, err := ms.Closure(append(append([]string{}, def...), m.addModules...))
		if err != nil {
			return nil, err
		}
		if m.st, err = LoadStackSet(mo.Mode, names); err != nil {
			return nil, err
		}
	}
	m.readVolumes(ctx, h)
	m.readSecrets()
	m.readState()
	m.readUnits(ctx, h)
	m.readPorts()
	m.checkKeycloakAdmin(ctx)
	if mo.WithHost {
		m.planHost()
	}
	return m, nil
}

// readCluster carries the checkout's cluster overlay (compose.cluster.yml) as
// the `cluster` module (#561): its network is the one the overlay's containers
// joined that also names a running container (minikube's docker driver: the
// node container and its network share the profile's name, as
// scripts/minikube-node-ip.sh reads them), and the address is that node's on
// it. A flag wins over what is read.
func (m *migration) readCluster(ctx context.Context, h Host) {
	if m.mo.Inputs == nil {
		m.mo.Inputs = map[string]string{}
	}
	m.addModules = append(m.addModules, "cluster")
	m.readClusterNode(ctx, h)
	cat := readCheckoutCatalog(m.mo.From)
	m.readNamespaces(ctx, h, cat)
	// The editable ConfigMap (#582), from the checkout's kube catalog: exactly
	// one valid name, else unset (no ConfigMap editable, nothing else lost).
	if m.mo.Inputs["KUBE_CONFIGMAP"] == "" {
		if cm := cat.configmap(); cm != "" {
			m.mo.Inputs["KUBE_CONFIGMAP"] = cm
			m.inputs["KUBE_CONFIGMAP"] = "the checkout's kube catalog (" + kubeCatalogFile + ")"
		}
	}
}

func (m *migration) readClusterNode(ctx context.Context, h Host) {
	if m.mo.Inputs["KUBE_NETWORK"] != "" && m.mo.Inputs["KUBE_NODE"] != "" {
		m.clusterFrom = "flags"
		return
	}
	seen := map[string]bool{}
	for _, c := range m.running {
		if !c.cluster() {
			continue
		}
		b, err := h.Run(ctx, "docker", "container", "inspect", "--format", "{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}", c.Name)
		if err != nil {
			continue
		}
		for _, n := range strings.Fields(string(b)) {
			if seen[n] {
				continue
			}
			seen[n] = true
			ip, err := h.Run(ctx, "docker", "container", "inspect", "--format", "{{(index .NetworkSettings.Networks \""+n+"\").IPAddress}}", n)
			addr := strings.TrimSpace(string(ip))
			if err != nil || CheckInput("address", addr) != nil {
				continue
			}
			if m.mo.Inputs["KUBE_NETWORK"] == "" {
				m.mo.Inputs["KUBE_NETWORK"] = n
			}
			if m.mo.Inputs["KUBE_NODE"] == "" {
				m.mo.Inputs["KUBE_NODE"] = addr
			}
			m.clusterFrom = "the node container " + n
			m.inputs["KUBE_NETWORK"], m.inputs["KUBE_NODE"] = m.clusterFrom, m.clusterFrom
			return
		}
	}
	m.refuse("the checkout runs its cluster overlay, but no cluster node was found on the networks its containers joined: pass --cluster-network and --cluster-address, or --without-cluster to migrate without it")
}

// clusterContext is the kube context the checkout's own scripts use
// (gen-kube-token.sh: KUBE_CONTEXT, default its minikube profile), which is
// also the profile the host layer's cluster group starts.
func (m *migration) clusterContext() string {
	if p := m.mo.ClusterProfile; p != "" {
		return p
	}
	return m.checkoutVar("KUBE_CONTEXT", m.mo.Inputs["KUBE_NETWORK"])
}

// readNamespaces is bothy-ops' scope (#576), carried as --cluster-namespaces:
// the namespaces of the checkout's kube catalog that the LIVE cluster has
// (#542 decision 1). The catalog may name a namespace the cluster lacks (the
// live box's thales-dev); carried, it made cluster-auth skip bothy-ops'
// account. So the cluster is asked, read only, and a catalog namespace it
// lacks is a warning, not carried. A flag wins (and is checked the same way).
// When the cluster cannot be asked, the catalog is carried as it is, with a
// warning that it was not checked.
func (m *migration) readNamespaces(ctx context.Context, h Host, cat checkoutCatalog) {
	flag := m.mo.Inputs["KUBE_NAMESPACES"]
	want := cat.Namespaces
	if flag != "" {
		want = strings.Split(flag, ",")
	}
	if len(want) == 0 {
		return
	}
	kctx := m.clusterContext()
	var live map[string]bool
	if profileRe.MatchString(kctx) {
		if b, err := h.Run(ctx, "kubectl", "--context", kctx, "get", "namespaces", "-o", "name"); err == nil {
			live = map[string]bool{}
			for _, l := range strings.Fields(string(b)) {
				live[strings.TrimPrefix(l, "namespace/")] = true
			}
		} else {
			m.warnings = append(m.warnings, fmt.Sprintf("the cluster (context %s) could not be asked for its namespaces (%s): %s carried unchecked", kctx, firstLine(string(b)), strings.Join(want, ",")))
		}
	}
	var keep, gone []string
	for _, ns := range want {
		if live == nil || live[ns] {
			keep = append(keep, ns)
		} else {
			gone = append(gone, ns)
		}
	}
	if len(gone) > 0 {
		if flag != "" {
			m.warnings = append(m.warnings, fmt.Sprintf("--cluster-namespaces names %s, which the cluster (context %s) does not have: cluster-auth will skip bothy-ops' account until it does (its kube verbs answer 503)", strings.Join(gone, ","), kctx))
		} else {
			m.warnings = append(m.warnings, fmt.Sprintf("the checkout's kube catalog (%s) names %s, which the cluster (context %s) does not have: not carried (bothy-ops acts in %s)", kubeCatalogFile, strings.Join(gone, ","), kctx, dashIfEmpty(strings.Join(keep, ","))))
		}
	}
	v := strings.Join(keep, ",")
	if v != "" && CheckInput("namespaces", v) != nil {
		v = ""
	}
	if flag != "" {
		return // a flag is the person's choice: warned about, carried as given
	}
	if v == "" {
		return
	}
	m.mo.Inputs["KUBE_NAMESPACES"] = v
	if live != nil {
		m.inputs["KUBE_NAMESPACES"] = "the checkout's kube catalog, as the cluster (context " + kctx + ") has them"
	} else {
		m.inputs["KUBE_NAMESPACES"] = "the checkout's kube catalog (" + kubeCatalogFile + "), unchecked"
	}
}

// kubeCatalogFile is the checkout's kube catalog as GET /kube/catalog serves it:
// scripts/gen-ops-wiring.py renders it from apps/bothy-ops/guard.py's scope and
// catalog.toml, and CI's --check holds it to them.
const kubeCatalogFile = "apps/bothy-web/web/src/lib/kube-catalog.dev.json"

// checkoutCatalog is the part of the checkout's kube catalog migrate carries.
// A file that does not read or parse is the zero value: nothing carried.
type checkoutCatalog struct {
	Namespaces []string `json:"namespaces"`
	ConfigMaps []string `json:"configmaps"`
}

func readCheckoutCatalog(from string) checkoutCatalog {
	var doc checkoutCatalog
	b, err := os.ReadFile(filepath.Join(from, filepath.FromSlash(kubeCatalogFile)))
	if err != nil || json.Unmarshal(b, &doc) != nil {
		return checkoutCatalog{}
	}
	return doc
}

// namespaces is the checkout's kube scope as a --cluster-namespaces value, or
// "" when there is none or it is not a valid one.
func (c checkoutCatalog) namespaces() string {
	if len(c.Namespaces) == 0 {
		return ""
	}
	v := strings.Join(c.Namespaces, ",")
	if CheckInput("namespaces", v) != nil {
		return ""
	}
	return v
}

// configmap is the checkout's editable ConfigMap as a --cluster-configmap
// value: the catalog's one name, or "" when it lists none, several (the input
// is one name, and picking one would be a guess) or an invalid one.
func (c checkoutCatalog) configmap() string {
	if len(c.ConfigMaps) != 1 || CheckInput("k8s-name", c.ConfigMaps[0]) != nil {
		return ""
	}
	return c.ConfigMaps[0]
}

func (m *migration) checkoutVar(k, def string) string {
	if v := m.getenv(k); v != "" {
		return v
	}
	if v := m.env[k]; v != "" {
		return v
	}
	return def
}

func (m *migration) stateRoot() string {
	return m.checkoutVar("STATE_ROOT", filepath.Join(m.mo.Home, ".local", "state"))
}

func (m *migration) readUpdater() {
	upd := filepath.Join(m.stateRoot(), "bothy", "updates")
	if ents, err := os.ReadDir(filepath.Join(upd, "spool")); err == nil {
		for _, e := range ents {
			if !strings.HasPrefix(e.Name(), ".") {
				m.pending = "a request is waiting in " + filepath.Join(upd, "spool", e.Name())
				break
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(upd, "status.json")); err == nil {
		var s struct {
			Job struct {
				State string `json:"state"`
				ID    string `json:"id"`
			} `json:"job"`
		}
		if json.Unmarshal(b, &s) == nil && s.Job.State == "running" {
			m.pending = "updater job " + s.Job.ID + " is running"
		}
	}
	if m.pending != "" {
		m.refuse("the checkout's updater is busy (%s): wait for it to finish", m.pending)
	}
}

// readBackups: the newest file of each backup set the stack has.
func (m *migration) readBackups() {
	root := m.checkoutVar("BACKUP_ROOT", filepath.Join(m.mo.Home, "backups"))
	for _, kind := range []string{"state", "postgres"} {
		ents, err := os.ReadDir(filepath.Join(root, kind))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if i, err := e.Info(); err == nil && i.Mode().IsRegular() && i.ModTime().After(m.backup[kind]) {
				m.backup[kind] = i.ModTime()
			}
		}
	}
}

// migrateBackupAge: a backup at most this old counts as taken for this
// migration; an older one makes the real run take one first (`just backup`).
const migrateBackupAge = 2 * time.Hour

func (m *migration) backupFresh() bool {
	for _, k := range []string{"state", "postgres"} {
		if m.mo.now().Sub(m.backup[k]) > migrateBackupAge {
			return false
		}
	}
	return true
}

const psFormat = "{{.ID}}\t{{.Names}}\t{{.State}}\t{{.Image}}\t{{.Label \"com.docker.compose.project\"}}\t{{.Label \"com.docker.compose.service\"}}\t{{.Label \"com.docker.compose.project.working_dir\"}}\t{{.Label \"com.docker.compose.project.config_files\"}}\t{{.Ports}}"

func (m *migration) readContainers(ctx context.Context, h Host) error {
	o, err := h.Run(ctx, "docker", "ps", "-a", "--filter", "label=com.docker.compose.project", "--format", psFormat)
	if err != nil {
		return fmt.Errorf("docker ps: %v: %s", err, firstLine(string(o)))
	}
	for _, l := range strings.Split(string(o), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 8 {
			continue
		}
		c := CheckoutContainer{ID: f[0], Name: f[1], State: f[2], Image: f[3], Project: f[4], Service: f[5], WorkDir: f[6], ConfigFiles: f[7]}
		if len(f) > 8 {
			c.Ports = f[8]
		}
		if rel, err := filepath.Rel(m.mo.From, c.WorkDir); err != nil || strings.HasPrefix(rel, "..") {
			continue // not the checkout's (the installed stack's, a project's)
		}
		m.containers = append(m.containers, c)
		if c.State == "running" {
			m.running = append(m.running, c)
			if c.cluster() {
				m.cluster = true
			}
			if _, rc := c.rank(m.mo.From); rc == "up-apps" {
				if _, tag, ok := strings.Cut(c.Image, ":"); ok && strings.HasPrefix(c.Image, "bothy-") {
					m.imageTag = tag
				}
			}
		}
	}
	from := m.mo.From
	sort.SliceStable(m.running, func(i, j int) bool {
		a, _ := m.running[i].rank(from)
		b, _ := m.running[j].rank(from)
		return a < b
	})
	if len(m.running) == 0 && (m.rec == nil || m.rec.Status != "migrated") {
		m.refuse("no container of the checkout is running: start it (`just up`) first, so there is something to migrate and a way back to verify")
	}
	return nil
}

func (m *migration) readVolumes(ctx context.Context, h Host) {
	o, err := h.Run(ctx, "docker", "volume", "ls", "--format", "{{.Name}}\t{{.Label \"com.docker.compose.project\"}}")
	if err != nil {
		m.refuse("docker volume ls: %s", firstLine(string(o)))
		return
	}
	for _, l := range strings.Split(string(o), "\n") {
		n, p, _ := strings.Cut(strings.TrimSpace(l), "\t")
		if n != "" {
			m.volumes[n] = p
		}
	}
}

func (m *migration) readSecrets() {
	if m.env == nil {
		return
	}
	declared := map[string]bool{}
	for _, s := range m.st.Meta.Secrets {
		declared[s.Name] = true
		if m.env[s.Name] != "" {
			m.imported = append(m.imported, s.Name)
		} else {
			m.generated = append(m.generated, s.Name)
		}
	}
	// a held secret that differs is refused before anything stops (install would refuse after)
	o := m.mo.Options
	o.ImportEnv = filepath.Join(m.mo.From, ".env")
	o.importExtra = m.importExtra()
	if _, _, err := loadImport(o, m.st); err != nil {
		m.refuse("%v", err)
	}
	for _, in := range m.st.Meta.Inputs {
		declared[in.Name] = true
		switch {
		case m.inputs[in.Name] != "":
		case m.mo.Inputs[in.Name] != "":
			m.inputs[in.Name] = "--" + in.Flag
		case m.env[in.Name] != "":
			if err := CheckInput(in.Kind, m.env[in.Name]); err != nil {
				m.refuse("%s in the checkout's .env %v: pass --%s", in.Name, err, in.Flag)
			}
			m.inputs[in.Name] = ".env"
		case in.Required:
			m.refuse("%s is not in the checkout's .env: pass --%s (%s)", in.Name, in.Flag, in.Description)
		}
	}
	for k := range m.env {
		if !declared[k] {
			m.otherKeys = append(m.otherKeys, k)
		}
	}
	sort.Strings(m.otherKeys)
}

func (m *migration) readState() {
	o := m.mo.Options
	stack := o.stackDir()
	// paths.tsv: the live-state paths the checkout writes (#531)
	tsv, err := os.ReadFile(filepath.Join(m.mo.From, "scripts", "lib", "paths.tsv"))
	if err != nil {
		m.notes = append(m.notes, "the checkout has no scripts/lib/paths.tsv: its live-state paths are not known to this binary")
	}
	for _, l := range strings.Split(string(tsv), "\n") {
		if strings.HasPrefix(l, "#") || strings.TrimSpace(l) == "" {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) < 3 {
			continue
		}
		src := m.checkoutVar(f[0], "")
		if src == "" || !filepath.IsAbs(src) {
			src = filepath.Join(m.mo.From, filepath.FromSlash(f[1]))
		}
		d, known := liveStateDest[f[0]]
		if c, ok := clusterStateDest[f[0]]; ok && m.st.hasModule("cluster") {
			d = c
			src = filepath.Join(src, filepath.FromSlash(c.sub))
		}
		row := stateRow{Name: f[0], Src: src, Why: f[2], Skip: d.skip}
		switch {
		case !known:
			m.unknown = append(m.unknown, f[0])
			row.Why = "not known to this binary: not migrated"
		case d.stackRel != "":
			row.Dst, row.Mode = filepath.Join(stack, filepath.FromSlash(d.stackRel)), 0o755
		case d.secretsRel != "":
			row.Dst, row.Mode = filepath.Join(o.secretsDir(), d.secretsRel), 0o700
		default:
			row.Why = d.why
		}
		m.state = append(m.state, row)
	}
	// the stores that are not paths.tsv rows (already variables in env.sh)
	sr := m.stateRoot()
	cfg := m.checkoutVar("XDG_CONFIG_HOME", filepath.Join(m.mo.Home, ".config"))
	m.state = append(m.state,
		stateRow{Name: "settings store", Src: filepath.Join(sr, "bothy", "settings"), Dst: filepath.Join(stack, "bothy-settings", "state"), Mode: 0o700, Skip: map[string]bool{"run": true}, Why: "Settings' database (its socket dir run/ is not copied)"},
		stateRow{Name: "master key", Src: filepath.Join(cfg, "bothy", "key", "master.key"), Dst: filepath.Join(o.secretsDir(), "master.key"), File: true, Mode: 0o700, Why: "what the settings database is encrypted with"},
		stateRow{Name: "bearer tokens", Src: filepath.Join(sr, "bothy", "tokens"), Dst: filepath.Join(stack, "bothy-ops", "state", "tokens"), Mode: 0o700, Why: "`bothy token` records (hashes)"},
	)
	// The notes are NOT copied: the installed reader binds the checkout's own
	// folder (the files module's NOTES_DIR input, read-only until #580), so
	// there is one source of truth and --back has nothing to undo there.
	if m.st.hasModule("files") {
		src := filepath.Clean(m.checkoutVar("NOTES_ROOT", filepath.Join(m.mo.Home, "claude-notes")))
		if v := m.mo.Inputs["NOTES_DIR"]; v != "" {
			src = v // --notes-dir wins
		}
		row := stateRow{Name: "notes", Src: src, Bind: true,
			Why: "bound in place into the installed notes reader (--notes-dir; read-only, or writable by editors where the set has files-write, as full does), not copied: the one folder you edit stays the only copy, and --back leaves it as it is"}
		if fi, err := os.Stat(src); err == nil && fi.IsDir() {
			if err := CheckInput("directory", src); err != nil {
				m.refuse("the notes folder %s %v: pass --notes-dir", src, err)
			} else {
				if m.mo.Inputs == nil {
					m.mo.Inputs = map[string]string{}
				}
				m.mo.Inputs["NOTES_DIR"] = src
				if m.inputs["NOTES_DIR"] == "" {
					m.inputs["NOTES_DIR"] = "the checkout's NOTES_ROOT"
				}
				m.notesBind = src
			}
		}
		m.state = append(m.state, row)
	}
	for i := range m.state {
		r := &m.state[i]
		if st, err := os.Stat(r.Src); err == nil {
			r.exists = true
			if r.File {
				r.files, r.bytes = 1, st.Size()
			} else if st.IsDir() {
				r.files, r.bytes = treeSize(r.Src, r.Skip)
			}
			// A file the copy cannot read fails it AFTER the checkout has
			// stopped (#541: the checkout's kubelet token is 600 and owned by
			// uid 65534, written so by gen-kube-prom-token.sh). Refuse now,
			// while nothing has changed.
			if !r.Bind && r.Dst != "" {
				if p, err := firstUnreadable(r.Src, r.Skip); p != "" {
					m.refuse("cannot read %s (%v): the copy of %s would fail after the checkout has stopped. Make it yours first, for example `sudo chown \"$USER\" %s` (bothy does not run sudo)", p, err, r.Name, p)
				}
			}
		}
	}
	// the master key: a different one already held would make the copied database unreadable
	for _, r := range m.state {
		if r.File && r.exists {
			if src, err := os.ReadFile(r.Src); err == nil {
				if _, perr := parseMasterKey(src); perr != nil {
					if _, legacy := legacyHexKey(src); !legacy {
						m.refuse("the checkout's %s is not a valid master key (%v): the settings database could not be read with it", r.Src, perr)
					}
				}
			}
			if held, err := os.ReadFile(r.Dst); err == nil {
				if src, _ := os.ReadFile(r.Src); string(src) != string(held) {
					m.refuse("%s already holds a different master key than the checkout's %s: the copied settings would not decrypt. Move it aside first", r.Dst, r.Src)
				}
			}
		}
	}
}

func (st *Stack) hasModule(name string) bool {
	for _, mm := range st.Meta.Modules {
		if mm.Name == name {
			return true
		}
	}
	return false
}

func treeSize(root string, skip map[string]bool) (files int, bytes int64) {
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if skip[e.Name()] && p != root {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.Type().IsRegular() {
			if i, err := e.Info(); err == nil {
				files++
				bytes += i.Size()
			}
		}
		return nil
	})
	return
}

// firstUnreadable names the first file or directory under root (or root
// itself, a file) that this user cannot open, walking what the copy walks.
func firstUnreadable(root string, skip map[string]bool) (string, error) {
	var bad string
	var why error
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			bad, why = p, err
			return filepath.SkipAll
		}
		if skip[e.Name()] && p != root {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.Type().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				bad, why = p, err
				return filepath.SkipAll
			}
			f.Close()
		}
		return nil
	})
	var pe *fs.PathError
	if errors.As(why, &pe) {
		why = pe.Err // the path is already named
	}
	return bad, why
}

// readUnits finds the units that run from the checkout: a unit file (or the
// file a link points at) that names the checkout's path, and the timer or
// path unit beside each such service.
func (m *migration) readUnits(ctx context.Context, h Host) {
	for _, d := range []struct {
		dir    string
		system bool
	}{{m.mo.UserUnitDir, false}, {m.mo.SystemUnitDir, true}} {
		if d.dir == "" {
			continue
		}
		ents, err := os.ReadDir(d.dir)
		if err != nil {
			continue
		}
		hit := map[string]bool{}
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || !(strings.HasSuffix(n, ".service") || strings.HasSuffix(n, ".timer") || strings.HasSuffix(n, ".path")) {
				continue
			}
			p := filepath.Join(d.dir, n)
			ref := false
			if t, err := filepath.EvalSymlinks(p); err == nil && strings.HasPrefix(t, m.mo.From+string(filepath.Separator)) {
				ref = true
			}
			if b, err := os.ReadFile(p); err == nil && pathMentioned(string(b), m.mo.From) {
				ref = true
			}
			if ref {
				hit[strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(n, ".service"), ".timer"), ".path")] = true
			}
		}
		for _, e := range ents {
			n := e.Name()
			base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(n, ".service"), ".timer"), ".path")
			if e.IsDir() || base == n || !hit[base] {
				continue
			}
			u := unitRow{Name: n, Path: filepath.Join(d.dir, n), System: d.system, Replacement: hostReplacement(n)}
			args := []string{"is-enabled", n}
			if !d.system {
				args = []string{"--user", "is-enabled", n}
			}
			o, _ := h.Run(ctx, "systemctl", args...)
			u.State = firstWord(o)
			m.units = append(m.units, u)
		}
	}
	for _, u := range m.units {
		if u.System && strings.Contains(u.Name, "updater") && u.State == "enabled" {
			m.refuse("the checkout's system unit %s is enabled: it can rebuild the checkout's `bothy` project over the installed one. Run `sudo systemctl disable --now %s` first (bothy does not run sudo); --back prints the command that enables it again", u.Name, u.Name)
		}
	}
}

// pathMentioned: the checkout path appears as a whole path (not as the
// prefix of a longer directory name).
func pathMentioned(s, dir string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], dir)
		if j < 0 {
			return false
		}
		end := i + j + len(dir)
		if end == len(s) || strings.ContainsRune("/ \t\n\"'=;:", rune(s[end])) {
			return true
		}
		i = end
	}
}

// hostReplacementSpec is the host layer's unit that does a checkout unit's
// job (nil when there is none).
func hostReplacementSpec(name string) *hostUnitSpec {
	want := name
	switch {
	case strings.HasPrefix(name, "stacks-backup."):
		want = "bothy-backup." + strings.TrimPrefix(name, "stacks-backup.")
	case strings.HasPrefix(name, "minikube."), strings.HasPrefix(name, "wsl-fix-mtu."):
		want = "bothy-" + name
	}
	for i := range hostUnits {
		if hostUnits[i].Name == want {
			return &hostUnits[i]
		}
	}
	return nil
}

// hostReplacement names the host layer's unit that does a checkout unit's job.
func hostReplacement(name string) string {
	if u := hostReplacementSpec(name); u != nil {
		return u.Name + " (host layer, group " + u.Group + ")"
	}
	return ""
}

// planHost (--host) is #587: the host layer gets the groups whose units do the
// jobs of the checkout's own units, whatever their enabled state (the updater's
// system units must be DISABLED before the real run, so "enabled" cannot be the
// test). Without them the installed box had no pod logs (cluster: the token
// unit copies kubernetes.alloy) and Settings > Updates said `checkout`
// (updater: discovery). Groups an earlier `bothy host install` chose are kept,
// and its cluster profile; a flag wins. The cluster group needs the cluster
// module carried (its token unit reads KUBE_NODE) and a profile. And #588: the
// checkout's BOTHY_BACKUP_MIRROR becomes the host layer's mirror.
func (m *migration) planHost() {
	m.hostWhy = map[string]string{}
	groups := map[string]bool{}
	prev, _ := readHostState(m.mo.HostOptions)
	if prev != nil {
		for _, g := range optGroups(prev.Groups) {
			groups[g] = true
			m.hostWhy[g] = "chosen by an earlier `bothy host install`"
		}
	}
	m.hostProfile = m.mo.ClusterProfile
	if m.hostProfile == "" && prev != nil {
		m.hostProfile = prev.ClusterProfile
	}
	for _, u := range m.units {
		spec := hostReplacementSpec(u.Name)
		if spec == nil || spec.Group == HostCore {
			continue
		}
		if spec.Group == HostCluster && !m.st.hasModule("cluster") {
			m.notes = append(m.notes, "the cluster host group (for "+u.Name+"): not installed, the cluster module is not carried")
			continue
		}
		if !groups[spec.Group] {
			m.hostWhy[spec.Group] = ""
		}
		groups[spec.Group] = true
		if w := m.hostWhy[spec.Group]; !strings.Contains(w, u.Name) {
			m.hostWhy[spec.Group] = strings.TrimPrefix(w+", "+u.Name, ", ")
		}
	}
	if groups[HostCluster] && m.hostProfile == "" {
		m.hostProfile = m.clusterContext()
	}
	if groups[HostCluster] && !profileRe.MatchString(m.hostProfile) {
		m.refuse("the host layer's cluster group needs the minikube profile to start, and none was found: pass --cluster-profile NAME")
	}
	for _, g := range HostGroups() {
		if groups[g] {
			m.hostGroups = append(m.hostGroups, g)
		}
	}
	switch {
	case m.mo.BackupMirrorSet:
		m.mirror, m.mirrorFrom = m.mo.BackupMirror, "--backup-mirror"
	case prev != nil && prev.BackupMirror != "":
		m.mirror, m.mirrorFrom = prev.BackupMirror, "an earlier `bothy host install`"
	case m.env["BOTHY_BACKUP_MIRROR"] != "":
		m.mirror, m.mirrorFrom = filepath.Clean(m.env["BOTHY_BACKUP_MIRROR"]), "the checkout's .env"
	}
	if m.mirror != "" {
		ho := m.mo.HostOptions
		ho.BackupMirror = m.mirror
		if !filepath.IsAbs(m.mirror) {
			m.refuse("BOTHY_BACKUP_MIRROR %q (from %s) is not an absolute path: pass --backup-mirror DIR", m.mirror, m.mirrorFrom)
		} else if err := checkMirror(ho); err != nil {
			m.refuse("%v (from %s): pass --backup-mirror DIR", err, m.mirrorFrom)
		}
	}
}

var portRe = regexp.MustCompile(`(?:([0-9.]+|\[::\]|::):)?(\d+)->(\d+)/tcp`)

func (m *migration) readPorts() {
	seen := map[int]bool{}
	for _, c := range m.running {
		for _, g := range portRe.FindAllStringSubmatch(c.Ports, -1) {
			n, _ := strconv.Atoi(g[2])
			if seen[n] || g[1] == "::" || g[1] == "[::]" {
				continue
			}
			seen[n] = true
			m.ports = append(m.ports, portRow{HostIP: g[1], Port: n, Name: c.Name})
		}
	}
	sort.Slice(m.ports, func(i, j int) bool { return m.ports[i].Port < m.ports[j].Port })
}

// sameProject: every container of the checkout (running or not) whose
// compose project has the installed stack's name.
func (m *migration) sameProject() []string {
	var out []string
	for _, c := range m.containers {
		if c.Project == m.st.Meta.Project {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

// edge: the checkout's address and port for the portal (container port 80).
func (m *migration) edge() (bind string, port int) {
	for _, c := range m.running {
		for _, g := range portRe.FindAllStringSubmatch(c.Ports, -1) {
			if g[3] == "80" && g[1] != "::" && g[1] != "[::]" {
				n, _ := strconv.Atoi(g[2])
				return g[1], n
			}
		}
	}
	return "", 0
}

func (m *migration) installedPorts() map[int]string {
	out := map[int]string{}
	for i, r := range m.st.Meta.Publish {
		out[rowPort(m.mo.Port, i, r)] = r.Service
	}
	return out
}

// ---- the report --------------------------------------------------------------

func (m *migration) print(p func(string, ...any)) {
	mo := m.mo
	p("bothy migrate: the checkout at %s -> an installed %s box at %s (%s; sudo is never run, values are never printed)",
		mo.From, mo.Mode, mo.DataDir, map[bool]string{true: "dry run", false: "apply"}[mo.DryRun])
	p("\ncheckout:")
	if len(m.dirty) > 0 {
		p("  git        %d local change(s)%s", len(m.dirty), map[bool]string{true: " (--allow-dirty)", false: ""}[mo.AllowDirty])
	} else {
		p("  git        clean")
	}
	if m.pending == "" {
		p("  updater    no job pending")
	}
	for _, k := range []string{"state", "postgres"} {
		if t := m.backup[k]; t.IsZero() {
			p("  backup     %-8s none", k)
		} else {
			p("  backup     %-8s newest %s ago", k, mo.now().Sub(t).Round(time.Minute))
		}
	}
	if m.backupFresh() {
		p("             fresh (under %s): used as the snapshot", migrateBackupAge)
	} else {
		p("             not fresh: the real run takes one first (`just backup` in the checkout) and stops if it fails")
	}

	p("\nrunning compose projects of the checkout (stopped with `docker stop`, kept for the way back):")
	byProj := map[string][]string{}
	var projs []string
	for _, c := range m.running {
		if _, ok := byProj[c.Project]; !ok {
			projs = append(projs, c.Project)
		}
		byProj[c.Project] = append(byProj[c.Project], c.Name)
	}
	for _, pr := range projs {
		p("  %-12s %s", pr, strings.Join(byProj[pr], " "))
	}
	if re := m.sameProject(); len(re) > 0 {
		p("  note: project %q is also the installed stack's name, so after the stop %s are REMOVED (containers only: no volume, no file); the way back recreates them with `just up-apps` (no build: the images tagged %s)", m.st.Meta.Project, strings.Join(re, " "), dashIfEmpty(m.imageTag))
	}

	if m.st.hasModule("cluster") {
		p("\ncluster overlay: carried as the cluster module, network %s, node %s (from %s)", m.mo.Inputs["KUBE_NETWORK"], m.mo.Inputs["KUBE_NODE"], m.clusterFrom)
	}
	p("\nvolumes (adopted by name: no data is copied, nothing is removed):")
	used := map[string]bool{}
	for _, v := range m.st.Meta.Volumes {
		used[v.Name] = true
		switch _, ok := m.volumes[v.Name]; {
		case v.Adopted && ok:
			p("  adopt      %-34s module %s", v.Name, v.Module)
		case v.Adopted:
			p("  new        %-34s module %s (the checkout has no such volume: it starts empty)", v.Name, v.Module)
		default:
			p("  new        %-34s module %s", v.Name, v.Module)
		}
	}
	projects := map[string]bool{}
	for _, c := range m.containers {
		projects[c.Project] = true
	}
	var idle []string
	for _, n := range sortedKeys(m.volumes) {
		if !used[n] && projects[m.volumes[n]] {
			idle = append(idle, n)
		}
	}
	if len(idle) > 0 {
		p("  kept, unused by %s: %s", mo.Mode, strings.Join(idle, " "))
	}

	p("\nsecrets (from the checkout's .env, names only; compared by hash after the install):")
	if len(m.imported) > 0 {
		p("  import     %s", strings.Join(m.imported, " "))
	}
	if len(m.generated) > 0 {
		p("  generate   %s (not in .env)", strings.Join(m.generated, " "))
	}
	p("inputs:")
	for _, in := range m.st.Meta.Inputs {
		if src := m.inputs[in.Name]; src != "" {
			p("  %-14s from %s", in.Name, src)
		} else {
			p("  %-14s not set (--%s)%s", in.Name, in.Flag, map[bool]string{true: " REQUIRED", false: ""}[in.Required])
		}
	}
	if len(m.otherKeys) > 0 {
		var left []string
		for _, k := range m.otherKeys {
			if k == "BOTHY_BACKUP_MIRROR" && m.mirror != "" {
				continue // carried into the host layer (below)
			}
			left = append(left, k)
		}
		if len(left) > 0 {
			p("  .env keys %s does not use (left in the checkout): %s", mo.Mode, strings.Join(left, " "))
		}
	}

	p("\nlive state (copied after the checkout stops, verified by hash; the originals are never changed; the notes are bound, not copied):")
	for _, r := range m.state {
		switch {
		case r.Bind && r.exists:
			access := "read-only"
			if m.st.hasModule("files-write") {
				access = "writable by editors"
			}
			p("  bind       %-24s %s -> /repos/notes in bothy-files, %s (NOTES_DIR; %d file(s), %d bytes): %s", r.Name, r.Src, access, r.files, r.bytes, r.Why)
		case r.Bind:
			p("  nothing    %-24s %s does not exist: the installed reader serves its own empty folder", r.Name, r.Src)
		case r.Dst == "":
			p("  not moved  %-24s %s: %s", r.Name, r.Src, r.Why)
		case !r.exists:
			p("  nothing    %-24s %s does not exist", r.Name, r.Src)
		default:
			p("  copy       %-24s %s -> %s (%d file(s), %d bytes): %s", r.Name, r.Src, r.Dst, r.files, r.bytes, r.Why)
		}
	}

	p("\nhost units that run from the checkout:")
	if len(m.units) == 0 {
		p("  none")
	}
	for _, u := range m.units {
		kind := "user"
		act := "disabled by migrate (`systemctl --user disable --now`), enabled again by --back"
		if u.System {
			kind = "system"
			act = "needs root: `sudo systemctl disable --now " + u.Name + "` (printed, never run)"
			if !strings.HasSuffix(u.Name, ".timer") && !strings.HasSuffix(u.Name, ".path") && u.State != "enabled" {
				act = "started by its timer or path unit"
			}
		}
		rep := ""
		if u.Replacement != "" {
			rep = "; replaced by " + u.Replacement
			if !u.System && !mo.WithHost {
				rep += " with --host"
			}
		}
		p("  %-6s %-32s %-9s %s%s", kind, u.Name, u.State, act, rep)
	}

	if mo.WithHost {
		p("\nthe host layer (--host): core (the backup, the collector)")
		for _, g := range m.hostGroups {
			extra := ""
			if g == HostCluster {
				extra = ", profile " + m.hostProfile
			}
			p("  group %-8s for %s%s", g, dashIfEmpty(m.hostWhy[g]), extra)
		}
		if m.mirror != "" {
			p("  backup mirror %s (from %s): BOTHY_BACKUP_MIRROR in host.env, the second copy of the small sets", m.mirror, m.mirrorFrom)
		} else {
			p("  backup mirror: none (the checkout sets no BOTHY_BACKUP_MIRROR): the backups share a device with the data; --backup-mirror DIR sets one")
		}
	} else if m.env["BOTHY_BACKUP_MIRROR"] != "" {
		p("\nbackup mirror: the checkout's BOTHY_BACKUP_MIRROR goes with the host layer (--host); without it the installed box has no backup units, so no second copy")
	}

	p("\nKeycloak: realm devbox, its users and sessions live in Postgres (%s, adopted); the issuer stays http://%s:8090/realms/devbox (BOX_IP from %s)",
		adoptedName(m.st, "postgres"), dashIfEmpty(m.inputValue("BOX_IP")), dashIfEmpty(m.inputs["BOX_IP"]))
	if m.kcAdminOK != "" {
		p("  %s: the installed keycloak-init signs in the same way", m.kcAdminOK)
	}
	p("  the adopted realm was imported from the checkout's file: after the install the oauth2-proxy client also accepts the installed edge's redirect URI (the old one stays) and the headlamp client is enabled with the installed secret, over Keycloak's admin API as KEYCLOAK_ADMIN_USER with DEV_LOGIN_PASSWORD; the way back undoes both")

	p("\nports:")
	inst := m.installedPorts()
	held := map[int]bool{}
	for _, r := range m.ports {
		held[r.Port] = true
		if svc, ok := inst[r.Port]; ok {
			p("  %-5d %-22s -> %s (installed)", r.Port, r.Name, svc)
		} else {
			p("  %-5d %-22s -> closed: nothing in %s publishes it", r.Port, r.Name, mo.Mode)
			if u := closedPortUsers[r.Port]; u != "" {
				p("        used by: %s", u)
			}
		}
	}
	for _, port := range sortedInts(inst) {
		if !held[port] {
			p("  %-5d %-22s -> %s (installed, new)", port, "-", inst[port])
		}
	}

	if len(m.warnings) > 0 {
		p("\nwarnings (not refusals):")
		for _, w := range m.warnings {
			p("  - %s", w)
		}
	}

	p("\nnot migrated / unsupported:")
	if m.cluster && mo.WithoutCluster {
		p("  - the cluster overlay (compose.cluster.yml): dropped with --without-cluster")
	}
	if m.st.hasModule("cluster") && !contains(m.hostGroups, HostCluster) {
		p("  - the cluster's token unit (pod logs, fresh tokens): `bothy migrate --host` installs it where the checkout has minikube.service; otherwise `bothy host install --with cluster --cluster-profile %s` (until then the copied tokens are used and Alloy ships no pod logs)", dashIfEmpty(m.clusterContext()))
	}
	if contains(m.hostGroups, HostCluster) {
		p("  - bothy-minikube.service, the host layer's replacement of minikube.service, is a system unit: its sudo commands are printed after the install, never run")
	}
	for _, u := range m.unknown {
		p("  - paths.tsv row %s: this binary does not know where it belongs", u)
	}
	p("  - containers and images are not moved: the installed stack runs the release's images by digest")
	if m.st.hasModule("files-write") {
		p("  - Files on the installed box serves the notes folder only (no home, projects or stacks roots, no config forms, no sandbox origin); editors save into the folder itself, with snapshots in <root>/stack/bothy-files/trash")
	} else {
		p("  - Files on the installed box is a read-only notes reader (no write routes, no sandbox origin)")
	}
	for _, l := range m.losses() {
		p("  - %s", l)
	}
	for _, n := range m.notes {
		p("  - %s", n)
	}
	sudo := m.stackSystemUnits()
	if len(sudo) > 0 {
		p("\nbefore the real run (bothy does not run sudo): sudo systemctl disable --now %s", strings.Join(sudo, " "))
	}
	extra := ""
	if len(m.addModules) > 0 {
		extra = " plus " + strings.Join(m.addModules, ",")
	}
	p("\nthen: bothy install --mode %s%s --import-env %s (bind %s), %s",
		mo.Mode, extra, filepath.Join(mo.From, ".env"), dashIfEmpty(m.bind()), map[bool]string{true: "and the host layer (--host)", false: "without the host layer (add --host)"}[mo.WithHost])
}

func (m *migration) bind() string {
	if m.mo.Bind != "" {
		return m.mo.Bind
	}
	if b, _ := m.edge(); b != "" {
		return b
	}
	return "127.0.0.1"
}

func (m *migration) inputValue(name string) string {
	if v := m.mo.Inputs[name]; v != "" {
		return v
	}
	return m.env[name]
}

func adoptedName(st *Stack, module string) string {
	for _, v := range st.Meta.Volumes {
		if v.Module == module {
			return v.Name
		}
	}
	return "not in this set"
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func sortedInts[V any](m map[int]V) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// stackSystemUnits: the checkout's system timers and path units (the ones that
// act on the stack; minikube and the MTU fix are the machine's, and stay).
func (m *migration) stackSystemUnits() []string {
	var out []string
	for _, u := range m.units {
		if !u.System || u.State != "enabled" || strings.HasPrefix(u.Name, "minikube.") || strings.HasPrefix(u.Name, "wsl-fix-mtu.") {
			continue
		}
		out = append(out, u.Name)
	}
	return out
}

// ---- apply -------------------------------------------------------------------

func (m *migration) apply(ctx context.Context, h Host, out io.Writer) error {
	mo := m.mo
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	o := mo.Options
	o.ImportEnv = filepath.Join(mo.From, ".env")
	o.importExtra = m.importExtra()
	o.Bind = m.bind()
	if o.Port == 0 {
		if _, port := m.edge(); port != 0 && port != 80 {
			o.Port = port
		}
	}
	o.Yes = true
	o.addModules = m.addModules

	// 1. the release, before anything stops: a bad manifest costs no downtime
	p("\n-> the release")
	mb, err := Fetch(o.ManifestSrc)
	if err != nil {
		return fmt.Errorf("fetch release manifest: %w (nothing was changed)", err)
	}
	cb, err := Fetch(o.ChecksumsSrc)
	if err != nil {
		return fmt.Errorf("fetch checksums.txt: %w (nothing was changed)", err)
	}
	man, _, err := VerifyManifest(mb, cb, o.BinaryVersion, PinnedManifestSHA)
	if err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	// the attestation too, before anything stops (install checks it again):
	// fail closed (#542 decision 5) unless --skip-attestation
	if err := checkAttestation(ctx, h, o.ChecksumsSrc, cb, out, o.attestPolicy()); err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	// pull every image while the checkout still serves: the downtime is the switch, not the download
	for _, s := range m.st.Meta.Services {
		ref, err := man.Lookup(s.ImageKey, s.Own)
		if err != nil {
			return fmt.Errorf("%w (nothing was changed)", err)
		}
		if b, err := h.Run(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", ref); err == nil && strings.TrimSpace(string(b)) != "" {
			continue
		}
		p("   docker pull %s", ref)
		if b, err := h.Run(ctx, "docker", "pull", "--quiet", ref); err != nil {
			return fmt.Errorf("docker pull %s: %v: %s (nothing was changed)", ref, err, firstLine(string(b)))
		}
	}

	// 2. the snapshot
	if !m.backupFresh() {
		p("\n-> backup: `just backup` in the checkout (no fresh one)")
		if b, err := h.Run(ctx, "just", justArgs(mo.From, "backup")...); err != nil {
			p("%s", tail(string(b), 15))
			return fmt.Errorf("the checkout's backup failed: %v (nothing was changed; fix it or take one by hand, then run migrate again)", err)
		}
		m.readBackups()
		if !m.backupFresh() {
			return fmt.Errorf("`just backup` ran but %s has no fresh state archive and Postgres dump (nothing was changed)", m.checkoutVar("BACKUP_ROOT", filepath.Join(mo.Home, "backups")))
		}
	} else {
		p("\n-> backup: a fresh one exists (state %s, postgres %s)", m.backup["state"].Format(time.RFC3339), m.backup["postgres"].Format(time.RFC3339))
	}

	// 3. the record, before the first change
	rec := &MigrationRecord{Schema: migrationSchema, From: mo.From, Mode: mo.Mode, Status: "stopping", StartedAt: mo.now().UTC().Format(time.RFC3339),
		Containers: m.running, ImageTag: m.imageTag, Host: mo.WithHost, NotesBound: m.notesBind}
	for _, u := range m.units {
		if u.System {
			rec.SystemUnits = append(rec.SystemUnits, u.Name)
		}
	}
	if bind, port := m.edge(); port != 0 {
		if bind == "" || bind == "0.0.0.0" {
			bind = "127.0.0.1"
		}
		u := fmt.Sprintf("http://%s:%d/", bind, port)
		if code, body, err := httpGet(o, u); err == nil && code == 200 {
			s := sha256.Sum256(body)
			rec.Portal = &PortalProof{URL: u, SHA256: hex.EncodeToString(s[:]), Bytes: len(body)}
		}
	}
	if err := writeMigration(mo, rec); err != nil {
		return err
	}

	fail := func(step string, err error) error {
		p("\n   FAILED at %s: %v", step, err)
		rec.LastError = step + ": " + err.Error()
		_ = writeMigration(mo, rec)
		p("\n-> restoring the checkout-run box")
		if rerr := restoreCheckout(ctx, h, mo, rec, out); rerr != nil {
			return fmt.Errorf("migrate failed at %s (%v) AND the way back did not finish: %w; the record is %s", step, err, rerr, mo.recordPath())
		}
		if m.asideBefore != nil {
			_ = atomicWrite(mo.asideReceipt(), m.asideBefore, 0o644)
		}
		rec.Status = "restored"
		_ = writeMigration(mo, rec)
		return fmt.Errorf("migrate failed at %s: %w; the checkout-run box was restored and verified (nothing was deleted)", step, err)
	}

	// 4. stop the checkout: its units first (a timer must not start what we stop), then its containers
	p("\n-> stopping the checkout")
	var userUnits []string
	for _, u := range m.units {
		if !u.System && u.State == "enabled" {
			userUnits = append(userUnits, u.Name)
		}
	}
	if len(userUnits) > 0 {
		rec.UserUnits = userUnits
		_ = writeMigration(mo, rec)
		if b, err := h.Run(ctx, "systemctl", append([]string{"--user", "disable", "--now"}, userUnits...)...); err != nil {
			return fail("disable the checkout's user units", fmt.Errorf("%v: %s", err, firstLine(string(b))))
		}
		p("   disabled %s", strings.Join(userUnits, " "))
	}
	names := make([]string, 0, len(m.running))
	for i := len(m.running) - 1; i >= 0; i-- { // apps first, data last
		names = append(names, m.running[i].Name)
	}
	if b, err := h.Run(ctx, "docker", append([]string{"stop"}, names...)...); err != nil {
		return fail("docker stop", fmt.Errorf("%v: %s", err, firstLine(string(b))))
	}
	p("   stopped %d container(s): %s", len(names), strings.Join(names, " "))
	// The checkout's project with the installed stack's name: install's
	// preflight (rightly) refuses to adopt a foreign project of that name, so
	// those containers are removed - containers only, no volume, no file. The
	// way back recreates them with the checkout's own recipe.
	if same := m.sameProject(); len(same) > 0 {
		if b, err := h.Run(ctx, "docker", append([]string{"rm"}, same...)...); err != nil {
			return fail("docker rm", fmt.Errorf("%v: %s", err, firstLine(string(b))))
		}
		p("   removed %s (project %q, the installed stack's name; recreated by `just up-apps` on the way back)", strings.Join(same, " "), m.st.Meta.Project)
	}

	// 5. live state: copies, verified by hash; a different earlier copy is moved aside, never deleted
	p("\n-> copying live state")
	for _, r := range m.state {
		if r.Dst == "" || !r.exists || r.Bind {
			continue
		}
		cr, err := copyState(r, mo.now())
		if err != nil {
			return fail("copy "+r.Name, err)
		}
		rec.Copies = append(rec.Copies, cr)
		_ = writeMigration(mo, rec)
		aside := ""
		if cr.Aside != "" {
			aside = " (an earlier copy was moved to " + cr.Aside + ")"
		}
		p("   %-16s %d file(s), sha256 %s ok%s", r.Name, cr.Files, cr.SHA256[:12], aside)
	}

	// 6. the receipt a --back put aside comes back, so the install resumes
	if b, err := os.ReadFile(mo.asideReceipt()); err == nil {
		m.asideBefore = b // a failure puts THIS one back, not the half-done one
		if err := os.Rename(mo.asideReceipt(), mo.receiptPath()); err != nil {
			return fail("restore the receipt", err)
		}
	}

	// 7. the install (it rolls its own stack back on a failure)
	rec.Status = "installing"
	_ = writeMigration(mo, rec)
	p("\n-> bothy install --mode %s --import-env %s --bind %s", mo.Mode, o.ImportEnv, o.Bind)
	if mo.WithHost {
		if err := moveCollidingUnits(mo, rec); err != nil {
			return fail("move the checkout's same-named units aside", err)
		}
		_ = writeMigration(mo, rec)
		ho := mo.HostOptions
		ho.Options = o
		// #587/#588: the groups that replace the checkout's units, and its mirror
		ho.Groups, ho.ClusterProfile = m.hostGroups, m.hostProfile
		ho.BackupMirror, ho.BackupMirrorSet = m.mirror, true
		if err := InstallWithHost(ctx, h, ho, out); err != nil {
			return fail("install", err)
		}
	} else if err := Install(ctx, h, o, out); err != nil {
		return fail("install", err)
	}

	// 8. the adopted realm accepts the installed clients; then verify what
	// install does not: adopted volumes, secrets by hash, the realm
	p("\n-> verifying the migration")
	if err := m.reconcileRealm(ctx, o, rec, p); err != nil {
		return fail("realm", err)
	}
	if err := m.verify(ctx, h, o, out); err != nil {
		return fail("verify", err)
	}
	r, err := readReceipt(mo.receiptPath())
	if err != nil || r == nil {
		return fail("receipt", fmt.Errorf("no receipt after the install (%v)", err))
	}
	r.MigratedFrom = mo.From
	if err := writeReceipt(mo.receiptPath(), r); err != nil {
		return fail("receipt", err)
	}
	rec.Status, rec.LastError = "migrated", ""
	if err := writeMigration(mo, rec); err != nil {
		return err
	}
	p("\nmigrated: this box now runs the installed %s release %s from %s.", mo.Mode, r.Version, mo.DataDir)
	p("The checkout at %s is untouched; its containers are stopped (those of its project named like the installed stack removed: containers only, recreated by --back).", mo.From)
	if len(rec.SystemUnits) > 0 {
		if s := m.stackSystemUnits(); len(s) > 0 {
			p("Its system units still point at the checkout (bothy does not run sudo):\n  sudo systemctl disable --now %s", strings.Join(s, " "))
		}
	}
	p("Way back: bothy migrate --back --from %s", mo.From)
	return nil
}

func httpGet(o Options, u string) (int, []byte, error) {
	if o.HTTPGet != nil {
		return o.HTTPGet(u)
	}
	return defaultGet(u)
}

func (m *migration) verify(ctx context.Context, h Host, o Options, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	// every adopted volume is mounted by a running container of the installed project
	for _, v := range m.st.Meta.Volumes {
		if !v.Adopted {
			continue
		}
		b, err := h.Run(ctx, "docker", "ps", "--filter", "volume="+v.Name, "--filter", "label=com.docker.compose.project="+m.st.Meta.Project, "--format", "{{.Names}}")
		names := strings.Fields(string(b))
		if err != nil || len(names) == 0 {
			return fmt.Errorf("volume %s is not mounted by a running %s container", v.Name, m.st.Meta.Project)
		}
		for _, n := range names {
			for _, c := range m.running {
				if c.Name == n {
					return fmt.Errorf("volume %s is mounted by the checkout's %s", v.Name, n)
				}
			}
		}
		p("   volume  %-34s mounted by %s", v.Name, strings.Join(names, " "))
	}
	// each imported secret equals its .env value (by hash)
	for _, n := range m.imported {
		held, err := readSecret(o.secretPath(n))
		if err != nil {
			return fmt.Errorf("secret %s: %v", n, err)
		}
		if sha256.Sum256([]byte(held)) != sha256.Sum256([]byte(m.env[n])) {
			return fmt.Errorf("secret %s does not equal the checkout's .env value (compared by hash)", n)
		}
	}
	if len(m.imported) > 0 {
		p("   secrets %d imported, each equal to its .env value by sha256", len(m.imported))
	}
	// the realm answers with the same issuer (the users came with the database)
	for i, r := range m.st.Meta.Publish {
		if r.Service != "keycloak" {
			continue
		}
		host := o.Bind
		if host == "0.0.0.0" {
			host = "127.0.0.1"
		}
		want := "http://" + m.inputValue("BOX_IP") + ":8090/realms/devbox"
		u := fmt.Sprintf("http://%s:%d/realms/devbox/.well-known/openid-configuration", host, rowPort(o.Port, i, r))
		var last string
		ok := false
		for try := 0; try < verifyRetries && !ok; try++ {
			code, body, err := httpGet(o, u)
			var doc struct {
				Issuer string `json:"issuer"`
			}
			if err == nil && code == 200 && json.Unmarshal(body, &doc) == nil && doc.Issuer == want {
				ok = true
				break
			}
			last = fmt.Sprintf("HTTP %d %v", code, err)
			m.mo.sleep(2 * time.Second)
		}
		if !ok {
			return fmt.Errorf("Keycloak's realm devbox does not answer with the issuer %s at %s (%s)", want, u, last)
		}
		p("   realm   devbox, issuer %s", want)
	}
	return nil
}

func tail(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return "   " + strings.Join(l, "\n   ")
}

// justArgs: the checkout's own justfile, run in the checkout (the allow-list
// in host.go accepts exactly this shape).
func justArgs(from, recipe string) []string {
	return []string{"--justfile", filepath.Join(from, "justfile"), "--working-directory", from, recipe}
}

// ---- copies ------------------------------------------------------------------

func copyState(r stateRow, now time.Time) (CopyRecord, error) {
	cr := CopyRecord{Name: r.Name, From: r.Src, To: r.Dst}
	want, files, err := treeDigest(r.Src, r.Skip)
	if err != nil {
		return cr, err
	}
	if _, err := os.Lstat(r.Dst); err == nil {
		have, _, err := treeDigest(r.Dst, r.Skip)
		if err == nil && have == want {
			cr.SHA256, cr.Files = want, files
			return cr, nil
		}
		cr.Aside = fmt.Sprintf("%s.pre-migrate-%s", r.Dst, now.UTC().Format("20060102T150405Z"))
		if err := os.Rename(r.Dst, cr.Aside); err != nil {
			return cr, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(r.Dst), r.Mode|0o700); err != nil {
		return cr, err
	}
	if r.File {
		if err := copyRegular(r.Src, r.Dst, 0o600); err != nil {
			return cr, err
		}
	} else if err := copyDir(r.Src, r.Dst, r.Skip); err != nil {
		return cr, err
	}
	have, _, err := treeDigest(r.Dst, r.Skip)
	if err != nil {
		return cr, err
	}
	if have != want {
		return cr, fmt.Errorf("the copy of %s does not match it (sha256 %s, want %s)", r.Src, have[:12], want[:12])
	}
	cr.SHA256, cr.Files = want, files
	return cr, nil
}

func copyRegular(src, dst string, perm os.FileMode) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return atomicWrite(dst, b, perm)
}

// copyDir copies directories and regular files (modes kept); links, sockets
// and devices are not copied (treeDigest does not count them either).
func copyDir(src, dst string, skip map[string]bool) error {
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel != "." && skip[e.Name()] {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		t := filepath.Join(dst, rel)
		switch {
		case e.IsDir():
			if err := os.MkdirAll(t, info.Mode().Perm()|0o700); err != nil {
				return err
			}
			return os.Chmod(t, info.Mode().Perm()|0o700)
		case info.Mode().IsRegular():
			return copyRegular(p, t, info.Mode().Perm())
		}
		return nil
	})
}

// treeDigest is one sha256 over every regular file's relative path, mode and
// content (a single file: its content), so a copy is verified by bytes.
func treeDigest(root string, skip map[string]bool) (string, int, error) {
	st, err := os.Stat(root)
	if err != nil {
		return "", 0, err
	}
	if st.Mode().IsRegular() {
		b, err := os.ReadFile(root)
		if err != nil {
			return "", 0, err
		}
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:]), 1, nil
	}
	hs := sha256.New()
	n := 0
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel != "." && skip[e.Name()] {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := sha256.Sum256(b)
		fmt.Fprintf(hs, "%s\x00%o\x00%x\n", filepath.ToSlash(rel), info.Mode().Perm(), s)
		n++
		return nil
	})
	return hex.EncodeToString(hs.Sum(nil)), n, err
}

// ---- units -------------------------------------------------------------------

// moveCollidingUnits: with --host, the checkout's user units that have the
// host layer's names (bothy-collector on a dev box) are moved into the
// migration dir, so the host layer can write its own; --back moves them back.
func moveCollidingUnits(mo MigrateOptions, rec *MigrationRecord) error {
	for _, u := range hostUnits {
		if u.Group != HostCore || u.System {
			continue
		}
		p := filepath.Join(mo.UserUnitDir, u.Name)
		if ex, mine := ours(p); !ex || mine {
			continue
		}
		if err := os.MkdirAll(filepath.Join(mo.dir(), "units"), 0o755); err != nil {
			return err
		}
		if err := os.Rename(p, filepath.Join(mo.dir(), "units", u.Name)); err != nil {
			return err
		}
		rec.MovedUnits = append(rec.MovedUnits, u.Name)
	}
	return nil
}

// ---- the way back ------------------------------------------------------------

func migrateBack(ctx context.Context, h Host, mo MigrateOptions, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	rec, err := readMigration(mo.recordPath())
	if err != nil {
		return err
	}
	if rec == nil {
		return &CodedError{ExitUsage, fmt.Sprintf("no migration is recorded at %s: nothing to go back from", mo.recordPath())}
	}
	if rec.From != mo.From {
		return &CodedError{ExitUsage, fmt.Sprintf("%s was migrated from %s, not %s", mo.DataDir, rec.From, mo.From)}
	}
	if rec.Status == "back" || rec.Status == "restored" {
		p("the checkout-run box is already back (%s says %q); checking it runs", mo.recordPath(), rec.Status)
	}
	p("bothy migrate --back: the installed %s box at %s -> the checkout at %s (%s)", rec.Mode, mo.DataDir, mo.From, map[bool]string{true: "dry run", false: "apply"}[mo.DryRun])
	p("  - stop the installed stack: docker compose down (no volume is removed; the install root, its copies and secrets are kept)")
	if rec.Host || len(rec.MovedUnits) > 0 {
		p("  - remove the host layer's user units this root wrote; put back %s", dashIfEmpty(strings.Join(rec.MovedUnits, " ")))
	}
	p("  - put the receipt aside in %s (the box is a checkout box again; a later migrate takes it back)", mo.asideReceipt())
	if len(rec.UserUnits) > 0 {
		p("  - enable the checkout's user units again: %s", strings.Join(rec.UserUnits, " "))
	}
	var names []string
	for _, c := range rec.Containers {
		names = append(names, c.Name)
	}
	p("  - start the checkout's containers (recreating any that are gone with their recipe): %s", strings.Join(names, " "))
	if rec.Portal != nil {
		p("  - verify: each is running (healthy where it has a check) and %s answers the same %d bytes (sha256 %s)", rec.Portal.URL, rec.Portal.Bytes, rec.Portal.SHA256[:12])
	}
	if rec.NotesBound != "" {
		p("  - the notes folder %s: nothing to do (it was bound in place, never copied or moved; edits made through the installed box are already in it)", rec.NotesBound)
	}
	p("  Changes made on the installed box to COPIED state (audit lines, Settings, tokens) stay in %s; data in the adopted volumes is shared and stays as it is.", mo.DataDir)
	if mo.DryRun {
		p("\ndry run: nothing was changed.")
		return nil
	}
	if err := restoreCheckout(ctx, h, mo, rec, out); err != nil {
		rec.LastError = "back: " + err.Error()
		_ = writeMigration(mo, rec)
		return err
	}
	rec.Status, rec.LastError = "back", ""
	if err := writeMigration(mo, rec); err != nil {
		return err
	}
	p("\nback: the checkout at %s runs this box again. `bothy migrate --from %s` migrates again.", mo.From, mo.From)
	if len(rec.SystemUnits) > 0 {
		var en []string
		for _, n := range rec.SystemUnits {
			if strings.HasSuffix(n, ".timer") || strings.HasSuffix(n, ".path") {
				en = append(en, n)
			}
		}
		if len(en) > 0 {
			p("The checkout's system units, if you disabled them for the migration (bothy does not run sudo):\n  sudo systemctl enable --now %s", strings.Join(en, " "))
		}
	}
	return nil
}

// restoreCheckout is the way back, for a failed migrate and for --back: the
// installed stack down (no volumes), the receipt aside, the checkout's units
// and containers back, verified.
func restoreCheckout(ctx context.Context, h Host, mo MigrateOptions, rec *MigrationRecord, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	o := mo.Options
	var errs []string
	// 1. the installed stack, if there is one: down, never -v
	if r, _ := readReceipt(o.receiptPath()); r != nil {
		if st, err := LoadStackSet(r.Mode, r.Modules); err == nil {
			if _, err := os.Stat(filepath.Join(o.stackDir(), "compose.yml")); err == nil {
				p("   docker compose down (project %s; volumes kept)", st.Meta.Project)
				if b, err := h.Run(ctx, "docker", o.composeArgs(st, "down")...); err != nil {
					errs = append(errs, fmt.Sprintf("compose down: %v: %s", err, firstLine(string(b))))
				}
			}
		}
		// 2. the host layer's user units for this root (when migrate installed them)
		if hs, _ := readHostState(HostOptions{Options: o}); hs != nil {
			ho := mo.HostOptions
			if ho.UserUnitDir == "" {
				ho.UserUnitDir = hs.UserUnitDir
			}
			if user, _, _, err := installedHostUnits(ctx, h, ho); err == nil && len(user) > 0 {
				p("   removing the host layer's user units: %d", len(user))
				if err := removeUserUnits(ctx, h, ho, user, p); err != nil {
					errs = append(errs, "host units: "+err.Error())
				}
			}
		}
		if err := os.MkdirAll(mo.dir(), 0o755); err == nil {
			if err := os.Rename(o.receiptPath(), mo.asideReceipt()); err != nil {
				errs = append(errs, "receipt aside: "+err.Error())
			} else {
				p("   receipt moved to %s", mo.asideReceipt())
			}
		}
	}
	// 3. the checkout's unit files that --host moved aside
	for _, n := range rec.MovedUnits {
		src := filepath.Join(mo.dir(), "units", n)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := os.Rename(src, filepath.Join(mo.UserUnitDir, n)); err != nil {
			errs = append(errs, "unit "+n+": "+err.Error())
		}
	}
	if len(rec.MovedUnits) > 0 || len(rec.UserUnits) > 0 {
		_, _ = h.Run(ctx, "systemctl", "--user", "daemon-reload")
	}
	// 4. the containers: the same ones where they still exist, their recipe where not
	byRank := map[int][]CheckoutContainer{}
	recipes := map[int]string{}
	for _, c := range rec.Containers {
		r, rc := c.rank(mo.From)
		byRank[r] = append(byRank[r], c)
		recipes[r] = rc
	}
	for _, r := range sortedInts(byRank) {
		var start, gone []string
		for _, c := range byRank[r] {
			if _, err := h.Run(ctx, "docker", "container", "inspect", "--format", "{{.Id}}", c.Name); err == nil {
				start = append(start, c.Name)
			} else {
				gone = append(gone, c.Name)
			}
		}
		if len(start) > 0 {
			p("   docker start %s", strings.Join(start, " "))
			if b, err := h.Run(ctx, "docker", append([]string{"start"}, start...)...); err != nil {
				errs = append(errs, fmt.Sprintf("docker start: %v: %s", err, firstLine(string(b))))
			}
		}
		if len(gone) == 0 {
			continue
		}
		rc := recipes[r]
		if rc == "" {
			errs = append(errs, fmt.Sprintf("%s are gone and no recipe recreates them: start them by hand", strings.Join(gone, " ")))
			continue
		}
		var b []byte
		var err error
		if rc == "up-apps" && rec.ImageTag != "" {
			p("   recreating %s: BOTHY_UP_NO_BUILD=1 BOTHY_IMAGE_TAG=%s just %s", strings.Join(gone, " "), rec.ImageTag, rc)
			b, err = h.Run(ctx, "env", append([]string{"BOTHY_UP_NO_BUILD=1", "BOTHY_IMAGE_TAG=" + rec.ImageTag, "just"}, justArgs(mo.From, rc)...)...)
		} else {
			p("   recreating %s: just %s", strings.Join(gone, " "), rc)
			b, err = h.Run(ctx, "just", justArgs(mo.From, rc)...)
		}
		if err != nil {
			p("%s", tail(string(b), 10))
			errs = append(errs, fmt.Sprintf("just %s: %v", rc, err))
		}
	}
	// 5. the checkout's user units
	if len(rec.UserUnits) > 0 {
		if b, err := h.Run(ctx, "systemctl", append([]string{"--user", "enable", "--now"}, rec.UserUnits...)...); err != nil {
			errs = append(errs, fmt.Sprintf("systemctl --user enable --now: %v: %s", err, firstLine(string(b))))
		} else {
			p("   enabled %s", strings.Join(rec.UserUnits, " "))
		}
	}
	// 6. verify: running (and healthy where there is a check), and the portal's bytes
	var waiting []string
	for try := 0; try < restoreTries; try++ {
		waiting = waiting[:0]
		for _, c := range rec.Containers {
			b, err := h.Run(ctx, "docker", "container", "inspect", "--format", "{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}", c.Name)
			f := strings.Fields(string(b))
			if err != nil || len(f) == 0 || f[0] != "running" || (len(f) > 1 && f[1] != "healthy") {
				waiting = append(waiting, c.Name+"="+strings.Join(f, "/"))
			}
		}
		if len(waiting) == 0 {
			break
		}
		mo.sleep(restorePause)
	}
	if len(waiting) > 0 {
		errs = append(errs, "not running and healthy: "+strings.Join(waiting, " "))
	} else {
		p("   %d container(s) running (healthy where they have a check)", len(rec.Containers))
	}
	// 7. the realm as the checkout had it (its Keycloak runs again by now)
	if rec.Realm != nil && len(waiting) == 0 {
		env := map[string]string{}
		if b, err := os.ReadFile(filepath.Join(rec.From, ".env")); err == nil {
			env, _ = ParseEnvFile(b)
		}
		if err := revertRealm(ctx, mo, rec, env, p); err != nil {
			errs = append(errs, "realm: "+err.Error())
		}
	}
	if rec.Portal != nil && len(waiting) == 0 {
		ok := false
		var last string
		for try := 0; try < verifyRetries && !ok; try++ {
			code, body, err := httpGet(o, rec.Portal.URL)
			s := sha256.Sum256(body)
			if err == nil && code == 200 && hex.EncodeToString(s[:]) == rec.Portal.SHA256 {
				ok = true
				break
			}
			last = fmt.Sprintf("HTTP %d, %d bytes, %v", code, len(body), err)
			mo.sleep(2 * time.Second)
		}
		if !ok {
			errs = append(errs, fmt.Sprintf("the portal at %s does not answer the bytes it did before (%s)", rec.Portal.URL, last))
		} else {
			p("   portal %s: the same %d bytes as before (sha256 %s)", rec.Portal.URL, rec.Portal.Bytes, rec.Portal.SHA256[:12])
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// ---- the record --------------------------------------------------------------

func readMigration(path string) (*MigrationRecord, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r MigrationRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, &CodedError{ExitCorrupt, fmt.Sprintf("%s does not parse (%v): it is what the way back reads; restore it rather than delete it", path, err)}
	}
	if r.Schema > migrationSchema {
		return nil, &CodedError{ExitVersion, fmt.Sprintf("%s is schema %d; this bothy reads %d", path, r.Schema, migrationSchema)}
	}
	return &r, nil
}

func writeMigration(mo MigrateOptions, r *MigrationRecord) error {
	r.UpdatedAt = mo.now().UTC().Format(time.RFC3339)
	if err := os.MkdirAll(mo.dir(), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return atomicWrite(mo.recordPath(), append(b, '\n'), 0o644)
}
