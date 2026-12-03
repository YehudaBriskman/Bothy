package install

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/BothyBox/bothy/cli/internal/stackgen"
)

// A module's own publish rows (#532): --port moves only the mode's first row,
// every other row publishes its declared default, and each is port-checked.
func TestModulePublishRows(t *testing.T) {
	st := &Stack{Meta: stackgen.Meta{Publish: []stackgen.PublishRow{
		{Service: "traefik", Container: 80, Env: "BOTHY_HTTP_PORT", Default: 80},
		{Service: "grafana", Container: 3000, Env: "BOTHY_GRAFANA_PORT", Default: 3000},
	}}}
	env := string(EnvFile(st, Options{Bind: "127.0.0.1", Port: 8080}, nil, nil))
	if !strings.Contains(env, "BOTHY_HTTP_PORT=8080\n") || !strings.Contains(env, "BOTHY_GRAFANA_PORT=3000\n") {
		t.Errorf("--port must move only the first row:\n%s", env)
	}
	f := newHost()
	f.listeners[3000] = []string{"127.0.0.1"}
	f.cmds["docker ps --filter publish=3000 --format {{.Names}}"] = "other\n"
	pf := Preflight(context.Background(), f, PreflightIn{Stack: st, Bind: "127.0.0.1", Port: 8080, DataDir: t.TempDir()})
	var got []string
	for _, c := range pf {
		if c.ID == "port" {
			got = append(got, string(c.Level)+" "+c.Msg)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], "127.0.0.1:8080 is free") || !strings.Contains(got[1], "127.0.0.1:3000 is already in use") {
		t.Errorf("port checks: %q", got)
	}
}

// The host-access exception is printed with its reason, so a person sees it
// before anything is applied (install, and module add for what is new).
func TestHostAccessIsShown(t *testing.T) {
	var out strings.Builder
	pr := func(f string, a ...any) { fmt.Fprintf(&out, f+"\n", a...) }
	printHostAccess(pr, nil)
	if out.Len() != 0 {
		t.Error("nothing to show must print nothing")
	}
	printHostAccess(pr, []stackgen.HostAccessRow{
		{Module: "metrics", Service: "cadvisor", Binds: []string{"/sys", "/var/run/docker.sock"}, Privileged: true, Reason: "per-container numbers"},
	})
	s := out.String()
	for _, must := range []string{"host access", "cadvisor (module metrics)", "/var/run/docker.sock (read-only)", "privileged", "why: per-container numbers"} {
		if !strings.Contains(s, must) {
			t.Errorf("output lacks %q:\n%s", must, s)
		}
	}
}
