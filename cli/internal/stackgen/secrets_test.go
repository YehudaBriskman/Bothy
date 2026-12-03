package stackgen

import (
	"strings"
	"testing"
	"testing/fstest"
)

func secretModes(aSecrets, bSecrets string) string {
	return `schema: 2
modes:
  mini:
    title: T
    project: p
    reserve_mib: 1
    publish: [{service: one, container: 80, env: P_PORT, default: 8080}]
modules:
  a: {core: true, compose: a/compose.yml, services: [one], memory_mib: 32, modes: [mini], secrets: ` + aSecrets + `}
  b: {compose: a/compose.yml, services: [two], memory_mib: 32, requires: [a], secrets: ` + bSecrets + `}
`
}

const secretCompose = `services:
  one:
    image: reg.example/one:1@sha256:` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `
    deploy: {resources: {limits: {memory: 32m}}}
    healthcheck: {test: ["CMD", "true"]}
  two:
    image: reg.example/two:1@sha256:` + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" + `
    deploy: {resources: {limits: {memory: 32m}}}
    healthcheck: {test: ["CMD", "true"]}
`

func TestSecretsValidated(t *testing.T) {
	for _, c := range []struct{ a, b, err string }{
		{`[{name: PG_PASSWORD, kind: password}]`, `[{name: PG_PASSWORD, kind: password}, {name: COOKIE, kind: cookie}]`, ""},
		{`[{name: pg_password, kind: password}]`, `[]`, "an env name"},
		{`[{name: BOTHY_X, kind: password}]`, `[]`, "installer's own"},
		{`[{name: P_PORT, kind: password}]`, `[]`, "installer's own"},
		{`[{name: X, kind: rsa}]`, `[]`, "not one of password, hex32, cookie"},
		{`[{name: X, kind: hex32}, {name: X, kind: hex32}]`, `[]`, "twice"},
		{`[{name: X, kind: hex32}]`, `[{name: X, kind: cookie}]`, "one value"},
		{`[{name: X, kind: hex32, value: nope}]`, `[]`, "not found"},
	} {
		_, err := Parse([]byte(secretModes(c.a, c.b)))
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s / %s: got %v, want %q", c.a, c.b, err, c.err)
		}
	}
}

// The set's meta carries names and kinds (sorted, a shared one once); a set
// without secrets omits the field, so its stack.json is unchanged.
func TestSecretsInSetMeta(t *testing.T) {
	fsys := fstest.MapFS{
		"stack/modes.yml": {Data: []byte(secretModes(`[{name: PG_PASSWORD, kind: password}]`, `[{name: PG_PASSWORD, kind: password}, {name: COOKIE, kind: cookie}]`))},
		"a/compose.yml":   {Data: []byte(secretCompose)},
	}
	ms, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	set, err := GenSet(fsys, ms, "mini", []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	got := set.Meta.Secrets
	if len(got) != 2 || got[0] != (SecretRow{"COOKIE", "cookie"}) || got[1] != (SecretRow{"PG_PASSWORD", "password"}) {
		t.Errorf("set secrets: %+v", got)
	}
	core, _ := GenSet(fsys, ms, "mini", nil)
	if len(core.Meta.Secrets) != 1 || len(core.Meta.Modules[0].Secrets) != 1 {
		t.Errorf("core secrets: %+v %+v", core.Meta.Secrets, core.Meta.Modules)
	}
	real, _ := Load(fstest.MapFS{"stack/modes.yml": {Data: []byte(strings.ReplaceAll(secretModes(`[]`, `[]`), "secrets: []", ""))}, "a/compose.yml": {Data: []byte(secretCompose)}})
	none, err := GenSet(fsys, real, "mini", nil)
	if err != nil || none.Meta.Secrets != nil {
		t.Errorf("a set without secrets must omit them: %v %+v", err, none.Meta.Secrets)
	}
}
