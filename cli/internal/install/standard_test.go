package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A release manifest that carries every image standard needs.
func standardRelease(t *testing.T, version string) (mpath, cpath string) {
	t.Helper()
	own := ""
	for i, k := range []string{"bothy-web", "bothy-files", "bothy-ops", "bothy-settings"} {
		if i > 0 {
			own += ","
		}
		own += fmt.Sprintf("%q:{\"ref\":\"ghcr.io/o/%s@%s\",\"platforms\":[\"linux/amd64\",\"linux/arm64\"]}", k, k, digest(byte('a'+i)))
	}
	third := ""
	for i, k := range []string{"traefik", "victoria-metrics", "cadvisor", "node-exporter", "loki", "alloy", "docker-socket-proxy"} {
		if i > 0 {
			third += ","
		}
		third += fmt.Sprintf("%q:{\"ref\":\"up/%s@%s\"}", k, k, digest(byte('0'+i)))
	}
	mb := []byte(fmt.Sprintf(`{"schema":1,"version":%q,"commit":%q,"images":{%s},"third_party":{%s},"assets":{"cli":"checksums.txt"}}`, version, commit, own, third))
	s := sha256.Sum256(mb)
	cb := []byte(hex.EncodeToString(s[:]) + "  release-manifest.json\n")
	dir := t.TempDir()
	mpath, cpath = filepath.Join(dir, "release-manifest.json"), filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(mpath, mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpath, cb, 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

// `bothy install --mode standard --dry-run` (#534): every image by digest, the
// four reviewed host-access rows with their reasons, the RAM gate at the mode's
// budget, and nothing changed on disk.
func TestStandardDryRun(t *testing.T) {
	mp, cp := standardRelease(t, "2026.11.0")
	root := t.TempDir()
	o := Options{Mode: "standard", Bind: "127.0.0.1", DataDir: filepath.Join(root, "data", "bothy"), ConfigDir: filepath.Join(root, "cfg", "bothy"),
		ManifestSrc: mp, ChecksumsSrc: cp, BinaryVersion: "2026.11.0", DryRun: true}
	var out bytes.Buffer
	if err := Install(context.Background(), newHost(), o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	if os.Getenv("PEEK") != "" {
		t.Log(s)
	}
	for _, want := range []string{
		"docker pull ghcr.io/o/bothy-ops@" + digest('c'), "docker pull ghcr.io/o/bothy-settings@" + digest('d'),
		"docker pull up/victoria-metrics@", "docker pull up/cadvisor@", "docker pull up/loki@", "docker pull up/alloy@", "docker pull up/docker-socket-proxy@",
		"cadvisor (module metrics)", "privileged", "alloy (module logs)", "socket-read (module socket-proxy)", "socket-write (module socket-proxy)",
		"/var/run/docker.sock (read-only)", "why: ",
		"3072", "dry run: nothing was changed",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("standard dry run lacks %q:\n%s", want, s)
		}
	}
	if _, err := os.Stat(o.DataDir); err == nil {
		t.Error("dry run created the install root")
	}
}

// The .env carries the config dir (the settings store's key bind) and the
// installing user (PUID/PGID: services that write under the install root run as
// the user who created those directories).
func TestEnvFileCarriesConfigDirAndUser(t *testing.T) {
	st, err := LoadStackSet("standard", nil)
	if err != nil {
		t.Fatal(err)
	}
	env := string(EnvFile(st, Options{Bind: "127.0.0.1", ConfigDir: "/home/José Smith/.config/bothy"}, nil, nil))
	for _, want := range []string{"BOTHY_CONFIG_DIR='/home/José Smith/.config/bothy'\n", fmt.Sprintf("PUID=%d\n", os.Getuid()), fmt.Sprintf("PGID=%d\n", os.Getgid())} {
		if !strings.Contains(env, want) {
			t.Errorf(".env lacks %q:\n%s", want, env)
		}
	}
}
