package stackgen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// The vocabulary `standard` and `full` need (#532), on a made-up repo: per-module
// publish rows, env_set, edge_files, named volumes (one adopted by
// external_name), a kept network name, files directories, and the host_access
// exception. Nothing here names a real module: the claim is that each row is
// generic data.

const vocabModes = `schema: 2
modes:
  t:
    title: T
    project: p
    reserve_mib: 1
    edge: {service: edge, dir: edge/dynamic}
    publish: [{service: edge, container: 80, env: P, default: 80}]
    networks: {devnet: {keep_name: true}}
modules:
  e:
    compose: e/compose.yml
    services: [edge]
    core: true
    memory_mib: 32
    modes: [t]
    health: {http: [{path: /, contains: x}]}
    overrides:
      edge:
        command_remove: ["--providers.docker"]
        replace: [{from: "--entrypoints.metrics.address=:8899", to: "--entrypoints.metrics.address=127.0.0.1:8899"}]
        volumes_remove: [/var/run/docker.sock]
  g:
    compose: g/compose.yml
    services: [grafana]
    memory_mib: 64
    requires: [e]
    publish: [{service: grafana, container: 3000, env: G_PORT, default: 3000}]
    volumes: {grafana-data: {external_name: monitoring_grafana_data}}
    files: [{from: g/provisioning, to: grafana/provisioning}]
    edge_files: [{from: g/edge/auth.yml}]
    overrides:
      grafana:
        env_set: [GF_A=2, GF_NEW=x]
  ops:
    compose: g/compose.yml
    services: [socket-proxy, scraper]
    memory_mib: 64
    requires: [e]
    volumes: {scraper-data: {}}
    host_access:
      - {service: socket-proxy, binds: [/var/run/docker.sock], reason: the one read-only socket proxy}
      - {service: scraper, binds: [/sys], privileged: true, reason: per-container metrics read from cgroups}
`

var sha = func(c string) string { return "@sha256:" + strings.Repeat(c, 64) }

var vocabFiles = map[string]string{
	"e/compose.yml": `services:
  edge:
    image: traefik:v3` + sha("a") + `
    command:
      - --providers.docker=true
      - --providers.file.directory=/etc/traefik/dynamic
      - --entrypoints.web.address=:80
      - --entrypoints.metrics.address=:8899
      - --api=true
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./dynamic:/etc/traefik/dynamic:ro
    networks: [devnet]
    deploy: {resources: {limits: {memory: 32m}}}
networks:
  devnet: {external: true}
`,
	"g/compose.yml": `services:
  grafana:
    image: reg/grafana:1` + sha("b") + `
    environment:
      - GF_A=1
      - GF_B=1
    volumes:
      - grafana-data:/var/lib/grafana
      - ./provisioning:/etc/grafana/provisioning:ro
    networks: [devnet]
    labels:
      - traefik.enable=true
      - traefik.http.services.grafana.loadbalancer.server.port=3000
      - traefik.http.routers.grafana.rule=Path(` + "`/-/grafana/api`" + `)
      - traefik.http.routers.grafana.priority=100
      - traefik.http.routers.grafana.entrypoints=web
      - traefik.http.routers.grafana.service=grafana
      - traefik.http.routers.grafana.middlewares=gate
    healthcheck: {test: [CMD, "true"]}
    deploy: {resources: {limits: {memory: 64m}}}
  socket-proxy:
    image: reg/socket-proxy:1` + sha("c") + `
    environment: {POST: 0}
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    networks: [socknet]
    healthcheck: {test: [CMD, "true"]}
    deploy: {resources: {limits: {memory: 32m}}}
  scraper:
    image: reg/scraper:1` + sha("d") + `
    privileged: true
    volumes:
      - /sys:/sys:ro
      - scraper-data:/data
    networks: [socknet, devnet]
    healthcheck: {test: [CMD, "true"]}
    deploy: {resources: {limits: {memory: 32m}}}
`,
	"g/edge/auth.yml": `# a static gate, as the repo keeps them in edge/dynamic/
http:
  middlewares:
    gate:
      forwardAuth:
        address: http://grafana:3000/-/auth
  routers:
    grafana-health:
      rule: Path(` + "`/-/grafana/health`" + `)
      priority: 50
      entryPoints: [web]
      service: grafana
`,
	"g/provisioning/datasources/ds.yml":   "apiVersion: 1\n",
	"g/provisioning/dashboards/home.json": "{}\n",
}

