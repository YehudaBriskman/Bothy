package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/BothyBox/bothy/cli/internal/install"
)

// installBase is where a release's metadata lives next to its binary.
const installBase = "https://github.com/BothyBox/bothy/releases/download"

const installHelpText = `bothy install - install BothyBox on this machine from the release this binary belongs to

  bothy install [--mode MODE] [--modules a,b,c] [--yes] [--bind 127.0.0.1] [--port 80] [--dry-run]
                [--root DIR] [--config-dir DIR] [--manifest SRC] [--checksums SRC]
                [--allow-downgrade] [--import-env FILE] [--expose-unauthenticated]
                [--INPUT VALUE ...] [--host] [--skip-attestation | --require-attestation]
  bothy update [--check] [--to vX.Y.Z] [--this-release] [--dry-run] [--allow-downgrade]
               [--require-attestation] [--wait-timeout SECONDS] [--root DIR] [--config-dir DIR] [--manifest SRC] [--checksums SRC]
  bothy uninstall [--purge] [--dry-run] [--root DIR] [--config-dir DIR]

No git checkout, no build, no sudo. It needs Docker (Engine 25+, the compose
plugin) and a user who can use it. Everything it would do is printed first;
--dry-run prints it and stops.

  --mode     which set of modules to install (default mini). This build has:
{{MODES}}  --modules  with --mode custom: the modules to install, comma-separated. What
             they require (and the core) is added; the set is shown with its
             memory and confirmed before anything changes (--yes skips the question).
             The receipt records the set; the mode is only the preset it came from.
  inputs     values a module needs that have NO default (an address, an e-mail, a
             kube context): never guessed from the machine that built the release.
             An install that needs one and lacks it stops before changing anything.
{{INPUTS}}  --bind     address the portal listens on (default 127.0.0.1: this machine only).
             Use 0.0.0.0 to reach it from other machines; the first login is then
             plain HTTP, so only do that on a network you trust.
  --expose-unauthenticated   allow a non-loopback --bind when the modules
             include read routes with no login (logs, metrics: marked
             unauthenticated_read in stack/modes.yml). Without it such a bind is
             refused. Recorded: update and module changes keep the choice. A
             module whose routes are all behind a login in the set (full: the
             sso gates) does not count.
  --host     after a complete install, also run ` + "`bothy host install`" + `: the
             host layer's core units (the nightly backup, the collector), user
             units with no root. Opt-in; groups an earlier ` + "`bothy host install --with`" + `
             chose are kept. See ` + "`bothy host --help`" + `. Implied when the
             root already has a host layer (host/host.json), so a reinstall
             after a plain uninstall enables the units it stopped.
  --manifest, --checksums   a path or https URL (default: this version's GitHub release)
  --import-env FILE   take the secrets the modules declare from FILE (KEY=value
             lines, e.g. a checkout box's .env) verbatim instead of generating
             them, and any input not given as a flag (BOX_IP, DEV_LOGIN_USER). A secret this machine already holds is never replaced; a
             different value in FILE is refused. Values are never printed.
  --skip-attestation   install a release download whose attestation cannot be
             checked (no gh, gh too old or not logged in, a network error). Without
             it ` + "`bothy install`" + ` refuses such a release, as scripts/install.sh does; a
             local --checksums file has nothing to attest and is never refused for it.
             A verdict of "not attested" from gh is always fatal. The sha256 checks
             are never skipped.
  --require-attestation   make every skipped attestation check fatal, a local
             source included (update: without it a skip is printed with the command).

update asks GitHub for the latest stable release (MAJOR.MINOR.PATCH; drafts and
prereleases are ignored). When it is newer than this binary it downloads that
release's archive, checksums.txt and release-manifest.json, verifies them as
install does, replaces this binary (the old one is kept as bothy.prev next to it)
and then updates the box with the NEW binary (the stack definition travels inside
it); if the stack update fails the old binary is put back. --check only reports.
--to vX picks a release (older than this binary needs --allow-downgrade).
--this-release (also implied by --manifest or --checksums) skips GitHub and moves
the box to the release THIS binary belongs to, as before. That step verifies the
release exactly as install does (same-version HTTPS, the hash line in
checksums.txt, 'gh attestation verify' when a working gh is installed, otherwise
the exact command is printed and the check is said to be skipped) and refuses a downgrade.
--check prints what would change and changes nothing. The previous release is kept;
if the update fails at any step (a missing digest, a container that never becomes
healthy, bytes that do not match) the previous receipt's digests are restored and
verified by bytes before the failure is reported.

The files module serves ONE read-only notes folder, <root>/stack/bothy-files/notes,
and this install has no login: with --bind 0.0.0.0 anyone who can reach the port
can read that folder. Keep it to a network you trust, or keep the default bind.

Secrets: master.key and every secret a module declares are generated on this
machine on the first run, one 0600 file each in <config-dir>/secrets (0700), and
rendered only into <root>/stack/.env (0600). A re-run, update or module change
never regenerates them; they are never printed or put in receipt.json.

uninstall removes the containers, network and generated files and keeps secrets
and data. It stops the host layer's user units (disable --now) and keeps their
files; system units get the printed sudo command. --purge also deletes them, after you type a confirmation phrase, and
takes away the host layer's user units that bothy wrote for this root (never a
unit it did not write; system units need root, so their commands are printed).
`

