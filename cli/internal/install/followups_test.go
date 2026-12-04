package install

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- lab follow-ups of #544: #563, #568, #569 --------------------------------

// fakeHostLayer gives an fbox an installed host layer without fetching an
// asset: host/current, and backup.tsv + host.json for the receipt's set.
func (b *fbox) fakeHostLayer() {
	b.t.Helper()
	hd := b.o.hostDir()
	if err := os.MkdirAll(filepath.Join(hd, "2026.11.0"), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.Symlink("2026.11.0", filepath.Join(hd, "current")); err != nil {
		b.t.Fatal(err)
	}
	r := b.receipt()
	st, err := LoadStackSet(r.Mode, r.Modules)
	if err != nil {
		b.t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hd, "backup.tsv"), backupTSV(st), 0o644)
	hs, _ := json.Marshal(hostState{Groups: []string{HostCore}, User: "u", UserUnitDir: "/nonexistent", Modules: r.Modules})
	_ = os.WriteFile(filepath.Join(hd, "host.json"), hs, 0o644)
}

func (b *fbox) hostFiles() (tsv string, hs hostState) {
	b.t.Helper()
	t, _ := os.ReadFile(filepath.Join(b.o.hostDir(), "backup.tsv"))
	j, _ := os.ReadFile(filepath.Join(b.o.hostDir(), "host.json"))
	if err := json.Unmarshal(j, &hs); err != nil {
		b.t.Fatalf("host.json: %v", err)
	}
	return string(t), hs
}

