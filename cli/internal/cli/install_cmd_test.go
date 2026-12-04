package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BothyBox/bothy/cli/internal/install"
)

func TestApplyArgsForwardsPolicyNeverDiscovery(t *testing.T) {
	_, flags, err := splitArgs([]string{"--root", "/x/bothy", "--to", "v2026.12.0", "--check", "--allow-downgrade", "--require-attestation", "--wait-timeout=9"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(applyArgs(flags), " ")
	want := "update --this-release --root=/x/bothy --wait-timeout=9 --allow-downgrade --require-attestation"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// --json changes nothing for an update that is not `--check`: it still runs the
// old path, which stops at the missing receipt before any network call.
func TestUpdateJSONWithoutCheckIsTheOldPath(t *testing.T) {
	var out, errb strings.Builder
	root := t.TempDir() + "/bothy"
	code := Run([]string{"--json", "update", "--root", root, "--config-dir", t.TempDir() + "/bothy"},
		IO{In: strings.NewReader(""), Out: &out, Err: &errb, Getenv: func(k string) string {
			if k == "HOME" {
				return t.TempDir()
			}
			return ""
		}, Version: "2026.11.2"})
	if code == 0 || !strings.Contains(errb.String(), "nothing is installed here") || out.Len() != 0 {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

// #543: one `bothy`. Run inside a development checkout, `bothy update` says
// which tool updates that box before it reports the missing receipt; outside
// one it says nothing of the kind.
func TestUpdateInACheckoutNamesJustUpgrade(t *testing.T) {
	updateIn := func(dir string) string {
		t.Chdir(dir)
		var out, errb strings.Builder
		home := t.TempDir()
		Run([]string{"update", "--root", t.TempDir() + "/bothy", "--config-dir", t.TempDir() + "/bothy"},
			IO{In: strings.NewReader(""), Out: &out, Err: &errb, Getenv: func(k string) string {
				if k == "HOME" {
					return home
				}
				return ""
			}, Version: "2026.11.2"})
		return errb.String()
	}
	co := t.TempDir()
	for _, d := range []string{".git", "apps/bothy-ops"} {
		if err := os.MkdirAll(filepath.Join(co, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(co, "apps/bothy-ops/updates.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := updateIn(co); !strings.Contains(got, "is a development checkout") || !strings.Contains(got, "just upgrade") {
		t.Errorf("in a checkout: %q", got)
	}
	if got := updateIn(t.TempDir()); strings.Contains(got, "development checkout") {
		t.Errorf("outside a checkout: %q", got)
	}
}

// #591: a repeated --with is merged (it is a list); any other repeated value
// flag is refused instead of keeping the last one silently.
func TestRepeatedFlags(t *testing.T) {
	_, flags, err := splitArgs([]string{"host", "install", "--with", "updater", "--with=cluster"})
	if err != nil || flags["with"] != "updater,cluster" {
		t.Fatalf("--with merged: %v %q", err, flags["with"])
	}
	if _, _, err := splitArgs([]string{"install", "--root", "/a/bothy", "--root", "/b/bothy"}); err == nil || !strings.Contains(err.Error(), "--root is given twice") {
		t.Fatalf("repeated --root: %v", err)
	}
	if _, flags, err := splitArgs([]string{"install", "--mode", "full", "--mode", "full", "--dry-run", "--dry-run"}); err != nil || flags["mode"] != "full" {
		t.Fatalf("the same value twice is harmless: %v", err)
	}
}

// #542 decision 5: install and migrate fail closed unless --skip-attestation.
func TestAttestFlags(t *testing.T) {
	var o install.Options
	if err := attestFlags(&o, map[string]string{}); err != nil || !o.AttestFailClosed || o.SkipAttestation {
		t.Fatalf("default: %v %+v", err, o)
	}
	o = install.Options{}
	if err := attestFlags(&o, map[string]string{"skip-attestation": "true"}); err != nil || !o.SkipAttestation {
		t.Fatalf("--skip-attestation: %v %+v", err, o)
	}
	if err := attestFlags(&o, map[string]string{"skip-attestation": "true", "require-attestation": "true"}); err == nil {
		t.Fatal("both flags accepted")
	}
}