// installHelp is the help text with the modes this binary carries, read from
// its embedded stack/modes.yml (never a literal list: a mode is data).
var installHelp = strings.NewReplacer("{{MODES}}", modeLines(), "{{INPUTS}}", inputLines()).Replace(installHelpText)

func inputLines() string {
	var b strings.Builder
	for _, in := range install.Inputs() {
		fmt.Fprintf(&b, "             --%-13s %s (%s)\n", in.Flag, in.Name, in.Kind)
	}
	return b.String()
}

func modeLines() string {
	var b strings.Builder
	for _, m := range install.ModeList() {
		fmt.Fprintf(&b, "             %-9s %s - %s\n", m.Name, m.Title, m.Summary)
	}
	return b.String()
}

func cmdInstall(args []string, flags map[string]string, g globals, io IO) error {
	if len(args) > 0 {
		return usagef("install takes flags, not arguments (got %q); try `bothy install --help`", args[0])
	}
	if _, ok := flags["help"]; ok {
		fmt.Fprint(io.Out, installHelp)
		return nil
	}
	o, err := installOptions(flags, io)
	if err != nil {
		return err
	}
	if err := attestFlags(&o, flags); err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	if v, ok := flags["host"]; ok && v != "true" {
		return usagef("--host takes no value (got %q)", v)
	}
	// --host, or a root whose host layer was installed before: a reinstall
	// after a plain uninstall enables the units it stopped (#574).
	if flags["host"] == "true" || install.HostLayerRecorded(o.DataDir) {
		ho, err := hostOptions(o, map[string]string{}, io)
		if err != nil {
			return err
		}
		return install.InstallWithHost(ctx, install.SysHost{}, ho, io.Out)
	}
	return install.Install(ctx, install.SysHost{}, o, io.Out)
}

