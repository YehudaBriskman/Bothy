package install

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// `bothy mode set MODE` moves an INSTALLED box to another mode. A mode is only a
// preset, so this is a module diff (plus the mode's own rows: its reserve, its
// kept networks) applied through the module machinery: preflight for what is
// added, a rollback point, apply, bytes verified, and a failure restores the
// previous generation and proves it. Nothing is deleted: a module that leaves
// keeps its data directories and volumes, so moving back finds them.

// ModeTarget is the set a mode change moves to: the target mode's preset, plus
// every module the person added beyond the current mode's preset (an addition is
// theirs, not the old preset's), closed over `requires`. `custom` keeps the
// current set as it is: it has no preset beyond the core.
func ModeTarget(fromMode string, current []string, toMode string) ([]string, error) {
	ms, err := Catalogue()
	if err != nil {
		return nil, err
	}
	if _, ok := ms.Modes[toMode]; !ok {
		return nil, fmt.Errorf("no mode %q (have: %s)", toMode, strings.Join(Modes(), ", "))
	}
	if toMode == "custom" {
		return ms.Closure(current)
	}
	oldDef, err := ms.DefaultSet(fromMode)
	if err != nil {
		return nil, err
	}
	want, err := ms.DefaultSet(toMode)
	if err != nil {
		return nil, err
	}
	return ms.Closure(append(want, minus(current, oldDef)...))
}

// ModeSet is `bothy mode set MODE`.
func ModeSet(ctx context.Context, h Host, o Options, target string, out io.Writer) error {
	if err := RefuseRoot(h); err != nil {
		return err
	}
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	if !o.DryRun {
		release, lerr := lockInstall(o.DataDir)
		if lerr != nil {
			return lerr
		}
		defer release()
	}
	rec, err := readReceipt(o.receiptPath())
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("nothing is installed here (no receipt at %s): run `bothy install --mode %s`", o.receiptPath(), target)
	}
	if rec.DataDir != o.DataDir {
		return fmt.Errorf("the receipt says the install root is %s, not %s", rec.DataDir, o.DataDir)
	}
	o.Mode, o.Bind, o.Port, o.ConfigDir = rec.Mode, rec.Bind, rec.Port, rec.ConfigDir
	ms, err := Catalogue()
	if err != nil {
		return err
	}
	sc := setChange{op: "mode", subject: target, toMode: target, exposeOptIn: o.ExposeUnauthenticated}
	if pd := rec.Pending; pd != nil {
		if pd.Op != "mode" || pd.Module != target {
			return pendingError(rec)
		}
		sc.fromMode, sc.from, sc.to, sc.resume = pd.FromMode, pd.From, pd.To, true
		if sc.fromMode == "" {
			sc.fromMode = rec.Mode
		}
		p("bothy mode set %s: resuming the change that did not finish", target)
		return applySetChange(ctx, h, o, rec, sc, out)
	}
	if rec.Status != "complete" {
		return fmt.Errorf("the last install did not finish (receipt says %q): run `bothy install` to resume it first", rec.Status)
	}
	sc.fromMode = rec.Mode
	if sc.from, err = receiptSet(ms, rec); err != nil {
		return fmt.Errorf("the receipt names a module this binary does not know: %w", err)
	}
	if sc.to, err = ModeTarget(rec.Mode, sc.from, target); err != nil {
		return err
	}
	add, drop := minus(sc.to, sc.from), minus(sc.from, sc.to)
	if rec.Mode == target && len(add)+len(drop) == 0 {
		return alreadyDone(ctx, h, o, rec, sc.from, "mode "+target, "set", out)
	}
	mem := func(l []string) int {
		n := 0
		for _, m := range l {
			n += ms.Modules[m].MemoryMiB
		}
		return n
	}
	p("mode %s (%s) -> %s (%s)", rec.Mode, ms.Modes[rec.Mode].Title, target, ms.Modes[target].Title)
	p("  add:    %s (+%d MiB)", orNone(add), mem(add))
	p("  remove: %s (-%d MiB; their data directories and volumes are kept)", orNone(drop), mem(drop))
	if !o.Yes && !o.DryRun && len(add)+len(drop) > 0 {
		p("Change the mode? [y/N]")
		line, _ := bufio.NewReader(orEmpty(o.In)).ReadString('\n')
		if l := strings.ToLower(strings.TrimSpace(line)); l != "y" && l != "yes" {
			return fmt.Errorf("not confirmed: nothing was changed (pass --yes to accept the change as shown)")
		}
	}
	return applySetChange(ctx, h, o, rec, sc, out)
}
