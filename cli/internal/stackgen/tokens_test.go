package stackgen

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A mode that runs bothy-ops (standard, #534) mounts its token directory READ-ONLY (the repo
// compose's shape), and bothy-ops itself has no docker socket: tokens are minted on the host only,
// and container actions go through the socket proxies.
func TestInstalledModeNeverRunsBothyOpsWithoutAReadOnlyTokenStore(t *testing.T) {
	out, err := Generate(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for p, b := range out {
		if !strings.HasSuffix(p, "compose.yml.tmpl") {
			continue
		}
		s := string(b)
		if !strings.Contains(s, "bothy-ops:") {
			continue
		}
		if !strings.Contains(s, "/tokens:ro") {
			t.Errorf("%s runs bothy-ops without a read-only /tokens mount", p)
		}
		// bothy-ops itself never holds the socket: it acts through the proxies
		// (decision 2 of #530); TestInstalledEdgeIsSocketlessAndHostless holds
		// every other service to its host_access row.
		var doc struct {
			Services map[string]map[string]any `yaml:"services"`
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		ops, _ := json.Marshal(doc.Services["bothy-ops"])
		if strings.Contains(string(ops), "docker.sock") || strings.Contains(string(ops), "privileged") || strings.Contains(s, "Host(") {
			t.Errorf("%s: bothy-ops holds the socket, or a Host rule in an installed stack", p)
		}
	}
}