func vocabRepo(t *testing.T, modes string, edits map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	files := map[string]string{"stack/modes.yml": modes}
	for k, v := range vocabFiles {
		files[k] = v
	}
	for k, v := range edits {
		files[k] = v
	}
	for p, body := range files {
		full := filepath.Join(repo, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func genVocab(t *testing.T, modes string, edits map[string]string, names ...string) (*SetOut, error) {
	t.Helper()
	fsys := os.DirFS(vocabRepo(t, modes, edits))
	ms, err := Load(fsys)
	if err != nil {
		return nil, err
	}
	return GenSet(fsys, ms, "t", names)
}

func checkGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	golden := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs (UPDATE_GOLDEN=1 to accept):\n%s", golden, got)
	}
}

// One golden per output of the set that uses every new row. Regenerate with
// UPDATE_GOLDEN=1 go test ./internal/stackgen and review the diff.
func TestVocabularyGolden(t *testing.T) {
	set, err := genVocab(t, vocabModes, nil, "g", "ops")
	if err != nil {
		t.Fatal(err)
	}
	mj, _ := json.MarshalIndent(set.Meta, "", "  ")
	checkGolden(t, "vocab.compose.golden.yml", set.Compose)
	checkGolden(t, "vocab.stack.golden.json", append(mj, '\n'))
	checkGolden(t, "vocab.routes.golden.yml", set.Files["edge/dynamic/routes.yml"])

	c := string(set.Compose)
	for _, must := range []string{
		"${BOTHY_BIND:-127.0.0.1}:${G_PORT:-3000}:3000", // publish row
		"GF_A=2", "GF_B=1", "GF_NEW=x", // env_set: replaced, kept, added
		"monitoring_grafana_data:/var/lib/grafana", "name: monitoring_grafana_data", // external_name
		"bothy-scraper-data:/data", "name: bothy-scraper-data", // default volume name
		"name: devnet", "name: bothy-socknet", // keep_name, and the default
		"/var/run/docker.sock:/var/run/docker.sock:ro", "privileged: true", "/sys:/sys:ro", // host_access
		"./grafana/provisioning:/etc/grafana/provisioning:ro",
	} {
		if !strings.Contains(c, must) {
			t.Errorf("compose lacks %q", must)
		}
	}
	// the edge file ships verbatim beside the generated routes; the files directory is copied whole
	if string(set.Files["edge/dynamic/auth.yml"]) != vocabFiles["g/edge/auth.yml"] {
		t.Error("the edge file is not copied verbatim")
	}
	for _, f := range []string{"grafana/provisioning/datasources/ds.yml", "grafana/provisioning/dashboards/home.json"} {
		if string(set.Files[f]) != vocabFiles["g/provisioning/"+strings.TrimPrefix(f, "grafana/provisioning/")] {
			t.Errorf("files directory: %s missing or wrong", f)
		}
	}
}

// The embedded sources carry everything the new rows read, so an installed box
// generates the same set at run time as the repo does.
func TestVocabularyFromEmbeddedSources(t *testing.T) {
	repo := vocabRepo(t, vocabModes, nil)
	out, err := Generate(repo)
	if err != nil {
		t.Fatal(err)
	}
	src := fstest.MapFS{}
	for p, b := range out {
		if strings.HasPrefix(p, SourceDir+"/") {
			src[strings.TrimPrefix(p, SourceDir+"/")] = &fstest.MapFile{Data: b}
		}
	}
	for _, must := range []string{"g/edge/auth.yml", "g/provisioning/datasources/ds.yml", "g/provisioning/dashboards/home.json"} {
		if _, ok := src[must]; !ok {
			t.Errorf("sources lack %s", must)
		}
	}
	ms, err := Load(src)
	if err != nil {
		t.Fatal(err)
	}
	run, err := GenSet(src, ms, "t", []string{"g", "ops"})
	if err != nil {
		t.Fatal(err)
	}
	fsys := os.DirFS(repo)
	ms2, _ := Load(fsys)
	want, err := GenSet(fsys, ms2, "t", []string{"g", "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if string(run.Compose) != string(want.Compose) || len(run.Files) != len(want.Files) {
		t.Errorf("run-time set differs from the repo's")
	}
}

func TestVocabularyRefusals(t *testing.T) {
	rep := func(old, new string) string {
		if !strings.Contains(vocabModes, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(vocabModes, old, new, 1)
	}
	compose := func(old, new string) map[string]string {
		if !strings.Contains(vocabFiles["g/compose.yml"], old) {
			t.Fatalf("fixture compose lacks %q", old)
		}
		return map[string]string{"g/compose.yml": strings.Replace(vocabFiles["g/compose.yml"], old, new, 1)}
	}
	edge := func(body string) map[string]string { return map[string]string{"g/edge/auth.yml": body} }
	gate := "http:\n  middlewares:\n    gate:\n      forwardAuth:\n        address: http://grafana:3000/-/auth\n"
	noSocketRow := "      - {service: socket-proxy, binds: [/var/run/docker.sock], reason: the one read-only socket proxy}\n"
	cases := []struct {
		name, modes string
		edits       map[string]string
		want        string
	}{
		// host_access: the socket stays refused unless declared
		{"socket without host_access", rep(noSocketRow, ""), nil, "/var/run/docker.sock"},
		{"socket allow-listed but not declared", strings.Replace(rep(noSocketRow, ""),
			"    networks: {devnet: {keep_name: true}}\n", "    networks: {devnet: {keep_name: true}}\n    allow_binds: [/var/run/docker.sock]\n", 1), nil, "Docker socket"},
		{"socket by env beside a declared bind", vocabModes, compose("privileged: true\n", "privileged: true\n    environment: [DOCKER_HOST=unix:///var/run/docker.sock]\n"), "Docker socket"},
		{"host bind not read-only", vocabModes, compose("/sys:/sys:ro", "/sys:/sys"), "read-only"},
		{"privileged not declared", rep("binds: [/sys], privileged: true,", "binds: [/sys],"), nil, "privileged"},
		{"host network even when declared", vocabModes, compose("privileged: true\n", "privileged: true\n    network_mode: host\n"), "host network"},
		{"host access and a port", rep("    volumes: {scraper-data: {}}\n", "    volumes: {scraper-data: {}}\n    publish: [{service: scraper, container: 8080, env: S_PORT, default: 8082}]\n"), nil, "never reachable"},
		{"host access and a route", vocabModes, compose("privileged: true\n", "privileged: true\n    labels: [traefik.enable=true]\n"), "edge route"},
		{"host access without a reason", rep("reason: per-container metrics read from cgroups", "reason: ''"), nil, "needs a reason"},
		{"stale host access bind", rep("binds: [/sys]", "binds: [/sys, /proc]"), nil, "matches no mount"},
		{"host access for the edge", rep("    modes: [t]\n    health: {http: [{path: /, contains: x}]}\n", "    modes: [t]\n    health: {http: [{path: /, contains: x}]}\n    host_access: [{service: edge, privileged: true, reason: none}]\n"), nil, "the edge"},
		// volumes
		{"undeclared named volume", rep("    volumes: {scraper-data: {}}\n", ""), nil, "not declared"},
		{"declared volume nobody mounts", rep("volumes: {scraper-data: {}}", "volumes: {scraper-data: {}, spare: {}}"), nil, "none of its services mounts"},
		{"one volume, two owners", rep("volumes: {scraper-data: {}}", "volumes: {scraper-data: {external_name: monitoring_grafana_data}}"), nil, "one owner"},
		// publish
		{"module port collides with the mode's", rep("default: 3000}", "default: 80}"), nil, "also used by mode t"},
		{"module env collides with the mode's", rep("env: G_PORT", "env: P"), nil, "also used by mode t"},
		{"publish names another module's service", rep("publish: [{service: grafana,", "publish: [{service: scraper,"), nil, "does not run"},
		// env_set
		{"env_set without a value", rep("env_set: [GF_A=2, GF_NEW=x]", "env_set: [GF_A]"), nil, "KEY=value"},
		// edge_files: linted with the generated routes
		{"edge file Host rule", vocabModes, edge(gate + "  routers:\n    h:\n      rule: Host(`x.test`)\n      priority: 9\n      entryPoints: [web]\n      service: grafana\n"), "Host rule"},
		{"edge file prefix", vocabModes, edge(gate + "  routers:\n    h:\n      rule: PathPrefix(`/-/grafana`)\n      priority: 9\n      entryPoints: [web]\n      service: grafana\n"), "not an exact Path()"},
		{"edge file tls", vocabModes, edge(gate + "  routers:\n    h:\n      rule: Path(`/x`)\n      priority: 9\n      entryPoints: [web]\n      service: grafana\n      tls: {}\n"), "not supported"},
		{"edge file tcp", vocabModes, edge(gate + "tcp: {}\n"), "only an http section"},
		{"edge file routes the API", vocabModes, edge(gate + "  routers:\n    h:\n      rule: Path(`/x`)\n      priority: 9\n      entryPoints: [web]\n      service: api@internal\n"), "api@internal"},
		{"edge file gate points nowhere", vocabModes, edge("http:\n  middlewares:\n    gate:\n      forwardAuth:\n        address: http://oauth2-proxy:4180/\n"), "not a service of this set"},
		{"edge file redeclares a label router", vocabModes, edge(gate + "  routers:\n    grafana:\n      rule: Path(`/x`)\n      priority: 9\n      entryPoints: [web]\n      service: grafana\n"), "already declared"},
		{"edge file named like the generated one", rep("edge_files: [{from: g/edge/auth.yml}]", "edge_files: [{from: g/edge/auth.yml, to: routes.yml}]"), nil, "collides"},
		{"label router needs the gate", vocabModes, edge("http: {middlewares: {}}\n"), "middleware \"gate\" is not declared"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := genVocab(t, c.modes, c.edits, "g", "ops")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
		})
	}
	// an empty files directory is refused
	repo := vocabRepo(t, strings.Replace(vocabModes, "from: g/provisioning,", "from: g/empty,", 1), nil)
	if err := os.MkdirAll(filepath.Join(repo, "g", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	fsys := os.DirFS(repo)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenSet(fsys, ms, "t", []string{"g"}); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("an empty files directory: %v", err)
	}
}

func TestEnvSetForms(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, `{"K":"v"}`},
		{map[string]any{"A": 1, "K": "old"}, `{"A":1,"K":"v"}`},
		{[]any{"A=1", "K=old"}, `["A=1","K=v"]`},
		{[]any{"A=1"}, `["A=1","K=v"]`},
	}
	for _, c := range cases {
		def := map[string]any{}
		if c.in != nil {
			def["environment"] = c.in
		}
		out, err := applyOverride(def, Override{EnvSet: []string{"K=v"}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out["environment"])
		if string(b) != c.want {
			t.Errorf("%v: got %s, want %s", c.in, b, c.want)
		}
	}
}
