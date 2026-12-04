package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/BothyBox/bothy/cli/internal/stackgen"
)

var testSecrets = []stackgen.SecretRow{{Name: "CLIENT_SECRET", Kind: "hex32"}, {Name: "COOKIE_SECRET", Kind: "cookie"}, {Name: "PG_PASSWORD", Kind: "password"}}

// withSecrets makes every generated set declare testSecrets (the embedded
// catalogue declares none yet).
func withSecrets(t *testing.T) {
	t.Helper()
	stackHook = func(st *Stack) { st.Meta.Secrets = append([]stackgen.SecretRow{}, testSecrets...) }
	t.Cleanup(func() { stackHook = nil })
}

func heldSecrets(t *testing.T, o Options) map[string][]byte {
	t.Helper()
	got := map[string][]byte{}
	for _, r := range testSecrets {
		b, err := os.ReadFile(o.secretPath(r.Name))
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		got[r.Name] = b
	}
	return got
}

// noLeak fails when any held value appears in text (output, receipt, a log).
func noLeak(t *testing.T, where, text string, held map[string][]byte) {
	t.Helper()
	for n, v := range held {
		if strings.Contains(text, string(v)) {
			t.Errorf("%s contains the value of %s", where, n)
		}
	}
}

func TestGenerateSecretFormats(t *testing.T) {
	for kind, re := range map[string]*regexp.Regexp{
		"password": regexp.MustCompile(`^[A-Za-z0-9]{24}$`),
		"hex32":    regexp.MustCompile(`^[0-9a-f]{64}$`),
		"cookie":   regexp.MustCompile(`^[A-Za-z0-9_-]{43}=$`),
	} {
		a, err := GenerateSecret(kind)
		b, _ := GenerateSecret(kind)
		if err != nil || !re.MatchString(a) || a == b {
			t.Errorf("%s: %q %v (or not fresh)", kind, a, err)
		}
		if kind == "cookie" {
			if k, err := base64.URLEncoding.DecodeString(a); err != nil || len(k) != 32 {
				t.Errorf("cookie does not decode to 32 bytes: %v", err)
			}
		}
		if kind == "hex32" {
			if k, _ := hex.DecodeString(a); len(k) != 32 {
				t.Error("hex32 is not 32 bytes")
			}
		}
	}
	if _, err := GenerateSecret("rsa"); err == nil {
		t.Error("an unknown kind generated something")
	}
}

