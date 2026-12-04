package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// ---- `bothy migrate` (#539) on a fake daemon and a fixture checkout ----------

// The checkout's .env: every value is a placeholder, never a real secret.
var checkoutEnv = map[string]string{
	"POSTGRES_PASSWORD":             "xxxxpgxxxxxxxxxxxxxxxxxx",
	"KEYCLOAK_DB_PASSWORD":          "xxxxkcdbxxxxxxxxxxxxxxxx",
	"DEV_LOGIN_PASSWORD":            "xxxxloginxxxxxxxxxxxxxxx",
	"KEYCLOAK_OAUTH2_CLIENT_SECRET": strings.Repeat("a1", 32),
	"OAUTH2_COOKIE_SECRET":          "xxxxcookiexxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
	"GRAFANA_PASSWORD":              "xxxxgrafanaxxxxxxxxxxxxx",
	"HEADLAMP_OAUTH2_CLIENT_SECRET": strings.Repeat("b2", 32),
	"HEADLAMP_OAUTH2_COOKIE_SECRET": "xxxxhlcookiexxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
	"BOX_IP":                        "192.0.2.10",
	"DEV_LOGIN_USER":                "owner@example.org",
	"SOME_DEV_ONLY_KEY":             "xxxxdevonly",
}

type fakeContainer struct {
	CheckoutContainer
	healthy bool
}

// migBox: an fbox (the installed stack) plus a checkout-run box on the same
// fake daemon: the checkout's containers, its volumes, git, just and systemd.
type migBox struct {
	*fbox
	from, home string
	mo         MigrateOptions
	cs         map[string]*fakeContainer
	vols       []string
	dirty      string
	userUnits  map[string]string // name -> is-enabled
	sysUnits   map[string]string
	ranJust    []string
	pendingRec bool
	kc         *fakeKeycloak
	// the live cluster's namespaces (`kubectl get namespaces -o name`), as
	// the live box's: thales-dev is in the catalog, not in the cluster
	namespaces string
	kubeErr    bool
}

func writeFile(t *testing.T, p, s string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), perm); err != nil {
		t.Fatal(err)
	}
}

