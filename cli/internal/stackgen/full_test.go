package stackgen

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// #535: `full` ("Basecamp") on the real repo. The committed stack/full/ is
// held by the drift test (Generate == the embedded copy); this pins what the
// set must BE, and the routes as a reviewable golden.
func TestFullStack(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	def, err := ms.DefaultSet("full")
	if err != nil {
		t.Fatal(err)
	}
	std, _ := ms.DefaultSet("standard")
	for _, m := range append(std, "postgres", "sso", "dashboards", "k8s-ui") {
		if !containsStr(def, m) {
			t.Errorf("full's default set %v lacks %s", def, m)
		}
	}
	if containsStr(def, "traces") || containsStr(def, "cluster") {
		t.Errorf("full carries a module that is not built: %v", def)
	}
	set, err := GenSet(fsys, ms, "full", def)
	if err != nil {
		t.Fatal(err)
	}
	m := set.Meta
	mem := 0
	for _, mm := range m.Modules {
		mem += mm.MemMiB
	}
	if mem != 5568 || m.ReserveMiB != 512 {
		t.Errorf("full: %d MiB of limits + %d reserve, want 5568 + 512 (the budget question on #535)", mem, m.ReserveMiB)
	}
	// host access: exactly standard's four reviewed rows; full adds none
	var ha []string
	for _, h := range m.HostAccess {
		ha = append(ha, h.Service)
	}
	sort.Strings(ha)
	if strings.Join(ha, ",") != "alloy,cadvisor,socket-read,socket-write" {
		t.Errorf("host access: %v", ha)
	}
	// published: the portal first, then the three module ports at their defaults
	var pub []string
	for _, p := range m.Publish {
		pub = append(pub, p.Service)
	}
	if strings.Join(pub, ",") != "traefik,grafana,oauth2-proxy-headlamp,postgres,keycloak" {
		t.Errorf("publish rows: %v", pub)
	}
	// Postgres for this machine's tools (#596): loopback only, never --bind
	for _, p := range m.Publish {
		if (p.Service == "postgres") != p.Loopback {
			t.Errorf("publish row %+v: only postgres is loopback-only", p)
		}
	}
	if c := string(set.Compose); !strings.Contains(c, "      - 127.0.0.1:${BOTHY_POSTGRES_PORT:-5432}:5432\n") ||
		strings.Contains(c, "${BOTHY_BIND:-127.0.0.1}:${BOTHY_POSTGRES_PORT") || strings.Contains(c, "      - 0.0.0.0:") {
		t.Error("full must publish postgres on 127.0.0.1:5432 only")
	}
	// devnet is this box's network, adopted: external, never removed by compose down
	if strings.Join(m.KeptNetworks, ",") != "devnet" || !strings.Contains(string(set.Compose), "  devnet:\n    external: true\n    name: devnet\n") {
		t.Errorf("devnet is not kept as an external network: %v", m.KeptNetworks)
	}
	vols := map[string]bool{}
	for _, v := range m.Volumes {
		if !v.Adopted {
			t.Errorf("volume %s is not adopted by name", v.Name)
		}
		vols[v.Name] = true
	}
	for _, v := range []string{"postgres_postgres_data", "monitoring_grafana_data", "monitoring_victoriametrics_data", "monitoring_loki_data", "monitoring_alloy_data"} {
		if !vols[v] {
			t.Errorf("volume %s is not in full", v)
		}
	}
	// the secrets are the dev box's .env names (scripts/bootstrap.sh), so --import-env maps 1:1
	var sec []string
	for _, s := range m.Secrets {
		sec = append(sec, s.Name+":"+s.Kind)
	}
	if got := strings.Join(sec, ","); got != "DEV_LOGIN_PASSWORD:password,GRAFANA_PASSWORD:password,HEADLAMP_OAUTH2_CLIENT_SECRET:hex32,HEADLAMP_OAUTH2_COOKIE_SECRET:cookie,"+
		"KEYCLOAK_DB_PASSWORD:password,KEYCLOAK_OAUTH2_CLIENT_SECRET:hex32,OAUTH2_COOKIE_SECRET:cookie,POSTGRES_PASSWORD:password" {
		t.Errorf("secrets: %s", got)
	}
	boot, err := os.ReadFile(repoRoot + "/scripts/lib/bootstrap-keys.sh")
	if err != nil {
		t.Fatal(err)
	}
	envEx, _ := os.ReadFile(repoRoot + "/.env.example")
	for _, s := range m.Secrets {
		if !strings.Contains(string(boot), s.Name) && !strings.Contains(string(envEx), s.Name+"=") {
			t.Errorf("secret %s is neither a bootstrap key nor in .env.example: an import of a checkout's .env would not map", s.Name)
		}
	}
	// inputs: no default from any machine (#323)
	var in []string
	for _, i := range m.Inputs {
		in = append(in, i.Name+":"+i.Flag+":"+map[bool]string{true: "required", false: "optional"}[i.Required])
	}
	if got := strings.Join(in, ","); got != "BOX_IP:box-ip:required,DEV_LOGIN_USER:login-email:required,KUBE_CONTEXT:kube-context:optional,NOTES_DIR:notes-dir:optional" {
		t.Errorf("inputs: %s", got)
	}
	if strings.Contains(string(set.Compose), "100.") || strings.Contains(string(set.Compose), "thales-scc") {
		t.Error("full's compose carries this box's address or its minikube network")
	}
	// the two one-shot jobs
	var jobs []string
	for _, s := range m.Services {
		if s.Job {
			jobs = append(jobs, s.Name)
		}
	}
	if strings.Join(jobs, ",") != "keycloak-db-init,keycloak-init" {
		t.Errorf("jobs: %v", jobs)
	}
	// with the login in the set, nothing serves data unauthenticated
	for _, mm := range m.Modules {
		if mm.UnauthenticatedRead {
			t.Errorf("full: %s is still unauthenticated_read", mm.Name)
		}
		if (mm.Name == "metrics" || mm.Name == "logs") != mm.LoginGated {
			t.Errorf("full: %s login_gated=%v", mm.Name, mm.LoginGated)
		}
	}
	for _, hr := range m.Verify.HTTP {
		want := strings.HasPrefix(hr.Path, "/-/api/prom/") || strings.HasPrefix(hr.Path, "/-/api/loki/") || hr.Path == "/-/api/files/write" || hr.Path == "/-/api/admin/users"
		if hr.BehindLogin != want {
			t.Errorf("health %s behind_login=%v", hr.Path, hr.BehindLogin)
		}
	}
	// the routes standard had to omit, behind the login's gates; nothing ungated reaches ops or settings
	for _, f := range []string{"auth.yml", "bothy-gates.yml", "bothy-ops.yml", "bothy-updates.yml", "bothy-settings.yml", "bothy-files-write.yml", "bothy-admin.yml"} {
		if _, ok := set.Files["traefik/dynamic/"+f]; !ok {
			t.Errorf("full's edge lacks %s", f)
		}
	}
	checkGatedBackends(t, set, "bothy-ops", "bothy-settings", "bothy-files", "victoriametrics", "loki")
	checkGolden(t, "full-routes.golden.yml", set.Files["traefik/dynamic/routes.yml"])
	checkGolden(t, "full-files-write.golden.yml", set.Files["traefik/dynamic/bothy-files-write.yml"])
	checkFilesWritable(t, set)
	checkSettingsAdmin(t, set)
}

