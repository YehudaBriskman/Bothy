package stackgen

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The generator proof of #534 on the real repo: every module of standard's
// default set can be added to mini, and removed from standard (with whatever
// depends on it), and each result is a valid stack that no longer runs it.
func TestStandardModulesAddableToMiniAndRemovableFromStandard(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	std, err := ms.DefaultSet("standard")
	if err != nil {
		t.Fatal(err)
	}
	mini, err := ms.DefaultSet("mini")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"metrics", "logs", "ops", "settings", "socket-proxy", "node-metrics", "files", "web", "edge"} {
		if !containsStr(std, want) {
			t.Errorf("standard's default set %v lacks %s", std, want)
		}
	}
	for _, m := range std {
		if containsStr(mini, m) {
			continue
		}
		t.Run("add "+m+" to mini", func(t *testing.T) {
			set, err := GenSet(fsys, ms, "mini", append(append([]string{}, mini...), m))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range ms.Modules[m].Services {
				if !strings.Contains(string(set.Compose), "\n  "+s+":\n") {
					t.Errorf("mini + %s does not run %s", m, s)
				}
			}
		})
	}
	for _, m := range std {
		if ms.Modules[m].Core {
			continue
		}
		t.Run("remove "+m+" from standard", func(t *testing.T) {
			// the module and, transitively, whatever stops being satisfied
			rest := remove(std, m)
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
			set, err := GenSet(fsys, ms, "standard", rest)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range ms.Modules[m].Services {
				if strings.Contains(string(set.Compose), "\n  "+s+":\n") {
					t.Errorf("standard - %s still runs %s", m, s)
				}
			}
			for _, h := range set.Meta.HostAccess {
				if h.Module == m {
					t.Errorf("standard - %s still grants %s host access", m, h.Service)
				}
			}
		})
	}
}

// What standard is, read from the generated stack: the budget, the reviewed
// host access (decision 2 of #530) and nothing else, no published port but the
// portal's, the adopted volume names (decision 5), and what a backup reads.
func TestStandardStack(t *testing.T) {
	out, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	var meta Meta
	if err := json.Unmarshal(out["stack/standard/stack.json"], &meta); err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, s := range meta.Services {
		sum += s.MemMiB
	}
	if meta.Title != "Bothy" || meta.Project != "bothy" || sum != 2048 || sum+meta.ReserveMiB != 3072 {
		t.Errorf("standard: title %q project %q limits %d reserve %d (the gate must be the 3 GB budget)", meta.Title, meta.Project, sum, meta.ReserveMiB)
	}
	var ha []string
	for _, h := range meta.HostAccess {
		ha = append(ha, h.Module+"/"+h.Service)
	}
	sort.Strings(ha)
	if strings.Join(ha, ",") != "logs/alloy,metrics/cadvisor,socket-proxy/socket-read,socket-proxy/socket-write" {
		t.Errorf("host access: %v", ha)
	}
	if len(meta.Publish) != 1 || meta.Publish[0].Service != "traefik" {
		t.Errorf("publish: %+v", meta.Publish)
	}
	var vols []string
	for _, v := range meta.Volumes {
		vols = append(vols, v.Name)
		if !v.Adopted {
			t.Errorf("volume %s is not adopted by name", v.Name)
		}
	}
	if strings.Join(vols, ",") != "monitoring_alloy_data,monitoring_loki_data,monitoring_victoriametrics_data" {
		t.Errorf("volumes: %v", vols)
	}
	var bk []string
	for _, b := range meta.Backup {
		bk = append(bk, b.Module+":"+b.Volume+b.Dir)
	}
	if strings.Join(bk, ",") != "files:bothy-files/notes,logs:monitoring_loki_data,logs:monitoring_alloy_data,metrics:monitoring_victoriametrics_data,ops:bothy-ops/audit,settings:bothy-settings/state" {
		t.Errorf("backup: %v", bk)
	}

	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(out["stack/standard/compose.yml.tmpl"], &doc); err != nil {
		t.Fatal(err)
	}
	// The edge never shares a network with a socket proxy: a proxy SERVES the
	// Docker API on the network. (cAdvisor and Alloy share the edge's network
	// with VictoriaMetrics and Loki: cAdvisor serves read-only metrics, Alloy
	// listens on loopback only, and neither has a route.)
	edgeNets := map[string]bool{}
	for _, n := range strList(doc.Services["traefik"]["networks"]) {
		edgeNets[n] = true
	}
	for _, s := range []string{"socket-read", "socket-write"} {
		for _, n := range strList(doc.Services[s]["networks"]) {
			if edgeNets[n] {
				t.Errorf("the edge shares %s with %s, which holds the host", n, s)
			}
		}
	}
	// bothy-ops reaches the daemon through the proxies, by service name
	ops := doc.Services["bothy-ops"]
	env, _ := ops["environment"].(map[string]any)
	if env["DOCKER_READ"] != "http://socket-read:2375" || env["DOCKER_WRITE"] != "http://socket-write:2375" {
		t.Errorf("bothy-ops proxies: %v", env)
	}
	// nothing reads a checkout's or $HOME's state: every bind is under the
	// install root, a host_access row, or the config dir's secrets (read-only)
	granted := map[string]bool{}
	for _, h := range meta.HostAccess {
		for _, b := range h.Binds {
			granted[h.Service+" "+b] = true
		}
	}
	for name, def := range doc.Services {
		for _, v := range strList(def["volumes"]) {
			src := strings.SplitN(v, ":", 2)[0]
			switch {
			case strings.HasPrefix(src, "./"+name+"/"), strings.HasPrefix(src, "monitoring_"):
			case granted[name+" "+src]:
			case name == "bothy-settings" && v == "${BOTHY_CONFIG_DIR}/secrets:/key:ro":
			case name == "bothy-files" && v == "${NOTES_DIR:-./bothy-files/notes}:/repos/notes:ro": // --notes-dir, read-only
			default:
				t.Errorf("%s mounts %q", name, v)
			}
		}
	}
	// ops and settings have no edge route: every gate on the dev box is a
	// login, and an installed box has none yet
	routes := string(out["stack/standard/files/traefik/dynamic/routes.yml"])
	for _, s := range []string{"bothy-ops", "bothy-settings", "/-/api/control", "/-/api/settings", "socket-"} {
		if strings.Contains(routes, s) {
			t.Errorf("routes.yml routes %s", s)
		}
	}
}