func newMigBox(t *testing.T) *migBox {
	t.Helper()
	b := &migBox{fbox: newFbox(t, "full"), home: t.TempDir(), cs: map[string]*fakeContainer{},
		userUnits: map[string]string{}, sysUnits: map[string]string{},
		namespaces: "namespace/default\nnamespace/kube-system\nnamespace/thales-pre-prod\n"}
	b.o.Inputs = nil
	b.from = filepath.Join(b.home, "stacks")
	// the checkout tree
	writeFile(t, filepath.Join(b.from, ".git", "HEAD"), "ref: refs/heads/main\n", 0o644)
	writeFile(t, filepath.Join(b.from, "apps", "bothy-ops", "updates.toml"), "# catalog\n", 0o644)
	writeFile(t, filepath.Join(b.from, "justfile"), "up:\n", 0o644)
	// the checkout's kube catalog (#576): its scope becomes --cluster-namespaces,
	// its one ConfigMap --cluster-configmap (#582)
	writeFile(t, filepath.Join(b.from, filepath.FromSlash(kubeCatalogFile)), `{"namespaces": ["thales-dev", "thales-pre-prod"], "actions": [], "configmaps": ["thales"]}`+"\n", 0o644)
	var env strings.Builder
	for _, k := range sortedKeys(checkoutEnv) {
		fmt.Fprintf(&env, "%s=%s\n", k, checkoutEnv[k])
	}
	writeFile(t, filepath.Join(b.from, ".env"), env.String(), 0o600)
	tsv := "# header\nBOTHY_OPS_SECRETS\tapps/bothy-ops/secrets\tops creds\nBOTHY_HEADLAMP_SECRETS\tapps/headlamp/secrets\theadlamp kubeconfig\n" +
		"BOTHY_COLLECTOR_SECRETS\tapps/bothy-collector/secrets\tcollector kubeconfig\nBOTHY_MONITORING_SECRETS\tmonitoring\tprom creds\n" +
		"BOTHY_OPS_AUDIT\tapps/bothy-ops/audit\tops audit\nBOTHY_FILES_AUDIT\tapps/bothy-files/audit\tfiles audit\nBOTHY_WEB_DATA\tapps/bothy-web/data\tportal data\n" +
		"BOTHY_NEW_THING\tapps/new\tsomething newer than this binary\n"
	writeFile(t, filepath.Join(b.from, "scripts", "lib", "paths.tsv"), tsv, 0o644)
	writeFile(t, filepath.Join(b.from, "apps", "bothy-ops", "audit", "actions.jsonl"), `{"a":"restart"}`+"\n", 0o600)
	writeFile(t, filepath.Join(b.from, "apps", "bothy-web", "data", "projects.json"), `{"projects":[]}`, 0o644)
	writeFile(t, filepath.Join(b.from, "apps", "bothy-ops", "secrets", "token"), "xxxxkubetoken", 0o600)
	writeFile(t, filepath.Join(b.from, "apps", "bothy-ops", "secrets", "keycloak-admin-client-secret"), "xxxxadmin", 0o600)
	writeFile(t, filepath.Join(b.from, "monitoring", "kube-auth", "token"), "xxxxkubelet", 0o600)
	writeFile(t, filepath.Join(b.from, "monitoring", "prom-password.txt"), "xxxxprom", 0o600)
	// the stores outside the checkout
	sr := filepath.Join(b.home, ".local", "state")
	writeFile(t, filepath.Join(sr, "bothy", "settings", "settings.db"), "SQLite xxxx", 0o600)
	writeFile(t, filepath.Join(sr, "bothy", "settings", "run", "sock"), "", 0o600)
	writeFile(t, filepath.Join(sr, "bothy", "tokens", "tokens.json"), `{"tokens":[]}`, 0o600)
	writeFile(t, filepath.Join(b.home, ".config", "bothy", "key", "master.key"), string(EncodeMasterKey(bytes.Repeat([]byte{7}, 32))), 0o600)
	writeFile(t, filepath.Join(b.home, "claude-notes", "a-note.md"), "# a note\n", 0o644)
	writeFile(t, filepath.Join(b.home, "claude-notes", ".git", "HEAD"), "x\n", 0o644)
	b.freshBackup()
	// units: the checkout's user collector, and system timers of the checkout
	uu := filepath.Join(b.home, ".config", "systemd", "user")
	writeFile(t, filepath.Join(uu, "bothy-collector.service"), "[Service]\nExecStart=/usr/bin/python3 "+b.from+"/apps/bothy-collector/collector.py\n", 0o644)
	writeFile(t, filepath.Join(uu, "bothy-collector.timer"), "[Timer]\nOnUnitActiveSec=30s\n", 0o644)
	writeFile(t, filepath.Join(uu, "shviltv.service"), "[Service]\nExecStart="+b.from+"-other/x\n", 0o644) // not the checkout's
	b.userUnits["bothy-collector.timer"], b.userUnits["bothy-collector.service"] = "enabled", "static"
	sys := filepath.Join(b.home, "etc-systemd")
	writeFile(t, filepath.Join(sys, "stacks-backup.service"), "[Service]\nExecStart=/bin/bash "+b.from+"/scripts/backup.sh\n", 0o644)
	writeFile(t, filepath.Join(sys, "stacks-backup.timer"), "[Timer]\nOnCalendar=03:00\n", 0o644)
	b.sysUnits["stacks-backup.timer"], b.sysUnits["stacks-backup.service"] = "enabled", "static"

	// the running checkout
	add := func(name, project, dir, files, ports, image string) {
		var fs []string
		for _, f := range strings.Split(files, ",") {
			fs = append(fs, filepath.Join(b.from, f))
		}
		b.cs[name] = &fakeContainer{CheckoutContainer{ID: "id-" + name, Name: name, State: "running", Image: image, Project: project, Service: name,
			WorkDir: filepath.Join(b.from, dir), ConfigFiles: strings.Join(fs, ","), Ports: ports}, true}
	}
	add("traefik", "edge", "edge", "edge/compose.yml", "0.0.0.0:80->80/tcp, [::]:80->80/tcp", "traefik:v3")
	add("postgres", "postgres", "data/postgres", "data/postgres/compose.yml", "127.0.0.1:5432->5432/tcp", "postgres:17")
	add("keycloak", "auth", "auth", "auth/compose.yml", "0.0.0.0:8090->8080/tcp", "keycloak:26")
	add("oauth2-proxy", "auth", "auth", "auth/compose.yml", "", "oauth2-proxy:7")
	add("keycloak-init", "auth", "auth", "auth/compose.yml", "", "keycloak:26")
	b.cs["keycloak-init"].State = "exited"
	add("victoriametrics", "monitoring", "monitoring", "monitoring/compose.yml,monitoring/compose.cluster.yml", "", "vm:1")
	add("grafana", "monitoring", "monitoring", "monitoring/compose.yml,monitoring/compose.cluster.yml", "0.0.0.0:3000->3000/tcp", "grafana:12")
	add("bothy-web", "bothy", "apps/bothy", "apps/bothy/compose.yml", "", "bothy-web:abc123")
	add("bothy-files", "bothy", "apps/bothy", "apps/bothy/compose.yml", "0.0.0.0:8100->8100/tcp", "bothy-files:abc123")
	add("bothy-settings", "bothy", "apps/bothy", "apps/bothy/compose.yml", "", "bothy-settings:abc123")
	add("bothy-settings-init", "bothy", "apps/bothy", "apps/bothy/compose.yml", "", "bothy-settings:abc123")
	b.cs["bothy-settings-init"].State = "exited" // a job: removed with its project, never started by the way back
	b.cs["other-app"] = &fakeContainer{CheckoutContainer{ID: "id-o", Name: "other-app", State: "running", Image: "x", Project: "cvops", Service: "x",
		WorkDir: filepath.Join(b.home, "projects", "cvops"), ConfigFiles: "/elsewhere/compose.yml"}, true}
	b.vols = []string{"postgres_postgres_data\tpostgres", "monitoring_grafana_data\tmonitoring", "monitoring_victoriametrics_data\tmonitoring",
		"monitoring_loki_data\tmonitoring", "monitoring_alloy_data\tmonitoring", "monitoring_prometheus_data\tmonitoring", "unrelated\t"}

	b.f.env = map[string]string{"HOME": b.home, "STATE_ROOT": sr, "XDG_CONFIG_HOME": filepath.Join(b.home, ".config"), "BACKUP_ROOT": filepath.Join(b.home, "backups")}
	inst := b.o.HTTPGet
	b.o.HTTPGet = func(u string) (int, []byte, error) {
		switch {
		case strings.Contains(u, "/realms/devbox/.well-known/openid-configuration"):
			return 200, []byte(`{"issuer":"http://` + checkoutEnv["BOX_IP"] + `:8090/realms/devbox"}`), nil
		case strings.HasSuffix(u, ":80/") && b.cs["traefik"] != nil && b.cs["traefik"].State == "running":
			return 200, []byte("<html>the checkout's portal</html>"), nil
		case strings.HasSuffix(u, ":80/") && len(b.f.ran) > 0 && !b.installedUp():
			return 502, nil, nil
		}
		return inst(u)
	}
	b.mo = MigrateOptions{HostOptions: HostOptions{Options: b.o, UserUnitDir: uu, StateRoot: sr, BackupRoot: filepath.Join(b.home, "backups"),
		User: "u", Group: "u", Home: b.home, Path: "/usr/bin:/bin", Python: "/usr/bin/python3"},
		From: b.from, SystemUnitDir: sys, Sleep: func(time.Duration) {}}
	b.kc = newFakeKeycloak(t, checkoutEnv["BOX_IP"], checkoutEnv["DEV_LOGIN_PASSWORD"])
	b.mo.HTTPDo = b.kc.do
	restoreTries, verifyRetries = 3, 2
	t.Cleanup(func() { restoreTries, verifyRetries = 120, 30 })
	return b
}

func (b *migBox) freshBackup() {
	bk := filepath.Join(b.home, "backups")
	writeFile(b.t, filepath.Join(bk, "state", "state-1.tar.gz"), "x", 0o600)
	writeFile(b.t, filepath.Join(bk, "postgres", "pg-1.sql.gz"), "x", 0o600)
}

func (b *migBox) staleBackup() {
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{"state/state-1.tar.gz", "postgres/pg-1.sql.gz"} {
		_ = os.Chtimes(filepath.Join(b.home, "backups", p), old, old)
	}
}

func (b *migBox) installedUp() bool {
	for i := len(b.f.ran) - 1; i >= 0; i-- {
		r := b.f.ran[i]
		if strings.HasPrefix(r, "docker compose --project-name bothy") {
			if strings.Contains(r, " up -d ") {
				return true
			}
			if strings.HasSuffix(r, " down") || strings.Contains(r, " down ") {
				return false
			}
		}
	}
	return false
}