// #563: a mode change and a module change keep the host layer's backup set in
// step with the module set, so `host status` does not report it stale; a box
// without a host layer gets no host files.
func TestSetChangesRefreshTheHostLayer(t *testing.T) {
	plain := newFbox(t, "standard")
	if out, err := plain.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	plain.o.Inputs = fullInputs
	if out, err := plain.modeSet("full"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(plain.o.hostDir()); err == nil {
		t.Error("a box without a host layer got host files from a mode change")
	}

	b := newFbox(t, "standard")
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b.fakeHostLayer()
	b.o.Inputs = fullInputs
	out, err := b.modeSet("full")
	if err != nil {
		t.Fatalf("standard -> full: %v\n%s", err, out)
	}
	tsv, hs := b.hostFiles()
	full, _ := LoadStackSet("full", b.receipt().Modules)
	if tsv != string(backupTSV(full)) || !strings.Contains(tsv, "postgres\tvolume\tpostgres_postgres_data") || !strings.Contains(tsv, "files\tdir\tbothy-files/notes\tNOTES_DIR\n") || !strings.Contains(tsv, "files-write\tdir\tbothy-files/trash\n") {
		t.Errorf("backup.tsv after standard -> full:\n%s", tsv)
	}
	if !sameStrings(hs.Modules, b.receipt().Modules) || hs.UserUnitDir != "/nonexistent" || len(hs.Groups) != 1 {
		t.Errorf("host.json after the mode change: %+v", hs)
	}
	if !strings.Contains(out, "host layer:") {
		t.Errorf("the mode change does not say it refreshed the host layer:\n%s", out)
	}
	// a module remove: grafana's volume leaves the backup set
	var mo bytes.Buffer
	if err := ModuleRemove(context.Background(), b, b.o, ModuleChange{Module: "dashboards"}, &mo); err != nil {
		t.Fatalf("module remove dashboards: %v\n%s", err, mo.String())
	}
	tsv, hs = b.hostFiles()
	if strings.Contains(tsv, "grafana_data") || contains(hs.Modules, "dashboards") {
		t.Errorf("after module remove dashboards: %s %+v", tsv, hs.Modules)
	}
	// and `host status` agrees: backup.tsv is not stale
	ho := HostOptions{Options: b.o}
	_, st, err := hostReceipt(ho)
	if err != nil || !sameFile(filepath.Join(b.o.hostDir(), "backup.tsv"), backupTSV(st)) {
		t.Errorf("host status would call backup.tsv stale: %v", err)
	}
}

// #569: full -> standard -> full keeps --box-ip/--login-email in the receipt
// (as the departed modules' secrets and data are kept), so coming back needs no
// inputs; .env carries only the set's inputs. A rolled-back mode change says it
// recorded last_module_error, which is the field it writes.
func TestModeRoundTripRemembersInputs(t *testing.T) {
	b := newFbox(t, "full")
	b.o.Inputs = fullInputs
	if out, err := b.install(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b.o.Inputs = nil
	if out, err := b.modeSet("standard"); err != nil {
		t.Fatalf("full -> standard: %v\n%s", err, out)
	}
	r := b.receipt()
	if r.Inputs["BOX_IP"] != "192.0.2.10" || r.Inputs["DEV_LOGIN_USER"] != "owner@example.org" {
		t.Errorf("standard forgot the departed modules' inputs: %+v", r.Inputs)
	}
	env, _ := os.ReadFile(filepath.Join(b.o.stackDir(), ".env"))
	if strings.Contains(string(env), "BOX_IP=") || strings.Contains(string(env), "DEV_LOGIN_USER=") {
		t.Errorf("standard's .env carries inputs no module of it declares:\n%s", env)
	}
	// back to full with no flags: the remembered values, not "needs --box-ip"
	b.upFail = 1
	out, err := b.modeSet("full")
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("forced failure: %v\n%s", err, out)
	}
	if !strings.Contains(out, "with last_module_error recorded") || strings.Contains(out, "last_update_error") {
		t.Errorf("the rollback names the wrong receipt field:\n%s", out)
	}
	if r := b.receipt(); r.LastModuleError == "" || r.LastUpdateError != "" {
		t.Errorf("receipt after a rolled-back mode change: module %q update %q", r.LastModuleError, r.LastUpdateError)
	}
	if out, err := b.modeSet("full"); err != nil {
		t.Fatalf("standard -> full without the inputs again: %v\n%s", err, out)
	}
	env, _ = os.ReadFile(filepath.Join(b.o.stackDir(), ".env"))
	for _, want := range []string{"BOX_IP=192.0.2.10\n", "DEV_LOGIN_USER=owner@example.org\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("full's .env lacks %q after the round trip", want)
		}
	}
	// a flag still wins over the remembered value
	b.o.Inputs = map[string]string{"BOX_IP": "192.0.2.20"}
	if out, err := b.modeSet("standard"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := b.receipt(); r.Inputs["BOX_IP"] != "192.0.2.10" {
		t.Errorf("a flag for an input the set does not declare replaced the kept one: %+v", r.Inputs)
	}
	if out, err := b.modeSet("full"); err != nil || b.receipt().Inputs["BOX_IP"] != "192.0.2.20" {
		t.Errorf("--box-ip on the way back did not win: %v %+v\n%s", err, b.receipt().Inputs, out)
	}
}

// #569: a manifest of the same version but other bytes is refused as "not the
// manifest this box was installed from", not as another release.
func TestModuleRefusesAnotherManifestOfTheSameRelease(t *testing.T) {
	b := newModBox(t)
	mp, cp := modRelease(t, "2026.11.0", commit2, 'a', 'b', 'c', '7') // same version, other commit
	b.o.ManifestSrc, b.o.ChecksumsSrc = mp, cp
	_, err := b.add("node-metrics", false)
	if err == nil || !strings.Contains(err.Error(), "not the manifest this box was installed from") || strings.Contains(err.Error(), "this binary is release") {
		t.Fatalf("same version, other manifest: %v", err)
	}
}

// #568: full's machine is 8 GB. The gate is unchanged (limits + reserve); a
// refusal names the machine, computed from the set (mini 2, standard 4, full 8).
func TestRAMRefusalNamesTheMachine(t *testing.T) {
	for mode, want := range map[string]int{"mini": 2, "standard": 4, "full": 8} {
		st, err := LoadStackSet(mode, nil)
		if err != nil {
			t.Fatal(err)
		}
		if gb, _ := machineGB(st); gb != want {
			t.Errorf("%s: machine %d GB, want %d", mode, gb, want)
		}
	}
	b := newFbox(t, "full")
	b.o.DryRun, b.o.Inputs = true, fullInputs
	b.f.mem = 5372 // lab-std, a 6 GiB guest (#568)
	out, err := b.install()
	if err == nil {
		t.Fatalf("full on 6 GiB was not refused:\n%s", out)
	}
	for _, want := range []string{"5372 MiB available, 6080 MiB needed", "Mode full needs a machine with 8 GB of memory"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal lacks %q:\n%s", want, out)
		}
	}
}

