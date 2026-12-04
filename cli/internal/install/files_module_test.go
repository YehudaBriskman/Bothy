package install

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The files module's roots policy, held: one read-only root, no write route,
// no sandbox origin, three independent read-only controls, and the RAM gate
// counting it.
func TestFilesModuleIsReadOnlyAndRoutedReadOnly(t *testing.T) {
	st := mini(t)
	var files *struct{ n, mem int }
	for _, s := range st.Meta.Services {
		if s.Name == "bothy-files" {
			files = &struct{ n, mem int }{1, s.MemMiB}
		}
	}
	if files == nil || files.mem != 256 {
		t.Fatalf("mini has no bothy-files service with its 256m limit: %+v", st.Meta.Services)
	}
	c := string(st.Compose)
	for _, must := range []string{"${NOTES_DIR:-./bothy-files/notes}:/repos/notes:ro", "read_only: true", "no-new-privileges:true", "- /audit"} {
		if !strings.Contains(c, must) {
			t.Errorf("compose lacks %q", must)
		}
	}
	for _, bad := range []string{"/repos/stacks", "/repos/home", "/repos/projects", "notes:rw", "docker.sock", ":8100"} {
		if strings.Contains(c, bad) {
			t.Errorf("compose contains %q", bad)
		}
	}
	routes := string(st.Files["traefik/dynamic/routes.yml"])
	for _, bad := range []string{"/-/api/files/write", "/-/api/files/delete", "/-/api/files/raw", "/-/api/files/archive", "/-/api/config", "sandbox", "sso-"} {
		if strings.Contains(routes, bad) {
			t.Errorf("routes expose %q", bad)
		}
	}
	if !strings.Contains(routes, "/-/api/files/roots") || !strings.Contains(routes, "X-Auth-Request-User") {
		t.Error("read routes or the identity-header strip are missing")
	}
	pol := string(st.Files["bothy-files/policy/policy.toml"])
	if !regexp.MustCompile(`(?s)\[roots\.notes\]\npath = "/repos/notes"\nwritable = false`).MatchString(pol) || strings.Count(pol, "[roots.") != 1 {
		t.Error("installed policy must declare exactly one root, notes, writable = false")
	}
	// RAM gate: traefik 128 + web 64 + files 256 + reserve 512
	sum := st.Meta.ReserveMiB
	for _, s := range st.Meta.Services {
		sum += s.MemMiB
	}
	if sum != 960 {
		t.Errorf("RAM gate is %d MiB, want 960", sum)
	}
}

// [deny] and [sensitive] of the installed policy are the shipped policy's, byte
// for byte: the secret-shaped-name rules must not fork.
func TestInstalledFilesPolicyTracksTheShippedOne(t *testing.T) {
	section := func(path, name, next string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		i := strings.Index(s, "\n["+name+"]\n")
		j := strings.Index(s[i+1:], "\n["+next+"]\n")
		if i < 0 || j < 0 {
			t.Fatalf("%s: cannot find [%s]..[%s]", path, name, next)
		}
		return s[i : i+1+j]
	}
	for _, p := range [][2]string{{"deny", "sensitive"}, {"sensitive", "snapshots"}} {
		a := section("../../../apps/bothy-files/policy.toml", p[0], p[1])
		b := section("../../../stack/installed/bothy-files.policy.toml", p[0], p[1])
		// the shipped file has comment lines between sections; compare the data lines only
		strip := func(s string) string {
			var o []string
			for _, l := range strings.Split(s, "\n") {
				if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
					o = append(o, t)
				}
			}
			return strings.Join(o, "\n")
		}
		if strip(a) != strip(b) {
			t.Errorf("[%s] drifted from apps/bothy-files/policy.toml: re-copy it (see the header of stack/installed/bothy-files.policy.toml)", p[0])
		}
	}
}