func (b *migBox) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	k := name + " " + strings.Join(args, " ")
	rec := func() { b.f.ran = append(b.f.ran, k) }
	switch {
	case name == "git":
		rec()
		return []byte(b.dirty), nil
	case strings.HasPrefix(k, "docker ps -a --filter label=com.docker.compose.project --format "):
		rec()
		var out strings.Builder
		for _, n := range sortedKeys(b.cs) {
			c := b.cs[n]
			fmt.Fprintf(&out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", c.ID, c.Name, c.State, c.Image, c.Project, c.Service, c.WorkDir, c.ConfigFiles, c.Ports)
		}
		return []byte(out.String()), nil
	case strings.HasPrefix(k, "docker volume ls "):
		rec()
		return []byte(strings.Join(b.vols, "\n") + "\n"), nil
	case strings.HasPrefix(k, "docker ps --filter volume="):
		rec()
		if b.installedUp() {
			return []byte("bothy-" + strings.TrimPrefix(strings.Fields(k)[3], "volume=") + "-1\n"), nil
		}
		return nil, nil
	case strings.HasPrefix(k, "docker ps -a --filter label=com.docker.compose.project=bothy "):
		rec()
		var out strings.Builder
		for _, c := range b.cs {
			if c.Project == "bothy" {
				out.WriteString(c.WorkDir + "\n")
			}
		}
		return []byte(out.String()), nil
	case strings.HasPrefix(k, "docker rm "):
		rec()
		for _, n := range args[1:] {
			if b.cs[n] == nil || b.cs[n].State == "running" {
				return []byte("cannot remove " + n), fmt.Errorf("exit 1")
			}
			delete(b.cs, n)
		}
		return nil, nil
	case strings.HasPrefix(k, "docker stop "):
		rec()
		for _, n := range args[1:] {
			b.cs[n].State = "exited"
		}
		return nil, nil
	case strings.HasPrefix(k, "docker start "):
		rec()
		for _, n := range args[1:] {
			if b.cs[n] == nil {
				return []byte("No such container: " + n), fmt.Errorf("exit 1")
			}
			b.cs[n].State = "running"
		}
		return nil, nil
	case strings.HasPrefix(k, "docker container inspect --format {{range $k, $v := .NetworkSettings.Networks}}"):
		rec()
		return []byte("devnet thales-scc "), nil
	case strings.HasPrefix(k, "docker container inspect --format {{(index .NetworkSettings.Networks"):
		rec()
		if args[len(args)-1] == "thales-scc" {
			return []byte("192.168.49.2\n"), nil
		}
		return []byte("Error: No such container"), fmt.Errorf("exit 1")
	case strings.HasPrefix(k, "docker container inspect --format {{.Id}} "):
		rec()
		if b.cs[args[len(args)-1]] != nil {
			return []byte("sha256:x"), nil
		}
		return []byte("Error: No such container"), fmt.Errorf("exit 1")
	case strings.HasPrefix(k, "docker container inspect --format {{.State.Status}}"):
		rec()
		c := b.cs[args[len(args)-1]]
		if c == nil {
			return nil, fmt.Errorf("exit 1")
		}
		if c.State == "running" && c.healthy {
			return []byte("running healthy\n"), nil
		}
		return []byte(c.State + "\n"), nil
	case name == "kubectl":
		rec()
		if b.kubeErr {
			return []byte("The connection to the server was refused"), fmt.Errorf("exit 1")
		}
		return []byte(b.namespaces), nil
	case name == "just" || name == "env":
		rec()
		b.ranJust = append(b.ranJust, k)
		switch {
		case strings.HasSuffix(k, " backup"):
			b.freshBackup()
		case strings.HasSuffix(k, " up-apps"):
			for _, n := range []string{"bothy-web", "bothy-files", "bothy-settings"} {
				b.cs[n] = &fakeContainer{CheckoutContainer{ID: "id2-" + n, Name: n, State: "running", Image: n + ":abc123", Project: "bothy", Service: n,
					WorkDir: filepath.Join(b.from, "apps", "bothy"), ConfigFiles: filepath.Join(b.from, "apps", "bothy", "compose.yml")}, true}
			}
		}
		return nil, nil
	case name == "systemctl" && len(args) == 2 && args[0] == "is-enabled":
		rec()
		if s, ok := b.sysUnits[args[1]]; ok {
			return []byte(s + "\n"), nil
		}
		return []byte("not-found\n"), fmt.Errorf("exit 1")
	case name == "systemctl" && len(args) == 3 && args[0] == "--user" && args[1] == "is-enabled":
		rec()
		return []byte(b.userUnits[args[2]] + "\n"), nil
	case name == "systemctl" && len(args) > 3 && args[0] == "--user" && (args[1] == "disable" || args[1] == "enable"):
		rec()
		for _, n := range args[3:] {
			b.userUnits[n] = args[1] + "d"
		}
		return nil, nil
	case k == "systemctl --user daemon-reload":
		rec()
		return nil, nil
	}
	if strings.HasPrefix(k, "docker compose --project-name bothy") {
		switch {
		case strings.Contains(k, " up -d "):
			// the installed `up` recreates the checkout's project-bothy containers as its own
			for n, c := range b.cs {
				if c.Project == "bothy" {
					delete(b.cs, n)
				}
			}
		case strings.Contains(k, " ps ") && !b.installedUp():
			rec()
			return nil, nil // nothing of the installed project runs
		}
	}
	return b.fbox.Run(ctx, name, args...)
}

func (b *migBox) migrate(adjust ...func(*MigrateOptions)) (string, error) {
	mo := b.mo
	for _, a := range adjust {
		a(&mo)
	}
	var out bytes.Buffer
	err := Migrate(context.Background(), b, mo, &out)
	return out.String(), err
}

// treeState: every file under the dirs, with its mode and hash.
func treeState(t *testing.T, dirs ...string) string {
	t.Helper()
	return snapshot(t, dirs...)
}

