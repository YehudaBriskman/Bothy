package install

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// PurgePhrase is what a person must type to delete data.
const PurgePhrase = "delete bothy data"

// UninstallOptions is the input of `bothy uninstall`.
type UninstallOptions struct {
	DataDir   string
	ConfigDir string // used only when no receipt says otherwise
	Purge     bool
	DryRun    bool
	In        io.Reader
}

// Uninstall removes what `bothy install` started and generated. It keeps
// everything that could be data (secrets, bind directories with content, pulled
// images) unless --purge is given AND the phrase is typed.
func Uninstall(ctx context.Context, h Host, o UninstallOptions, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	// The same lock as install, update and module: a removal must not interleave with a
	// rollback. A dry run writes nothing and takes none. The lock file lives in the root, so
	// the root is removed (when it is left empty) only after the lock is released.
	if !o.DryRun {
		release, err := lockInstall(o.DataDir)
		if err != nil {
			return err
		}
		err = uninstall(ctx, h, o, out)
		release()
		_ = os.Remove(o.DataDir) // only if now empty
		return err
	}
	return uninstall(ctx, h, o, out)
}

func uninstall(ctx context.Context, h Host, o UninstallOptions, out io.Writer) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	rpath := filepath.Join(o.DataDir, "receipt.json")
	rec, err := readReceipt(rpath)
	if err != nil {
		return err
	}
	if rec == nil {
		p("nothing to uninstall: no receipt at %s", rpath)
		return nil
	}
	st, err := uninstallStack(rec)
	if err != nil {
		return err
	}
	io2 := Options{DataDir: rec.DataDir, ConfigDir: rec.ConfigDir}
	if rec.DataDir != o.DataDir {
		return fmt.Errorf("the receipt says the install root is %s, not %s", rec.DataDir, o.DataDir)
	}
	stackDir := io2.stackDir()

	p("bothy uninstall: %s %s (receipt %s)", rec.Mode, rec.Version, rpath)
	type step struct {
		desc string
		run  func() error
	}
	var steps []step
	// The host layer (#563). --purge takes away the user units bothy wrote for
	// THIS root (marker and root checked: never a unit it did not write); the
	// system units need root, so their commands are printed. Without --purge
	// they stay, as the host code does.
	var hostSys []RenderedUnit
	if hs, herr := readHostState(HostOptions{Options: io2}); herr != nil {
		return herr
	} else if hs != nil {
		ho := HostOptions{Options: io2, UserUnitDir: hs.UserUnitDir}
		if o.Purge {
			user, sys, foreign, err := installedHostUnits(ctx, h, ho)
			if err != nil {
				return err
			}
			hostSys = sys
			for _, f := range foreign {
				p("  (keeping %s: not written by bothy for %s)", f, rec.DataDir)
			}
			if len(user) > 0 {
				var names []string
				for _, u := range user {
					names = append(names, u.Name)
				}
				steps = append(steps, step{"PURGE: disable and delete the host units this install wrote in " + ho.UserUnitDir + ": " + strings.Join(names, ", "), func() error {
					return removeUserUnits(ctx, h, ho, user, p)
				}})
			}
		} else {
			// #574: a plain uninstall keeps the unit files but stops them, so
			// the timers do not fire against a stack that is gone. A reinstall
			// with the host layer (`bothy install --host`, `bothy host install`)
			// enables them again.
			user, sys, foreign, err := installedHostUnits(ctx, h, ho)
			if err != nil {
				return err
			}
			hostSys = sys
			for _, f := range foreign {
				p("  (leaving %s alone: not written by bothy for %s)", f, rec.DataDir)
			}
			var names []string
			for _, u := range user {
				if u.Enable {
					names = append(names, u.Name)
				}
			}
			if len(names) > 0 {
				steps = append(steps, step{"disable and stop the host layer's user units " + strings.Join(names, ", ") + " (their files in " + ho.UserUnitDir + " and the host code are kept; `bothy install --host` enables them again)", func() error {
					args := append([]string{"--user", "disable", "--now"}, names...)
					if out, err := h.Run(ctx, "systemctl", args...); err != nil {
						p("  note: systemctl --user disable --now: %s", strings.TrimSpace(string(out)))
					}
					return nil
				}})
			}
		}
	}
	steps = append(steps, step{"docker compose down --remove-orphans (project " + rec.Project + "): removes the containers and the network, no volumes", func() error {
		if _, err := os.Stat(filepath.Join(stackDir, "compose.yml")); err != nil {
			return nil
		}
		o2 := Options{DataDir: rec.DataDir}
		if out, err := h.Run(ctx, "docker", o2.composeArgs(st, "down", "--remove-orphans")...); err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}})
	// A kept network (a mode's keep_name, e.g. devnet) is external to the
	// project, so `compose down` leaves it. It is removed only when this install
	// created it (the receipt says so) and no container is attached any more: on
	// a box that adopted it, other projects use it.
	for _, n := range st.Meta.KeptNetworks {
		n := n
		if !contains(rec.Created, createdNetwork(n)) {
			p("  (keeping the network %s: this install adopted it, it did not create it)", n)
			continue
		}
		steps = append(steps, step{"docker network rm " + n + " if no container uses it any more (this install created it)", func() error {
			b, err := h.Run(ctx, "docker", "network", "inspect", "--format", "{{len .Containers}}", n)
			if err != nil {
				return nil // already gone
			}
			if strings.TrimSpace(string(b)) != "0" {
				p("   kept the network %s: %s container(s) of other projects still use it", n, strings.TrimSpace(string(b)))
				return nil
			}
			if out, err := h.Run(ctx, "docker", "network", "rm", n); err != nil {
				return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		}})
	}
	gen := append([]string{"compose.yml", ".env"}, st.Meta.Files...)
	steps = append(steps, step{fmt.Sprintf("delete the generated files %s in %s", strings.Join(gen, ", "), stackDir), func() error {
		for _, n := range gen {
			if err := os.Remove(filepath.Join(stackDir, filepath.FromSlash(n))); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		// the rollback point `bothy update` keeps: a copy of generated files only
		return os.RemoveAll(filepath.Join(rec.DataDir, "previous"))
	}})
	steps = append(steps, step{"remove the stack directories only if they are empty (os.Remove, never recursive); a directory with content is KEPT", func() error {
		dirs := append([]string{}, st.Meta.Mkdirs...)
		for i := len(dirs) - 1; i >= 0; i-- { // deepest first is enough: Mkdirs is sorted, parents sort first
			_ = os.Remove(filepath.Join(stackDir, filepath.FromSlash(dirs[i])))
		}
		for _, s := range st.Meta.Services {
			_ = os.Remove(filepath.Join(stackDir, s.Name))
		}
		_ = os.Remove(stackDir)
		return nil
	}})
	if o.Purge {
		steps = append(steps, step{"PURGE: delete the secrets directory " + filepath.Join(rec.ConfigDir, "secrets") + " (includes master.key: anything encrypted with it becomes unreadable)", func() error {
			if err := guardedRemoveAll(filepath.Join(rec.ConfigDir, "secrets"), "secrets"); err != nil {
				return err
			}
			_ = os.Remove(rec.ConfigDir) // only if now empty
			return nil
		}})
		// Named volumes: only the ones this install named itself (bothy-<name>).
		// An adopted volume (external_name: the dev stack's, say) may hold data
		// that predates this install, so purge never deletes it; it says so.
		var mine, adopted []string
		for _, v := range st.Meta.Volumes {
			if v.Adopted {
				adopted = append(adopted, v.Name)
			} else {
				mine = append(mine, v.Name)
			}
		}
		if len(mine) > 0 {
			steps = append(steps, step{"PURGE: docker volume rm " + strings.Join(mine, " ") + " (the volumes this install named)", func() error {
				for _, v := range mine {
					if out, err := h.Run(ctx, "docker", "volume", "rm", v); err != nil && !strings.Contains(string(out), "no such volume") {
						return fmt.Errorf("docker volume rm %s: %v: %s", v, err, strings.TrimSpace(string(out)))
					}
				}
				return nil
			}})
		}
		if len(adopted) > 0 {
			steps = append(steps, step{"PURGE keeps the adopted volume(s) " + strings.Join(adopted, ", ") + ": they may hold data from before this install (`docker volume rm` them yourself if not)", func() error { return nil }})
		}
		steps = append(steps, step{"PURGE: docker image rm for the pulled images", func() error {
			refs := map[string]bool{}
			for _, ref := range rec.Images {
				refs[ref] = true
			}
			if rec.Previous != nil {
				for _, ref := range rec.Previous.Images {
					refs[ref] = true
				}
			}
			for _, ref := range sortedKeys(refs) {
				_, _ = h.Run(ctx, "docker", "image", "rm", ref) // best effort; in use or shared is fine
			}
			return nil
		}})
		steps = append(steps, step{"PURGE: delete the install root " + rec.DataDir, func() error {
			return guardedRemoveAll(rec.DataDir, "bothy")
		}})
	} else {
		steps = append(steps, step{"delete the receipt " + rpath + " (secrets in " + filepath.Join(rec.ConfigDir, "secrets") + " and pulled images are kept)", func() error {
			if err := os.Remove(rpath); err != nil {
				return err
			}
			_ = os.Remove(rec.DataDir) // only if now empty
			return nil
		}})
	}
	for _, s := range steps {
		p("  - %s", s.desc)
	}
	if o.DryRun {
		if len(hostSys) > 0 && o.Purge {
			printRemoveSudo(p, hostSys)
		} else if len(hostSys) > 0 {
			printDisableSudo(p, hostSys)
		}
		p("\ndry run: nothing was changed.")
		return nil
	}
	if o.Purge {
		p("\nThis deletes data. Type exactly %q to continue, anything else aborts:", PurgePhrase)
		line, _ := bufio.NewReader(o.In).ReadString('\n')
		if strings.TrimSpace(line) != PurgePhrase {
			p("aborted: nothing was changed.")
			return fmt.Errorf("purge not confirmed")
		}
	}
	for _, s := range steps {
		if err := s.run(); err != nil {
			return fmt.Errorf("%s: %w", s.desc, err)
		}
	}
	if o.Purge {
		p("\npurged.")
		if len(hostSys) > 0 {
			printRemoveSudo(p, hostSys)
			return fmt.Errorf("%d system unit(s) of the host layer are still installed and now point at a deleted root: run the commands above (bothy does not run sudo)", len(hostSys))
		}
	} else {
		p("\nuninstalled. Kept: secrets and any data directories. `bothy uninstall --purge` deletes them (typed confirmation).")
		if len(hostSys) > 0 {
			printDisableSudo(p, hostSys)
		}
	}
	return nil
}

// printDisableSudo: the system units of the host layer stay installed on a
// plain uninstall (#574); stopping them needs root, so the command is printed.
func printDisableSudo(p func(string, ...any), units []RenderedUnit) {
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	p("\nsystem units of the host layer are still enabled; stopping them needs root, bothy does not run sudo:")
	p("  sudo systemctl disable --now %s", strings.Join(names, " "))
}

// guardedRemoveAll refuses anything that is not a real directory whose name is
// `wantBase` (or lives under such a directory): the install root is user
// supplied, and `rm -rf` on a wrong path is the one unrecoverable mistake.
func guardedRemoveAll(dir, wantBase string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(abs); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	} else if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("refusing to delete %s: not a plain directory", abs)
	}
	home, _ := os.UserHomeDir()
	if abs == "/" || abs == home || filepath.Base(abs) != wantBase {
		return fmt.Errorf("refusing to delete %s: it is not a directory named %q", abs, wantBase)
	}
	return os.RemoveAll(abs)
}
