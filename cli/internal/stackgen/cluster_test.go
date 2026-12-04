package stackgen

import (
	"os"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"
)

// #561: the cluster tier on the real repo. full + cluster must render the
// repo's two compose.cluster.yml overlays (and Headlamp's network) with the
// box's inputs in place of the dev box's minikube profile: no `thales-scc`,
// no 192.168.49.2 anywhere in what an installed box runs.
func TestFullPlusCluster(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := ms.DefaultSet("full")
	set, err := GenSet(fsys, ms, "full", append(def, "cluster"))
	if err != nil {
		t.Fatal(err)
	}
	// (the files full already ships - an edge route file's comments, a
	// dashboard's description - may still NAME the dev box's cluster; what the
	// cluster tier brings may not)
	for p, b := range set.Files {
		if strings.Contains(p, "kubernetes") && (strings.Contains(string(b), "thales-scc") || strings.Contains(string(b), "192.168.49")) {
			t.Errorf("%s carries the dev box's cluster", p)
		}
	}
	if s := string(set.Compose); strings.Contains(s, "thales-scc") || strings.Contains(s, "192.168.49") {
		t.Errorf("full+cluster's compose carries the dev box's cluster:\n%s", s)
	}
	var doc struct {
		Services map[string]struct {
			Environment any      `yaml:"environment"`
			Volumes     []string `yaml:"volumes"`
			Networks    []string `yaml:"networks"`
		} `yaml:"services"`
		Networks map[string]map[string]any `yaml:"networks"`
	}
	if err := yaml.Unmarshal(set.Compose, &doc); err != nil {
		t.Fatal(err)
	}
	// the cluster's network: external, named by the input, never created
	cn := doc.Networks["bothy-cluster"]
	if cn["external"] != true || cn["name"] != "${KUBE_NETWORK:?set it with bothy install --cluster-network}" {
		t.Errorf("the cluster network: %v", cn)
	}
	for _, n := range set.Meta.Networks {
		if n == "bothy-cluster" {
			t.Error("stack.json networks lists the external cluster network (the installer would treat it as the stack's)")
		}
	}
	envOf := func(svc string) string {
		b, _ := yaml.Marshal(doc.Services[svc].Environment)
		return string(b)
	}
	want := map[string]struct {
		vol string
		env []string
	}{
		"victoriametrics": {"./victoriametrics/kube-auth:/etc/kube-auth:ro", []string{"KUBE_NODE: ${KUBE_NODE:?set it with bothy install --cluster-address}", "KUBE_NETWORK: ${KUBE_NETWORK:?set it with bothy install --cluster-network}"}},
		"bothy-ops":       {"./bothy-ops/kube:/secrets:ro", []string{"KUBE_API: https://${KUBE_NODE:?set it with bothy install --cluster-address}:8443", "KUBE_NAMESPACES: ${KUBE_NAMESPACES:-}", "KUBE_CONFIGMAP: ${KUBE_CONFIGMAP:-}"}},
		"headlamp":        {"./headlamp/kube:/secrets:ro", nil},
		// #576: pod logs through the API server, with the minted reader token
		"alloy": {"./alloy/kube-logs:/etc/kube-logs:ro", []string{"KUBE_NODE: ${KUBE_NODE:?set it with bothy install --cluster-address}", "KUBE_NETWORK: ${KUBE_NETWORK:?set it with bothy install --cluster-network}"}},
	}
	for svc, w := range want {
		s := doc.Services[svc]
		if !containsStr(s.Networks, "bothy-cluster") {
			t.Errorf("%s does not join the cluster's network: %v", svc, s.Networks)
		}
		if !containsStr(s.Volumes, w.vol) {
			t.Errorf("%s lacks %s: %v", svc, w.vol, s.Volumes)
		}
		for _, e := range w.env {
			if !strings.Contains(envOf(svc), e) {
				t.Errorf("%s env lacks %s:\n%s", svc, e, envOf(svc))
			}
		}
	}
	// #576: bothy-ops reads the settings store's socket dir, read-only, at the
	// store's installed place - so the ConfigMap lock switches work
	if !containsStr(doc.Services["bothy-ops"].Volumes, "./bothy-settings/state/settings/run:/settings-run:ro") {
		t.Errorf("bothy-ops lacks the settings socket dir: %v", doc.Services["bothy-ops"].Volumes)
	}
	// #576: Alloy runs its whole config directory (kubernetes.alloy joins it later)
	var cmd struct {
		Services map[string]struct {
			Command []string `yaml:"command"`
		} `yaml:"services"`
	}
	_ = yaml.Unmarshal(set.Compose, &cmd)
	if c := cmd.Services["alloy"].Command; !containsStr(c, "/etc/alloy") || containsStr(c, "/etc/alloy/config.alloy") {
		t.Errorf("alloy does not run its config directory: %v", c)
	}
	// Headlamp reads the minted kubeconfig, not the --kube-context one
	for _, v := range doc.Services["headlamp"].Volumes {
		if strings.HasSuffix(v, ":/secrets:ro") && v != "./headlamp/kube:/secrets:ro" {
			t.Errorf("headlamp still mounts %s", v)
		}
	}
	// nothing else joins the cluster
	for name, s := range doc.Services {
		if _, ok := want[name]; !ok && containsStr(s.Networks, "bothy-cluster") {
			t.Errorf("%s joins the cluster network", name)
		}
	}
	// the module: runs nothing, costs nothing, owns its mount dirs and scrape file
	var cm *ModuleMeta
	for i := range set.Meta.Modules {
		if set.Meta.Modules[i].Name == "cluster" {
			cm = &set.Meta.Modules[i]
		}
	}
	if cm == nil {
		t.Fatal("no cluster module in stack.json")
	}
	if cm.MemMiB != 0 || len(cm.Services) != 0 {
		t.Errorf("cluster runs something: %+v", cm)
	}
	if strings.Join(cm.Overlays, ",") != "alloy,bothy-ops,headlamp,victoriametrics" {
		t.Errorf("overlays: %v", cm.Overlays)
	}
	if strings.Join(cm.Mkdirs, ",") != "alloy/kube-logs,bothy-ops/kube,bothy-settings/state/settings/run,headlamp/kube,victoriametrics/config/scrape.d,victoriametrics/kube-auth" {
		t.Errorf("cluster mkdirs: %v", cm.Mkdirs)
	}
	if strings.Join(cm.Files, ",") != "victoriametrics/config/scrape.d/kubernetes.yml" {
		t.Errorf("cluster files: %v", cm.Files)
	}
	var in []string
	for _, i := range set.Meta.Inputs {
		in = append(in, i.Name+":"+i.Kind+":"+map[bool]string{true: "required", false: "optional"}[i.Required])
	}
	if got := strings.Join(in, ","); !strings.Contains(got, "KUBE_NETWORK:docker-network:required") || !strings.Contains(got, "KUBE_NODE:address:required") ||
		!strings.Contains(got, "KUBE_NAMESPACES:namespaces:optional") || !strings.Contains(got, "KUBE_CONFIGMAP:k8s-name:optional") {
		t.Errorf("inputs: %s", got)
	}
	// the scrape file reads the inputs from VictoriaMetrics' environment
	sc := string(set.Files["victoriametrics/config/scrape.d/kubernetes.yml"])
	for _, w := range []string{`"%{KUBE_NODE}:30808"`, `"%{KUBE_NODE}:10250"`, `cluster: "%{KUBE_NETWORK}"`, "credentials_file: /etc/kube-auth/token"} {
		if !strings.Contains(sc, w) {
			t.Errorf("scrape file lacks %s", w)
		}
	}
	// the rest of full is unchanged by the overlay except the three services
	base, err := GenSet(fsys, ms, "full", def)
	if err != nil {
		t.Fatal(err)
	}
	var bdoc struct {
		Services map[string]any `yaml:"services"`
	}
	_ = yaml.Unmarshal(base.Compose, &bdoc)
	var all struct {
		Services map[string]any `yaml:"services"`
	}
	_ = yaml.Unmarshal(set.Compose, &all)
	var changed []string
	for n, s := range all.Services {
		a, _ := yaml.Marshal(s)
		b, _ := yaml.Marshal(bdoc.Services[n])
		if string(a) != string(b) {
			changed = append(changed, n)
		}
	}
	sort.Strings(changed)
	if strings.Join(changed, ",") != "alloy,bothy-ops,headlamp,victoriametrics" {
		t.Errorf("cluster changed %v", changed)
	}
}