func (b *migBox) runningNames() string {
	var out []string
	for n, c := range b.cs {
		if c.State == "running" && c.Project != "cvops" {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

const checkoutRunning = "bothy-files bothy-settings bothy-web grafana keycloak oauth2-proxy postgres traefik victoriametrics"

func TestMigrateDryRunChangesNothing(t *testing.T) {
	b := newMigBox(t)
	before := treeState(t, b.home, filepath.Dir(b.o.DataDir), filepath.Dir(b.o.ConfigDir))
	out, err := b.migrate(func(mo *MigrateOptions) { mo.DryRun = true })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if after := treeState(t, b.home, filepath.Dir(b.o.DataDir), filepath.Dir(b.o.ConfigDir)); after != before {
		t.Error("the dry run changed a file")
	}
	for _, r := range b.f.ran {
		for _, bad := range []string{"docker stop", "docker rm", "docker start", " up -d", " down", "disable", "enable --now", "docker pull", "just", "docker network create"} {
			if strings.Contains(r, bad) {
				t.Errorf("the dry run ran %q", r)
			}
		}
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("running after the dry run: %s", b.runningNames())
	}
	for _, want := range []string{
		"adopt      postgres_postgres_data",
		"adopt      monitoring_grafana_data",
		"kept, unused by full: monitoring_prometheus_data",
		"import     DEV_LOGIN_PASSWORD GRAFANA_PASSWORD",
		"BOX_IP         from .env",
		"KUBE_NETWORK   from the node container thales-scc",
		"KUBE_NAMESPACES from the checkout's kube catalog, as the cluster (context thales-scc) has them",
		"KUBE_CONFIGMAP from the checkout's kube catalog (" + kubeCatalogFile + ")",
		"cluster overlay: carried as the cluster module, network thales-scc, node 192.168.49.2",
		".env keys full does not use (left in the checkout): SOME_DEV_ONLY_KEY",
		"copy       BOTHY_OPS_AUDIT",
		"copy       settings store",
		"copy       master key",
		"bind       notes                    " + filepath.Join(b.home, "claude-notes") + " -> /repos/notes in bothy-files, writable by editors (NOTES_DIR", // full has files-write (#580)
		"editors save into the folder itself",
		"NOTES_DIR      from the checkout's NOTES_ROOT",
		"copy       BOTHY_OPS_SECRETS", // the cluster tier's token, carried
		"not moved  BOTHY_FILES_AUDIT",
		"not known to this binary",
		"user   bothy-collector.timer",
		"replaced by bothy-collector.timer (host layer, group core) with --host",
		"system stacks-backup.timer",
		"sudo systemctl disable --now stacks-backup.timer",
		"80    traefik",
		"8100  bothy-files            -> closed",
		"8110  -                      -> oauth2-proxy-headlamp (installed, new)",
		"are REMOVED (containers only: no volume, no file)",
		"then: bothy install --mode full plus cluster",
		"dry run: nothing was changed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "read-only notes reader") || strings.Contains(out, "writes nothing") {
		t.Error("the dry run of a full migrate still calls Files read-only (#541)")
	}
	if strings.Contains(out, "other-app") || strings.Contains(out, "shviltv") {
		t.Error("the dry run lists something that is not the checkout's")
	}
	for k, v := range checkoutEnv {
		if len(v) > 8 && strings.Contains(out, v) && k != "BOX_IP" && k != "DEV_LOGIN_USER" {
			t.Errorf("the dry run printed the value of %s", k)
		}
	}
}

func TestMigrateAdoptsVerifiesAndRecords(t *testing.T) {
	b := newMigBox(t)
	b.staleBackup()
	checkout := treeState(t, b.from)
	out, err := b.migrate()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if treeState(t, b.from) != checkout {
		t.Error("migrate changed the checkout")
	}
	if !contains(b.ranJust, "just --justfile "+b.from+"/justfile --working-directory "+b.from+" backup") {
		t.Errorf("no backup was taken first: %v", b.ranJust)
	}
	for _, n := range strings.Fields(checkoutRunning) {
		if c := b.cs[n]; c != nil && c.State == "running" {
			t.Errorf("%s still runs", n)
		}
	}
	if b.cs["other-app"].State != "running" {
		t.Error("migrate stopped a container that is not the checkout's")
	}
	r := b.receipt()
	if r.MigratedFrom != b.from || r.Status != "complete" || !contains(r.Modules, "cluster") {
		t.Errorf("receipt: migrated_from %q status %q modules %v", r.MigratedFrom, r.Status, r.Modules)
	}
	if r.Inputs["KUBE_NETWORK"] != "thales-scc" || r.Inputs["KUBE_NODE"] != "192.168.49.2" || r.Inputs["BOX_IP"] != "192.0.2.10" ||
		r.Inputs["KUBE_NAMESPACES"] != "thales-pre-prod" || r.Inputs["KUBE_CONFIGMAP"] != "thales" {
		t.Errorf("inputs: %v", r.Inputs)
	}
	for _, s := range []string{"POSTGRES_PASSWORD", "GRAFANA_PASSWORD", "OAUTH2_COOKIE_SECRET"} {
		got, _ := os.ReadFile(filepath.Join(b.o.ConfigDir, "secrets", s))
		if sha256.Sum256(got) != sha256.Sum256([]byte(checkoutEnv[s])) {
			t.Errorf("secret %s is not the .env value", s)
		}
	}
	stack := b.o.stackDir()
	for src, dst := range map[string]string{
		filepath.Join(b.from, "apps", "bothy-ops", "audit", "actions.jsonl"):         filepath.Join(stack, "bothy-ops", "audit", "actions.jsonl"),
		filepath.Join(b.home, ".local", "state", "bothy", "settings", "settings.db"): filepath.Join(stack, "bothy-settings", "state", "settings.db"),
		filepath.Join(b.home, ".config", "bothy", "key", "master.key"):               filepath.Join(b.o.ConfigDir, "secrets", "master.key"),
		filepath.Join(b.from, "monitoring", "kube-auth", "token"):                    filepath.Join(stack, "victoriametrics", "kube-auth", "token"),
		filepath.Join(b.from, "apps", "bothy-ops", "secrets", "token"):               filepath.Join(stack, "bothy-ops", "kube", "token"),
	} {
		a, err1 := os.ReadFile(src)
		c, err2 := os.ReadFile(dst)
		if err1 != nil || err2 != nil || !bytes.Equal(a, c) {
			t.Errorf("copy %s -> %s: %v %v", src, dst, err1, err2)
		}
	}
	// the notes are bound, never copied: the installed .env names the original folder
	notes := filepath.Join(b.home, "claude-notes")
	if env, _ := os.ReadFile(filepath.Join(stack, ".env")); !strings.Contains(string(env), "NOTES_DIR="+notes+"\n") {
		t.Errorf("the installed .env does not bind the notes folder:\n%s", env)
	}
	// #582: the editable ConfigMap reaches bothy-ops through the installed .env
	if env, _ := os.ReadFile(filepath.Join(stack, ".env")); !strings.Contains(string(env), "KUBE_CONFIGMAP=thales\n") {
		t.Errorf("the installed .env does not carry the checkout's ConfigMap:\n%s", env)
	}
	if ents, _ := os.ReadDir(filepath.Join(stack, "bothy-files", "notes")); len(ents) != 0 {
		t.Errorf("the notes were copied: %v", ents)
	}
	for _, never := range []string{filepath.Join(stack, "bothy-files", "notes", "a-note.md"), filepath.Join(stack, "bothy-settings", "state", "run"),
		filepath.Join(stack, "bothy-ops", "kube", "keycloak-admin-client-secret")} {
		if _, err := os.Stat(never); err == nil {
			t.Errorf("%s was copied", never)
		}
	}
	if b.userUnits["bothy-collector.timer"] != "disabled" {
		t.Errorf("the checkout's collector timer: %s", b.userUnits["bothy-collector.timer"])
	}
	rec, _ := readMigration(b.mo.recordPath())
	if rec == nil || rec.Status != "migrated" || len(rec.Containers) != 9 || rec.ImageTag != "abc123" || rec.Portal == nil || rec.NotesBound != notes {
		t.Fatalf("record: %+v", rec)
	}
	for _, want := range []string{"secrets 8 imported, each equal to its .env value by sha256", "volume  postgres_postgres_data", "realm   devbox, issuer http://192.0.2.10:8090/realms/devbox", "Way back: bothy migrate --back"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	for _, v := range checkoutEnv {
		if len(v) > 12 && strings.Contains(out, v) {
			t.Error("migrate printed a secret value")
		}
	}
	if out2, err := b.migrate(); err == nil || !strings.Contains(out2, "already migrated") {
		t.Errorf("a second migrate: %v\n%s", err, out2)
	}
}

func TestMigrateRestoresTheCheckoutOnAFailure(t *testing.T) {
	b := newMigBox(t)
	checkout := treeState(t, b.from)
	b.upFail = 1 // the installed stack never becomes healthy
	out, err := b.migrate()
	if err == nil || !strings.Contains(err.Error(), "restored and verified") {
		t.Fatalf("want a restored failure, got %v\n%s", err, out)
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("after the failure, running: %s\n%s", b.runningNames(), out)
	}
	var recreate string
	for _, j := range b.ranJust {
		if strings.HasSuffix(j, "up-apps") {
			recreate = j
		}
	}
	if recreate != "env BOTHY_UP_NO_BUILD=1 BOTHY_IMAGE_TAG=abc123 just --justfile "+b.from+"/justfile --working-directory "+b.from+" up-apps" {
		t.Errorf("the replaced apps containers were not recreated from the images they ran: %v", b.ranJust)
	}
	if !allowedCommand("env", strings.Fields(strings.TrimPrefix(recreate, "env "))) {
		t.Errorf("the recreate command is not on SysHost's allow-list: %s", recreate)
	}
	if b.userUnits["bothy-collector.timer"] != "enabled" {
		t.Errorf("the collector timer was not enabled again: %s", b.userUnits["bothy-collector.timer"])
	}
	if _, err := os.Stat(b.o.receiptPath()); err == nil {
		t.Error("the failed install's receipt is still in place (the box would read as installed)")
	}
	if treeState(t, b.from) != checkout {
		t.Error("the checkout changed")
	}
	rec, _ := readMigration(b.mo.recordPath())
	if rec == nil || rec.Status != "restored" || !strings.Contains(rec.LastError, "install") {
		t.Errorf("record: %+v", rec)
	}
	if !strings.Contains(out, "portal http://127.0.0.1:80/: the same") {
		t.Errorf("the way back was not verified by bytes:\n%s", out)
	}
	// it can be tried again
	if out, err := b.migrate(); err != nil {
		t.Fatalf("migrate after a restored failure: %v\n%s", err, out)
	}
}

func TestMigrateBackAndAgain(t *testing.T) {
	b := newMigBox(t)
	if out, err := b.migrate(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// a dry --back changes nothing
	ran := len(b.f.ran)
	out, err := b.migrate(func(mo *MigrateOptions) { mo.Back, mo.DryRun = true, true })
	if err != nil || len(b.f.ran) != ran || !strings.Contains(out, "dry run: nothing was changed") {
		t.Fatalf("dry --back: %v %v\n%s", err, b.f.ran[ran:], out)
	}
	out, err = b.migrate(func(mo *MigrateOptions) { mo.Back = true })
	if err != nil {
		t.Fatalf("--back: %v\n%s", err, out)
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("after --back, running: %s", b.runningNames())
	}
	if b.installedUp() {
		t.Error("the installed stack is still up")
	}
	for _, r := range b.f.ran[ran:] {
		if strings.Contains(r, "volume rm") || strings.Contains(r, " -v") || strings.Contains(r, "--volumes") {
			t.Errorf("--back removed data: %s", r)
		}
	}
	if _, err := os.Stat(b.o.receiptPath()); err == nil {
		t.Error("--back left the receipt in place")
	}
	if k := DetectKind(b.o.DataDir, b.from); k.Kind != KindCheckout {
		t.Errorf("after --back the box is %s", k.Kind)
	}
	if !strings.Contains(out, "sudo systemctl enable --now stacks-backup.timer") {
		t.Errorf("--back does not print the system unit's command:\n%s", out)
	}
	// a failed migrate after --back leaves the receipt --back put aside as it was
	aside, _ := os.ReadFile(b.mo.asideReceipt())
	b.upFail = 1
	if out, err := b.migrate(); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Fatalf("forced failure after --back: %v\n%s", err, out)
	}
	if now, _ := os.ReadFile(b.mo.asideReceipt()); !bytes.Equal(now, aside) {
		t.Errorf("the aside receipt changed:\n%s\n%s", aside, now)
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("after the forced failure, running: %s", b.runningNames())
	}
	// and again: the receipt comes back, the install resumes
	out, err = b.migrate()
	if err != nil {
		t.Fatalf("migrate again: %v\n%s", err, out)
	}
	if r := b.receipt(); r.MigratedFrom != b.from {
		t.Errorf("receipt after migrating again: %+v", r)
	}
}

func TestMigrateRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(b *migBox, mo *MigrateOptions)
		want string
	}{
		"dirty": {func(b *migBox, _ *MigrateOptions) { b.dirty = " M justfile\n" }, "1 local change(s)"},
		"pending": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, filepath.Join(b.home, ".local/state/bothy/updates/spool/req-1.json"), "{}", 0o600)
		}, "updater is busy"},
		"ambiguous": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, b.o.receiptPath(), `{"schema":2,"status":"complete","mode":"full"}`, 0o644)
		}, "ambiguous"},
		"updater unit": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, filepath.Join(b.mo.SystemUnitDir, "bothy-updater.service"), "ExecStart="+b.from+"/x\n", 0o644)
			writeFile(t, filepath.Join(b.mo.SystemUnitDir, "bothy-updater.path"), "[Path]\n", 0o644)
			b.sysUnits["bothy-updater.path"] = "enabled"
		}, "sudo systemctl disable --now bothy-updater.path"},
		"no box ip": {func(b *migBox, _ *MigrateOptions) {
			env, _ := os.ReadFile(filepath.Join(b.from, ".env"))
			writeFile(t, filepath.Join(b.from, ".env"), strings.Replace(string(env), "BOX_IP=192.0.2.10\n", "", 1), 0o600)
		}, "BOX_IP is not in the checkout's .env: pass --box-ip"},
		"other master key": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, filepath.Join(b.o.ConfigDir, "secrets", "master.key"), string(EncodeMasterKey(bytes.Repeat([]byte{9}, 32))), 0o600)
		}, "different master key"},
		"held secret differs": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, filepath.Join(b.o.ConfigDir, "secrets", "GRAFANA_PASSWORD"), "xxxxsomethingelsexxxxxxx", 0o600)
		}, "GRAFANA_PASSWORD differs"},
		"corrupt master key": {func(b *migBox, _ *MigrateOptions) {
			writeFile(t, filepath.Join(b.home, ".config", "bothy", "key", "master.key"), "not a key\n", 0o600)
		}, "is not a valid master key"},
		"nothing runs": {func(b *migBox, _ *MigrateOptions) {
			for _, c := range b.cs {
				c.State = "exited"
			}
		}, "no container of the checkout is running"},
		// #541: on the live box the kubelet token is 600 and owned by uid 65534
		"unreadable state": {func(b *migBox, _ *MigrateOptions) {
			if err := os.Chmod(filepath.Join(b.from, "monitoring", "kube-auth", "token"), 0); err != nil {
				t.Fatal(err)
			}
		}, "kube-auth/token (permission denied): the copy of BOTHY_MONITORING_SECRETS would fail after the checkout has stopped. Make it yours first, for example `sudo chown \"$USER\""},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "unreadable state" && os.Geteuid() == 0 {
				t.Skip("root reads a mode-0 file")
			}
			b := newMigBox(t)
			mo := b.mo
			tc.set(b, &mo)
			b.mo = mo
			before := treeState(t, b.from, filepath.Dir(b.o.DataDir))
			out, err := b.migrate()
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want a refusal naming %q, got %v\n%s", tc.want, err, out)
			}
			for _, r := range b.f.ran {
				if strings.HasPrefix(r, "docker stop") || strings.Contains(r, " up -d ") {
					t.Errorf("a refused migrate ran %s", r)
				}
			}
			if treeState(t, b.from, filepath.Dir(b.o.DataDir)) != before {
				t.Error("a refused migrate changed a file")
			}
		})
	}
}

