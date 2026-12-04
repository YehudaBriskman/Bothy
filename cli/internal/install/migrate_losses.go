package install

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// What a migrated box would LOSE, by name (#589). The dry run's "not migrated /
// unsupported" list is what the owner reads before the window, so everything
// the checkout does that the installed box will not do is named here with its
// consequence - never left for the owner to supplement from memory.

// closedPortUsers: who on a dev box uses a port that the installed stack does
// not publish, and what replaces it. Ports a module of the set publishes are
// not "closed" and never reach this table.
var closedPortUsers = map[int]string{
	5432: "psql and a database MCP server on this machine (postgresql://...@127.0.0.1:5432); the postgres-port module publishes it on 127.0.0.1 - add it with `bothy module add postgres-port`",
	8428: "VictoriaMetrics' own UI and API (vmui, `just doctor`): on the installed box the portal's queries go through /-/api/prom/* behind the login, and Grafana reads it by name",
	3100: "Loki's API, and the in-cluster Alloy DaemonSet that pushes pod logs to the host's :3100 (k8s/monitoring/alloy.yaml): its pushes fail; the cluster module's Alloy reads pod logs through the API server instead (k8s/monitoring/pod-logs-rbac.yaml)",
	9100: "node-exporter's page: on the installed box /-/api/node/metrics",
	8082: "cAdvisor's UI: it holds the host, so an installed box never publishes it; its numbers are in VictoriaMetrics and Grafana",
	8100: "the Files sandbox origin (raw file bytes, archives): an installed box routes neither",
}

// envKeyConsequence: what stops when a checkout .env key is left behind.
func envKeyConsequence(k string) string {
	switch {
	case strings.HasPrefix(k, "GF_SMTP_"):
		return "Grafana's mail (alert e-mail) stops: the installed Grafana has no SMTP settings"
	case k == "ALERT_EMAIL_TO":
		return "where Grafana's alert e-mail went; with no SMTP settings nothing is sent"
	case k == "BOTHY_BACKUP_MIRROR":
		return "the backups' second copy on another device stops unless the installed backup is given it (#588)"
	case k == "OCI_NODE":
		return "the OCI data sources' node: with no monitoring/oci-auth.env there is nothing to carry it for"
	}
	return ""
}

// losses is the list the dry run prints under "not migrated / unsupported".
func (m *migration) losses() []string {
	var out []string
	// Settings > Users & roles, Credentials, Backups, Audit (settings-admin)
	if m.st.hasModule("settings-admin") {
		out = append(out, "Settings > Users & roles, Credentials, Backups and Audit: carried (settings-admin), behind the operator role as on the dev box. The Keycloak client bothy-admin keeps its secret (keycloak-init reads it from the adopted realm; the checkout's file is not copied). Credentials and Backups need the host layer's inventory timer (core: any --host)")
	} else if m.st.hasModule("ops") {
		out = append(out, "Settings > Users & roles, Credentials, Backups and Audit: LOST - this set has no settings-admin module, so /-/api/admin/* answers the portal page")
	}
	// Grafana's OCI data sources
	switch {
	case m.ociFile != "":
		out = append(out, "Grafana's OCI data sources (OCI Prometheus, OCI Loki, OCI Tempo): carried (oci-sources) - the node from .env's OCI_NODE, the token and CA imported from "+m.ociFile+" (never printed)")
	case m.ociSkip != "":
		out = append(out, "Grafana's OCI data sources (OCI Prometheus, OCI Loki, OCI Tempo): NOT carried - "+m.ociSkip)
	}
	// closed ports, by what used them
	var closed []string
	inst := m.installedPorts()
	for _, r := range m.ports {
		if _, ok := inst[r.Port]; !ok {
			closed = append(closed, strconv.Itoa(r.Port))
		}
	}
	if len(closed) > 0 {
		out = append(out, "ports "+strings.Join(closed, ", ")+" close: anything on this machine that used them loses them (each closed row under ports says who)")
	}
	// .env keys left behind, by consequence
	var keys []string
	for _, k := range m.otherKeys {
		if k == "BOTHY_BACKUP_MIRROR" && m.mirror != "" {
			continue // carried into the host layer's host.env (--host), as "the host layer" section says
		}
		if c := envKeyConsequence(k); c != "" {
			keys = append(keys, k+": "+c)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, ".env "+k)
	}
	return out
}

// ociAuthFile is the checkout's oci-auth.env (scripts/gen-oci-grafana-token.sh
// writes it under BOTHY_MONITORING_SECRETS), when it exists.
func (m *migration) ociAuthFile() string {
	dir := m.checkoutVar("BOTHY_MONITORING_SECRETS", "")
	if dir == "" || !filepath.IsAbs(dir) {
		dir = filepath.Join(m.mo.From, "monitoring")
	}
	f := filepath.Join(dir, "oci-auth.env")
	if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
		return f
	}
	return ""
}

// readOCI carries Grafana's OCI data sources (#596): with an oci-auth.env and
// .env's OCI_NODE, the migrate adds oci-sources and imports the token and CA
// from that file, exactly as it imports .env. Only the two declared names are
// taken (its OCI_K8S_SERVER is rebuilt from OCI_NODE); values are checked
// here, before anything stops, and never printed.
func (m *migration) readOCI() {
	f := m.ociAuthFile()
	if f == "" || m.env == nil {
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		m.ociSkip = f + " does not read (" + err.Error() + ")"
		return
	}
	kv, err := ParseEnvFile(b)
	switch {
	case err != nil:
		m.ociSkip = f + ": " + err.Error()
		return
	case m.env["OCI_NODE"] == "":
		m.ociSkip = ".env has no OCI_NODE; after the migrate: `bothy module add oci-sources --oci-node ADDR --import-env " + f + "`"
		return
	case CheckInput("address", m.env["OCI_NODE"]) != nil:
		m.ociSkip = ".env's OCI_NODE is not an address"
		return
	}
	for _, k := range []struct{ name, kind string }{{"OCI_K8S_TOKEN", "token"}, {"OCI_K8S_CA", "pem"}} {
		if err := checkKind(k.kind, kv[k.name]); err != nil || kv[k.name] == "" {
			m.ociSkip = f + "'s " + k.name + " is missing or malformed"
			return
		}
		if v := m.env[k.name]; v != "" && v != kv[k.name] {
			m.ociSkip = ".env and " + f + " disagree on " + k.name
			return
		}
	}
	for _, k := range []string{"OCI_K8S_TOKEN", "OCI_K8S_CA"} {
		m.env[k] = kv[k] // compared by sha256 after the install, like .env's
	}
	m.ociFile = f
	m.addModules = append(m.addModules, "oci-sources")
}

func (m *migration) importExtra() []string {
	if m.ociFile == "" {
		return nil
	}
	return []string{m.ociFile}
}