func cmdUpdate(args []string, flags map[string]string, g globals, io IO) error {
	if len(args) > 0 {
		return usagef("update takes flags, not arguments (got %q); try `bothy update --help`", args[0])
	}
	if _, ok := flags["import-env"]; ok {
		return usagef("--import-env is for `bothy install`: an update never replaces a secret")
	}
	if _, ok := flags["help"]; ok {
		fmt.Fprint(io.Out, installHelp)
		return nil
	}
	o, err := installOptions(flags, io)
	if err != nil {
		return err
	}
	if v := flags["wait-timeout"]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3600 {
			return usagef("--wait-timeout %q is not a number of seconds (1-3600)", v)
		}
		o.WaitTimeout = n
	}
	ctx, cancel := signalContext()
	defer cancel()
	check := flags["check"] == "true"
	if flags["to"] == noValue {
		return usagef("flag --to needs a release like v2026.12.0")
	}
	explicit := flags["manifest"] != "" || flags["checksums"] != ""
	if g.json && check && flags["this-release"] != "true" && !explicit && flags["to"] == "" {
		// Machine output of `update --check`: the read-only signal, nothing else.
		// Every other combination behaves exactly as before.
		exe, _ := os.Executable()
		cwd, _ := os.Getwd()
		res := install.CheckRelease(ctx, install.DefaultSource(), io.Version, install.DetectKind(o.DataDir, filepath.Dir(exe), cwd))
		if err := res.WriteJSON(io.Out); err != nil {
			return err
		}
		if res.Error != "" {
			return fmt.Errorf("could not determine the latest release: %s", res.Error)
		}
		return nil
	}
	// #543: one `bothy`. A development checkout has no receipt and is updated by
	// `just upgrade` (or Settings > Updates), never by this verb - say so before
	// anything else, instead of leaving "no receipt" to explain it.
	if exe, err := os.Executable(); err == nil && io.Err != nil {
		cwd, _ := os.Getwd()
		if k := install.DetectKind(o.DataDir, filepath.Dir(exe), cwd); k.Kind == install.KindCheckout {
			fmt.Fprintf(io.Err, "note: %s is a development checkout: it updates with `just upgrade` (or Settings > Updates). `bothy update` moves an installed box.\n", k.Checkout)
		}
	}
	if flags["this-release"] != "true" && !explicit {
		so := install.SelfOptions{Source: install.DefaultSource(), To: flags["to"], Check: check || o.DryRun, ApplyArgs: applyArgs(flags)}
		handled, err := install.SelfUpdate(ctx, install.SysHost{}, o, so, io.Out)
		if err != nil || handled {
			return err
		}
	} else if flags["to"] != "" {
		return usagef("--to cannot be combined with --this-release, --manifest or --checksums")
	}
	return install.Update(ctx, install.SysHost{}, o, check, io.Out)
}

// applyArgs is the command line the NEW binary is run with to update the stack:
// the same box and policy flags, never a discovery flag (it must not look for
// yet another release).
func applyArgs(flags map[string]string) []string {
	a := []string{"update", "--this-release"}
	for _, k := range []string{"root", "config-dir", "wait-timeout"} {
		if v := flags[k]; v != "" && v != noValue {
			a = append(a, "--"+k+"="+v)
		}
	}
	for _, k := range []string{"allow-downgrade", "require-attestation"} {
		if flags[k] == "true" {
			a = append(a, "--"+k)
		}
	}
	return a
}

func cmdUninstall(args []string, flags map[string]string, g globals, io IO) error {
	if len(args) > 0 {
		return usagef("uninstall takes flags, not arguments (got %q)", args[0])
	}
	if _, ok := flags["help"]; ok {
		fmt.Fprint(io.Out, installHelp)
		return nil
	}
	data, conf, err := installDirs(flags, io)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	return install.Uninstall(ctx, install.SysHost{}, install.UninstallOptions{
		DataDir: data, ConfigDir: conf, Purge: flags["purge"] == "true", DryRun: flags["dry-run"] == "true", In: io.In,
	}, io.Out)
}

func installDirs(flags map[string]string, io IO) (data, conf string, err error) {
	home := io.Getenv("HOME")
	if home == "" {
		return "", "", fmt.Errorf("HOME is not set")
	}
	data = flags["root"]
	if data == "" {
		base := io.Getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home, ".local", "share")
		}
		data = filepath.Join(base, "bothy")
	}
	conf = flags["config-dir"]
	if conf == "" {
		base := io.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		conf = filepath.Join(base, "bothy")
	}
	for _, d := range []string{data, conf} {
		if !filepath.IsAbs(d) {
			return "", "", usagef("%s must be an absolute path", d)
		}
		if filepath.Base(d) != "bothy" {
			return "", "", usagef("%s: the install root and config directory must be named \"bothy\" (so a purge can never point at something else)", d)
		}
	}
	return filepath.Clean(data), filepath.Clean(conf), nil
}