func TestMigrateWithoutClusterAndWithHost(t *testing.T) {
	b := newMigBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	out, err := b.migrate(func(mo *MigrateOptions) { mo.WithoutCluster, mo.WithHost = true, true })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r := b.receipt()
	if contains(r.Modules, "cluster") {
		t.Error("--without-cluster carried the cluster")
	}
	uu := b.mo.UserUnitDir
	if _, mine := ours(filepath.Join(uu, "bothy-collector.timer")); !mine {
		t.Error("the host layer's collector timer is not ours")
	}
	moved := filepath.Join(b.mo.dir(), "units", "bothy-collector.service")
	if bb, err := os.ReadFile(moved); err != nil || !strings.Contains(string(bb), b.from) {
		t.Errorf("the checkout's collector unit was not kept aside: %v", err)
	}
	out, err = b.migrate(func(mo *MigrateOptions) { mo.Back = true })
	if err != nil {
		t.Fatalf("--back: %v\n%s", err, out)
	}
	if bb, err := os.ReadFile(filepath.Join(uu, "bothy-collector.service")); err != nil || !strings.Contains(string(bb), b.from) {
		t.Errorf("--back did not put the checkout's unit back: %v", err)
	}
	if b.userUnits["bothy-collector.timer"] != "enabled" {
		t.Errorf("collector timer after --back: %s", b.userUnits["bothy-collector.timer"])
	}
}