// checkSettingsAdmin (#596): Settings > Users, Credentials, Backups and Audit
// are routed exactly as the dev box's bothy-admin.yml routes them - GET only,
// one exact Path each, after the identity strip, behind the dev box's own gate
// (sso-operator); keycloak-init makes the admin client as the installing user and
// runs the repo's own command unchanged; bothy-ops reads its secret and the
// notes editor's write log read-only.
func checkSettingsAdmin(t *testing.T, set *SetOut) {
	t.Helper()
	var doc struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string   `yaml:"rule"`
				Middlewares []string `yaml:"middlewares"`
				Service     string   `yaml:"service"`
			} `yaml:"routers"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(set.Files["traefik/dynamic/bothy-admin.yml"], &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.HTTP.Routers) != 4 {
		t.Errorf("admin routers: %v", doc.HTTP.Routers)
	}
	for _, ep := range []string{"users", "credentials", "backups", "audit"} {
		r := doc.HTTP.Routers["bothy-admin-"+ep]
		if r.Rule != "Path(`/-/api/admin/"+ep+"`) && Method(`GET`)" || r.Service != "bothy-admin" ||
			strings.Join(r.Middlewares, ",") != "bothy-admin-strip,admin-deidentify,sso-operator,sso-errors" {
			t.Errorf("admin router %s: %q %s %v", ep, r.Rule, r.Service, r.Middlewares)
		}
	}
	c := string(set.Compose)
	for _, must := range []string{
		"    entrypoint:\n      - /bin/bash\n      - /bothy-init/keycloak-init.sh\n",
		"    user: ${PUID:-1000}:${PGID:-1000}\n",
		"      - ./keycloak-init/admin-client:/admin-client:rw\n",
		"      - ./keycloak-init/admin-client:/admin-client:ro\n",
		"      - ./bothy-files/audit:/audit-files:ro\n",
		"      KEYCLOAK_SECRET_FILE: /admin-client/keycloak-admin-client-secret\n",
		"      KEYCLOAK_URL: http://keycloak:8080\n",
		"set -euo pipefail\n", // the repo's own keycloak-init command, still there
	} {
		if !strings.Contains(c, must) {
			t.Errorf("full's compose lacks %q", must)
		}
	}
	kci := c[strings.Index(c, "\n  keycloak-init:\n"):]
	kci = kci[:strings.Index(kci, "\n  loki:\n")]
	if !strings.Contains(kci, "    user: ${PUID:-1000}:${PGID:-1000}\n") {
		t.Error("keycloak-init must run as the installing user (the secret file is bothy-ops')")
	}
	// bothy-ops reaches Keycloak by name on a network holding the two of them
	// and nothing else: never devnet, never a published address
	var cd struct {
		Services map[string]struct {
			Networks []string `yaml:"networks"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(strings.NewReplacer("{{", "#", "}}", "#").Replace(c)), &cd); err != nil {
		t.Fatal(err)
	}
	var on []string
	for name, s := range cd.Services {
		for _, n := range s.Networks {
			if n == "bothy-kcadminnet" {
				on = append(on, name)
			}
		}
		if name == "bothy-ops" && slices.Contains(s.Networks, "devnet") {
			t.Error("bothy-ops must never join devnet")
		}
	}
	slices.Sort(on)
	if strings.Join(on, ",") != "bothy-ops,keycloak" {
		t.Errorf("bothy-kcadminnet holds %v, want bothy-ops and keycloak only", on)
	}
	if !strings.Contains(string(set.Files["keycloak-init/init/keycloak-init.sh"]), `default-client-scopes/$scope_id`) {
		t.Error("the bothy-admin client must carry kc-admin-api (Keycloak 26.8's admin audience, #598)")
	}
	if !strings.Contains(string(set.Files["keycloak-init/init/keycloak-init.sh"]), `bash -c "$1"`) {
		t.Error("the keycloak-init wrapper must run the repo's command unchanged first")
	}
}

