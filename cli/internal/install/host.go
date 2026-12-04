package install

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// SysHost is the real machine.
type SysHost struct{}

func (SysHost) GOOS() string           { return runtime.GOOS }
func (SysHost) GOARCH() string         { return runtime.GOARCH }
func (SysHost) Euid() int              { return os.Geteuid() }
func (SysHost) Getenv(k string) string { return os.Getenv(k) }

// Run only ever runs docker, `gh` for exactly two read-only calls (its
// version, and `attestation verify`), the USER's systemd manager (`systemctl
// --user`, for `bothy host`), two read-only system queries (`systemctl
// is-enabled|is-active`) and `loginctl show-user`: the allow-list is here, not
// at the call sites. `bothy migrate` (#539) adds three exact shapes on a
// checkout: `git -C DIR status --porcelain` (read only), and the checkout's own
// `just` recipes it may run (backup, and the bring-up recipes of the way back,
// the apps one with BOTHY_UP_NO_BUILD/BOTHY_IMAGE_TAG through `env`), and
// `kubectl --context CTX get namespaces -o name` (read only). Nothing
// that needs root is on it (I4).
func (SysHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if !allowedCommand(name, args) {
		return nil, fmt.Errorf("install: refusing to run %q (only docker, gh attestation verify, systemctl --user, read-only systemctl queries, loginctl show-user, git status, kubectl get namespaces and a checkout's own just recipes are ever run)", name)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func allowedCommand(name string, args []string) bool {
	switch name {
	case "docker":
		return true
	case "gh":
		return (len(args) == 1 && args[0] == "--version") || (len(args) >= 2 && args[0] == "attestation" && args[1] == "verify")
	case "systemctl":
		if len(args) >= 1 && args[0] == "--user" {
			return true
		}
		return len(args) == 2 && (args[0] == "is-enabled" || args[0] == "is-active")
	case "loginctl":
		return len(args) >= 1 && args[0] == "show-user"
	case "git":
		return len(args) == 4 && args[0] == "-C" && filepath.IsAbs(args[1]) && args[2] == "status" && args[3] == "--porcelain"
	case "just":
		return justAllowed(args)
	case "kubectl":
		// migrate (#542 decision 1): the namespaces the checkout's cluster
		// really has, read only, through the checkout's own context
		return len(args) == 6 && args[0] == "--context" && profileRe.MatchString(args[1]) &&
			args[2] == "get" && args[3] == "namespaces" && args[4] == "-o" && args[5] == "name"
	case "env":
		return len(args) == 8 && args[0] == "BOTHY_UP_NO_BUILD=1" && imageTagArg.MatchString(args[1]) && args[2] == "just" &&
			justAllowed(args[3:]) && args[7] == "up-apps"
	}
	return false
}

var imageTagArg = regexp.MustCompile(`^BOTHY_IMAGE_TAG=[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// justAllowed: `just --justfile DIR/justfile --working-directory DIR RECIPE`,
// with RECIPE one migrate runs (MigrateRecipes).
func justAllowed(args []string) bool {
	if len(args) != 5 || args[0] != "--justfile" || args[2] != "--working-directory" {
		return false
	}
	if !filepath.IsAbs(args[1]) || filepath.Base(args[1]) != "justfile" || filepath.Dir(args[1]) != filepath.Clean(args[3]) {
		return false
	}
	return contains(MigrateRecipes(), args[4])
}

func (SysHost) MemAvailableMiB() (int, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "MemAvailable:") {
			fs := strings.Fields(sc.Text())
			kb, err := strconv.Atoi(fs[1])
			return kb / 1024, err
		}
	}
	return 0, fmt.Errorf("no MemAvailable in /proc/meminfo")
}

// ListenAddrs reads the kernel's TCP tables: a listener on `port`, any address.
func (SysHost) ListenAddrs(port int) []string {
	var out []string
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Scan() // header
		for sc.Scan() {
			c := strings.Fields(sc.Text())
			if len(c) < 4 || c[3] != "0A" { // 0A = LISTEN
				continue
			}
			addr, p, ok := strings.Cut(c[1], ":")
			if !ok {
				continue
			}
			if n, _ := strconv.ParseInt(p, 16, 32); int(n) != port {
				continue
			}
			out = append(out, hexAddr(addr))
		}
		fh.Close()
	}
	return out
}

// hexAddr decodes /proc/net/tcp addresses: IPv4 is one little-endian word;
// IPv6 is four of them. An all-zero address is the wildcard.
func hexAddr(h string) string {
	switch len(h) {
	case 8:
		n, _ := strconv.ParseUint(h, 16, 32)
		return fmt.Sprintf("%d.%d.%d.%d", n&0xff, n>>8&0xff, n>>16&0xff, n>>24&0xff)
	case 32:
		if strings.Trim(h, "0") == "" {
			return "::"
		}
		if strings.HasPrefix(h, "0000000000000000FFFF0000") { // v4-mapped
			return hexAddr(h[24:])
		}
		if h == "00000000000000000000000001000000" {
			return "::1"
		}
		return "ipv6:" + h
	}
	return h
}