func TestSysHostAllowsOnlyMigratesShapes(t *testing.T) {
	jf, wd := "/srv/box/stacks/justfile", "/srv/box/stacks"
	for _, ok := range [][]string{
		{"git", "-C", wd, "status", "--porcelain"},
		{"just", "--justfile", jf, "--working-directory", wd, "backup"},
		{"just", "--justfile", jf, "--working-directory", wd, "up-auth"},
		{"env", "BOTHY_UP_NO_BUILD=1", "BOTHY_IMAGE_TAG=abc123", "just", "--justfile", jf, "--working-directory", wd, "up-apps"},
		{"kubectl", "--context", "thales-scc", "get", "namespaces", "-o", "name"},
	} {
		if !allowedCommand(ok[0], ok[1:]) {
			t.Errorf("refused %v", ok)
		}
	}
	for _, bad := range [][]string{
		{"git", "-C", wd, "pull"},
		{"git", "-C", "rel", "status", "--porcelain"},
		{"just", "--justfile", jf, "--working-directory", wd, "nuke"},
		{"just", "--justfile", jf, "--working-directory", "/elsewhere", "backup"},
		{"just", "--justfile", "/x/Makefile", "--working-directory", "/x", "backup"},
		{"just", "backup"},
		{"env", "BOTHY_UP_NO_BUILD=1", "BOTHY_IMAGE_TAG=abc;rm", "just", "--justfile", jf, "--working-directory", wd, "up-apps"},
		{"env", "BOTHY_UP_NO_BUILD=1", "BOTHY_IMAGE_TAG=abc", "just", "--justfile", jf, "--working-directory", wd, "backup"},
		{"env", "PATH=/tmp", "sh"},
		{"sudo", "systemctl", "disable", "--now", "x"},
		{"kubectl", "--context", "thales-scc", "delete", "namespace", "thales-dev"},
		{"kubectl", "--context", "x;y", "get", "namespaces", "-o", "name"},
		{"kubectl", "get", "namespaces"},
		{"kubectl", "--context", "thales-scc", "get", "secrets", "-o", "name"},
	} {
		if allowedCommand(bad[0], bad[1:]) {
			t.Errorf("allowed %v", bad)
		}
	}
}

func TestTreeDigestNotices(t *testing.T) {
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "a", "f"), "1", 0o600)
	h1, n, err := treeDigest(d, nil)
	if err != nil || n != 1 {
		t.Fatal(err, n)
	}
	_ = os.Chmod(filepath.Join(d, "a", "f"), 0o644)
	h2, _, _ := treeDigest(d, nil)
	writeFile(t, filepath.Join(d, "a", "f"), "2", 0o644)
	h3, _, _ := treeDigest(d, nil)
	if h1 == h2 || h2 == h3 {
		t.Error("a mode or content change does not change the digest")
	}
	s := sha256.Sum256([]byte("2"))
	if h, _, _ := treeDigest(filepath.Join(d, "a", "f"), nil); h != hex.EncodeToString(s[:]) {
		t.Error("a single file's digest is not its sha256")
	}
}

func TestMigrateBindsTheNotesAndBackLeavesThem(t *testing.T) {
	b := newMigBox(t)
	b.freshBackup()
	notes := filepath.Join(b.home, "claude-notes")
	before := treeState(t, notes)
	if out, err := b.migrate(); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	r, _ := readReceipt(b.mo.receiptPath())
	if r == nil || r.Inputs["NOTES_DIR"] != notes {
		t.Fatalf("receipt inputs: %+v", r)
	}
	b.mo.Back = true
	out, err := b.migrate()
	if err != nil {
		t.Fatalf("back: %v\n%s", err, out)
	}
	if !strings.Contains(out, "the notes folder "+notes+": nothing to do") {
		t.Errorf("back does not say it leaves the notes:\n%s", out)
	}
	if after := treeState(t, notes); after != before {
		t.Errorf("the notes folder changed across migrate and back")
	}
}

func TestMigrateNotesDirFlagWinsAndBadPathRefuses(t *testing.T) {
	b := newMigBox(t)
	other := filepath.Join(b.home, "elsewhere-notes")
	writeFile(t, filepath.Join(other, "n.md"), "x\n", 0o644)
	b.mo.Inputs = map[string]string{"NOTES_DIR": other}
	b.mo.DryRun = true
	out, err := b.migrate()
	if err != nil || !strings.Contains(out, "bind       notes                    "+other) || !strings.Contains(out, "NOTES_DIR      from --notes-dir") {
		t.Fatalf("--notes-dir: %v\n%s", err, out)
	}
	odd := filepath.Join(b.home, "a:b")
	writeFile(t, filepath.Join(odd, "n.md"), "x\n", 0o644)
	b.mo.Inputs = map[string]string{"NOTES_DIR": odd}
	if out, err := b.migrate(); err == nil || !strings.Contains(out, "has a character a Compose bind cannot carry") {
		t.Fatalf("a path with ':' must refuse: %v\n%s", err, out)
	}
}