func remove(ss []string, x string) []string {
	var out []string
	for _, s := range ss {
		if s != x {
			out = append(out, s)
		}
	}
	return out
}

func toSet(ss []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range ss {
		m[s] = true
	}
	return m
}

// The rows #534 added to the vocabulary, on the made-up repo: networks_remove,
// a healthcheck override, and backup. Each refuses what is stale or wrong.
func TestStandardVocabulary(t *testing.T) {
	rep := func(old, new string) string {
		if !strings.Contains(vocabModes, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(vocabModes, old, new, 1)
	}
	modes := rep("    volumes: {scraper-data: {}}\n", `    volumes: {scraper-data: {}}
    backup: {volumes: [scraper-data]}
    overrides:
      scraper:
        networks_remove: [socknet]
      socket-proxy:
        healthcheck: {test: [CMD, wget, -q, http://127.0.0.1:2375/_ping], interval: 30s}
`)
	modes = strings.Replace(modes, "        env_set: [GF_A=2, GF_NEW=x]\n", "        env_set: [GF_A=2, GF_NEW=x]\n    backup: {volumes: [grafana-data], dirs: [grafana/provisioning]}\n", 1)
	set, err := genVocab(t, modes, nil, "g", "ops")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(set.Compose, &doc); err != nil {
		t.Fatal(err)
	}
	if nets := strList(doc.Services["scraper"]["networks"]); len(nets) != 1 || nets[0] != "devnet" {
		t.Errorf("scraper networks after networks_remove: %v", nets)
	}
	hc, _ := doc.Services["socket-proxy"]["healthcheck"].(map[string]any)
	if strings.Join(strList(hc["test"]), " ") != "CMD wget -q http://127.0.0.1:2375/_ping" {
		t.Errorf("healthcheck override: %v", hc)
	}
	var bk []string
	for _, b := range set.Meta.Backup {
		bk = append(bk, b.Module+":"+b.Volume+b.Dir)
	}
	if strings.Join(bk, ",") != "g:monitoring_grafana_data,g:grafana/provisioning,ops:bothy-scraper-data" {
		t.Errorf("backup rows: %v", bk)
	}

	for _, c := range []struct{ name, modes, want string }{
		{"stale networks_remove", strings.Replace(modes, "networks_remove: [socknet]", "networks_remove: [opsnet]", 1), "matches no network"},
		{"healthcheck without a test", strings.Replace(modes, "healthcheck: {test: [CMD, wget, -q, http://127.0.0.1:2375/_ping], interval: 30s}", "healthcheck: {interval: 30s}", 1), "needs a test"},
		{"healthcheck that disables", strings.Replace(modes, "interval: 30s}\n", "interval: 30s, disable: true}\n", 1), "never disable"},
		{"backup of an undeclared volume", strings.Replace(modes, "backup: {volumes: [scraper-data]}", "backup: {volumes: [other]}", 1), "does not declare"},
		{"backup of a dir nothing mounts", strings.Replace(modes, "dirs: [grafana/provisioning]", "dirs: [grafana/data]", 1), "none of its services mounts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := genVocab(t, c.modes, nil, "g", "ops"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
		})
	}
}

// A disabled healthcheck is no health contract: a module whose only check is
// `disable: true` (a one-shot init, say) must declare health.http or .bytes.
func TestDisabledHealthcheckIsNoContract(t *testing.T) {
	modes := vocabModes
	edits := map[string]string{"g/compose.yml": strings.Replace(vocabFiles["g/compose.yml"],
		"    healthcheck: {test: [CMD, \"true\"]}\n    deploy: {resources: {limits: {memory: 64m}}}",
		"    healthcheck: {disable: true}\n    deploy: {resources: {limits: {memory: 64m}}}", 1)}
	if edits["g/compose.yml"] == vocabFiles["g/compose.yml"] {
		t.Fatal("fixture did not change")
	}
	if _, err := genVocab(t, modes, edits, "g"); err == nil || !strings.Contains(err.Error(), "no health contract") {
		t.Fatalf("want no health contract, got %v", err)
	}
}