// The acceptance test of #533: generated once with the right modes, rendered
// only into .env, never printed or recorded; byte-identical after a re-run, an
// update and a rollback point; kept by uninstall, removed by --purge.
func TestSecretsGeneratedOnceAndKept(t *testing.T) {
	withSecrets(t)
	b := newBoxWith(t, nil)
	o := b.o
	held := heldSecrets(t, o)
	for p, want := range map[string]os.FileMode{
		o.secretsDir(): 0o700, o.ConfigDir: 0o700, filepath.Join(o.stackDir(), ".env"): 0o600,
		o.secretPath("PG_PASSWORD"): 0o600, o.secretPath("COOKIE_SECRET"): 0o600, o.secretPath("CLIENT_SECRET"): 0o600,
	} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %o", p, err, want)
		}
	}
	env := b.readFile(".env")
	for n, v := range held {
		if !strings.Contains(env, "\n"+n+"="+string(v)+"\n") {
			t.Errorf(".env lacks %s", n)
		}
	}
	noLeak(t, "install output", b.out, held)
	for _, n := range []string{"generate CLIENT_SECRET (hex32), COOKIE_SECRET (cookie), PG_PASSWORD (password)", "never regenerated or printed"} {
		if !strings.Contains(b.out, n) {
			t.Errorf("plan does not say %q:\n%s", n, b.out)
		}
	}
	rb, _ := os.ReadFile(o.receiptPath())
	noLeak(t, "receipt.json", string(rb), held)
	// no other file under the install root carries a value
	_ = filepath.Walk(o.DataDir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && p != filepath.Join(o.stackDir(), ".env") {
			bb, _ := os.ReadFile(p)
			noLeak(t, p, string(bb), held)
		}
		return nil
	})

	// re-run: nothing to do, same bytes
	var out bytes.Buffer
	if err := Install(context.Background(), b.h, o, &out); err != nil || !strings.Contains(out.String(), "nothing to do") {
		t.Fatalf("re-run: %v\n%s", err, out.String())
	}
	assertSame(t, "re-run", held, heldSecrets(t, o))

	// a lost .env is rewritten from the held values, not regenerated
	envPath := filepath.Join(o.stackDir(), ".env")
	_ = os.Remove(envPath)
	b.h.cmds[b.ca("ps", "--format", "json")] = ""
	out.Reset()
	if err := Install(context.Background(), b.h, o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if b.readFile(".env") != env {
		t.Error("a rewritten .env differs")
	}
	assertSame(t, "rewrite .env", held, heldSecrets(t, o))
	b.h.cmds[b.ca("ps", "--format", "json")] = `{"Service":"bothy-web","State":"running","Health":"healthy"}
{"Service":"traefik","State":"running","Health":"healthy"}
{"Service":"bothy-files","State":"running","Health":"healthy"}
`

	// update to a new release
	b.toRelease("2026.11.1", commit2, 'd', 'e', 'f', true)
	b.rev, b.web = commit2, []byte("<html>portal 2</html>")
	b.h.cmds[b.ca("exec", "-T", "bothy-web", "cat", "/usr/share/nginx/html/index.html")] = string(b.web)
	out.Reset()
	if err := Update(context.Background(), b.h, b.o, false, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	assertSame(t, "update", held, heldSecrets(t, o))
	noLeak(t, "update output", out.String(), held)
	env2 := b.readFile(".env")
	for n, v := range held {
		if !strings.Contains(env2, "\n"+n+"="+string(v)+"\n") {
			t.Errorf(".env after update lacks %s", n)
		}
	}
	if fi, err := os.Stat(filepath.Join(o.DataDir, "previous", "stack", ".env")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the rollback point's .env: %v", err)
	}

	// uninstall keeps them; --purge removes them
	b.h.cmds[b.ca("down", "--remove-orphans")] = ""
	if err := Uninstall(context.Background(), b.h, UninstallOptions{DataDir: o.DataDir, ConfigDir: o.ConfigDir}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	assertSame(t, "uninstall", held, heldSecrets(t, o))
	if err := Install(context.Background(), b.h, b.o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	assertSame(t, "re-install after uninstall", held, heldSecrets(t, o))
	out.Reset()
	if err := Uninstall(context.Background(), b.h, UninstallOptions{DataDir: o.DataDir, ConfigDir: o.ConfigDir, Purge: true, In: strings.NewReader(PurgePhrase + "\n")}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	noLeak(t, "purge output", out.String(), held)
	for _, r := range testSecrets {
		if _, err := os.Stat(o.secretPath(r.Name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("purge left %s", r.Name)
		}
	}
}

func assertSame(t *testing.T, when string, a, b map[string][]byte) {
	t.Helper()
	for n := range a {
		if !bytes.Equal(a[n], b[n]) {
			t.Errorf("%s changed %s", when, n)
		}
	}
}

// --import-env takes the values verbatim (quotes and all characters but the
// one surrounding pair), generates only what the file lacks, renders a value
// compose would otherwise interpolate in single quotes, and never replaces a
// held secret with a different import.
func TestImportEnvVerbatim(t *testing.T) {
	withSecrets(t)
	dir := t.TempDir()
	imp := filepath.Join(dir, "old.env")
	if err := os.WriteFile(imp, []byte("# a checkout .env\nBOX_IP=10.0.0.1\nexport PG_PASSWORD='p$w d#1'\nCLIENT_SECRET=abc123def456\nCOOKIE_SECRET=\n"), 0o600); err != nil { // gitleaks:allow - a test fixture, not a credential
		t.Fatal(err)
	}
	b := newBoxWith(t, func(o *Options) { o.ImportEnv = imp })
	o := b.o
	held := heldSecrets(t, o)
	if string(held["PG_PASSWORD"]) != "p$w d#1" || string(held["CLIENT_SECRET"]) != "abc123def456" {
		t.Fatalf("not verbatim: %q %q", held["PG_PASSWORD"], held["CLIENT_SECRET"])
	}
	if len(held["COOKIE_SECRET"]) != 44 {
		t.Error("an empty imported value must be generated")
	}
	env := b.readFile(".env")
	if !strings.Contains(env, "\nPG_PASSWORD='p$w d#1'\n") || !strings.Contains(env, "\nCLIENT_SECRET=abc123def456\n") { // gitleaks:allow - a test fixture, not a credential
		t.Errorf(".env rendering:\n%s", env)
	}
	if !strings.Contains(b.out, "import: 2 secret(s)") || !strings.Contains(b.out, "generate COOKIE_SECRET (cookie)") || !strings.Contains(b.out, "import CLIENT_SECRET, PG_PASSWORD") {
		t.Errorf("plan output:\n%s", b.out)
	}
	noLeak(t, "install output", b.out, held)

	// the same import again: fine, nothing changes
	if err := Install(context.Background(), b.h, o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// a different value is refused, and the message does not carry it
	_ = os.WriteFile(imp, []byte("PG_PASSWORD=other-value-xyz\n"), 0o600)
	var out bytes.Buffer
	err := Install(context.Background(), b.h, o, &out)
	if err == nil || !strings.Contains(err.Error(), "never overwritten") || strings.Contains(err.Error()+out.String(), "other-value-xyz") {
		t.Fatalf("conflict: %v\n%s", err, out.String())
	}
	assertSame(t, "refused import", held, heldSecrets(t, o))
}

func TestHeldSecretRules(t *testing.T) {
	withSecrets(t)
	o := opts(t)
	st, err := LoadStackSet("mini", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(o.secretsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// a hand-written file with a newline and a loose mode is read, kept, tightened
	_ = os.WriteFile(o.secretPath("PG_PASSWORD"), []byte("handmade\n"), 0o644)
	if s := scanSecrets(o, st); !s.loosePerm || s.held["PG_PASSWORD"] != "handmade" || len(s.missing) != 2 {
		t.Fatalf("scan: %+v", s)
	}
	if err := ensureSecrets(o, st); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(o.secretPath("PG_PASSWORD")); fi.Mode().Perm() != 0o600 {
		t.Error("mode not tightened")
	}
	if b, _ := os.ReadFile(o.secretPath("PG_PASSWORD")); string(b) != "handmade\n" {
		t.Error("a held value was rewritten")
	}
	// an empty (corrupt) file is refused with exit 74 and not replaced
	_ = os.WriteFile(o.secretPath("CLIENT_SECRET"), nil, 0o600)
	var ce *CodedError
	if err := ensureSecrets(o, st); !errors.As(err, &ce) || ce.Code != ExitCorrupt {
		t.Fatalf("empty secret: %v", err)
	}
	if b, _ := os.ReadFile(o.secretPath("CLIENT_SECRET")); len(b) != 0 {
		t.Error("a corrupt secret was replaced")
	}
}

func TestDryRunListsSecretsAndWritesNone(t *testing.T) {
	withSecrets(t)
	o := opts(t)
	var out bytes.Buffer
	if err := Install(context.Background(), newHost(), o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "generate CLIENT_SECRET (hex32), COOKIE_SECRET (cookie), PG_PASSWORD (password)") {
		t.Errorf("dry run does not list the secrets:\n%s", out.String())
	}
	if _, err := os.Stat(o.ConfigDir); err == nil {
		t.Error("dry run created the config dir")
	}
}

func TestParseEnvFile(t *testing.T) {
	m, err := ParseEnvFile([]byte("A=1\r\n  # c\n\nexport B=\"x y\"\nC=a=b\nD='q'\nE=\"unbalanced\n"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"A": "1", "B": "x y", "C": "a=b", "D": "q", "E": "\"unbalanced"} {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
	if _, err := ParseEnvFile([]byte("A=1\nsecret-without-equals\n")); err == nil || strings.Contains(err.Error(), "secret-without") {
		t.Errorf("bad line: %v", err)
	}
}

// Imported-only kinds (#596): a token and a certificate somebody else issued
// are never generated. Without an import they stay unset (no file, no .env
// line, said in the plan); with one they are taken verbatim, the certificate
// rendered so compose restores its line breaks; a wrong shape is refused
// without echoing it.
func TestImportedOnlySecretsAreNeverGenerated(t *testing.T) {
	stackHook = func(st *Stack) {
		st.Meta.Secrets = append([]stackgen.SecretRow{}, testSecrets...)
		st.Meta.Secrets = append(st.Meta.Secrets, stackgen.SecretRow{Name: "REMOTE_CA", Kind: "pem"}, stackgen.SecretRow{Name: "REMOTE_TOKEN", Kind: "token"})
	}
	t.Cleanup(func() { stackHook = nil })

	b := newBox(t)
	for _, n := range []string{"REMOTE_CA", "REMOTE_TOKEN"} {
		if _, err := os.Stat(b.o.secretPath(n)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written without an import: %v", n, err)
		}
		if strings.Contains(b.readFile(".env"), n+"=") {
			t.Errorf("%s is in .env without an import", n)
		}
	}
	if !strings.Contains(b.out, "not set, because they are only ever imported (--import-env) and are not: REMOTE_CA, REMOTE_TOKEN") {
		t.Errorf("plan output:\n%s", b.out)
	}

	dir := t.TempDir()
	imp := filepath.Join(dir, "remote-auth.env")
	ca := `-----BEGIN CERTIFICATE-----\nQUJDREVGR0hJSktMTU5PUA==\nUVJTVFVWV1hZWg==\n-----END CERTIFICATE-----` // a test fixture, not a certificate
	tok := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.c2lnbmF0dXJlLWZpeHR1cmU"                                  // gitleaks:allow - a test fixture, not a credential
	if err := os.WriteFile(imp, []byte("REMOTE_SERVER=https://10.0.0.9:6443\nREMOTE_TOKEN="+tok+"\nREMOTE_CA=\""+ca+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.o.ImportEnv = imp
	var out bytes.Buffer
	if err := Install(context.Background(), b.h, b.o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for n, want := range map[string]string{"REMOTE_TOKEN": tok, "REMOTE_CA": ca} {
		got, err := os.ReadFile(b.o.secretPath(n))
		if err != nil || string(got) != want {
			t.Errorf("%s: %v %q", n, err, got)
		}
	}
	env := b.readFile(".env")
	if !strings.Contains(env, "\nREMOTE_CA=\""+ca+"\"\n") || !strings.Contains(env, "\nREMOTE_TOKEN="+tok+"\n") {
		t.Errorf(".env rendering:\n%s", env)
	}
	noLeak(t, "install output", out.String(), map[string][]byte{"REMOTE_TOKEN": []byte(tok), "REMOTE_CA": []byte(ca)})

	for _, bad := range []string{"REMOTE_TOKEN=has space and $dollar\n", "REMOTE_CA=\"-----BEGIN CERTIFICATE-----\\n$(id)\\n-----END CERTIFICATE-----\"\n"} {
		b2 := newBoxWith(t, func(o *Options) {})
		f := filepath.Join(t.TempDir(), "bad.env")
		_ = os.WriteFile(f, []byte(bad), 0o600)
		b2.o.ImportEnv = f
		var o2 bytes.Buffer
		err := Install(context.Background(), b2.h, b2.o, &o2)
		if err == nil || strings.Contains(err.Error()+o2.String(), "$(id)") || strings.Contains(err.Error()+o2.String(), "dollar") {
			t.Errorf("%q: got %v", bad, err)
		}
	}
}

func TestCheckKind(t *testing.T) {
	for _, c := range []struct {
		kind, v string
		ok      bool
	}{
		{"token", "abcdefghijklmnop.qrs-_~+/=", true},
		{"token", "short", false},
		{"token", "with space in it here", false},
		{"pem", `-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----`, true},
		{"pem", `-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\nREVG\n-----END CERTIFICATE-----\n`, true},
		{"pem", "-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----", false}, // real line breaks: not one line
		{"pem", `-----BEGIN CERTIFICATE-----\n"x"\n-----END CERTIFICATE-----`, false},
		{"password", "anything", true},
	} {
		if err := checkKind(c.kind, c.v); (err == nil) != c.ok {
			t.Errorf("%s %q: %v", c.kind, c.v, err)
		}
	}
}