func TestCheckInputDirectory(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "file")
	writeFile(t, f, "x", 0o644)
	for v, ok := range map[string]bool{d: true, "relative/dir": false, d + "/": false, d + "/../x": false, "/": false, f: false,
		filepath.Join(d, "missing"): false, d + "/a$b": false, d + "/a,b": false} {
		if err := CheckInput("directory", v); (err == nil) != ok {
			t.Errorf("CheckInput(directory, %q) = %v, want ok=%v", v, err, ok)
		}
	}
}

// #576: the checkout's kube scope is read from its kube catalog, never
// hard-coded; a missing or invalid one leaves the optional input unset.
func TestCheckoutNamespaces(t *testing.T) {
	dir := t.TempDir()
	checkoutNamespaces := func(d string) string { return readCheckoutCatalog(d).namespaces() }
	if got := checkoutNamespaces(dir); got != "" {
		t.Errorf("no catalog: %q", got)
	}
	f := filepath.Join(dir, filepath.FromSlash(kubeCatalogFile))
	for body, want := range map[string]string{
		`{"namespaces": ["app-dev", "app-qa"]}`:  "app-dev,app-qa",
		`{"namespaces": []}`:                     "",
		`{"namespaces": ["kube-system"]}`:        "",
		`{"namespaces": ["app-dev", "app-dev"]}`: "",
		`{"namespaces": ["App"]}`:                "",
		`not json`:                               "",
		`{"actions": []}`:                        "",
	} {
		writeFile(t, f, body, 0o644)
		if got := checkoutNamespaces(dir); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
	// the real checkout's catalog is a valid value (the dev box's scope)
	if got := checkoutNamespaces(filepath.Join("..", "..", "..")); got != "thales-dev,thales-pre-prod" {
		t.Errorf("this repository's kube catalog: %q", got)
	}
}

// #582: the checkout's editable ConfigMap is its catalog's ONE name; none,
// several or an invalid one leaves the optional input unset.
func TestCheckoutConfigMap(t *testing.T) {
	dir := t.TempDir()
	if got := readCheckoutCatalog(dir).configmap(); got != "" {
		t.Errorf("no catalog: %q", got)
	}
	f := filepath.Join(dir, filepath.FromSlash(kubeCatalogFile))
	for body, want := range map[string]string{
		`{"configmaps": ["app-config"]}`:       "app-config",
		`{"configmaps": []}`:                   "",
		`{"configmaps": ["one", "two"]}`:       "",
		`{"configmaps": ["Bad_Name"]}`:         "",
		`{"configmaps": ["kube-root-ca.crt"]}`: "",
		`{"namespaces": ["app-dev"]}`:          "",
		`not json`:                             "",
	} {
		writeFile(t, f, body, 0o644)
		if got := readCheckoutCatalog(dir).configmap(); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
	// the real checkout's catalog names the dev box's ConfigMap
	if got := readCheckoutCatalog(filepath.Join("..", "..", "..")).configmap(); got != "thales" {
		t.Errorf("this repository's kube catalog: %q", got)
	}
}

// #542 decision 1: the namespaces carried are the catalog's that the LIVE
// cluster has; a catalog namespace it lacks is a warning, not carried. A
// cluster that cannot be asked carries the catalog unchecked, saying so. A
// flag is carried as given, with a warning for what the cluster lacks.
func TestMigrateNamespacesFromTheLiveCluster(t *testing.T) {
	b := newMigBox(t)
	b.mo.DryRun = true
	out, err := b.migrate()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b.mo.Inputs["KUBE_NAMESPACES"] != "" {
		t.Fatalf("the caller's inputs changed")
	}
	if !strings.Contains(out, "KUBE_NAMESPACES from the checkout's kube catalog, as the cluster (context thales-scc) has them") ||
		!strings.Contains(out, "names thales-dev, which the cluster (context thales-scc) does not have: not carried (bothy-ops acts in thales-pre-prod)") {
		t.Errorf("live namespaces:\n%s", out)
	}
	if !slices.Contains(b.f.ran, "kubectl --context thales-scc get namespaces -o name") {
		t.Errorf("the cluster was not asked: %v", b.f.ran)
	}
	// the real run carries only what the cluster has
	b.mo.DryRun = false
	if out, err := b.migrate(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if env := readEnvFile(t, filepath.Join(b.o.stackDir(), ".env")); env["KUBE_NAMESPACES"] != "thales-pre-prod" {
		t.Errorf("KUBE_NAMESPACES in the installed .env: %q", env["KUBE_NAMESPACES"])
	}

	b = newMigBox(t)
	b.mo.DryRun, b.kubeErr = true, true
	if out, err := b.migrate(); err != nil || !strings.Contains(out, "could not be asked for its namespaces") || !strings.Contains(out, "unchecked") {
		t.Errorf("unreachable cluster: %v\n%s", err, out)
	}

	b = newMigBox(t)
	b.mo.DryRun = true
	b.mo.Inputs = map[string]string{"KUBE_NAMESPACES": "thales-dev,thales-pre-prod"}
	if out, err := b.migrate(); err != nil || !strings.Contains(out, "--cluster-namespaces names thales-dev, which the cluster") || !strings.Contains(out, "KUBE_NAMESPACES from --cluster-namespaces") {
		t.Errorf("a flag: %v\n%s", err, out)
	}
}

func readEnvFile(t *testing.T, p string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseEnvFile(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// #590: a master admin password changed in Keycloak is a refusal before
// anything stops (the dry run says it too), never a failed install after.
func TestMigrateRefusesAChangedKeycloakAdmin(t *testing.T) {
	b := newMigBox(t)
	b.kc.admin = "changed-in-keycloak"
	for _, dry := range []bool{true, false} {
		b.mo.DryRun = dry
		out, err := b.migrate()
		if err == nil || !strings.Contains(out, "does not sign in with the checkout's DEV_LOGIN_PASSWORD") || !strings.Contains(out, "kcadm.sh set-password -r master --username admin") {
			t.Fatalf("dry=%v: want a refusal: %v\n%s", dry, err, out)
		}
		if strings.Contains(out, checkoutEnv["DEV_LOGIN_PASSWORD"]) {
			t.Errorf("printed the password")
		}
	}
	for _, r := range b.f.ran {
		if strings.HasPrefix(r, "docker stop") || strings.HasPrefix(r, "docker compose") {
			t.Errorf("ran %q before refusing", r)
		}
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("the checkout changed: %s", b.runningNames())
	}
	// the right password: the check passes and says so
	b.kc.admin = checkoutEnv["DEV_LOGIN_PASSWORD"]
	b.mo.DryRun = true
	if out, err := b.migrate(); err != nil || !strings.Contains(out, `the master admin "admin" signs in with DEV_LOGIN_PASSWORD`) {
		t.Errorf("admin ok: %v\n%s", err, out)
	}
	// a Keycloak that does not answer is a refusal too
	b.mo.HTTPDo = func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("connection refused") }
	if out, err := b.migrate(); err == nil || !strings.Contains(out, "did not answer a sign-in check") {
		t.Errorf("no answer: %v\n%s", err, out)
	}
}

// #587/#588: with --host the host layer gets the groups whose units do the
// checkout units' jobs (the updater's system units are DISABLED by then, as
// the refusal demands), the cluster profile from the carried overlay, and the
// checkout's BOTHY_BACKUP_MIRROR; --back keeps host.json, so they are
// remembered.
func TestMigrateHostGroupsAndMirror(t *testing.T) {
	b := newMigBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	mirror := filepath.Join(b.home, "mirror")
	f, err := os.OpenFile(filepath.Join(b.from, ".env"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, "BOTHY_BACKUP_MIRROR=%s\n", mirror)
	f.Close()
	sys := b.mo.SystemUnitDir
	writeFile(t, filepath.Join(sys, "bothy-updater.path"), "[Path]\nPathChanged="+b.from+"/x\n", 0o644)
	writeFile(t, filepath.Join(sys, "bothy-updater.service"), "[Service]\nExecStart="+b.from+"/apps/bothy-ops/updater/run.sh\n", 0o644)
	writeFile(t, filepath.Join(sys, "minikube.service"), "[Service]\nExecStartPost=/bin/bash "+b.from+"/scripts/minikube-node-ip.sh\n", 0o644)
	b.sysUnits["bothy-updater.path"], b.sysUnits["bothy-updater.service"], b.sysUnits["minikube.service"] = "disabled", "static", "enabled"

	b.mo.DryRun = true
	out, err := b.migrate(func(mo *MigrateOptions) { mo.WithHost = true })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"group updater  for bothy-updater.path, bothy-updater.service", "group cluster  for minikube.service, profile thales-scc",
		"backup mirror " + mirror + " (from the checkout's .env)"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "left in the checkout): BOTHY_BACKUP_MIRROR") {
		t.Errorf("the mirror is said to be left behind:\n%s", out)
	}
	// #541 final rehearsal: "not migrated / unsupported" said the mirror stops while it was carried.
	if strings.Contains(out, ".env BOTHY_BACKUP_MIRROR:") {
		t.Errorf("the mirror is listed as lost although --host carries it:\n%s", out)
	}

	b.mo.DryRun = false
	if out, err := b.migrate(func(mo *MigrateOptions) { mo.WithHost = true }); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	hs, err := readHostState(b.mo.HostOptions)
	if err != nil || hs == nil {
		t.Fatalf("host.json: %v", err)
	}
	if strings.Join(hs.Groups, ",") != "core,cluster,updater" || hs.ClusterProfile != "thales-scc" || hs.BackupMirror != mirror {
		t.Errorf("host.json: %+v", hs)
	}
	env := readEnvFile(t, filepath.Join(b.o.hostDir(), "host.env"))
	if env["BOTHY_BACKUP_MIRROR"] != mirror || env["BOTHY_COLLECTOR_K8S_CONTEXT"] != "thales-scc" {
		t.Errorf("host.env: %v", env)
	}
	for _, u := range []string{"bothy-updater.path", "bothy-updates-discover.timer", "bothy-inventory.timer", "bothy-cluster-auth.timer"} {
		if _, mine := ours(filepath.Join(b.mo.UserUnitDir, u)); !mine {
			t.Errorf("%s was not installed", u)
		}
	}
	if out, err := b.migrate(func(mo *MigrateOptions) { mo.Back = true }); err != nil {
		t.Fatalf("--back: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(b.mo.UserUnitDir, "bothy-cluster-auth.timer")); err == nil {
		t.Error("--back left the host layer's cluster unit")
	}
	// again: a mirror given as a flag wins over the remembered one
	other := filepath.Join(b.home, "other-mirror")
	if out, err := b.migrate(func(mo *MigrateOptions) { mo.WithHost, mo.BackupMirror, mo.BackupMirrorSet = true, other, true }); err != nil {
		t.Fatalf("again: %v\n%s", err, out)
	}
	if hs, _ := readHostState(b.mo.HostOptions); hs == nil || hs.BackupMirror != other || !contains(hs.Groups, HostUpdater) {
		t.Errorf("again: %+v", hs)
	}
}

// #589: the dry run names what the migrated box would lose, with the
// consequence - the Settings admin pages (now carried), the OCI data sources
// (one command after), each closed port's users, and the .env keys left behind.
func TestMigrateDryRunNamesWhatIsLost(t *testing.T) {
	b := newMigBox(t)
	f, err := os.OpenFile(filepath.Join(b.from, ".env"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("GF_SMTP_HOST=smtp.example.org\nOCI_NODE=192.0.2.20\nBOTHY_BACKUP_MIRROR=/mnt/mirror\n")
	f.Close()
	oci := filepath.Join(b.from, "monitoring", "oci-auth.env")
	writeFile(t, oci, "OCI_K8S_SERVER=https://192.0.2.20:6443\nOCI_K8S_TOKEN=xxxxocitokenxxxxxxxxxxxx\nOCI_K8S_CA=\"-----BEGIN CERTIFICATE-----\\nQUJDRA==\\n-----END CERTIFICATE-----\\n\"\n", 0o600)
	out, err := b.migrate(func(mo *MigrateOptions) { mo.DryRun = true })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"Settings > Users & roles, Credentials, Backups and Audit: carried (settings-admin), behind the operator role",
		"inventory timer (core: any --host)",
		"Grafana's OCI data sources (OCI Prometheus, OCI Loki, OCI Tempo): carried (oci-sources)",
		"imported from " + oci,
		"OCI_K8S_TOKEN", "OCI_K8S_CA",
		"plus oci-sources,cluster",
		"8100  bothy-files            -> closed",
		"        used by: the Files sandbox origin",
		"close: anything on this machine that used them loses them",
		".env GF_SMTP_HOST: Grafana's mail (alert e-mail) stops",
		".env BOTHY_BACKUP_MIRROR: the backups' second copy",
		"keycloak-init reads it from the adopted realm",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "xxxxocitoken") || strings.Contains(out, "QUJDRA") || strings.Contains(out, "5432  postgres               -> closed") {
		t.Errorf("the dry run printed the OCI token or CA, or called the loopback Postgres port closed\n%s", out)
	}
	if strings.Contains(out, ".env OCI_NODE:") {
		t.Errorf("OCI_NODE is carried as an input now\n%s", out)
	}
}

// Without OCI_NODE the OCI file is not carried, and the dry run says what to run.
func TestMigrateDryRunOCINeedsTheNode(t *testing.T) {
	b := newMigBox(t)
	oci := filepath.Join(b.from, "monitoring", "oci-auth.env")
	writeFile(t, oci, "OCI_K8S_TOKEN=xxxxocitokenxxxxxxxxxxxx\n", 0o600)
	out, err := b.migrate(func(mo *MigrateOptions) { mo.DryRun = true })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "OCI Tempo): NOT carried - .env has no OCI_NODE") || !strings.Contains(out, "--import-env "+oci) || strings.Contains(out, "oci-sources,") || strings.Contains(out, ",oci-sources") {
		t.Errorf("want the OCI line NOT carried, with the command\n%s", out)
	}
}