// #576: the cluster's memory is the person's business. The module declares
// none; a refusal of a set with it says so, and what avoids it.
func TestRAMRefusalNamesTheCluster(t *testing.T) {
	ms, err := Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	def, _ := ms.DefaultSet("full")
	for _, set := range [][]string{def, append(append([]string{}, def...), "cluster")} {
		st, err := LoadStackSet("full", set)
		if err != nil {
			t.Fatal(err)
		}
		f := newHost()
		f.mem = 5372
		var msg string
		for _, c := range Preflight(context.Background(), f, PreflightIn{Stack: st, Bind: "127.0.0.1", Port: 8080, DataDir: t.TempDir()}) {
			if c.ID == "memory" {
				msg = string(c.Level) + " " + c.Fix
			}
		}
		withCluster := containsCluster(st)
		if says := strings.Contains(msg, "cluster module's cluster is not in this budget"); says != withCluster || !strings.HasPrefix(msg, string(Fail)) {
			t.Errorf("cluster in set %v: memory refusal %q", withCluster, msg)
		}
	}
}

func containsCluster(st *Stack) bool {
	for _, m := range st.Meta.Modules {
		if m.Name == "cluster" {
			return true
		}
	}
	return false
}

// #563: `bothy install --host` installs, then the host layer for that root; a
// re-run keeps the groups an earlier `host install` chose.
func TestInstallWithHost(t *testing.T) {
	b := newBox(t)
	putHostAsset(t, b.o.ChecksumsSrc, "2026.11.0")
	ho := hostOpts(b)
	b.systemdOK("bothy-backup.timer bothy-collector.timer bothy-inventory.timer")

	// dry run on a box with no complete receipt: the host step is announced only
	fresh := opts(t)
	fho := ho
	fho.Options = fresh
	var out bytes.Buffer
	if err := InstallWithHost(context.Background(), newHost(), fho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "then (--host): bothy host install") {
		t.Errorf("dry run does not announce the host step:\n%s", out.String())
	}

	out.Reset()
	if err := InstallWithHost(context.Background(), b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if b.o.hostLink("current") != "2026.11.0" {
		t.Fatalf("no host layer after install --host:\n%s", out.String())
	}
	for _, n := range []string{"bothy-backup.timer", "bothy-collector.timer"} {
		if _, mine := oursFor(filepath.Join(ho.UserUnitDir, n), b.o.DataDir); !mine {
			t.Errorf("%s not written for this root", n)
		}
	}
	// an earlier choice of the updater group survives a re-run of install --host
	b.systemdOK("bothy-backup.timer bothy-collector.timer bothy-inventory.timer bothy-updater.path bothy-updater-auto.timer bothy-updates-discover.timer")
	ho.Groups = []string{HostUpdater}
	if err := HostInstall(context.Background(), b.h, ho, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	ho.Groups = nil
	out.Reset()
	if err := InstallWithHost(context.Background(), b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(ho.UserUnitDir, "bothy-updater.path")); err != nil || strings.Contains(out.String(), "is no longer selected") {
		t.Errorf("install --host dropped the updater group: %v\n%s", err, out.String())
	}
}

// #563: `uninstall --purge` disables and deletes the user units bothy wrote for
// this root and nothing else: a same-named unit somebody else wrote, and one
// bothy wrote for ANOTHER install root, stay. A plain uninstall keeps them.
func TestPurgeRemovesOnlyOurHostUnits(t *testing.T) {
	b := newBox(t)
	ho := installHostLayer(t, b)
	foreign := filepath.Join(ho.UserUnitDir, "bothy-updater-auto.timer") // not core: never written here
	other := filepath.Join(ho.UserUnitDir, "bothy-updater.path")
	_ = os.WriteFile(foreign, []byte("[Timer]\nOnCalendar=daily\n"), 0o644)
	_ = os.WriteFile(other, []byte(hostMarker+" (group updater) for /srv/other/bothy - edits are overwritten.\n[Path]\n"), 0o644)

	// plain uninstall: unit files kept, the timers stopped (#574), and it says so
	var out bytes.Buffer
	if err := Uninstall(context.Background(), b.h, UninstallOptions{DataDir: b.o.DataDir, ConfigDir: b.o.ConfigDir, DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "disable and stop the host layer's user units bothy-backup.timer, bothy-collector.timer") || strings.Contains(out.String(), "PURGE") {
		t.Errorf("plain uninstall:\n%s", out.String())
	}

	b.h.cmds[b.ca("down", "--remove-orphans")] = ""
	b.h.cmds["systemctl --user disable --now bothy-backup.timer"] = ""
	b.h.cmds["systemctl --user disable --now bothy-collector.timer"] = ""
	b.h.cmds["systemctl --user disable --now bothy-inventory.timer"] = ""
	b.h.ran = nil
	out.Reset()
	err := Uninstall(context.Background(), b.h, UninstallOptions{DataDir: b.o.DataDir, ConfigDir: b.o.ConfigDir, Purge: true, In: strings.NewReader(PurgePhrase + "\n")}, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, n := range []string{"bothy-backup.service", "bothy-backup.timer", "bothy-collector.service", "bothy-collector.timer", "bothy-inventory.service", "bothy-inventory.timer"} {
		if _, err := os.Stat(filepath.Join(ho.UserUnitDir, n)); err == nil {
			t.Errorf("purge left %s", n)
		}
	}
	for _, keep := range []string{foreign, other} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("purge removed %s, which it did not write for this root", keep)
		}
	}
	if !ranAny(b.h, "systemctl --user disable --now bothy-backup.timer") || !ranAny(b.h, "systemctl --user daemon-reload") {
		t.Errorf("purge did not disable the timers: %v", b.h.ran)
	}
	if ranAny(b.h, "disable --now bothy-updater-auto.timer") || ranAny(b.h, "disable --now bothy-updater.path") {
		t.Errorf("purge disabled a unit it did not write: %v", b.h.ran)
	}
	if !strings.Contains(out.String(), "keeping "+foreign) {
		t.Errorf("purge does not say what it kept:\n%s", out.String())
	}
	if _, err := os.Stat(b.o.DataDir); err == nil {
		t.Error("purge left the install root")
	}
}

// #574: a plain uninstall disables and stops the user units the host layer
// wrote for this root and keeps their files; a system unit gets the printed
// sudo command; `bothy install --host` afterwards enables them again.
func TestPlainUninstallStopsOurHostUnits(t *testing.T) {
	b := newBox(t)
	ho := installHostLayer(t, b)
	foreign := filepath.Join(ho.UserUnitDir, "bothy-updater-auto.timer") // not core: never written here
	_ = os.WriteFile(foreign, []byte("[Timer]\nOnCalendar=daily\n"), 0o644)
	b.h.cmds["systemctl is-enabled bothy-minikube.service"] = "enabled\n"
	b.h.cmds["systemctl is-enabled bothy-wsl-fix-mtu.service"] = "!not-found\n"
	b.h.cmds[b.ca("down", "--remove-orphans")] = ""
	b.h.cmds["systemctl --user disable --now bothy-backup.timer bothy-collector.timer bothy-inventory.timer"] = ""
	b.h.ran = nil
	var out bytes.Buffer
	if err := Uninstall(context.Background(), b.h, UninstallOptions{DataDir: b.o.DataDir, ConfigDir: b.o.ConfigDir}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !ranAny(b.h, "systemctl --user disable --now bothy-backup.timer bothy-collector.timer bothy-inventory.timer") {
		t.Errorf("plain uninstall did not stop the timers: %v\n%s", b.h.ran, out.String())
	}
	if ranAny(b.h, "bothy-updater-auto.timer") {
		t.Errorf("plain uninstall touched a unit it did not write: %v", b.h.ran)
	}
	for _, n := range []string{"bothy-backup.service", "bothy-backup.timer", "bothy-collector.service", "bothy-collector.timer", "bothy-inventory.timer"} {
		if _, err := os.Stat(filepath.Join(ho.UserUnitDir, n)); err != nil {
			t.Errorf("plain uninstall removed %s: %v", n, err)
		}
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("the foreign unit is gone: %v", err)
	}
	if !strings.Contains(out.String(), "sudo systemctl disable --now bothy-minikube.service") || strings.Contains(out.String(), "sudo rm") {
		t.Errorf("the system unit's command is not printed (or a removal is):\n%s", out.String())
	}

	// a reinstall with the host layer enables them again
	b.h.cmds["systemctl --user enable --now bothy-backup.timer bothy-collector.timer bothy-inventory.timer"] = ""
	b.h.ran = nil
	out.Reset()
	if err := InstallWithHost(context.Background(), b.h, ho, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !ranAny(b.h, "systemctl --user enable --now bothy-backup.timer bothy-collector.timer bothy-inventory.timer") {
		t.Errorf("install --host did not enable the timers again: %v\n%s", b.h.ran, out.String())
	}
}