// The installed admin routes are the dev box's file, gates included (parity).
func TestInstalledAdminRoutesTrackTheRepos(t *testing.T) {
	repo, err := os.ReadFile(repoRoot + "/edge/dynamic/bothy-admin.yml")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := os.ReadFile(repoRoot + "/stack/installed/traefik/bothy-admin.yml")
	if err != nil {
		t.Fatal(err)
	}
	body := func(b []byte) string { return string(b[strings.Index(string(b), "\nhttp:\n"):]) }
	if body(inst) != body(repo) {
		t.Error("stack/installed/traefik/bothy-admin.yml drifted from edge/dynamic/bothy-admin.yml")
	}
	if strings.Count(body(inst), "sso-operator, sso-errors]") != 4 {
		t.Error("every installed admin router must be behind the dev box's gate, sso-operator")
	}
}

// The installed OCI data sources are the dev box's three, verbatim.
func TestInstalledOCISourcesTrackTheRepos(t *testing.T) {
	repo, err := os.ReadFile(repoRoot + "/monitoring/provisioning/datasources/datasources.yml")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := os.ReadFile(repoRoot + "/stack/installed/grafana/oci-datasources.yml")
	if err != nil {
		t.Fatal(err)
	}
	from := func(b []byte) string { return string(b[strings.Index(string(b), "  - name: OCI Prometheus"):]) }
	if from(repo) != from(inst) {
		t.Error("stack/installed/grafana/oci-datasources.yml drifted from the dev box's OCI data sources")
	}
}

