package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/BothyBox/bothy/cli/internal/install"
)

// `bothy migrate` (#539): a box that runs from a git checkout (`just up`)
// becomes an installed box, and `--back` returns. Host-only like install: no
// HTTP route, no MCP tool, no place in `discover`.

const migrateHelp = `bothy migrate - move a box that runs from a git checkout (` + "`just up`" + `) onto an installed release, and back

  bothy migrate --from DIR [--dry-run] [--mode full] [--host] [--bind ADDR] [--port N]
                [--allow-dirty] [--without-cluster] [--INPUT VALUE ...]
                [--cluster-profile NAME] [--backup-mirror DIR]
                [--root DIR] [--config-dir DIR] [--manifest SRC] [--checksums SRC]
                [--skip-attestation | --require-attestation]
  bothy migrate --back --from DIR [--dry-run] [--root DIR] [--config-dir DIR]

--dry-run reads and changes nothing. It prints what runs (the checkout's compose
projects), every volume the installed stack adopts by name (nothing is copied),
the .env secrets it imports and the inputs it takes (names only, never values),
the live-state directories it copies and where to (scripts/lib/paths.tsv, the
settings store and its master key, tokens), the notes folder it binds in
place (--notes-dir, default the checkout's NOTES_ROOT: never copied; editors write to it in full), the host units that run
from the checkout, Keycloak's realm, the ports that change hands, what is NOT
migrated, and every reason the real run would refuse.

The real run, in order: verifies the release and pulls its images while the
checkout still serves; takes a backup unless one under 2 h old exists (` + "`just backup`" + `
in the checkout); records what it is about to do (<root>/migration/migration.json);
disables the checkout's user units; STOPS the checkout's containers (those of its
project named like the installed stack, ` + "`bothy`" + `, are then removed: containers only); copies the live state, each copy verified by sha256 (the originals
are never changed); runs ` + "`bothy install --mode full --import-env DIR/.env`" + `; then
verifies the adopted volumes, every imported secret against .env (by hash) and
Keycloak's issuer. Any failure restores the checkout-run box and verifies it.

--back stops the installed stack (no volume is removed), puts its receipt aside,
starts the checkout's containers again (those removed are recreated with the checkout's own ` + "`just up-apps`" + `, running the images they ran),
enables its units again, and verifies the portal answers the same bytes as
before. ` + "`--rollback`" + ` is the same flag.

It refuses: a checkout with local changes (--allow-dirty), a pending updater job,
an install root that holds an install no migrate made (ambiguous), a checkout
system unit of the updater that is enabled, a secret already held with another
value, a different master key. It never deletes the checkout or its data, never
runs sudo (system units get printed commands) and never prints a secret.
A running cluster overlay (the checkout's minikube network) is carried as the
cluster module: --cluster-network and --cluster-address are read from it, its kube
token, CA and kubeconfig are copied. --without-cluster leaves it behind.
--host also installs the host layer (` + "`bothy host install`" + `); a checkout user unit
with the same name is moved into <root>/migration/units and put back by --back.
The host layer gets the groups that do the jobs of the checkout's own units: the
updater group where the checkout has the updater's units, the cluster group
(its profile from the carried cluster overlay, or --cluster-profile) where it
has minikube.service; groups an earlier ` + "`bothy host install`" + ` chose are kept. The
checkout's BOTHY_BACKUP_MIRROR (its .env) becomes the host layer's backup
mirror (--backup-mirror overrides it), so backups keep their second copy.
The Keycloak master admin (KEYCLOAK_ADMIN_USER, DEV_LOGIN_PASSWORD) is signed
in to on the running checkout first, read only: the installed keycloak-init
needs it, so a password changed in Keycloak is a refusal, not a failed install.
Like ` + "`bothy install`" + `, it refuses a release download whose attestation cannot
be checked, before anything stops, unless --skip-attestation.
`

func cmdMigrate(args []string, flags map[string]string, g globals, io IO) error {
	if _, ok := flags["help"]; ok {
		fmt.Fprint(io.Out, migrateHelp)
		return nil
	}
	if len(args) > 0 {
		return usagef("migrate takes flags, not arguments (got %q); try `bothy migrate --help`", args[0])
	}
	if _, ok := flags["import-env"]; ok {
		return usagef("migrate imports the checkout's own .env (DIR/.env); --import-env is for `bothy install`")
	}
	for _, k := range []string{"back", "rollback", "host", "allow-dirty", "without-cluster", "dry-run"} {
		if v, ok := flags[k]; ok && v != "true" {
			return usagef("--%s takes no value (got %q)", k, v)
		}
	}
	from := flags["from"]
	if from == "" || from == noValue || from == "true" {
		wd, _ := os.Getwd()
		exe, _ := os.Executable()
		k := install.DetectKind("", wd, filepath.Dir(exe))
		if k.Checkout == "" {
			return usagef("--from DIR: the checkout to migrate (none found above the working directory)")
		}
		from = k.Checkout
	}
	if !filepath.IsAbs(from) {
		wd, _ := os.Getwd()
		from = filepath.Join(wd, from)
	}
	f2 := map[string]string{}
	for k, v := range flags {
		f2[k] = v
	}
	if f2["mode"] == "" {
		f2["mode"] = "full"
	}
	o, err := installOptions(f2, io)
	if err != nil {
		return err
	}
	if flags["bind"] == "" {
		o.Bind = "" // the checkout's own edge address
	}
	if v := flags["wait-timeout"]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3600 {
			return usagef("--wait-timeout %q is not a number of seconds (1-3600)", v)
		}
		o.WaitTimeout = n
	}
	if err := attestFlags(&o, flags); err != nil {
		return err
	}
	hf := map[string]string{}
	for _, k := range []string{"cluster-profile", "backup-mirror"} {
		if v, ok := flags[k]; ok {
			hf[k] = v
		}
	}
	ho, err := hostOptions(o, hf, io)
	if err != nil {
		return err
	}
	mo := install.MigrateOptions{HostOptions: ho, From: filepath.Clean(from),
		Back: flags["back"] == "true" || flags["rollback"] == "true", WithHost: flags["host"] == "true",
		AllowDirty: flags["allow-dirty"] == "true", WithoutCluster: flags["without-cluster"] == "true"}
	ctx, cancel := signalContext()
	defer cancel()
	return install.Migrate(ctx, install.SysHost{}, mo, io.Out)
}
