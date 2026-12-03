package cli

import (
	"strings"
	"testing"
)

func runMigrate(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb strings.Builder
	home := t.TempDir()
	code := Run(append([]string{"migrate"}, args...), IO{In: strings.NewReader(""), Out: &out, Err: &errb, Getenv: func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}, Version: "2026.11.2"})
	return code, out.String(), errb.String()
}

func TestMigrateCommandLine(t *testing.T) {
	if code, out, _ := runMigrate(t, "--help"); code != 0 || !strings.Contains(out, "bothy migrate --back --from DIR") {
		t.Errorf("help: %d\n%s", code, out)
	}
	if code, _, errb := runMigrate(t, "--from", t.TempDir(), "--import-env", "/x/.env"); code != 64 || !strings.Contains(errb, "imports the checkout's own .env") {
		t.Errorf("--import-env: %d %s", code, errb)
	}
	if code, _, errb := runMigrate(t, "--from", t.TempDir(), "--back=yes"); code != 64 || !strings.Contains(errb, "--back takes no value") {
		t.Errorf("--back=yes: %d %s", code, errb)
	}
	// a directory that is not a checkout is refused before anything is read
	if code, _, errb := runMigrate(t, "--from", t.TempDir(), "--dry-run"); code != 64 || !strings.Contains(errb, "is not a BothyBox checkout") {
		t.Errorf("not a checkout: %d %s", code, errb)
	}
	var out strings.Builder
	_ = help(&out)
	if !strings.Contains(out.String(), "migrate --from DIR") {
		t.Error("bothy help does not list migrate")
	}
}