// checkFilesWritable (#580): in a set with the login, the notes are writable
// and the write routes are exactly /write and /delete, each behind the
// editor gate AFTER the identity-header strip; the undo net and the write
// log are real stack dirs in the backup set; nothing else of the dev box's
// write surface (config forms, raw, archive) is routed.
func checkFilesWritable(t *testing.T, set *SetOut) {
	t.Helper()
	c := string(set.Compose)
	for _, must := range []string{
		"${NOTES_DIR:-./bothy-files/notes}:/repos/notes:rw",
		"./bothy-files/trash:/var/lib/bothy/trash:rw",
		"./bothy-files/audit:/audit:rw",
		"POLICY_FILE: /etc/bothy-files/policy-write.toml",
	} {
		if !strings.Contains(c, must) {
			t.Errorf("full's compose lacks %q", must)
		}
	}
	if strings.Contains(c, "/repos/notes:ro") || strings.Contains(c, "      - /var/lib/bothy/trash\n") || strings.Contains(c, "      - /audit\n") {
		t.Error("full still mounts the notes read-only, or the undo net / write log on tmpfs")
	}
	pol := string(set.Files["bothy-files/policy/policy-write.toml"])
	if !strings.Contains(pol, "[roots.notes]\npath = \"/repos/notes\"\nwritable = true\n") || strings.Count(pol, "[roots.") != 1 {
		t.Error("the write policy must declare exactly one root, notes, writable = true")
	}
	var doc struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string   `yaml:"rule"`
				Middlewares []string `yaml:"middlewares"`
			} `yaml:"routers"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(set.Files["traefik/dynamic/bothy-files-write.yml"], &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"bothy-files-write": "Path(`/-/api/files/write`)", "bothy-files-delete": "Path(`/-/api/files/delete`)"}
	if len(doc.HTTP.Routers) != len(want) {
		t.Errorf("write routers: %v", doc.HTTP.Routers)
	}
	for n, rule := range want {
		r := doc.HTTP.Routers[n]
		if r.Rule != rule || strings.Join(r.Middlewares, ",") != "bothy-files-strip,files-deidentify,sso-editor,sso-errors" {
			t.Errorf("router %s: %q %v, want %q behind strip, deidentify, sso-editor, sso-errors", n, r.Rule, r.Middlewares, rule)
		}
	}
	for p, b := range set.Files {
		if strings.HasPrefix(p, "traefik/dynamic/") {
			for _, bad := range []string{"`/-/api/config", "`/-/api/files/raw`", "`/-/api/files/archive`"} {
				if strings.Contains(string(b), bad) {
					t.Errorf("%s routes %s (a rule, not a comment)", p, bad)
				}
			}
		}
	}
	backed := map[string]bool{}
	for _, b := range set.Meta.Backup {
		backed[b.Dir] = true
		// the notes follow --notes-dir: the backup reads the folder NOTES_DIR names
		if want := map[bool]string{true: "NOTES_DIR"}[b.Dir == "bothy-files/notes"]; b.Input != want {
			t.Errorf("backup row %s: input %q, want %q", b.Dir, b.Input, want)
		}
	}
	for _, d := range []string{"bothy-files/notes", "bothy-files/trash", "bothy-files/audit"} {
		if !backed[d] {
			t.Errorf("%s is not in the backup set", d)
		}
	}
}

