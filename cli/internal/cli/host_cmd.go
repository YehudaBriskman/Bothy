package cli

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/BothyBox/bothy/cli/internal/install"
)

// `bothy host install|status|remove` (#537): the systemd units of an INSTALLED
// box, rendered from templates in this binary and running the release's host
// asset from <root>/host/current. Host-only like install and module: no HTTP
// route, no MCP tool, no place in `discover`.

const hostHelp = `bothy host - the host half of an installed box: systemd units for the backup and the collector

  bothy host install [--with GROUP,...] [--cluster-profile NAME] [--backup-mirror DIR|none] [--dry-run]
                     [--root DIR] [--config-dir DIR] [--checksums SRC] [--host-asset SRC] [--require-attestation]
  bothy host status  [--root DIR]
  bothy host remove  [--dry-run] [--root DIR]

install unpacks the release's host asset (bothy-host_<version>.tar.gz, verified
against the release's checksums.txt) to <root>/host/<version>, points
<root>/host/current at it, and writes units that run ONLY from there:

  core          bothy-backup.timer (03:00) and bothy-collector.timer (30 s): user
                units, enabled with systemctl --user. No root.
  updater       the box updater, update discovery and the admin inventory (user
                units; opt-in). On an installed box the updater offers the next
                release in Settings > Updates and runs ` + "`bothy update`" + ` for it.
  cluster       bothy-minikube.service: start the minikube profile --cluster-profile
                with the machine (system unit).
  windows-host  bothy-wsl-fix-mtu.service: WSL's eth0 MTU fix (system unit).

--backup-mirror DIR sets the backup's second copy (BOTHY_BACKUP_MIRROR in host.env:
the small sets are copied there, on another device); it is remembered, and
--backup-mirror none clears it. status warns while a box has no mirror.
--with may be repeated; the groups are merged.

bothy never runs sudo: for a system unit it writes the file under <root>/host/units
and prints the sudo commands that copy it into /etc/systemd/system and enable it.
User timers run with nobody logged in only with linger on (` + "`loginctl enable-linger`" + `).
` + "`bothy update`" + ` switches host/current with the stack and switches it back on a rollback.
status exits non-zero when a file is missing or stale. remove disables and deletes
the units (printing the sudo commands for system ones) and keeps the host code
and every backup. --dry-run prints everything, including each unit, and writes nothing.
`

func cmdHost(args []string, flags map[string]string, g globals, io IO) error {
	if _, ok := flags["help"]; ok || len(args) == 0 {
		fmt.Fprint(io.Out, hostHelp)
		return nil
	}
	verb := args[0]
	if len(args) > 1 {
		return usagef("host %s takes flags, not arguments (got %q)", verb, args[1])
	}
	for k := range flags {
		switch k {
		case "dry-run", "root", "config-dir", "checksums", "manifest", "with", "cluster-profile", "backup-mirror", "host-asset", "require-attestation":
		default:
			return usagef("unknown flag --%s for `bothy host %s`", k, verb)
		}
	}
	o, err := installOptions(flags, io)
	if err != nil {
		return err
	}
	ho, err := hostOptions(o, flags, io)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	switch verb {
	case "install":
		return install.HostInstall(ctx, install.SysHost{}, ho, io.Out)
	case "status":
		return install.HostStatus(ctx, install.SysHost{}, ho, io.Out)
	case "remove":
		return install.HostRemove(ctx, install.SysHost{}, ho, io.Out)
	}
	return usagef("unknown host verb %q (install, status or remove)", verb)
}

func hostOptions(o install.Options, flags map[string]string, io IO) (install.HostOptions, error) {
	home := io.Getenv("HOME")
	ho := install.HostOptions{Options: o, Home: home, ClusterProfile: flags["cluster-profile"], AssetSrc: flags["host-asset"]}
	if v, ok := flags["cluster-profile"]; ok && (v == "" || v == noValue || v == "true") {
		return ho, usagef("--cluster-profile needs a minikube profile name")
	}
	if v, ok := flags["backup-mirror"]; ok {
		switch {
		case v == "" || v == noValue || v == "true":
			return ho, usagef("--backup-mirror needs a directory on another device (or none)")
		case v == "none":
			ho.BackupMirror, ho.BackupMirrorSet = "", true
		case !filepath.IsAbs(v):
			return ho, usagef("--backup-mirror %q must be an absolute path", v)
		default:
			ho.BackupMirror, ho.BackupMirrorSet = filepath.Clean(v), true
		}
	}
	if v := flags["with"]; v != "" && v != noValue {
		for _, g := range strings.Split(v, ",") {
			if g = strings.TrimSpace(g); g != "" {
				ho.Groups = append(ho.Groups, g)
			}
		}
	}
	base := io.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	ho.UserUnitDir = filepath.Join(base, "systemd", "user")
	ho.StateRoot = io.Getenv("STATE_ROOT")
	if ho.StateRoot == "" {
		ho.StateRoot = filepath.Join(home, ".local", "state")
	}
	ho.BackupRoot = io.Getenv("BACKUP_ROOT")
	if ho.BackupRoot == "" {
		ho.BackupRoot = filepath.Join(home, "backups")
	}
	u, err := user.Current()
	if err != nil {
		return ho, fmt.Errorf("who is this user: %w", err)
	}
	ho.User, ho.Group = u.Username, u.Username
	if gr, err := user.LookupGroupId(u.Gid); err == nil {
		ho.Group = gr.Name
	}
	// PATH for the units: this shell's absolute entries (docker, minikube and
	// friends are wherever the user's own commands find them).
	var keep []string
	for _, d := range filepath.SplitList(io.Getenv("PATH")) {
		if filepath.IsAbs(d) && !strings.ContainsAny(d, " \t\"'%$\\") {
			keep = append(keep, d)
		}
	}
	if len(keep) == 0 {
		keep = []string{"/usr/local/bin", "/usr/bin", "/bin"}
	}
	ho.Path = strings.Join(keep, ":")
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			ho.Binary = real
		}
	}
	ho.Python = "/usr/bin/python3"
	if _, err := os.Stat(ho.Python); err != nil {
		if p, err := exec.LookPath("python3"); err == nil {
			ho.Python = p
		}
	}
	return ho, nil
}
