package cli

import (
	"fmt"
	"strconv"

	"github.com/BothyBox/bothy/cli/internal/install"
)

// `bothy mode set MODE` moves an INSTALLED box on THIS machine to another mode.
// Host-only, like install and module: no catalog op, no HTTP route, no MCP tool.

const modeHelp = `bothy mode - move an installed box to another mode (Docker Compose runtime)

  bothy mode set MODE [--yes] [--dry-run] [--wait-timeout SECONDS] [--root DIR] [--config-dir DIR]
                      [--manifest SRC] [--checksums SRC] [--require-attestation]
                      [--expose-unauthenticated] [--INPUT VALUE ...]

A mode is a preset module set. mode set computes the target set (the mode's
preset, plus every module you added beyond the current mode's preset, plus what
they require), shows what is added and removed with its memory, asks (or
--yes), and applies it like ` + "`bothy module add`" + `: preflight for what is added,
the previous generation kept, the new one health-checked by bytes, and any
failure restores the previous generation and proves it. Modules that leave keep
their data directories and volumes, so moving back finds them. ` + "`mode set custom`" + `
keeps the set and only records that it is now yours. A mode that needs inputs
(full: --box-ip, --login-email) takes them here as in install. An interrupted
change resumes with the same command; ` + "`bothy module rollback`" + ` abandons it.
`

func cmdMode(args []string, flags map[string]string, g globals, io IO) error {
	if _, ok := flags["help"]; ok || len(args) == 0 {
		fmt.Fprint(io.Out, modeHelp)
		return nil
	}
	if args[0] != "set" || len(args) != 2 {
		return usagef("usage: bothy mode set MODE (have: %v)", install.Modes())
	}
	if _, ok := flags["modules"]; ok {
		return usagef("--modules is for `bothy install --mode custom`; change a set with `bothy module add|remove`")
	}
	if _, ok := flags["mode"]; ok {
		return usagef("name the mode as an argument: bothy mode set MODE")
	}
	flags["mode"] = args[1] // installOptions checks it is a mode of this build
	o, err := installOptions(flags, io)
	if err != nil {
		return err
	}
	if v := flags["wait-timeout"]; v != "" {
		n, err := waitTimeout(v)
		if err != nil {
			return err
		}
		o.WaitTimeout = n
	}
	ctx, cancel := signalContext()
	defer cancel()
	return install.ModeSet(ctx, install.SysHost{}, o, args[1], io.Out)
}

func waitTimeout(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 3600 {
		return 0, usagef("--wait-timeout %q is not a number of seconds (1-3600)", v)
	}
	return n, nil
}
