package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// ---- #535: full, custom, mode changes, the kept network and purge -------------

var (
	fullOwn   = []string{"bothy-web", "bothy-files", "bothy-ops", "bothy-settings"}
	fullThird = []string{"traefik", "victoria-metrics", "cadvisor", "node-exporter", "loki", "alloy", "docker-socket-proxy",
		"postgres", "postgres-exporter", "keycloak", "oauth2-proxy", "grafana", "headlamp"}
)

// fullRelease is a manifest that carries every image any mode needs.
func fullRelease(t *testing.T, version string) (mpath, cpath string) {
	t.Helper()
	var own, third []string
	for i, k := range fullOwn {
		own = append(own, fmt.Sprintf("%q:{\"ref\":\"ghcr.io/o/%s@%s\",\"platforms\":[\"linux/amd64\"]}", k, k, digest(byte('a'+i))))
	}
	for i, k := range fullThird {
		third = append(third, fmt.Sprintf("%q:{\"ref\":\"up/%s@%s\"}", k, k, digest("0123456789abcdef"[i])))
	}
	mb := []byte(fmt.Sprintf(`{"schema":1,"version":%q,"commit":%q,"images":{%s},"third_party":{%s},"assets":{"cli":"checksums.txt"}}`,
		version, commit, strings.Join(own, ","), strings.Join(third, ",")))
	s := sha256.Sum256(mb)
	dir := t.TempDir()
	mpath, cpath = filepath.Join(dir, "release-manifest.json"), filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(mpath, mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpath, []byte(hex.EncodeToString(s[:])+"  release-manifest.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

// fbox is a fake machine for any mode: the daemon's answers are derived from
// the compose file the installer last wrote (which services run, whether a
// login is in front of the read routes), so a mode change, a rollback and an
// uninstall all see the generation that is actually on disk.
type fbox struct {
	t        *testing.T
	f        *fakeHost
	o        Options
	pulled   map[string]bool
	networks map[string]int // name -> containers attached (other projects' included)
	upFail   int
}

func (b *fbox) GOOS() string                      { return b.f.GOOS() }
func (b *fbox) GOARCH() string                    { return b.f.GOARCH() }
func (b *fbox) Euid() int                         { return b.f.Euid() }
func (b *fbox) Getenv(k string) string            { return b.f.Getenv(k) }
func (b *fbox) MemAvailableMiB() (int, error)     { return b.f.MemAvailableMiB() }
func (b *fbox) FreeDiskMiB(p string) (int, error) { return b.f.FreeDiskMiB(p) }
func (b *fbox) FSType(p string) string            { return b.f.FSType(p) }
func (b *fbox) Writable(p string) bool            { return b.f.Writable(p) }
func (b *fbox) ListenAddrs(p int) []string        { return b.f.ListenAddrs(p) }

func (b *fbox) onDisk() (services []string, login bool) {
	raw, err := os.ReadFile(filepath.Join(b.o.stackDir(), "compose.yml"))
	if err != nil {
		return nil, false
	}
	var doc struct {
		Services map[string]struct {
			Restart string `yaml:"restart"`
		} `yaml:"services"`
	}
	_ = yaml.Unmarshal(raw, &doc)
	for s := range doc.Services {
		services = append(services, s)
	}
	_, login = doc.Services["oauth2-proxy"]
	return
}

func (b *fbox) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	k := name + " " + strings.Join(args, " ")
	b.f.ran = append(b.f.ran, k)
	switch {
	case strings.HasPrefix(k, "docker version"), strings.HasPrefix(k, "docker compose version"), strings.HasPrefix(k, "docker info"):
		return b.f.Run(ctx, name, args...)
	case strings.HasPrefix(k, "docker pull --quiet "):
		ref := strings.TrimPrefix(k, "docker pull --quiet ")
		b.pulled[ref] = true
		return []byte(ref), nil
	case strings.HasPrefix(k, "docker image inspect --format {{json .RepoDigests}} "):
		return []byte(`["` + strings.TrimPrefix(k, "docker image inspect --format {{json .RepoDigests}} ") + `"]`), nil
	case strings.HasPrefix(k, "docker image inspect --format {{.Id}} "):
		if b.pulled[strings.TrimPrefix(k, "docker image inspect --format {{.Id}} ")] {
			return []byte("sha256:id"), nil
		}
		return nil, fmt.Errorf("no such image")
	case strings.HasPrefix(k, "docker network inspect --format {{.Name}} "):
		n := strings.TrimPrefix(k, "docker network inspect --format {{.Name}} ")
		if _, ok := b.networks[n]; ok {
			return []byte(n), nil
		}
		return nil, fmt.Errorf("no such network")
	case strings.HasPrefix(k, "docker network inspect --format {{len .Containers}} "):
		n := strings.TrimPrefix(k, "docker network inspect --format {{len .Containers}} ")
		if c, ok := b.networks[n]; ok {
			return []byte(fmt.Sprint(c)), nil
		}
		return nil, fmt.Errorf("no such network")
	case strings.HasPrefix(k, "docker network create "):
		b.networks[strings.TrimPrefix(k, "docker network create ")] = 0
		return nil, nil
	case strings.HasPrefix(k, "docker network rm "):
		delete(b.networks, strings.TrimPrefix(k, "docker network rm "))
		return nil, nil
	case strings.HasPrefix(k, "docker volume rm "), strings.HasPrefix(k, "docker image rm "):
		return nil, nil
	case strings.HasPrefix(k, "kubectl config view"):
		return []byte("apiVersion: v1\nkind: Config\nclusters: [{name: lab}]\n"), nil
	case strings.HasPrefix(k, "docker compose"):
		switch {
		case strings.Contains(k, " up -d "):
			if b.upFail > 0 {
				b.upFail--
				return []byte("container never became healthy"), fmt.Errorf("exit 1")
			}
			return nil, nil
		case strings.Contains(k, " ps "):
			svcs, _ := b.onDisk()
			var out strings.Builder
			for _, s := range svcs {
				if s == "keycloak-db-init" || s == "keycloak-init" {
					fmt.Fprintf(&out, `{"Service":%q,"State":"exited","ExitCode":0}`+"\n", s)
					continue
				}
				fmt.Fprintf(&out, `{"Service":%q,"State":"running","Health":"healthy"}`+"\n", s)
			}
			return []byte(out.String()), nil
		case strings.Contains(k, " exec -T bothy-web cat "):
			return []byte("<html>portal</html>"), nil
		case strings.Contains(k, " down ") || strings.HasSuffix(k, " down"):
			return nil, nil
		}
	}
	return nil, fmt.Errorf("unexpected command in test: %s", k)
}

// filesWriteGated: the edge on disk routes /-/api/files/write behind the
// editor gate (what the fake edge answers 401 for, as Traefik would).
func (b *fbox) filesWriteGated() bool {
	raw, err := os.ReadFile(filepath.Join(b.o.stackDir(), "traefik", "dynamic", "bothy-files-write.yml"))
	return err == nil && strings.Contains(string(raw), "Path(`/-/api/files/write`)") && strings.Contains(string(raw), "files-deidentify, sso-editor, sso-errors]")
}

// adminGated: the edge on disk routes the Settings admin reads behind the
// dev box's gate, sso-operator (#596).
func (b *fbox) adminGated() bool {
	raw, err := os.ReadFile(filepath.Join(b.o.stackDir(), "traefik", "dynamic", "bothy-admin.yml"))
	return err == nil && strings.Contains(string(raw), "Path(`/-/api/admin/users`) && Method(`GET`)") && strings.Contains(string(raw), "admin-deidentify, sso-operator, sso-errors]")
}

func newFbox(t *testing.T, mode string) *fbox {
	t.Helper()
	mp, cp := fullRelease(t, "2026.11.0")
	root := t.TempDir()
	b := &fbox{t: t, f: newHost(), pulled: map[string]bool{}, networks: map[string]int{}}
	b.f.mem = 16000
	b.o = Options{Mode: mode, Bind: "127.0.0.1", DataDir: filepath.Join(root, "data", "bothy"), ConfigDir: filepath.Join(root, "cfg", "bothy"),
		ManifestSrc: mp, ChecksumsSrc: cp, BinaryVersion: "2026.11.0", Yes: true}
	b.o.HTTPGet = func(u string) (int, []byte, error) {
		_, login := b.onDisk()
		switch {
		case strings.HasSuffix(u, "/version.json"):
			return 200, []byte(`{"revision":"` + commit + `"}`), nil
		case login && (strings.Contains(u, "/-/api/prom/") || strings.Contains(u, "/-/api/loki/")):
			return 401, []byte("sign in"), nil
		case strings.Contains(u, "/-/api/files/write") && b.filesWriteGated():
			return 401, []byte("sign in"), nil
		case strings.Contains(u, "/-/api/admin/") && b.adminGated():
			return 401, []byte("sign in"), nil
		case strings.HasSuffix(u, ":80/"):
			return 200, []byte("<html>portal</html>"), nil
		}
		return 200, []byte(`node_memory_MemAvailable_bytes "status":"success" Sign in with Keycloak`), nil
	}
	return b
}

func (b *fbox) install() (string, error) {
	var out bytes.Buffer
	err := Install(context.Background(), b, b.o, &out)
	return out.String(), err
}

func (b *fbox) modeSet(mode string) (string, error) {
	var out bytes.Buffer
	err := ModeSet(context.Background(), b, b.o, mode, &out)
	return out.String(), err
}

func (b *fbox) receipt() *Receipt {
	r, err := readReceipt(b.o.receiptPath())
	if err != nil || r == nil {
		b.t.Fatalf("receipt: %v", err)
	}
	return r
}

func (b *fbox) ran(sub string) bool {
	for _, r := range b.f.ran {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

var fullInputs = map[string]string{"BOX_IP": "192.0.2.10", "DEV_LOGIN_USER": "owner@example.org"}

// `bothy install --mode full`: the inputs have no default and are asked for
// before anything happens; with them (or an --import-env of a checkout's .env)
// the plan pulls every image by digest, gates at limits + reserve, creates the
// kept network, and writes the empty kubeconfig.
func TestFullInstallNeedsItsInputs(t *testing.T) {
	b := newFbox(t, "full")
	b.o.DryRun = true
	out, err := b.install()
	var ce *CodedError
	if err == nil || !asCoded(err, &ce) || ce.Code != ExitUsage || !strings.Contains(err.Error(), "--box-ip") || !strings.Contains(err.Error(), "--login-email") {
		t.Fatalf("full without inputs: %v\n%s", err, out)
	}
	if strings.Contains(out, "manifest:") {
		t.Errorf("refused only after fetching the release:\n%s", out)
	}
	b.o.Inputs = map[string]string{"BOX_IP": "192.0.2.10", "DEV_LOGIN_USER": "not-an-email"}
	if _, err := b.install(); err == nil || !strings.Contains(err.Error(), "not an e-mail") || strings.Contains(err.Error(), "not-an-email") {
		t.Errorf("a bad input: %v", err)
	}
	b.o.Inputs = fullInputs
	out, err = b.install()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"mode full (Basecamp)", "6080", "docker network create devnet", "a kubeconfig with no cluster",
		"up/keycloak@", "up/postgres@", "up/grafana@", "up/headlamp@", "up/oauth2-proxy@", "dry run: nothing was changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("full dry run lacks %q:\n%s", want, out)
		}
	}
	// --import-env: a checkout box's .env maps 1:1, inputs included
	b2 := newFbox(t, "full")
	b2.o.DryRun = true
	env := filepath.Join(t.TempDir(), ".env")
	body := "BOX_IP=192.0.2.11\nDEV_LOGIN_USER=owner@example.org\n"
	for _, n := range []string{"POSTGRES_PASSWORD", "KEYCLOAK_DB_PASSWORD", "DEV_LOGIN_PASSWORD", "GRAFANA_PASSWORD"} {
		body += n + "=" + strings.Repeat("x", 24) + "\n"
	}
	for _, n := range []string{"KEYCLOAK_OAUTH2_CLIENT_SECRET", "HEADLAMP_OAUTH2_CLIENT_SECRET"} {
		body += n + "=" + strings.Repeat("0", 64) + "\n"
	}
	for _, n := range []string{"OAUTH2_COOKIE_SECRET", "HEADLAMP_OAUTH2_COOKIE_SECRET"} {
		body += n + "=" + strings.Repeat("x", 43) + "=\n"
	}
	if err := os.WriteFile(env, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	b2.o.ImportEnv = env
	out, err = b2.install()
	if err != nil {
		t.Fatalf("--import-env: %v\n%s", err, out)
	}
	if !strings.Contains(out, "import: 8 secret(s)") || strings.Contains(out, strings.Repeat("x", 24)) {
		t.Errorf("--import-env did not take the 8 secrets (or printed one):\n%s", out)
	}
}

// The bind guard is "unauthenticated unless the route is gated": full on 0.0.0.0
// needs no opt-in (its read routes are behind sso-viewer); a custom set with
// metrics alone is refused, metrics + sso is not.
func TestBindGuardCountsOnlyUngatedRoutes(t *testing.T) {
	b := newFbox(t, "full")
	b.o.DryRun, b.o.Bind, b.o.Inputs = true, "0.0.0.0", fullInputs
	if out, err := b.install(); err != nil {
		t.Fatalf("full on 0.0.0.0: %v\n%s", err, out)
	}
	c := newFbox(t, "custom")
	c.o.DryRun, c.o.Bind, c.o.Modules = true, "0.0.0.0", []string{"metrics"}
	if _, err := c.install(); err == nil || !strings.Contains(err.Error(), "refusing to bind 0.0.0.0") || !strings.Contains(err.Error(), "metrics") {
		t.Errorf("custom metrics on 0.0.0.0: %v", err)
	}
	c.o.Modules, c.o.Inputs = []string{"metrics", "sso"}, fullInputs
	if out, err := c.install(); err != nil {
		t.Errorf("custom metrics+sso on 0.0.0.0: %v\n%s", err, out)
	}
}

// `--mode custom --modules`: the closure is shown with its memory and asked
// for; a non-interactive run without --yes changes nothing; the receipt records
// the set, and the mode is only the preset's name.
func TestCustomInstallConfirmsTheClosure(t *testing.T) {
	b := newFbox(t, "custom")
	b.o.Modules, b.o.Yes = []string{"metrics"}, false
	out, err := b.install()
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("custom without an answer: %v\n%s", err, out)
	}
	for _, want := range []string{"metrics", "named", "node-metrics", "required by the set", "edge", "core (every set has it)", "Install this set? [y/N]"} {
		if !strings.Contains(out, want) {
			t.Errorf("closure lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(b.o.DataDir); err == nil {
		t.Error("an unconfirmed custom install created the install root")
	}
	b.o.In = strings.NewReader("y\n")
	if out, err := b.install(); err != nil {
		t.Fatalf("custom, answered y: %v\n%s", err, out)
	}
	r := b.receipt()
	if r.Mode != "custom" || strings.Join(r.Modules, ",") != "edge,metrics,node-metrics,web" || r.Status != "complete" {
		t.Errorf("custom receipt: %+v", r)
	}
	// a re-run with a different --modules does not change the set
	b.o.Modules = []string{"logs"}
	if _, err := b.install(); err == nil || !strings.Contains(err.Error(), "bothy module add|remove") {
		t.Errorf("re-run with another set: %v", err)
	}
	// --modules belongs to custom
	m := newFbox(t, "standard")
	m.o.Modules = []string{"metrics"}
	if _, err := m.install(); err == nil || !strings.Contains(err.Error(), "--mode custom") {
		t.Errorf("--modules with standard: %v", err)
	}
}

// #535 acceptance 3 at the installer level: mini -> standard -> full ->
// standard keeps every data directory (and deletes no volume), records the
// inputs and the created network, and a forced failure on the way to full
// rolls back to standard and proves it.
func TestModeChangesKeepDataAndRollBack(t *testing.T) {
	b := newFbox(t, "mini")
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := b.modeSet("standard"); err != nil {
		t.Fatalf("mini -> standard: %v\n%s", err, out)
	}
	if r := b.receipt(); r.Mode != "standard" || strings.Join(r.Modules, ",") != "edge,files,logs,metrics,node-metrics,ops,settings,socket-proxy,web" || r.Pending != nil {
		t.Fatalf("after mini -> standard: %+v", r)
	}
	// data the person has by now
	marker := filepath.Join(b.o.stackDir(), "bothy-ops", "audit", "kept.jsonl")
	notes := filepath.Join(b.o.stackDir(), "bothy-files", "notes", "kept.md")
	for _, f := range []string{marker, notes} {
		if err := os.WriteFile(f, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdCompose, _ := os.ReadFile(filepath.Join(b.o.stackDir(), "compose.yml"))

	// a forced failure on the way to full: rolled back to standard, proved, files as before
	b.upFail = 1
	b.o.Inputs = fullInputs
	out, err := b.modeSet("full")
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("forced failure: %v\n%s", err, out)
	}
	r := b.receipt()
	if r.Mode != "standard" || r.Pending != nil || r.Status != "complete" || r.LastModuleError == "" {
		t.Errorf("receipt after the rolled-back mode change: %+v", r)
	}
	if now, _ := os.ReadFile(filepath.Join(b.o.stackDir(), "compose.yml")); string(now) != string(stdCompose) {
		t.Error("the rollback did not restore standard's compose")
	}
	if _, err := os.Stat(filepath.Join(b.o.stackDir(), "traefik", "dynamic", "auth.yml")); err == nil {
		t.Error("the rollback left full's edge file behind")
	}

	// standard -> full
	out, err = b.modeSet("full")
	if err != nil {
		t.Fatalf("standard -> full: %v\n%s", err, out)
	}
	r = b.receipt()
	if r.Mode != "full" || !contains(r.Modules, "sso") || r.Inputs["BOX_IP"] != "192.0.2.10" || !contains(r.Created, createdNetwork("devnet")) {
		t.Errorf("after standard -> full: %+v", r)
	}
	env, _ := os.ReadFile(filepath.Join(b.o.stackDir(), ".env"))
	for _, want := range []string{"BOX_IP=192.0.2.10\n", "DEV_LOGIN_USER=owner@example.org\n", "KEYCLOAK_DB_PASSWORD=", "OAUTH2_COOKIE_SECRET="} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env lacks %q", want)
		}
	}
	if kc, err := os.ReadFile(filepath.Join(b.o.ConfigDir, "kube", "kubeconfig")); err != nil || string(kc) != emptyKubeconfig {
		t.Errorf("kubeconfig: %q %v", kc, err)
	}
	if !strings.Contains(out, "+dashboards,files-write,k8s-ui,postgres,postgres-port,settings-admin,sso") || !strings.Contains(out, "behind the login") {
		t.Errorf("mode change output:\n%s", out)
	}

	// full -> standard: the login's modules leave, their data stays
	b.o.Inputs = nil
	if out, err := b.modeSet("standard"); err != nil {
		t.Fatalf("full -> standard: %v\n%s", err, out)
	}
	r = b.receipt()
	if r.Mode != "standard" || contains(r.Modules, "sso") {
		t.Errorf("after full -> standard: %+v", r)
	}
	for _, f := range []string{marker, notes} {
		if b, err := os.ReadFile(f); err != nil || string(b) != "data" {
			t.Errorf("%s was not kept: %v", f, err)
		}
	}
	if b.ran("docker volume rm") {
		t.Error("a mode change deleted a volume")
	}
	if _, err := os.Stat(filepath.Join(b.o.stackDir(), "keycloak", "import")); err != nil {
		t.Errorf("the removed module's directory is gone: %v", err)
	}
	if now, _ := os.ReadFile(filepath.Join(b.o.stackDir(), "compose.yml")); string(now) != string(stdCompose) {
		t.Error("full -> standard is not standard's generation")
	}
	// same mode again: nothing to do, proved by bytes
	if out, err := b.modeSet("standard"); err != nil || !strings.Contains(out, "nothing to do") {
		t.Errorf("standard -> standard: %v\n%s", err, out)
	}
}

// A mode change that needs an input it lacks stops before planning.
func TestModeSetAsksForInputs(t *testing.T) {
	b := newFbox(t, "standard")
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := b.modeSet("full")
	if err == nil || !strings.Contains(err.Error(), "--box-ip") || strings.Contains(out, "-> keep the current generation") {
		t.Errorf("full without inputs: %v\n%s", err, out)
	}
	if r := b.receipt(); r.Mode != "standard" || r.Pending != nil {
		t.Errorf("receipt changed: %+v", r)
	}
	b.o.Yes = false
	b.o.Inputs = fullInputs
	if _, err := b.modeSet("full"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("unconfirmed mode change: %v", err)
	}
}

// Uninstall leaves a kept network to whoever else uses it: an adopted one is
// never removed, one this install created is removed only once empty. --purge
// removes only the volumes this install named, never an adopted one.
func TestUninstallKeptNetworkAndPurge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		before  map[string]int // networks that exist before the install
		after   int            // containers left on devnet at uninstall
		removed bool
	}{
		{"adopted, shared", map[string]int{"devnet": 3}, 3, false},
		{"adopted, now empty", map[string]int{"devnet": 0}, 0, false},
		{"created, still shared", nil, 2, false},
		{"created, empty", nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newFbox(t, "full")
			b.o.Inputs = fullInputs
			for n, c := range tc.before {
				b.networks[n] = c
			}
			if out, err := b.install(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			b.networks["devnet"] = tc.after
			var out bytes.Buffer
			if err := Uninstall(context.Background(), b, UninstallOptions{DataDir: b.o.DataDir, ConfigDir: b.o.ConfigDir}, &out); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			_, still := b.networks["devnet"]
			if still == tc.removed || b.ran("docker network rm devnet") != tc.removed {
				t.Errorf("devnet removed=%v, want %v\n%s", !still, tc.removed, out.String())
			}
		})
	}
	// purge: full's volumes are all adopted (this box's names): none is deleted
	b := newFbox(t, "full")
	b.o.Inputs = fullInputs
	stackHook = func(st *Stack) {
		for i := range st.Meta.Volumes {
			if st.Meta.Volumes[i].Name == "monitoring_loki_data" {
				st.Meta.Volumes[i].Name, st.Meta.Volumes[i].Adopted = "bothy-loki_data", false // as a fresh name would be
			}
		}
	}
	t.Cleanup(func() { stackHook = nil })
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var out bytes.Buffer
	if err := Uninstall(context.Background(), b, UninstallOptions{DataDir: b.o.DataDir, ConfigDir: b.o.ConfigDir, Purge: true, In: strings.NewReader(PurgePhrase + "\n")}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !b.ran("docker volume rm bothy-loki_data") || b.ran("docker volume rm postgres_postgres_data") || b.ran("docker volume rm monitoring_grafana_data") {
		t.Errorf("purge removed the wrong volumes: %v", b.f.ran)
	}
	if !strings.Contains(out.String(), "keeps the adopted volume(s)") {
		t.Errorf("purge does not say what it keeps:\n%s", out.String())
	}
}

// A route that should be behind the login but answers without one fails the
// verify: the gate itself is what is proved.
func TestVerifyFailsWhenAGatedRouteIsOpen(t *testing.T) {
	b := newFbox(t, "full")
	b.o.Inputs = fullInputs
	get := b.o.HTTPGet
	b.o.HTTPGet = func(u string) (int, []byte, error) {
		if strings.Contains(u, "/-/api/loki/labels") {
			return 200, []byte(`"status":"success"`), nil
		}
		return get(u)
	}
	slow := verifyRetries
	verifyRetries = 2
	t.Cleanup(func() { verifyRetries = slow })
	out, err := b.install()
	if err == nil || !strings.Contains(err.Error(), "/-/api/loki/labels without a login answered 200, not 401") {
		t.Fatalf("an open gated route: %v\n%s", err, out)
	}
}

// #596: the OCI data sources are an opt-in module whose token and CA come
// only from --import-env. `module add oci-sources --import-env FILE` takes
// them (and the node from --oci-node), renders them for Grafana, and never
// prints them; without the file the module is added with both unset.
func TestModuleAddImportsTheOCISecrets(t *testing.T) {
	b := newFbox(t, "full")
	b.o.Inputs = fullInputs
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tok := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.c2lnbmF0dXJlLWZpeHR1cmU" // gitleaks:allow - a test fixture, not a credential
	ca := `-----BEGIN CERTIFICATE-----\nQUJDREVGR0hJSktMTU5PUA==\n-----END CERTIFICATE-----`
	imp := filepath.Join(t.TempDir(), "oci-auth.env")
	if err := os.WriteFile(imp, []byte("OCI_K8S_SERVER=https://192.0.2.20:6443\nOCI_K8S_TOKEN="+tok+"\nOCI_K8S_CA=\""+ca+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := b.o
	o.Inputs = map[string]string{"OCI_NODE": "192.0.2.20"}
	o.ImportEnv = imp
	var out bytes.Buffer
	if err := ModuleAdd(context.Background(), b, o, ModuleChange{Module: "oci-sources", Yes: true}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), tok) || strings.Contains(out.String(), "QUJDREVG") {
		t.Error("module add printed an imported value")
	}
	if !strings.Contains(out.String(), "import: 2 secret(s)") {
		t.Errorf("output:\n%s", out.String())
	}
	env, _ := os.ReadFile(filepath.Join(b.o.stackDir(), ".env"))
	for _, want := range []string{"\nOCI_NODE=192.0.2.20\n", "\nOCI_K8S_TOKEN=" + tok + "\n", "\nOCI_K8S_CA=\"" + ca + "\"\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env lacks %q", want)
		}
	}
	compose, _ := os.ReadFile(filepath.Join(b.o.stackDir(), "compose.yml"))
	for _, want := range []string{"OCI_K8S_SERVER: https://${OCI_NODE:?set it with --oci-node}:6443", "OCI_K8S_TOKEN: ${OCI_K8S_TOKEN:-}", "OCI_K8S_CA: ${OCI_K8S_CA:-}"} {
		if !strings.Contains(string(compose), want) {
			t.Errorf("grafana lacks %q", want)
		}
	}
	if _, err := os.Stat(filepath.Join(b.o.stackDir(), "grafana", "provisioning", "datasources", "oci-datasources.yml")); err != nil {
		t.Error(err)
	}
	for n, want := range map[string]string{"OCI_K8S_TOKEN": tok, "OCI_K8S_CA": ca} {
		got, err := os.ReadFile(o.secretPath(n))
		fi, _ := os.Stat(o.secretPath(n))
		if err != nil || string(got) != want || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", n, err)
		}
	}
}
