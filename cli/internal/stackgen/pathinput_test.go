package stackgen

import (
	"strings"
	"testing"
)

// The vocabulary #580 adds, on the made-up repo of vocab_test.go: an overlay
// that re-mounts the owner's directory-input folder :rw (it stays the owner's
// data - mkdir and backup), tmpfs_remove, and new dirs of the overlay's own.
func TestOverlayRemountsADirectoryInputAndTmpfsRemove(t *testing.T) {
	modes := strings.Replace(vocabModes, "    overrides:\n      grafana:\n        env_set: [GF_A=2, GF_NEW=x]\n",
		"    inputs:\n      - {name: NOTES_DIR, flag: notes-dir, kind: directory, description: a folder of the person's}\n"+
			"    backup: {dirs: [grafana/provisioning]}\n"+
			"    overrides:\n      grafana:\n        env_set: [GF_A=2, GF_NEW=x]\n        volumes_remove: [/etc/grafana/provisioning]\n        volumes_add: [\"${NOTES_DIR:-./provisioning}:/etc/grafana/provisioning:ro\"]\n", 1) + `  w:
    requires: [g]
    backup: {dirs: [grafana/trash]}
    overlays:
      grafana:
        volumes_remove: [/etc/grafana/provisioning]
        volumes_add:
          - ${NOTES_DIR:-./provisioning}:/etc/grafana/provisioning:rw
          - ./trash:/trash:rw
        tmpfs_remove: [/trash]
`
	compose := strings.Replace(vocabFiles["g/compose.yml"], "    networks: [devnet]\n    labels:", "    tmpfs: [/tmp, /trash]\n    networks: [devnet]\n    labels:", 1)
	files := map[string]string{"g/compose.yml": compose}

	without, err := genVocab(t, modes, files, "g")
	if err != nil {
		t.Fatal(err)
	}
	c := string(without.Compose)
	if !strings.Contains(c, "${NOTES_DIR:-./grafana/provisioning}:/etc/grafana/provisioning:ro") || !strings.Contains(c, "      - /trash\n") || strings.Contains(c, ":rw") {
		t.Errorf("without the overlay the owner's mounts change:\n%s", c)
	}

	with, err := genVocab(t, modes, files, "g", "w")
	if err != nil {
		t.Fatal(err)
	}
	c = string(with.Compose)
	for _, must := range []string{"${NOTES_DIR:-./grafana/provisioning}:/etc/grafana/provisioning:rw", "./grafana/trash:/trash:rw", "      - /tmp\n"} {
		if !strings.Contains(c, must) {
			t.Errorf("compose lacks %q:\n%s", must, c)
		}
	}
	if strings.Contains(c, "      - /trash\n") || strings.Contains(c, "provisioning:ro") {
		t.Errorf("the tmpfs or the :ro mount survived:\n%s", c)
	}
	// the re-mounted folder is still g's data; the new dir is w's
	if g := strings.Join(metaOf(with, "g").Mkdirs, ","); !strings.Contains(g, "grafana/provisioning") || strings.Contains(g, "grafana/trash") {
		t.Errorf("g's mkdirs: %s", g)
	}
	if w := strings.Join(metaOf(with, "w").Mkdirs, ","); w != "grafana/trash" {
		t.Errorf("w's mkdirs: %s", w)
	}
	if in := with.Meta.Inputs; len(in) != 1 || in[0].Kind != "directory" || in[0].Required {
		t.Errorf("inputs: %+v", in)
	}
	if b := with.Meta.Backup; len(b) != 2 || b[0].Module != "g" || b[0].Dir != "grafana/provisioning" || b[0].Input != "NOTES_DIR" || b[1].Module != "w" || b[1].Input != "" {
		t.Errorf("backup rows: %+v", b)
	}

	for _, c := range []struct{ name, from, to, want string }{
		{"the owner's own input bind :rw", "./provisioning}:/etc/grafana/provisioning:ro", "./provisioning}:/etc/grafana/provisioning:rw", "read-only"},
		{"an overlay :rw of another folder", "- ${NOTES_DIR:-./provisioning}:/etc/grafana/provisioning:rw", "- ${NOTES_DIR:-./other}:/etc/grafana/provisioning:rw", "not a directory input of module w"},
		{"an overlay naming an input it lacks", "- ${NOTES_DIR:-./provisioning}:/etc/grafana/provisioning:rw", "- ${OTHER_DIR:-./provisioning}:/etc/grafana/provisioning:rw", "not a directory input"},
		{"a stale tmpfs_remove", "tmpfs_remove: [/trash]", "tmpfs_remove: [/nope]", "matches no tmpfs mount"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			_, err := genVocab(t, strings.Replace(modes, c.from, c.to, 1), files, "g", "w")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
	// an overlay's OWN directory input is read-only like anyone's: :rw is only
	// ever a re-mount of the owner's folder
	own := strings.Replace(modes, "  w:\n    requires: [g]\n", "  w:\n    requires: [g]\n    inputs: [{name: OWN_DIR, flag: own-dir, kind: directory, description: d}]\n", 1)
	own = strings.Replace(own, "          - ./trash:/trash:rw\n", "          - ./trash:/trash:rw\n          - ${OWN_DIR:-./own}:/own:rw\n", 1)
	if _, err := genVocab(t, own, files, "g", "w"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("an overlay's own input bound :rw: err = %v", err)
	}
}