// checkGatedBackends: every router (generated or an edge file) that reaches one
// of these services has a forwardAuth middleware.
func checkGatedBackends(t *testing.T, set *SetOut, backends ...string) {
	t.Helper()
	routers, svcs, mws := map[string]any{}, map[string]any{}, map[string]any{}
	for p, b := range set.Files {
		if !strings.HasPrefix(p, "traefik/dynamic/") {
			continue
		}
		var doc struct {
			HTTP map[string]map[string]any `yaml:"http"`
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for k, v := range doc.HTTP["routers"] {
			routers[k] = v
		}
		for k, v := range doc.HTTP["services"] {
			svcs[k] = v
		}
		for k, v := range doc.HTTP["middlewares"] {
			mws[k] = v
		}
	}
	v := viewOf(routers, svcs, mws)
	for _, b := range backends {
		if !v.routed[b] {
			t.Errorf("no router reaches %s", b)
		}
		if v.open[b] {
			t.Errorf("a router reaches %s with no login", b)
		}
	}
}

// The subset proofs of #535: each full module joins mini and standard, and each
// non-core module leaves full (with what then stops being satisfied). Every
// result is a valid stack without the module's services. Removing the login
// takes its routes with it and makes logs and metrics unauthenticated again.
func TestFullModulesAddableAndRemovable(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	full, _ := ms.DefaultSet("full")
	for _, mode := range []string{"mini", "standard", "custom"} {
		base, _ := ms.DefaultSet(mode)
		for _, m := range full {
			if containsStr(base, m) {
				continue
			}
			if _, err := GenSet(fsys, ms, mode, append(append([]string{}, base...), m)); err != nil {
				t.Errorf("%s + %s: %v", mode, m, err)
			}
		}
	}
	for _, m := range full {
		if ms.Modules[m].Core {
			continue
		}
		t.Run("remove "+m+" from full", func(t *testing.T) {
			rest := withoutDependants(ms, full, m)
			set, err := GenSet(fsys, ms, "full", rest)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range ms.Modules[m].Services {
				if strings.Contains(string(set.Compose), "\n  "+s+":\n") {
					t.Errorf("full - %s still runs %s", m, s)
				}
			}
			if m == "sso" || m == "postgres" {
				for _, f := range []string{"auth.yml", "bothy-ops.yml", "bothy-settings.yml", "bothy-updates.yml", "bothy-gates.yml"} {
					if _, ok := set.Files["traefik/dynamic/"+f]; ok {
						t.Errorf("full - %s still ships %s", m, f)
					}
				}
				open := map[string]bool{}
				for _, mm := range set.Meta.Modules {
					open[mm.Name] = mm.UnauthenticatedRead
				}
				if !open["metrics"] || !open["logs"] {
					t.Errorf("full - %s: metrics/logs are not unauthenticated again: %v", m, open)
				}
			}
		})
	}
}

func withoutDependants(ms *Modes, set []string, m string) []string {
	rest := remove(set, m)
	for changed := true; changed; {
		changed = false
		for _, n := range rest {
			for _, r := range ms.Modules[n].Requires {
				if !anyIn(ms.candidates(r), toSet(rest)) {
					rest, changed = remove(rest, n), true
					break
				}
			}
			if changed {
				break
			}
		}
	}
	return rest
}

// Mode changes at generator level (#535 acceptance 3): mini -> standard -> full
// -> standard. Every data directory and volume a step had is either still
// mounted by the next or belongs to a module that left (whose data the
// installer keeps: it never deletes on remove); and coming back to standard
// gives exactly standard's generation, byte for byte.
func TestModeChangesKeepDataAndReturnByteIdentical(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	gen := func(mode string) *SetOut {
		def, err := ms.DefaultSet(mode)
		if err != nil {
			t.Fatal(err)
		}
		s, err := GenSet(fsys, ms, mode, def)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	mini, std, full, back := gen("mini"), gen("standard"), gen("full"), gen("standard")
	steps := []struct {
		name     string
		from, to *SetOut
	}{{"mini->standard", mini, std}, {"standard->full", std, full}, {"full->standard", full, back}}
	for _, st := range steps {
		toMods := map[string]bool{}
		for _, m := range st.to.Meta.Modules {
			toMods[m.Name] = true
		}
		toDirs := map[string]bool{}
		for _, d := range st.to.Meta.Mkdirs {
			toDirs[d] = true
		}
		toVols := map[string]bool{}
		for _, v := range st.to.Meta.Volumes {
			toVols[v.Name] = true
		}
		for _, mm := range st.from.Meta.Modules {
			if !toMods[mm.Name] {
				continue // left: its directories are kept on disk by the installer
			}
			for _, d := range mm.Mkdirs {
				if !toDirs[d] {
					t.Errorf("%s: module %s stays but its data dir %s is gone", st.name, mm.Name, d)
				}
			}
		}
		for _, v := range st.from.Meta.Volumes {
			if toMods[v.Module] && !toVols[v.Name] {
				t.Errorf("%s: volume %s of %s changed name", st.name, v.Name, v.Module)
			}
		}
	}
	if string(back.Compose) != string(std.Compose) || len(back.Files) != len(std.Files) {
		t.Error("full -> standard does not give standard's generation back")
	}
}

// The vocabulary #535 adds, on the made-up repo of vocab_test.go: a module
// gate, an edge file that joins only with a login, networks_add, inputs, a
// job, the Method-narrowed exact rule, and their refusals.
func TestLoginVocabulary(t *testing.T) {
	modes := vocabModes + `  login:
    compose: g/compose.yml
    services: [proxy, seed]
    memory_mib: 48
    requires: [e]
    provides: [sso]
    inputs:
      - {name: BOX_IP, flag: box-ip, kind: address, required: true, description: the address browsers use}
    edge_files: [{from: l/gates.yml}]
  reader:
    compose: g/compose.yml
    services: [reader]
    memory_mib: 16
    requires: [e]
    unauthenticated_read: true
    gate: {when: [sso], middlewares: [viewer]}
    edge_files: [{from: l/admin.yml, when: [sso]}]
    health: {http: [{path: "/-/read?q=1", contains: ok}]}
`
	files := map[string]string{
		"g/compose.yml": vocabFiles["g/compose.yml"] + `  proxy:
    image: reg/proxy:1` + sha("e") + `
    networks: [devnet]
    healthcheck: {test: [CMD, "true"]}
    deploy: {resources: {limits: {memory: 32m}}}
  seed:
    image: reg/proxy:1` + sha("e") + `
    restart: "no"
    networks: [socknet]
    deploy: {resources: {limits: {memory: 16m}}}
  reader:
    image: reg/reader:1` + sha("f") + `
    networks: [devnet]
    labels:
      - traefik.enable=true
      - traefik.http.services.reader.loadbalancer.server.port=80
      - traefik.http.routers.reader.rule=Path(` + "`/-/read`" + `)
      - traefik.http.routers.reader.priority=100
      - traefik.http.routers.reader.entrypoints=web
      - traefik.http.routers.reader.service=reader
    deploy: {resources: {limits: {memory: 16m}}}
`,
		"l/gates.yml": "http:\n  middlewares:\n    viewer:\n      forwardAuth:\n        address: http://proxy:4180/auth\n",
		"l/admin.yml": "http:\n  routers:\n    reader-admin:\n      rule: Path(`/-/read/admin`) && Method(`PUT`) || Path(`/-/read/admin`) && Method(`GET`)\n      priority: 110\n      entryPoints: [web]\n      service: reader\n      middlewares: [viewer]\n",
	}
	modes = strings.Replace(modes, "    overrides:\n      grafana:\n", "    overrides:\n      grafana:\n        networks_add: [socknet]\n", 1)
	// alone: the reader is open, has no admin route, its health is read as bytes
	alone, err := genVocab(t, modes, files, "g", "reader")
	if err != nil {
		t.Fatal(err)
	}
	if mm := metaOf(alone, "reader"); !mm.UnauthenticatedRead || mm.LoginGated {
		t.Errorf("reader without a login: %+v", mm)
	}
	if _, ok := alone.Files["edge/dynamic/admin.yml"]; ok {
		t.Error("an edge file with when: [sso] joined a set without sso")
	}
	if httpRow(alone, "/-/read?q=1").BehindLogin || len(alone.Meta.Inputs) != 0 {
		t.Errorf("reader alone: %+v %+v", alone.Meta.Verify.HTTP, alone.Meta.Inputs)
	}
	// with the login: the gate is appended, the admin file joins, the module is
	// login_gated, its health proves the gate, the seed is a job
	with, err := genVocab(t, modes, files, "g", "reader", "login")
	if err != nil {
		t.Fatal(err)
	}
	if mm := metaOf(with, "reader"); mm.UnauthenticatedRead || !mm.LoginGated {
		t.Errorf("reader behind the login: %+v", mm)
	}
	if !strings.Contains(string(with.Files["edge/dynamic/routes.yml"]), "      middlewares:\n        - viewer\n") {
		t.Errorf("the gate was not appended:\n%s", with.Files["edge/dynamic/routes.yml"])
	}
	if _, ok := with.Files["edge/dynamic/admin.yml"]; !ok {
		t.Error("the when: [sso] edge file did not join")
	}
	// networks_add: grafana joins socknet, which the seed job also uses, so it is kept for both
	var doc struct {
		Services map[string]struct {
			Networks []string `yaml:"networks"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(with.Compose, &doc); err != nil {
		t.Fatal(err)
	}
	if !containsStr(doc.Services["grafana"].Networks, "bothy-socknet") {
		t.Errorf("networks_add did not attach grafana to socknet: %v", doc.Services["grafana"].Networks)
	}
	if !httpRow(with, "/-/read?q=1").BehindLogin || httpRow(with, "/").BehindLogin || len(with.Meta.Inputs) != 1 || !with.Meta.Inputs[0].Required {
		t.Errorf("with login: %+v %+v", with.Meta.Verify.HTTP, with.Meta.Inputs)
	}
	for _, s := range with.Meta.Services {
		if (s.Name == "seed") != s.Job {
			t.Errorf("service %s job=%v", s.Name, s.Job)
		}
	}

	rep := func(old, new string) string {
		if !strings.Contains(modes, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(modes, old, new, 1)
	}
	withFile := func(name, body string) map[string]string {
		out := map[string]string{}
		for k, v := range files {
			out[k] = v
		}
		out[name] = body
		return out
	}
	cases := []struct {
		name, modes string
		files       map[string]string
		want        string
	}{
		{"networks_add of a network it has", rep("networks_add: [socknet]", "networks_add: [devnet]"), files, "already on it"},
		{"gate when names nothing", rep("gate: {when: [sso]", "gate: {when: [nobody]"), files, "neither a module nor provided"},
		{"gate without middlewares", rep("middlewares: [viewer]}", "middlewares: []}"), files, "needs when"},
		{"edge file when names nothing", rep("when: [sso]}]", "when: [nobody]}]"), files, "neither a module nor provided"},
		{"input of an unknown kind", rep("kind: address", "kind: url"), files, "is not one of"},
		{"input that is the installer's", rep("name: BOX_IP", "name: BOTHY_BOX"), files, "installer's own"},
		{"input that takes an installer flag", rep("flag: box-ip", "flag: bind"), files, "installer's own flags"},
		{"input without a description", rep("description: the address browsers use", "description: ''"), files, "needs a description"},
		{"Method alone", modes, withFile("l/admin.yml", strings.Replace(files["l/admin.yml"], "Path(`/-/read/admin`) && Method(`PUT`) || ", "Method(`PUT`) || ", 1)), "not an exact Path()"},
		{"a prefix narrowed by a method", modes, withFile("l/admin.yml", strings.Replace(files["l/admin.yml"], "Path(`/-/read/admin`) && Method(`PUT`)", "PathPrefix(`/-/read`) && Method(`PUT`)", 1)), "not an exact Path()"},
		{"a bytes row behind the login", rep("health: {http: [{path: \"/-/read?q=1\", contains: ok}]}", "health: {bytes: [{path: /-/read, service: reader, file: /x}]}"), files, "behind a login"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := genVocab(t, c.modes, c.files, "g", "reader", "login")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
		})
	}
}

func metaOf(s *SetOut, name string) ModuleMeta {
	for _, m := range s.Meta.Modules {
		if m.Name == name {
			return m
		}
	}
	return ModuleMeta{}
}

func httpRow(s *SetOut, p string) HTTPRow {
	for _, r := range s.Meta.Verify.HTTP {
		if r.Path == p {
			return r
		}
	}
	return HTTPRow{}
}

// The installed realm is the repo's, except that the Headlamp client is imported
// enabled with its secret from the .env (on the dev box a script does that). A
// role, a mapper or the oauth2-proxy client may not drift.
func TestInstalledRealmTracksTheRepos(t *testing.T) {
	read := func(p string) map[string]any {
		b, err := os.ReadFile(repoRoot + "/" + p)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		return v
	}
	repo, inst := read("auth/realm-devbox.json"), read("stack/installed/keycloak/realm-devbox.json")
	for i, r := range []map[string]any{repo, inst} {
		for _, c := range r["clients"].([]any) {
			cm := c.(map[string]any)
			if cm["clientId"] == "headlamp" {
				if i == 1 && (cm["enabled"] != true || cm["secret"] != "${DEVBOX_HEADLAMP_CLIENT_SECRET}") {
					t.Errorf("installed headlamp client: enabled=%v secret=%v", cm["enabled"], cm["secret"])
				}
				delete(cm, "enabled")
				delete(cm, "secret")
				delete(cm, "description")
			}
		}
	}
	a, _ := json.Marshal(repo)
	b, _ := json.Marshal(inst)
	if string(a) != string(b) {
		t.Error("stack/installed/keycloak/realm-devbox.json drifted from auth/realm-devbox.json beyond the headlamp client")
	}
}
