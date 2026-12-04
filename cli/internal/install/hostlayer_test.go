package install

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func testParams() HostParams {
	return HostParams{Root: "/srv/u/.local/share/bothy", Code: "/srv/u/.local/share/bothy/host/current",
		EnvFile: "/srv/u/.local/share/bothy/host/host.env", StateRoot: "/srv/u/.local/state",
		UpdatesState: "/srv/u/.local/share/bothy/stack/bothy-ops/state/updates", User: "u", Group: "u",
		Home: "/srv/u", Path: "/usr/local/bin:/usr/bin:/bin", Python: "/usr/bin/python3", ClusterProfile: "dev"}
}

// No rendered unit may point into a checkout: not the repo, not the updater's
// checkout-archive copy. Everything runs from <root>/host/current.
func TestHostUnitsNameNoCheckout(t *testing.T) {
	units, err := RenderHostUnits(testParams(), HostGroups())
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != len(hostUnits) {
		t.Fatalf("rendered %d units, want all %d", len(units), len(hostUnits))
	}
	bad := regexp.MustCompile(`/stacks\b|bothy-updater/current|\.local/lib/|/home/`)
	exec := regexp.MustCompile(`(?m)^(ExecStart|ExecStartPre|ExecStartPost|ExecStop|WorkingDirectory)=(\S+)(?:\s+(\S+))?`)
	for _, u := range units {
		c := string(u.Content)
		if !strings.HasPrefix(c, hostMarker) {
			t.Errorf("%s does not start with the marker", u.Name)
		}
		if m := bad.FindString(c); m != "" {
			t.Errorf("%s names a checkout path (%q):\n%s", u.Name, m, c)
		}
		if strings.Contains(c, "{{") || strings.Contains(c, "<no value>") {
			t.Errorf("%s has an unrendered field", u.Name)
		}
		for _, m := range exec.FindAllStringSubmatch(c, -1) {
			prog := m[2]
			if prog == "/bin/bash" || prog == "/usr/bin/python3" {
				prog = m[3]
			}
			if strings.HasPrefix(prog, "-") || prog == "" {
				continue // `python3 -m updater ...` runs from WorkingDirectory
			}
			ok := strings.HasPrefix(prog, testParams().Code+"/") || prog == testParams().Code+"/apps/bothy-ops" ||
				prog == "/usr/bin/env" || prog == "/usr/local/sbin/wsl-fix-mtu"
			if !ok {
				t.Errorf("%s: %s=%s runs something outside %s", u.Name, m[1], prog, testParams().Code)
			}
		}
	}
}