func installOptions(flags map[string]string, io IO) (install.Options, error) {
	data, conf, err := installDirs(flags, io)
	if err != nil {
		return install.Options{}, err
	}
	o := install.Options{Mode: "mini", Bind: "127.0.0.1", DataDir: data, ConfigDir: conf,
		BinaryVersion: io.Version, DryRun: flags["dry-run"] == "true", AllowDowngrade: flags["allow-downgrade"] == "true",
		RequireAttestation: flags["require-attestation"] == "true", ExposeUnauthenticated: flags["expose-unauthenticated"] == "true"}
	if v := flags["mode"]; v != "" {
		o.Mode = v
	}
	if v, ok := flags["modules"]; ok {
		if v == "" || v == noValue || v == "true" {
			return o, usagef("--modules needs a list like metrics,logs")
		}
		o.Modules = []string{}
		for _, m := range strings.Split(v, ",") {
			if m = strings.TrimSpace(m); m != "" {
				o.Modules = append(o.Modules, m)
			}
		}
	}
	o.Yes, o.In = flags["yes"] == "true", io.In
	for _, in := range install.Inputs() {
		v, ok := flags[in.Flag]
		if !ok {
			continue
		}
		if v == "" || v == noValue || v == "true" {
			return o, usagef("--%s needs a value: %s", in.Flag, in.Description)
		}
		if err := install.CheckInput(in.Kind, v); err != nil {
			return o, usagef("--%s %v", in.Flag, err)
		}
		if o.Inputs == nil {
			o.Inputs = map[string]string{}
		}
		o.Inputs[in.Name] = v
	}
	if v, ok := flags["import-env"]; ok {
		if v == "" || v == noValue || v == "true" {
			return o, usagef("--import-env needs a file")
		}
		if !filepath.IsAbs(v) {
			if wd, err := os.Getwd(); err == nil {
				v = filepath.Join(wd, v)
			}
		}
		o.ImportEnv = v
	}
	if v := flags["bind"]; v != "" {
		if net.ParseIP(v) == nil {
			return o, usagef("--bind %q is not an IP address (use 127.0.0.1, 0.0.0.0, or this machine's address)", v)
		}
		o.Bind = v
	}
	if v := flags["port"]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return o, usagef("--port %q is not a port number", v)
		}
		o.Port = n
	}
	found := false
	for _, m := range install.Modes() {
		found = found || m == o.Mode
	}
	if !found {
		return o, usagef("mode %q is not in this build (have: %s)", o.Mode, strings.Join(install.Modes(), ", "))
	}
	base := installBase + "/v" + strings.TrimPrefix(io.Version, "v")
	o.ManifestSrc, o.ChecksumsSrc = flags["manifest"], flags["checksums"]
	if o.ManifestSrc == "" {
		o.ManifestSrc = base + "/release-manifest.json"
	}
	if o.ChecksumsSrc == "" {
		o.ChecksumsSrc = base + "/checksums.txt"
	}
	return o, nil
}

// attestFlags: `bothy install` and `bothy migrate` fail closed on a release
// download whose attestation cannot be verified (#542 decision 5, as
// scripts/install.sh does); --skip-attestation is the explicit way past it.
func attestFlags(o *install.Options, flags map[string]string) error {
	for _, k := range []string{"skip-attestation", "require-attestation"} {
		if v, ok := flags[k]; ok && v != "true" {
			return usagef("--%s takes no value (got %q)", k, v)
		}
	}
	if flags["skip-attestation"] == "true" && flags["require-attestation"] == "true" {
		return usagef("--skip-attestation and --require-attestation contradict each other: give one")
	}
	o.AttestFailClosed = true
	o.SkipAttestation = flags["skip-attestation"] == "true"
	return nil
}

func signalContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal the run winds down (and cleans up); a second one
	// gets the default behaviour back so a stuck cleanup can still be killed.
	go func() { <-ctx.Done(); stop() }()
	return ctx, stop
}
