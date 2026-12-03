package cli

import (
	"strings"
	"testing"
)

func TestInstallOptionsBindAndPaths(t *testing.T) {
	env := map[string]string{"HOME": "/home/José Smith"}
	io := IO{Getenv: func(k string) string { return env[k] }, Version: "2026.11.0"}

	for _, bad := range []string{"localhost", "foo", "127.0.0", "80"} {
		if _, err := installOptions(map[string]string{"bind": bad}, io); err == nil || !strings.Contains(err.Error(), "not an IP address") {
			t.Errorf("--bind %q: %v", bad, err)
		}
	}
	for _, good := range []string{"127.0.0.1", "0.0.0.0", "::1", "192.168.1.5"} {
		if _, err := installOptions(map[string]string{"bind": good}, io); err != nil {
			t.Errorf("--bind %q refused: %v", good, err)
		}
	}
	// A home with a space and a non-ASCII name is an ordinary home.
	o, err := installOptions(map[string]string{}, io)
	if err != nil || !strings.HasPrefix(o.DataDir, "/home/José Smith/.local/share/bothy") || !strings.HasPrefix(o.ConfigDir, "/home/José Smith/.config/bothy") {
		t.Fatalf("%+v %v", o, err)
	}
	// No HOME at all is a clear error, not a path under "".
	if _, err := installOptions(map[string]string{}, IO{Getenv: func(string) string { return "" }}); err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Errorf("empty HOME: %v", err)
	}
}

func TestInstallOptionsImportEnv(t *testing.T) {
	io := IO{Getenv: func(k string) string { return map[string]string{"HOME": "/home/u"}[k] }, Version: "2026.11.0"}
	o, err := installOptions(map[string]string{"import-env": "/srv/old/.env"}, io)
	if err != nil || o.ImportEnv != "/srv/old/.env" {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := installOptions(map[string]string{"import-env": "rel.env"}, io); err != nil || !strings.HasSuffix(o.ImportEnv, "/rel.env") || !strings.HasPrefix(o.ImportEnv, "/") {
		t.Errorf("relative --import-env: %q %v", o.ImportEnv, err)
	}
	for _, bad := range []string{"", noValue, "true"} {
		if _, err := installOptions(map[string]string{"import-env": bad}, io); err == nil || !strings.Contains(err.Error(), "needs a file") {
			t.Errorf("--import-env %q: %v", bad, err)
		}
	}
	if err := cmdUpdate(nil, map[string]string{"import-env": "/x"}, globals{}, io); err == nil || !strings.Contains(err.Error(), "never replaces a secret") {
		t.Errorf("update --import-env: %v", err)
	}
}

// The modes come from the embedded stack/modes.yml (#534): standard is accepted,
// an unknown mode names the ones this build has, and the help lists each with
// its title, never a literal "the only mode in this build".
func TestInstallModesComeFromTheCatalogue(t *testing.T) {
	io := IO{Getenv: func(k string) string { return map[string]string{"HOME": "/home/u"}[k] }, Version: "2026.11.0"}
	for _, m := range []string{"", "mini", "standard", "full", "custom"} {
		o, err := installOptions(map[string]string{"mode": m}, io)
		want := m
		if m == "" {
			want = "mini"
		}
		if err != nil || o.Mode != want {
			t.Errorf("--mode %q: %+v %v", m, o.Mode, err)
		}
	}
	if _, err := installOptions(map[string]string{"mode": "huge"}, io); err == nil || !strings.Contains(err.Error(), "have: custom, full, mini, standard") {
		t.Errorf("--mode huge: %v", err)
	}
	for _, want := range []string{"mini      Bivvy - ", "standard  Bothy - ", "full      Basecamp - ", "custom    Cairn - ", "metrics", "--mode MODE",
		"--modules", "--box-ip", "--login-email", "--kube-context"} {
		if !strings.Contains(installHelp, want) {
			t.Errorf("help lacks %q:\n%s", want, installHelp)
		}
	}
	if strings.Contains(installHelp, "only mode") || strings.Contains(installHelp, "{{MODES}}") || strings.Contains(installHelp, "{{INPUTS}}") {
		t.Errorf("help still hard-wires the mode list")
	}
}

func TestExposeUnauthenticatedFlag(t *testing.T) {
	io := IO{Getenv: func(k string) string { return map[string]string{"HOME": "/home/u"}[k] }, Version: "2026.11.0"}
	_, flags, err := splitArgs([]string{"--expose-unauthenticated", "--bind", "0.0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := installOptions(flags, io)
	if err != nil || !o.ExposeUnauthenticated || o.Bind != "0.0.0.0" {
		t.Fatalf("%+v %v", o, err)
	}
	if o, _ := installOptions(map[string]string{}, io); o.ExposeUnauthenticated {
		t.Error("the opt-in must default to off")
	}
	if !strings.Contains(installHelp, "--expose-unauthenticated") {
		t.Error("help lacks --expose-unauthenticated")
	}
}