// The overlay is generic: on a set without ops or k8s-ui it touches only what
// is there, and removing metrics takes it along.
func TestClusterOverlaysOnlyWhatIsThere(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"mini", "standard", "custom"} {
		def, _ := ms.DefaultSet(mode)
		set, err := GenSet(fsys, ms, mode, append(def, "cluster"))
		if err != nil {
			t.Fatalf("%s + cluster: %v", mode, err)
		}
		var cm ModuleMeta
		for _, m := range set.Meta.Modules {
			if m.Name == "cluster" {
				cm = m
			}
		}
		for _, s := range cm.Overlays {
			found := false
			for _, sv := range set.Meta.Services {
				found = found || sv.Name == s
			}
			if !found {
				t.Errorf("%s: overlays %s, which is not in the set", mode, s)
			}
		}
		if !containsStr(cm.Overlays, "victoriametrics") {
			t.Errorf("%s + cluster: VictoriaMetrics not overlaid (%v)", mode, cm.Overlays)
		}
		if s := string(set.Compose); strings.Contains(s, "thales-scc") || strings.Contains(s, "192.168.49") {
			t.Errorf("%s + cluster carries the dev box's cluster", mode)
		}
		after, _ := ms.Closure(append(def, "cluster"))
		if dep := ms.Dependants(after, "metrics"); !containsStr(dep, "cluster") {
			t.Errorf("%s: removing metrics does not take cluster along: %v", mode, dep)
		}
	}
}

