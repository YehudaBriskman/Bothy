package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostCommandHelpAndRefusals(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home, "PATH": "/usr/bin:/bin"}
	run1 := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := Run(args, IO{Out: &out, Err: &errb, Getenv: func(k string) string { return env[k] }, Version: "1.2.3"})
		return code, out.String() + errb.String()
	}
	if code, s := run1("host", "--help"); code != 0 || !strings.Contains(s, "bothy host install") || !strings.Contains(s, "never runs sudo") {
		t.Errorf("host --help: %d\n%s", code, s)
	}
	if code, s := run1("help"); code != 0 || !strings.Contains(s, "host install|status|remove") {
		t.Errorf("help does not list host: %d\n%s", code, s)
	}
	if code, _ := run1("host", "install", "--bogus"); code == 0 {
		t.Error("an unknown flag was accepted")
	}
	// nothing installed: status says so and succeeds; install refuses
	if code, s := run1("host", "status", "--root", filepath.Join(home, "bothy")); code != 0 || !strings.Contains(s, "not installed") {
		t.Errorf("status on an empty root: %d\n%s", code, s)
	}
	if code, s := run1("host", "install", "--dry-run", "--root", filepath.Join(home, "bothy")); code == 0 || !strings.Contains(s, "no receipt") {
		t.Errorf("install with no receipt: %d\n%s", code, s)
	}
	// #563: `install --host` is a bare flag: it never swallows the next flag
	if code, s := run1("install", "--host", "--mode", "bogus"); code == 0 || !strings.Contains(s, `mode "bogus" is not in this build`) {
		t.Errorf("install --host --mode bogus: %d\n%s", code, s)
	}
	if code, s := run1("install", "--help"); code != 0 || !strings.Contains(s, "--host") || !strings.Contains(s, "bothy host install") {
		t.Errorf("install --help does not document --host: %d\n%s", code, s)
	}
}