// #580: in full (a login in the set) the notes are writable, behind the
// editor gate - on a fake daemon, with the person's own notes folder
// (--notes-dir, as bothy migrate passes it). Install proves the write route is
// refused without a login; the undo net and the write log are real stack dirs;
// leaving full (no login) gives the read-only reader back, byte for byte.
func TestFullServesTheNotesWritableBehindTheEditorGate(t *testing.T) {
	notes := t.TempDir()
	b := newFbox(t, "full")
	in := map[string]string{"NOTES_DIR": notes}
	for k, v := range fullInputs {
		in[k] = v
	}
	// a folder that is, holds or is inside the install is refused before anything happens
	for _, bad := range []string{b.o.DataDir, filepath.Dir(b.o.DataDir), filepath.Join(b.o.DataDir, "stack"), b.o.ConfigDir} {
		if err := os.MkdirAll(bad, 0o755); err != nil {
			t.Fatal(err)
		}
		in["NOTES_DIR"] = bad
		b.o.Inputs = in
		var ce *CodedError
		if _, err := b.install(); err == nil || !asCoded(err, &ce) || ce.Code != ExitUsage || !strings.Contains(err.Error(), "outside the install") {
			t.Fatalf("--notes-dir %s: %v", bad, err)
		}
	}
	in["NOTES_DIR"] = notes
	b.o.Inputs = in
	out, err := b.install()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "verify: GET /-/api/files/write without a login is refused (401)") {
		t.Errorf("install did not prove the write gate:\n%s", out)
	}
	sd := b.o.stackDir()
	c, _ := os.ReadFile(filepath.Join(sd, "compose.yml"))
	for _, must := range []string{"${NOTES_DIR:-./bothy-files/notes}:/repos/notes:rw", "./bothy-files/trash:/var/lib/bothy/trash:rw", "./bothy-files/audit:/audit:rw", "POLICY_FILE: /etc/bothy-files/policy-write.toml"} {
		if !strings.Contains(string(c), must) {
			t.Errorf("full's compose lacks %q", must)
		}
	}
	env, _ := os.ReadFile(filepath.Join(sd, ".env"))
	if !strings.Contains(string(env), "NOTES_DIR="+notes) {
		t.Errorf(".env does not carry the notes folder")
	}
	for _, d := range []string{"bothy-files/trash", "bothy-files/audit", "bothy-files/policy"} {
		if fi, err := os.Stat(filepath.Join(sd, d)); err != nil || !fi.IsDir() {
			t.Errorf("%s was not created: %v", d, err)
		}
	}
	pol, _ := os.ReadFile(filepath.Join(sd, "bothy-files", "policy", "policy-write.toml"))
	if !regexp.MustCompile(`(?s)\[roots\.notes\]\npath = "/repos/notes"\nwritable = true`).Match(pol) {
		t.Error("the write policy on disk is not writable = true")
	}
	edge, _ := os.ReadFile(filepath.Join(sd, "traefik", "dynamic", "bothy-files-write.yml"))
	if strings.Count(string(edge), "files-deidentify, sso-editor, sso-errors]") != 2 {
		t.Errorf("the write routes on disk are not both behind sso-editor:\n%s", edge)
	}

	// standard has no login: the files module is the read-only reader again
	if out, err := b.modeSet("standard"); err != nil {
		t.Fatalf("full -> standard: %v\n%s", err, out)
	}
	now, _ := os.ReadFile(filepath.Join(sd, "compose.yml"))
	if !strings.Contains(string(now), "${NOTES_DIR:-./bothy-files/notes}:/repos/notes:ro") || strings.Contains(string(now), "/repos/notes:rw") || strings.Contains(string(now), "policy-write") {
		t.Errorf("after full -> standard the notes are still writable")
	}
	if _, err := os.Stat(filepath.Join(sd, "traefik", "dynamic", "bothy-files-write.yml")); err == nil {
		t.Error("the write routes stayed on the edge after the login left")
	}
	if _, err := os.Stat(filepath.Join(sd, "bothy-files", "trash")); err != nil {
		t.Error("leaving full deleted the snapshot net (data is kept on remove)")
	}
}

// The write policy is the read policy with one word changed: below the header
// comment, only `writable = false` -> `writable = true` of the one root. A
// fork of [deny], [sensitive] or [snapshots] would be silent otherwise.
func TestInstalledWritePolicyDiffersOnlyInTheRoot(t *testing.T) {
	body := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		i := strings.Index(s, "\n[roots.notes]\n")
		if i < 0 {
			t.Fatalf("%s: no [roots.notes]", p)
		}
		return s[i:]
	}
	ro := body("../../../stack/installed/bothy-files.policy.toml")
	rw := body("../../../stack/installed/bothy-files-write.policy.toml")
	const from, to = "\n[roots.notes]\npath = \"/repos/notes\"\nwritable = false\n", "\n[roots.notes]\npath = \"/repos/notes\"\nwritable = true\n"
	if !strings.HasPrefix(ro, from) || strings.Replace(ro, from, to, 1) != rw {
		t.Error("stack/installed/bothy-files-write.policy.toml differs from the read policy by more than `writable = true`")
	}
}

// backup.tsv carries the directory input of a relocatable dir (#580), in
// every mode the files module is in: scripts/backup.sh reads the notes from
// the folder NOTES_DIR names when the stack's .env sets it (proved by
// scripts/checks/backup-installed.sh), so a migrated box backs up the real
// notes rather than the empty stack placeholder.
func TestBackupTSVNamesTheNotesInput(t *testing.T) {
	for _, mode := range []string{"mini", "standard", "full"} {
		st, err := LoadStack(mode)
		if err != nil {
			t.Fatal(err)
		}
		tsv := string(backupTSV(st))
		if !strings.Contains(tsv, "files\tdir\tbothy-files/notes\tNOTES_DIR\n") {
			t.Errorf("%s: backup.tsv lacks the notes row with its input:\n%s", mode, tsv)
		}
		for _, l := range strings.Split(strings.TrimSpace(tsv), "\n") {
			if f := strings.Split(l, "\t"); !strings.HasPrefix(l, "#") && len(f) == 4 && f[2] != "bothy-files/notes" {
				t.Errorf("%s: only a directory-input dir has a 4th column: %q", mode, l)
			}
		}
	}
}