// The vocabulary's refusals, on a toy catalogue.
func TestOverlayVocabulary(t *testing.T) {
	compose := `services:
  app:
    image: example/app:1
    healthcheck: {test: ["CMD", "true"]}
    networks: [inner]
    deploy: {resources: {limits: {memory: 64m}}}
  other:
    image: example/other:1
    healthcheck: {test: ["CMD", "true"]}
    networks: [inner]
    deploy: {resources: {limits: {memory: 64m}}}
networks:
  inner: {}
`
	head := `schema: 2
modes:
  m: {title: M, project: p, reserve_mib: 1}
modules:
  app:
    compose: c/compose.yml
    services: [app, other]
    memory_mib: 128
    modes: [m]
`
	ok := head + `  tier:
    requires: [app]
    inputs:
      - {name: NET, flag: net, kind: docker-network, required: true, description: d}
    networks: {outside: {input: NET}}
    overlays:
      app:
        env_set: [X=1]
        volumes_add: [./tok:/tok:ro]
        networks_add: [outside]
`
	fs := fstest.MapFS{"c/compose.yml": {Data: []byte(compose)}}
	ms, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	set, err := GenSet(fs, ms, "m", []string{"tier"})
	if err != nil {
		t.Fatal(err)
	}
	c := string(set.Compose)
	if !strings.Contains(c, "  bothy-outside:\n    external: true\n    name: ${NET:?set it with bothy install --net}\n") {
		t.Errorf("external network:\n%s", c)
	}
	if strings.Join(set.Meta.Networks, ",") != "bothy-inner" {
		t.Errorf("networks: %v", set.Meta.Networks)
	}
	for _, m := range set.Meta.Modules {
		if m.Name == "tier" && strings.Join(m.Mkdirs, ",") != "app/tok" {
			t.Errorf("the overlay's mount is not its module's: %v", m.Mkdirs)
		}
		if m.Name == "app" && len(m.Mkdirs) != 0 {
			t.Errorf("the owner got the overlay's mount: %v", m.Mkdirs)
		}
	}
	for name, body := range map[string]string{
		"names a service no module runs": strings.Replace(ok, "    overlays:\n      app:", "    overlays:\n      ghost:", 1),
		"names its own service":          ok + "    compose: c/compose.yml\n    services: [other]\n    memory_mib: 64\n",
		"network without its input":      strings.Replace(ok, "{input: NET}", "{input: OTHER}", 1),
		"network nobody joins":           strings.Replace(ok, "networks_add: [outside]", "networks_add: []", 1),
		"overlay-only with memory":       strings.Replace(ok, "    requires: [app]\n", "    requires: [app]\n    memory_mib: 5\n", 1),
		"input of an unknown kind":       strings.Replace(ok, "kind: docker-network", "kind: network", 1),
	} {
		if name == "names its own service" {
			// the toy catalogue's tier runs `other` and overlays `app`: fine; make it overlay `other`
			body = strings.Replace(body, "    overlays:\n      app:", "    overlays:\n      other:", 1)
			body = strings.Replace(body, "    services: [app, other]\n    memory_mib: 128", "    services: [app]\n    memory_mib: 64", 1)
		}
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
	// #576: ../<service>/<path> names another service's directory - from an
	// overlay, read-only, made by the installer, and dropped without that service
	cross := strings.Replace(ok, "volumes_add: [./tok:/tok:ro]", "volumes_add: [./tok:/tok:ro, ../other/run:/run-other:ro]", 1)
	ms3, err := Parse([]byte(cross))
	if err != nil {
		t.Fatal(err)
	}
	set3, err := GenSet(fs, ms3, "m", []string{"tier"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(set3.Compose), "- ./other/run:/run-other:ro\n") || !containsStr(set3.Meta.Mkdirs, "other/run") {
		t.Errorf("another service's dir:\n%s\n%v", set3.Compose, set3.Meta.Mkdirs)
	}
	for _, m := range set3.Meta.Modules {
		if m.Name == "tier" && !containsStr(m.Mkdirs, "other/run") {
			t.Errorf("the cross mount is not the overlaying module's: %v", m.Mkdirs)
		}
	}
	for name, vol := range map[string]string{
		"read-write":            "../other/run:/run-other",
		"rw spelled":            "../other/run:/run-other:rw",
		"escapes":               "../other/../../etc:/x:ro",
		"its own service":       "../app/run:/x:ro",
		"no path":               "../other:/x:ro",
		"a service nobody runs": "../ghost/run:/x:ro",
	} {
		b := strings.Replace(ok, "volumes_add: [./tok:/tok:ro]", "volumes_add: [./tok:/tok:ro, \""+vol+"\"]", 1)
		msx, err := Parse([]byte(b))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := GenSet(fs, msx, "m", []string{"tier"}); err == nil {
			t.Errorf("%s (%s): generated", name, vol)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
	// a service's OWN compose may not use the form: only an overlay may
	own := strings.Replace(compose, "  other:\n    image: example/other:1\n", "  other:\n    image: example/other:1\n    volumes: [\"../app/x:/x:ro\"]\n", 1)
	if _, err := GenSet(fstest.MapFS{"c/compose.yml": {Data: []byte(own)}}, ms3, "m", []string{"tier"}); err == nil {
		t.Error("a service's own compose named another service's dir")
	}
	// a stale overlay row is an error at generate time, like a stale override
	stale := strings.Replace(ok, "env_set: [X=1]", "volumes_remove: [/nothing]", 1)
	ms2, err := Parse([]byte(stale))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenSet(fs, ms2, "m", []string{"tier"}); err == nil {
		t.Error("a stale overlay row generated")
	}
}

// The tokens are minted on the host (#561): the host layer's script writes each
// into exactly the stack directory the module mounts, and the host asset
// carries it. A renamed mount dir with a stale script would leave a service
// with an empty credential directory and no error anywhere.
func TestClusterTokensAreWhereTheMountsAre(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := ms.DefaultSet("full")
	set, err := GenSet(fsys, ms, "full", append(def, "cluster"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(repoRoot + "/scripts/cluster-auth.sh")
	if err != nil {
		t.Fatal(err)
	}
	prom, _ := os.ReadFile(repoRoot + "/scripts/gen-kube-prom-token.sh")
	// stack-relative mount dir -> how the script names it
	for dir, w := range map[string]string{
		"victoriametrics/kube-auth": `BOTHY_MONITORING_SECRETS="$BOTHY_STACK_DIR/victoriametrics"`, // + /kube-auth, by gen-kube-prom-token.sh
		"headlamp/kube":             `BOTHY_HEADLAMP_SECRETS="$BOTHY_STACK_DIR/headlamp/kube"`,
		"bothy-ops/kube":            `BOTHY_OPS_SECRETS="$BOTHY_STACK_DIR/bothy-ops/kube"`,
		"alloy/kube-logs":           `logs="$BOTHY_STACK_DIR/alloy/kube-logs"`, // #576
	} {
		if !containsStr(set.Meta.Mkdirs, dir) {
			t.Errorf("the stack does not mkdir %s", dir)
		}
		if !strings.Contains(string(script), w) {
			t.Errorf("scripts/cluster-auth.sh does not write %s (%s)", dir, w)
		}
	}
	if !strings.Contains(string(prom), `dir="$BOTHY_MONITORING_SECRETS/kube-auth"`) {
		t.Error("gen-kube-prom-token.sh no longer writes <secrets>/kube-auth")
	}
	if !strings.Contains(string(script), `HEADLAMP_KUBE_API="https://$KUBE_NODE:8443"`) {
		t.Error("Headlamp's kubeconfig is not built from the module's address input")
	}
	// #576: the script copies kubernetes.alloy into the dir the logs module
	// ships config.alloy to, which the alloy overlay runs whole
	if !containsStr(set.Meta.Files, "alloy/alloy/config.alloy") || !strings.Contains(string(script), `"$BOTHY_STACK_DIR/alloy/alloy/kubernetes.alloy"`) {
		t.Error("kubernetes.alloy does not land beside config.alloy")
	}
	asset, _ := os.ReadFile(repoRoot + "/host/asset.list")
	for _, p := range []string{"scripts/cluster-auth.sh", "scripts/gen-kube-prom-token.sh", "scripts/gen-headlamp-token.sh", "scripts/gen-kube-token.sh", "k8s/monitoring/scraper-rbac.yaml",
		// #576
		"scripts/gen-pod-logs-token.sh", "scripts/gen-collector-token.sh", "k8s/monitoring/pod-logs-rbac.yaml", "k8s/rbac/bothy-kube.namespace.yaml",
		"scripts/lib/bothy-kube-probes.namespace.sh", "k8s/rbac/bothy-collector.yaml", "scripts/lib/bothy-collector-probes.sh", "stack/installed/alloy/kubernetes.alloy"} {
		if !strings.Contains("\n"+string(asset), "\n"+p+"\n") {
			t.Errorf("host/asset.list lacks %s", p)
		}
	}
}

// A directory input replaces a module's own folder, read-only; anything else is refused.
func TestDirectoryInputBind(t *testing.T) {
	compose := `services:
  app:
    image: example/app:1
    healthcheck: {test: ["CMD", "true"]}
    deploy: {resources: {limits: {memory: 64m}}}
`
	mk := func(vol, kind string) string {
		return `schema: 2
modes:
  m: {title: M, project: p, reserve_mib: 1}
modules:
  app:
    compose: c/compose.yml
    services: [app]
    memory_mib: 64
    modes: [m]
    inputs:
      - {name: DIR, flag: dir, kind: ` + kind + `, description: d}
    overrides:
      app:
        volumes_add: ["` + vol + `"]
`
	}
	fs := fstest.MapFS{"c/compose.yml": {Data: []byte(compose)}}
	gen := func(body string) (*SetOut, error) {
		ms, err := Parse([]byte(body))
		if err != nil {
			return nil, err
		}
		return GenSet(fs, ms, "m", []string{"app"})
	}
	set, err := gen(mk("${DIR:-./data}:/data:ro", "directory"))
	if err != nil {
		t.Fatal(err)
	}
	if c := string(set.Compose); !strings.Contains(c, "- ${DIR:-./app/data}:/data:ro\n") {
		t.Errorf("bind:\n%s", c)
	}
	if strings.Join(set.Meta.Mkdirs, ",") != "app/data" {
		t.Errorf("mkdirs: %v", set.Meta.Mkdirs)
	}
	for name, body := range map[string]string{
		"writable":         mk("${DIR:-./data}:/data", "directory"),
		"not a directory":  mk("${DIR:-./data}:/data:ro", "address"),
		"default escapes":  mk("${DIR:-./../x}:/data:ro", "directory"),
		"undeclared input": mk("${OTHER:-./data}:/data:ro", "directory"),
		"absolute default": mk("${DIR:-/etc}:/data:ro", "directory"),
	} {
		if _, err := gen(body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