// The user/system split: only the two units that need root are system units,
// and every system unit is opt-in.
func TestHostUnitsUserSystemSplit(t *testing.T) {
	core, err := RenderHostUnits(testParams(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range core {
		names = append(names, u.Name)
		if u.System || u.Group != HostCore {
			t.Errorf("default set has %s (group %s, system %v)", u.Name, u.Group, u.System)
		}
	}
	if strings.Join(names, " ") != "bothy-backup.service bothy-backup.timer bothy-collector.service bothy-collector.timer bothy-inventory.service bothy-inventory.timer" {
		t.Errorf("core units: %v", names)
	}
	all, _ := RenderHostUnits(testParams(), HostGroups())
	for _, u := range all {
		wantSys := u.Name == "bothy-minikube.service" || u.Name == "bothy-wsl-fix-mtu.service"
		if u.System != wantSys {
			t.Errorf("%s: system=%v, want %v", u.Name, u.System, wantSys)
		}
		if !u.System && strings.Contains(string(u.Content), "\nUser=") {
			t.Errorf("user unit %s sets User=", u.Name)
		}
	}
}

func TestHostUnitsRefuseBadParams(t *testing.T) {
	for name, adj := range map[string]func(*HostParams){
		"space in root":       func(p *HostParams) { p.Root = "/srv/my box" },
		"percent (specifier)": func(p *HostParams) { p.Code = "/srv/%h/x" },
		"relative state root": func(p *HostParams) { p.StateRoot = "state" },
		"newline in path":     func(p *HostParams) { p.Path = "/bin\nExecStart=/bin/sh" },
		"odd user":            func(p *HostParams) { p.User = "root;x" },
		"no cluster profile":  func(p *HostParams) { p.ClusterProfile = "" },
	} {
		p := testParams()
		adj(&p)
		if _, err := RenderHostUnits(p, []string{HostCluster}); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
	if _, err := RenderHostUnits(testParams(), []string{"bogus"}); err == nil {
		t.Error("an unknown group rendered")
	}
}

// Every path a template runs under {{.Code}} is in host/asset.list, so the
// asset carries what the units execute.
func TestHostUnitsRunOnlyWhatTheAssetCarries(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "..", "host", "asset.list"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var listed []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(strings.SplitN(sc.Text(), "#", 2)[0])
		if l != "" {
			listed = append(listed, l)
		}
	}
	in := func(p string) bool {
		for _, l := range listed {
			if p == l || strings.HasPrefix(p, l+"/") || strings.HasPrefix(l, p+"/") {
				return true
			}
		}
		return false
	}
	re := regexp.MustCompile(`\{\{\.Code\}\}/([A-Za-z0-9._/-]+)`)
	err = fs.WalkDir(hostUnitFS, "hostunits", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := hostUnitFS.ReadFile(p)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if !in(m[1]) {
				t.Errorf("%s runs %s, which host/asset.list does not carry", p, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !in("host/wsl/sbin/wsl-fix-mtu") {
		t.Error("the asset must carry wsl-fix-mtu: the printed `sudo install` copies it from host/current")
	}
	// every template has a spec row, and the other way round
	ents, _ := hostUnitFS.ReadDir("hostunits")
	if len(ents) != len(hostUnits) {
		t.Errorf("%d templates, %d spec rows", len(ents), len(hostUnits))
	}
}

// hostAssetTar builds a bothy-host_<version>.tar.gz like scripts/build-host.sh.
func hostAssetTar(t *testing.T, version string, files map[string]string, extra func(*tar.Writer)) []byte {
	t.Helper()
	var hm HostManifest
	hm.Schema, hm.Version, hm.Commit = 1, version, commit
	names := sortedKeys(files)
	for _, n := range names {
		s := sha256.Sum256([]byte(files[n]))
		hm.Files = append(hm.Files, struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Mode   string `json:"mode"`
		}{n, hex.EncodeToString(s[:]), "0644"})
	}
	mj, _ := json.Marshal(hm)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	add := func(n string, b []byte, mode int64) {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: mode, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(b)
	}
	add("HOST.json", mj, 0o644)
	for _, n := range names {
		add(n, []byte(files[n]), 0o755)
	}
	if extra != nil {
		extra(tw)
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

// putHostAsset writes the asset beside checksums.txt and adds its line.
func putHostAsset(t *testing.T, checksums, version string) {
	t.Helper()
	b := hostAssetTar(t, version, map[string]string{"scripts/backup.sh": "#!/bin/sh\necho " + version + "\n"}, nil)
	name := HostAssetName(version)
	if err := os.WriteFile(filepath.Join(filepath.Dir(checksums), name), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	f, _ := os.OpenFile(checksums, os.O_APPEND|os.O_WRONLY, 0)
	fmt.Fprintf(f, "%s  %s\n", hex.EncodeToString(s[:]), name)
	f.Close()
}

func hostOpts(b *box) HostOptions {
	home := b.t.TempDir()
	return HostOptions{Options: b.o, UserUnitDir: filepath.Join(home, ".config", "systemd", "user"),
		StateRoot: filepath.Join(home, ".local", "state"), BackupRoot: filepath.Join(home, "backups"),
		User: "u", Group: "u", Home: home, Path: "/usr/bin:/bin", Python: "/usr/bin/python3"}
}

func (b *box) systemdOK(enable string) {
	b.h.cmds["systemctl --user daemon-reload"] = ""
	b.h.cmds["systemctl --user enable --now "+enable] = ""
	b.h.cmds["loginctl show-user u --property=Linger"] = "Linger=yes\n"
}

func snapshot(t *testing.T, dirs ...string) string {
	t.Helper()
	var out []string
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			info, _ := os.Lstat(p)
			b, _ := os.ReadFile(p)
			out = append(out, fmt.Sprintf("%s %v %x", p, info.Mode(), sha256.Sum256(b)))
			return nil
		})
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func TestHostInstallDryRunWritesNothing(t *testing.T) {
	b := newBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	ho.DryRun = true
	ho.Groups = []string{HostCluster, HostWindowsHost}
	ho.ClusterProfile = "dev"
	before := snapshot(t, b.o.DataDir, ho.Home)
	b.h.ran = nil
	var out bytes.Buffer
	if err := HostInstall(context.Background(), b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if snapshot(t, b.o.DataDir, ho.Home) != before {
		t.Error("--dry-run changed the disk")
	}
	for _, r := range b.h.ran {
		if strings.HasPrefix(r, "systemctl") || strings.HasPrefix(r, "loginctl") {
			t.Errorf("--dry-run ran %q", r)
		}
	}
	s := out.String()
	for _, want := range []string{"Dry run: nothing was written", "bothy-backup.timer", "ExecStart=/bin/bash " + filepath.Join(b.o.DataDir, "host", "current", "scripts", "backup.sh"),
		"sudo install -o root -g root -m 0644 " + filepath.Join(b.o.DataDir, "host", "units", "bothy-minikube.service") + " /etc/systemd/system/bothy-minikube.service",
		"sudo systemctl enable --now bothy-minikube.service bothy-wsl-fix-mtu.service", "/usr/local/sbin/wsl-fix-mtu"} {
		if !strings.Contains(s, want) {
			t.Errorf("dry run lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "sudo systemctl link") {
		t.Error("prints `systemctl link`: a linked unit file stays user-editable")
	}
}

func TestHostInstallStatusRemove(t *testing.T) {
	b := newBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	b.systemdOK("bothy-backup.timer bothy-collector.timer bothy-inventory.timer")
	var out bytes.Buffer
	ctx := context.Background()
	if err := HostInstall(ctx, b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got := b.o.hostLink("current"); got != "2026.11.0" {
		t.Fatalf("current -> %q", got)
	}
	if bb, _ := os.ReadFile(filepath.Join(b.o.hostDir(), "current", "scripts", "backup.sh")); !strings.Contains(string(bb), "2026.11.0") {
		t.Error("the unpacked asset is not under host/current")
	}
	for _, n := range []string{"bothy-backup.service", "bothy-backup.timer", "bothy-collector.service", "bothy-collector.timer"} {
		bb, err := os.ReadFile(filepath.Join(ho.UserUnitDir, n))
		if err != nil || !bytes.HasPrefix(bb, []byte(hostMarker)) {
			t.Errorf("%s not written: %v", n, err)
		}
	}
	env, _ := os.ReadFile(filepath.Join(b.o.hostDir(), "host.env"))
	if !strings.Contains(string(env), "BOTHY_LAYOUT=installed\n") || !strings.Contains(string(env), "BOTHY_STACK_DIR="+b.o.stackDir()+"\n") {
		t.Errorf("host.env:\n%s", env)
	}
	if _, err := os.Stat(filepath.Join(b.o.hostDir(), "backup.tsv")); err != nil {
		t.Error(err)
	}
	if strings.Contains(out.String(), "sudo install") || strings.Contains(out.String(), "sudo systemctl") {
		t.Errorf("core needs no root, yet sudo was printed:\n%s", out.String())
	}
	// re-running converges: nothing written the second time
	out.Reset()
	if err := HostInstall(ctx, b.h, ho, &out); err != nil || strings.Contains(out.String(), "   wrote ") {
		t.Errorf("second install: %v\n%s", err, out.String())
	}

	for _, n := range []string{"bothy-backup.service", "bothy-backup.timer", "bothy-collector.service", "bothy-collector.timer"} {
		b.h.cmds["systemctl --user is-enabled "+n] = "enabled"
		b.h.cmds["systemctl --user is-active "+n] = "active"
	}
	out.Reset()
	if err := HostStatus(ctx, b.h, ho, &out); err != nil {
		t.Fatalf("status: %v\n%s", err, out.String())
	}
	// a hand edit shows as STALE
	unit := filepath.Join(ho.UserUnitDir, "bothy-backup.service")
	orig, _ := os.ReadFile(unit)
	_ = os.WriteFile(unit, append(orig, "# edited by hand\n"...), 0o644)
	out.Reset()
	if err := HostStatus(ctx, b.h, ho, &out); err == nil || !strings.Contains(out.String(), "STALE") {
		t.Errorf("status after an edit: %v\n%s", err, out.String())
	}

	// remove: no unit left, the code and the stack kept
	b.h.cmds["systemctl --user disable --now bothy-backup.timer"] = ""
	b.h.cmds["systemctl --user disable --now bothy-collector.timer"] = ""
	out.Reset()
	if err := HostRemove(ctx, b.h, ho, &out); err != nil {
		t.Fatalf("remove: %v\n%s", err, out.String())
	}
	ents, _ := os.ReadDir(ho.UserUnitDir)
	if len(ents) != 0 {
		t.Errorf("units left after remove: %v", ents)
	}
	for _, keep := range []string{filepath.Join(b.o.hostDir(), "2026.11.0", "HOST.json"), b.o.receiptPath(), filepath.Join(b.o.stackDir(), "compose.yml")} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("remove took %s", keep)
		}
	}
	if _, err := os.Stat(filepath.Join(b.o.hostDir(), "host.env")); err == nil {
		t.Error("host.env survived remove")
	}
}

func TestHostInstallRefusesAForeignUnit(t *testing.T) {
	b := newBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	_ = os.MkdirAll(ho.UserUnitDir, 0o755)
	foreign := filepath.Join(ho.UserUnitDir, "bothy-collector.service")
	_ = os.WriteFile(foreign, []byte("[Service]\nExecStart=/somewhere/collect.py\n"), 0o644)
	var out bytes.Buffer
	err := HostInstall(context.Background(), b.h, ho, &out)
	if err == nil || !strings.Contains(err.Error(), "not written by bothy") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if bb, _ := os.ReadFile(foreign); !strings.Contains(string(bb), "/somewhere/") {
		t.Error("the foreign unit was changed")
	}
	if b.o.HostInstalled() {
		t.Error("a refused install switched host/current")
	}
}

func TestHostAssetRefusals(t *testing.T) {
	good := hostAssetTar(t, "1.2.3", map[string]string{"a/b.sh": "x"}, nil)
	sumOf := func(b []byte) []byte {
		s := sha256.Sum256(b)
		return []byte(hex.EncodeToString(s[:]) + "  bothy-host_1.2.3.tar.gz\n")
	}
	if _, err := verifyHostAsset(good, sumOf([]byte("other")), "1.2.3"); err == nil {
		t.Error("a checksum mismatch was accepted")
	}
	if _, err := verifyHostAsset(good, []byte{}, "1.2.3"); err == nil {
		t.Error("a release without the asset line was accepted")
	}
	cases := map[string][]byte{
		"dot-dot": hostAssetTar(t, "1.2.3", map[string]string{"a": "x"}, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("x"))
		}),
		"absolute": hostAssetTar(t, "1.2.3", map[string]string{"a": "x"}, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "/etc/evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("x"))
		}),
		"symlink": hostAssetTar(t, "1.2.3", map[string]string{"a": "x"}, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
		}),
		"unlisted file": hostAssetTar(t, "1.2.3", map[string]string{"a": "x"}, func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "extra", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte("x"))
		}),
		"wrong version": hostAssetTar(t, "9.9.9", map[string]string{"a": "x"}, nil),
	}
	for name, b := range cases {
		dst := filepath.Join(t.TempDir(), "x")
		if err := unpackHostAsset(b, dst, "1.2.3"); err == nil {
			t.Errorf("%s: unpacked", name)
		}
	}
	if err := unpackHostAsset(good, filepath.Join(t.TempDir(), "x"), "1.2.3"); err != nil {
		t.Errorf("the good asset: %v", err)
	}
}

// The switch is two renames and keeps the previous copy; rollback puts it back.
func TestHostSwitchAndRollback(t *testing.T) {
	o := Options{DataDir: filepath.Join(t.TempDir(), "bothy")}
	_ = os.MkdirAll(o.hostDir(), 0o755)
	unpack := func(v string) {
		if err := unpackHostAsset(hostAssetTar(t, v, map[string]string{"f": v}, nil), filepath.Join(o.hostDir(), v), v); err != nil {
			t.Fatal(err)
		}
	}
	unpack("1.0.0")
	if prev, err := switchHost(o, "1.0.0"); err != nil || prev != "" {
		t.Fatalf("first switch: %q %v", prev, err)
	}
	unpack("1.1.0")
	prev, err := switchHost(o, "1.1.0")
	if err != nil || prev != "1.0.0" || o.hostLink("previous") != "1.0.0" || o.hostLink("current") != "1.1.0" {
		t.Fatalf("switch: prev %q err %v links %s/%s", prev, err, o.hostLink("current"), o.hostLink("previous"))
	}
	if l, _ := os.Readlink(filepath.Join(o.hostDir(), "current")); filepath.IsAbs(l) {
		t.Errorf("current is an absolute link (%s): the root could not move as a whole", l)
	}
	if bb, _ := os.ReadFile(filepath.Join(o.hostDir(), "current", "f")); string(bb) != "1.1.0" {
		t.Errorf("current/f = %q", bb)
	}
	if err := rollbackHost(o, prev, ""); err != nil || o.hostLink("current") != "1.0.0" {
		t.Fatalf("rollback: %v, current %q", err, o.hostLink("current"))
	}
	if bb, _ := os.ReadFile(filepath.Join(o.hostDir(), "current", "f")); string(bb) != "1.0.0" {
		t.Errorf("after rollback current/f = %q", bb)
	}
	if _, err := os.Stat(filepath.Join(o.hostDir(), "1.1.0")); err == nil {
		t.Error("the rolled-back copy 1.1.0 was kept")
	}
	unpack("1.1.0")
	_, _ = switchHost(o, "1.1.0")
	unpack("1.2.0")
	// a failed switch to a third version: current AND previous go back, and the
	// copy that previous named before the switch is still there to roll back to
	pp := o.hostLink("previous")
	prev, _ = switchHost(o, "1.2.0")
	if err := rollbackHost(o, prev, pp); err != nil || o.hostLink("current") != "1.1.0" || o.hostLink("previous") != "1.0.0" {
		t.Fatalf("failed switch rolled back to %s/%s (%v), want 1.1.0/1.0.0", o.hostLink("current"), o.hostLink("previous"), err)
	}
	if _, err := os.Stat(filepath.Join(o.hostDir(), "1.0.0", "HOST.json")); err != nil {
		t.Error("the older copy was pruned by a switch that was rolled back")
	}
	if _, err := os.Stat(filepath.Join(o.hostDir(), "1.2.0")); err == nil {
		t.Error("the failed version's copy was kept after the rollback")
	}
	unpack("1.2.0")
	_, _ = switchHost(o, "1.2.0")
	pruneHost(o)
	// a third version, once kept, prunes what no rollback can reach
	if _, err := os.Stat(filepath.Join(o.hostDir(), "1.0.0")); err == nil {
		t.Error("1.0.0 was kept, though neither current nor previous names it")
	}
	if _, err := os.Stat(filepath.Join(o.hostDir(), "1.1.0")); err != nil {
		t.Error("previous was pruned")
	}
	if !strings.HasPrefix(o.hostLink("current"), "1.2.0") {
		t.Error("current is not 1.2.0")
	}
}

func installHostLayer(t *testing.T, b *box) HostOptions {
	t.Helper()
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	b.systemdOK("bothy-backup.timer bothy-collector.timer bothy-inventory.timer")
	var out bytes.Buffer
	if err := HostInstall(context.Background(), b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return ho
}

func TestUpdateSwitchesHostLayer(t *testing.T) {
	b := newBox(t)
	installHostLayer(t, b)
	b.toRelease("2026.11.1", commit2, 'd', 'e', 'f', true)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.1")
	b.rev = commit2
	b.h.cmds[b.ca("exec", "-T", "bothy-web", "cat", "/usr/share/nginx/html/index.html")] = string(b.web)
	var out bytes.Buffer
	if err := Update(context.Background(), b.h, b.o, false, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if b.o.hostLink("current") != "2026.11.1" || b.o.hostLink("previous") != "2026.11.0" {
		t.Fatalf("after update: current %q previous %q\n%s", b.o.hostLink("current"), b.o.hostLink("previous"), out.String())
	}
	if !strings.Contains(out.String(), "host     2026.11.0 -> 2026.11.1") {
		t.Errorf("the plan does not show the host change:\n%s", out.String())
	}
}

func TestUpdateRollsBackHostLayer(t *testing.T) {
	b := newBox(t)
	installHostLayer(t, b)
	b.toRelease("2026.11.1", commit2, 'd', 'e', 'f', true)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.1")
	b.h.upCmd, b.h.upFailures = b.ca(upArgs...), 1
	var out bytes.Buffer
	err := Update(context.Background(), b.h, b.o, false, &out)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("want a rolled-back failure, got %v\n%s", err, out.String())
	}
	if b.o.hostLink("current") != "2026.11.0" {
		t.Fatalf("host/current after rollback: %q\n%s", b.o.hostLink("current"), out.String())
	}
	if !strings.Contains(out.String(), "host layer: current -> 2026.11.0 again") {
		t.Errorf("the rollback does not say the host layer went back:\n%s", out.String())
	}
}

func TestUpdateRefusesAReleaseWithoutHostAsset(t *testing.T) {
	b := newBox(t)
	installHostLayer(t, b)
	b.toRelease("2026.11.1", commit2, 'd', 'e', 'f', true) // no host asset line
	before := snapshot(t, b.o.DataDir)
	var out bytes.Buffer
	if err := Update(context.Background(), b.h, b.o, false, &out); err == nil || !strings.Contains(err.Error(), "no host asset") {
		t.Fatalf("want a refusal, got %v\n%s", err, out.String())
	}
	if snapshot(t, b.o.DataDir) != before {
		t.Error("a refused update changed the install root")
	}
}

// #538: the updater group on an installed box watches the spool the generated
// compose file mounts into bothy-ops (<stack>/bothy-ops/state/updates), and
// host.env tells the updater where that is, where the inventory goes and which
// binary runs `bothy update`.
func TestHostUpdaterFollowsTheStack(t *testing.T) {
	ho := HostOptions{Options: Options{DataDir: "/srv/u/.local/share/bothy", ConfigDir: "/srv/u/.config/bothy"},
		StateRoot: "/srv/u/.local/state", BackupRoot: "/srv/u/backups", Home: "/srv/u", User: "u", Group: "u",
		Path: "/usr/bin:/bin", Python: "/usr/bin/python3", Binary: "/srv/u/.local/bin/bothy"}
	units, err := RenderHostUnits(ho.params(), []string{HostUpdater})
	if err != nil {
		t.Fatal(err)
	}
	spool := "PathExistsGlob=/srv/u/.local/share/bothy/stack/bothy-ops/state/updates/spool/*.json\n"
	found := false
	for _, u := range units {
		if u.Name == "bothy-updater.path" {
			found = strings.Contains(string(u.Content), spool)
			if strings.Contains(string(u.Content), ho.StateRoot+"/bothy/updates") {
				t.Errorf("the path unit watches the checkout's spool:\n%s", u.Content)
			}
		}
	}
	if !found {
		t.Errorf("bothy-updater.path does not watch %s", spool)
	}
	env := string(hostEnv(ho))
	for _, want := range []string{
		"BOTHY_LAYOUT=installed\n",
		"BOTHY_INSTALL_ROOT=/srv/u/.local/share/bothy\n",
		"BOTHY_UPDATES_STATE=/srv/u/.local/share/bothy/stack/bothy-ops/state/updates\n",
		"INVENTORY_OUT=/srv/u/.local/share/bothy/stack/bothy-ops/state/inventory/inventory.json\n",
		"BOTHY_BIN=/srv/u/.local/bin/bothy\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("host.env lacks %q:\n%s", want, env)
		}
	}
	ho.Binary = "/srv/u/my bin/bothy" // a space cannot go into an EnvironmentFile line: left out
	if strings.Contains(string(hostEnv(ho)), "BOTHY_BIN=") {
		t.Error("a binary path with a space was written to host.env")
	}
}

// #576: the cluster group names the collector's context in host.env (its
// kubeconfig, minted by scripts/cluster-auth.sh, names the same); without the
// group, nothing - the collector keeps its default.
func TestHostEnvCollectorContext(t *testing.T) {
	ho := HostOptions{Options: Options{DataDir: "/srv/u/.local/share/bothy"}, ClusterProfile: "labk8s"}
	if strings.Contains(string(hostEnv(ho)), "BOTHY_COLLECTOR_K8S_CONTEXT") {
		t.Error("a profile without the cluster group named the collector's context")
	}
	ho.Groups = []string{HostCluster}
	if env := string(hostEnv(ho)); !strings.Contains(env, "BOTHY_COLLECTOR_K8S_CONTEXT=labk8s\n") {
		t.Errorf("host.env lacks the collector's context:\n%s", env)
	}
}

// #582: the `k8s-name` input kind (--cluster-configmap) - one Kubernetes name,
// the rule guard.configmaps_from_env and cluster-auth.sh re-check.
func TestCheckInputK8sName(t *testing.T) {
	for _, v := range []string{"thales", "app-config", "a", "a1", strings.Repeat("a", 63)} {
		if err := CheckInput("k8s-name", v); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
	for _, v := range []string{"", "App", "app config", "app,config", "kube-root-ca.crt", "a/b", "-a", "a-", "a_b",
		"$(x)", "a&b", strings.Repeat("a", 64)} {
		if err := CheckInput("k8s-name", v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// #576: the `namespaces` input kind - the same rule as guard.parse_namespaces.
func TestCheckInputNamespaces(t *testing.T) {
	for _, v := range []string{"app-dev", "app-dev,app-staging", "default", "a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p"} {
		if err := CheckInput("namespaces", v); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
	for _, v := range []string{"", "App", "app dev", "app-dev, app-staging", "app-dev,", ",app", "app-dev,app-dev",
		"kube-system", "app,kube-public", "kube-node-lease", "bothy", "monitoring", "a/b", "a.b", "-a", "a-",
		"a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q", strings.Repeat("a", 64)} {
		if err := CheckInput("namespaces", v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// #588: the backup mirror is a host-layer setting: written into host.env,
// remembered in host.json (a re-run without the flag keeps it, `none`
// clears it), refused when host.env cannot carry it or it is inside the
// install root; status warns while there is none.
func TestHostBackupMirror(t *testing.T) {
	b := newBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	b.systemdOK("bothy-backup.timer bothy-collector.timer bothy-inventory.timer")
	ctx := context.Background()
	mirror := filepath.Join(ho.Home, "mirror")
	envOf := func() string {
		bb, _ := os.ReadFile(filepath.Join(b.o.hostDir(), "host.env"))
		return string(bb)
	}
	var out bytes.Buffer
	if err := HostInstall(ctx, b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(envOf(), "BOTHY_BACKUP_MIRROR") || !strings.Contains(out.String(), "warning: no backup mirror") {
		t.Errorf("no mirror:\n%s\n%s", envOf(), out.String())
	}
	out.Reset()
	if err := HostStatus(ctx, b.h, ho, &out); !strings.Contains(out.String(), "warning: no backup mirror") {
		t.Errorf("status without a mirror must warn: %v\n%s", err, out.String())
	}

	set := ho
	set.BackupMirror, set.BackupMirrorSet = mirror, true
	out.Reset()
	if err := HostInstall(ctx, b.h, set, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(envOf(), "BOTHY_BACKUP_MIRROR="+mirror+"\n") {
		t.Errorf("host.env:\n%s", envOf())
	}
	// a re-run without the flag keeps it, and status reads it (not STALE)
	out.Reset()
	if err := HostInstall(ctx, b.h, ho, &out); err != nil || !strings.Contains(envOf(), "BOTHY_BACKUP_MIRROR="+mirror+"\n") {
		t.Errorf("re-run dropped the mirror: %v\n%s", err, envOf())
	}
	out.Reset()
	if err := HostStatus(ctx, b.h, ho, &out); strings.Contains(out.String(), "STALE") || !strings.Contains(out.String(), "backup mirror: "+mirror) {
		t.Errorf("status with a mirror: %v\n%s", err, out.String())
	}
	// none clears it
	clr := ho
	clr.BackupMirrorSet = true
	if err := HostInstall(ctx, b.h, clr, &out); err != nil || strings.Contains(envOf(), "BOTHY_BACKUP_MIRROR") {
		t.Errorf("clear: %v\n%s", err, envOf())
	}
	for _, badDir := range []string{filepath.Join(ho.Home, "a b"), filepath.Join(b.o.DataDir, "mirror")} {
		x := ho
		x.BackupMirror, x.BackupMirrorSet = badDir, true
		if err := HostInstall(ctx, b.h, x, &out); err == nil {
			t.Errorf("mirror %q was accepted", badDir)
		}
	}
}

// #590: a failed `up` names the service compose reported, with its last log
// lines, instead of `docker compose --project-name: exit status 1`.
func TestUpFailureNamesTheService(t *testing.T) {
	b := newBox(t)
	st, err := LoadStack("full")
	if err != nil {
		t.Fatal(err)
	}
	out := " Container bothy-keycloak-1  Healthy\n service \"keycloak-init\" didn't complete successfully: exit 1\n"
	b.h.cmds[strings.Join(append([]string{"docker"}, b.o.composeArgs(st, "logs", "--no-color", "--tail", "8", "keycloak-init")...), " ")] = "keycloak-init-1  | Invalid user credentials [invalid_grant]\n"
	e := upFailure(context.Background(), b.h, b.o, st, out, fmt.Errorf("exit status 1"))
	if e == nil || !strings.HasPrefix(e.Error(), "docker compose up: service keycloak-init exit 1 (it signs in to Keycloak's master realm") || !strings.Contains(e.Error(), "Invalid user credentials") {
		t.Errorf("keycloak-init: %v", e)
	}
	e = upFailure(context.Background(), b.h, b.o, st, "dependency failed to start: container bothy-grafana-1 is unhealthy\n", fmt.Errorf("exit status 1"))
	if e == nil || !strings.HasPrefix(e.Error(), "docker compose up: service grafana is unhealthy") {
		t.Errorf("unhealthy: %v", e)
	}
	e = upFailure(context.Background(), b.h, b.o, st, "something else\n", fmt.Errorf("exit status 1"))
	if e == nil || !strings.HasPrefix(e.Error(), "docker compose up: exit status 1") {
		t.Errorf("unrecognised: %v", e)
	}
}
