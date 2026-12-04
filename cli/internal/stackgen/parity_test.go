package stackgen

import (
	"strings"
	"testing"
	"testing/fstest"
)

// The vocabulary #596 added, on a made-up repo: a module that runs nothing and
// publishes another module's port on loopback only, the imported secret kinds,
// and an override's `user` and `entrypoint`.

func parityModes(extra string) string {
	return `schema: 2
modes:
  mini:
    title: T
    project: p
    reserve_mib: 1
    publish: [{service: one, container: 80, env: P_PORT, default: 8080}]
modules:
  a: {core: true, compose: a/compose.yml, services: [one], memory_mib: 32, modes: [mini]}
  b: {compose: a/compose.yml, services: [two], memory_mib: 32, requires: [a]}
` + extra
}

func TestLoopbackPublishOnlyFromARequiredService(t *testing.T) {
	for _, c := range []struct{ extra, err string }{
		{`  c: {requires: [b], publish: [{service: two, container: 5432, env: C_PORT, default: 5432, loopback: true}]}` + "\n", ""},
		{`  c: {requires: [b], publish: [{service: two, container: 5432, env: C_PORT, default: 5432}]}` + "\n", "only on loopback"},
		{`  c: {requires: [a], publish: [{service: two, container: 5432, env: C_PORT, default: 5432, loopback: true}]}` + "\n", "no module it requires runs"},
		{`  c: {requires: [b], memory_mib: 8, publish: [{service: two, container: 5432, env: C_PORT, default: 5432, loopback: true}]}` + "\n", "runs no service"},
		{`  c: {requires: [b]}` + "\n", "at least one service"},
	} {
		_, err := Parse([]byte(parityModes(c.extra)))
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: got %v, want %q", c.extra, err, c.err)
		}
	}
	fsys := fstest.MapFS{
		"stack/modes.yml": {Data: []byte(parityModes(`  c: {requires: [b], publish: [{service: two, container: 5432, env: C_PORT, default: 5432, loopback: true}]}` + "\n"))},
		"a/compose.yml":   {Data: []byte(secretCompose)},
	}
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	set, err := GenSet(fsys, ms, "mini", []string{"c"})
	if err != nil {
		t.Fatal(err)
	}
	c := string(set.Compose)
	if !strings.Contains(c, "      - 127.0.0.1:${C_PORT:-5432}:5432\n") || strings.Contains(c, "${BOTHY_BIND:-127.0.0.1}:${C_PORT") {
		t.Errorf("a loopback row must bind 127.0.0.1 whatever --bind says:\n%s", c)
	}
	if !strings.Contains(c, "${BOTHY_BIND:-127.0.0.1}:${P_PORT:-8080}:80") {
		t.Error("the mode's own row still follows --bind")
	}
	var lo []PublishRow
	for _, p := range set.Meta.Publish {
		if p.Loopback {
			lo = append(lo, p)
		}
	}
	if len(lo) != 1 || lo[0].Bind("0.0.0.0") != "127.0.0.1" || set.Meta.Publish[0].Bind("0.0.0.0") != "0.0.0.0" {
		t.Errorf("stack.json must say which rows are loopback: %+v", set.Meta.Publish)
	}
	// without the module, nothing is published for it
	none, err := GenSet(fsys, ms, "mini", []string{"b"})
	if err != nil || strings.Contains(string(none.Compose), "5432") {
		t.Errorf("removing the module closes the port: %v", err)
	}
}

func TestImportedSecretKinds(t *testing.T) {
	for _, k := range []string{"token", "pem"} {
		if _, err := Parse([]byte(secretModes(`[{name: X, kind: `+k+`}]`, `[]`))); err != nil {
			t.Errorf("kind %s: %v", k, err)
		}
		if !ImportedKinds[k] {
			t.Errorf("kind %s must be imported-only", k)
		}
	}
	for _, k := range []string{"password", "hex32", "cookie"} {
		if ImportedKinds[k] {
			t.Errorf("kind %s is generated", k)
		}
	}
}

func TestOverrideUserAndEntrypoint(t *testing.T) {
	in := map[string]any{"command": []any{"set -e\necho repo"}, "entrypoint": []any{"/bin/bash", "-c"}}
	out, err := applyOverride(in, Override{User: InstallingUser, Entrypoint: []string{"/bin/bash", "/w.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["user"] != InstallingUser || strList(out["entrypoint"])[1] != "/w.sh" || strList(out["command"])[0] != "set -e\necho repo" {
		t.Errorf("got %+v", out)
	}
	for _, u := range []string{"0", "root", "0:0", "1000:1000", "${PUID}:0"} {
		if _, err := applyOverride(in, Override{User: u}); err == nil || !strings.Contains(err.Error(), "installing user") {
			t.Errorf("user %q: got %v", u, err)
		}
	}
}
