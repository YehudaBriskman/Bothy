# Installing BothyBox

Two supported paths. **A development checkout** ends at a repository you can
read and change, a `.env` full of secrets that were generated rather than typed,
and about twenty containers running - two of which are one-shots that do their
work and exit, and two of which (`prometheus`, `promtail`) are rollback profiles
that stay down. **The `bothy` binary** installs a release - one of four modes,
`mini` to `full` - with no git and no build, and is what a machine that only
wants to *run* BothyBox should use.

The install is exercised on every pull request by
[`.github/workflows/install.yml`](../../.github/workflows/install.yml) - clone
into an empty directory, `cp .env.example .env`, `just up`, then every test
suite in the repository run against the stack that came up. (The updater's
end-to-end suites build their own throwaway projects, so they run as parallel
jobs beside it.) Nightly,
[`.github/workflows/elsewhere.yml`](../../.github/workflows/elsewhere.yml) runs
the same job at a path with a space in it and at a deeply nested path, because
every portability bug this repository has had looked fine at exactly one path.
The same workflow's `installer` job runs `scripts/install.sh` against the real
pinned release, and `scripts/checks/cli-release.sh` proves on every pull request
that it refuses a tampered archive or checksum file.

## Before anything

**A checkout** (path A) needs **docker with the compose v2 plugin, `just` 1.54
or newer, git, curl, python3 and openssl**. `just bootstrap`, which `just up`
runs first, checks them in its preflight and names the one that is missing.

**The binary** (path B) needs **docker with the compose plugin** and a user who
can use it - no git, no `just`, no checkout. `bothy install --dry-run` runs the
same preflight as a real install and changes nothing.

- `jq` is optional and worth having. Without it `just doctor` reports less than
  it should, and `scripts/bootstrap.sh` says so rather than staying quiet -
  `doctor.sh` learned the hard way that a missing `jq` reads as a clean bill of
  health.
- Tailscale is not required. Without it BothyBox resolves its own address to
  `127.0.0.1`, which works and is reachable only from the machine itself.

## Path A: a development checkout - you want to read and change the repository

```sh
git clone https://github.com/BothyBox/bothy.git && cd bothy
cp .env.example .env
just up
just urls
just doctor
```

**There is nothing to fill in.** Five credentials are generated for you - see
*What gets generated, and what you must keep* below. Everything on a checkout box
is a `just` recipe; `just --list` describes each one.

## Path B: the `bothy` binary, for a machine with no checkout at all

```sh
curl -fsSL https://raw.githubusercontent.com/BothyBox/bothy/main/scripts/install.sh -o install.sh
less install.sh
sh install.sh
```

`curl … | sh` works too, and it is the convenience rather than the documented
path. That ordering is argued at the top of
[`scripts/install.sh`](../../scripts/install.sh) and again in
[`SECURITY.md`](../../SECURITY.md): what it installs ends up holding a Docker
socket, which is root-equivalent on the machine, and a pipe from a URL to a
shell should not be able to reach that in one step.

What the installer actually does, and the list is short on purpose:

1. downloads the pinned release's `checksums.txt` and **refuses it unless its
   sha256 is the one baked into the script** (`BOTHY_PIN_CHECKSUMS_SHA256`,
   beside `BOTHY_PIN_VERSION` and `BOTHY_PIN_SHA`);
2. downloads the archive for this OS and architecture and refuses it unless it
   matches its line in that file - then, when `gh` is installed, checks its
   build provenance with `gh attestation verify`. That needs `gh` to be logged
   in (`gh auth login` or `GH_TOKEN`); an installed but logged-out `gh` is
   refused with a message that says so;
3. puts the one file the archive holds at `~/.local/bin/bothy`;
4. prints `bothy install` - **and does not run it.**

`bothy install` (and `bothy migrate`) apply the same rule to the release they
install: a release download whose attestation cannot be checked (no `gh`, a
logged-out or too-old `gh`) is refused before anything changes, unless you pass
`--skip-attestation`. A local `--checksums` file has nothing to attest and is not
refused for it.

It never uses sudo, refuses to run under sudo, refuses a `--bin-dir` outside
`$HOME`, and writes one path. `sh install.sh --dry-run` names it and touches
nothing. `scripts/bothy.sh`, the installer's name until #543, still works: it
prints a one-line notice and forwards to `install.sh`.

> [!note] Why the checksum is in the script
> A checksum published beside the file it checks catches a corrupt download,
> not a swapped one. The sha256 of `checksums.txt` travels with the script you
> read, not with the release, so a replaced release fails the first check.
> `scripts/checks/installer-pin.sh` holds the three pin lines to `VERSION` and
> the tag, and the release procedure moves them in a follow-up PR after every
> release. It proves nothing about whether the installer itself is genuine,
> which is what reading it first is for.

Then, on the machine, having read what you are about to run:

```sh
bothy install --dry-run     # the preflight and the plan; changes nothing
bothy install               # mini; --mode standard | full | custom for more
```

`bothy install --help` lists the modes and the inputs each needs. The rest of
this page - `just up`, the generated `.env`, the ports - describes path A;
an installed box keeps its secrets and state under its install root, and
[The `bothy` command](the-cli.md) covers the verbs that manage it.

## What `just up` does

`up` depends on `bootstrap`, and that is load-bearing rather than tidy: on a
fresh clone, four gitignored files that nothing creates are missing and
Prometheus is started with `--web.config.file` pointing at one of them. The
failure is not a message, it is a container that will not come up. The rule the
repository states about itself applies - if a step can be forgotten, put it
somewhere it cannot be skipped.

[`scripts/bootstrap.sh`](../../scripts/bootstrap.sh) runs in three phases and
prints `created` or `already present` for every action, so a second run is
*seen* to be a no-op rather than assumed to be one:

- **preflight** changes nothing and every failure names its fix;
- **create** makes the directories the writing services need, including the two
  snapshot directories that the file and config tiers refuse to start without;
- **generate** writes the credentials and the two Prometheus files.

Then the stack comes up in dependency order:
`network`, `up-edge`, `up-data`, `up-auth`, `up-monitoring`, `up-apps`.

Data before auth is a bug fix rather than a preference. Keycloak's database is
created by a one-shot inside the *shared* Postgres, which lives in a different
compose project, so `depends_on` cannot reach it and the script waits on
`pg_isready` instead - and a wait cannot help when the thing waited for has not
been started yet. On a genuinely fresh box with auth first, that one-shot spent
a minute failing to resolve `postgres`, exited 2, and took `just up` with it. It
never showed up on a developer machine because Postgres was already running from
the previous `just up`, every time.

> [!warning] Always `just`, never `docker compose` directly
> `just` loads the values set in Settings and the root `.env` (Settings wins),
> through `set dotenv-command`. `docker compose` looks for a `.env` beside the
> compose file it was handed, finds none, and either falls back to an insecure
> default or aborts on a required variable.

## What gets generated, and what you must keep

Five credentials are generated when they are blank or still hold a
`.env.example` placeholder. The list has one definition, in
[`scripts/lib/bootstrap-keys.sh`](../../scripts/lib/bootstrap-keys.sh), shared
between `bootstrap` and the `up` recipe:

| Key | What it is |
|---|---|
| `POSTGRES_PASSWORD` | the shared dev database |
| `KEYCLOAK_DB_PASSWORD` | Keycloak's own database, in that same Postgres |
| `OAUTH2_COOKIE_SECRET` | signs the SSO session cookie |
| `KEYCLOAK_OAUTH2_CLIENT_SECRET` | the OIDC client secret, consumed at both ends |
| `DEV_LOGIN_PASSWORD` | the password a human types |

Bootstrap also resolves `BOX_IP` if it is still the shipped placeholder, and
writes `PUID`/`PGID` when your uid is not 1000.

Three properties are worth knowing before you go looking for a rotate button:

- **The values are never printed.** Only key names. This runs in CI and into
  scrollback that outlives the session.
- **They are never overwritten, and `--force` does not change that.**
  `POSTGRES_PASSWORD` and `KEYCLOAK_DB_PASSWORD` are baked into their database
  volumes at first start, so regenerating one locks you out of your own data
  with no error that mentions the script. Rotation is a real operation with a
  real order, documented per key in [`.env.example`](../../.env.example).
- **`.env` is gitignored and exists in exactly one place.** Losing it loses
  every credential on the box. The nightly backup copies it; the backups sit on
  the same disk they protect, which is not solved.

`DEV_LOGIN_PASSWORD` is generated as 24 alphanumeric characters rather than
base64, deliberately: it is the one a person types into a login form, far more
often than it needs to be strong once, and a 44-character string containing `-`
and `_` is a password people copy wrong.

Two values you may still want to set, neither of which blocks a first start:

- **`BOX_IP`** - the address this box answers on. Keycloak's issuer is built
  from it, so changing it later means re-running `just up-auth` or every login
  fails with a mismatch nobody can read from the error.
- **`DEV_LOGIN_USER`** - your login, `dev@example.com` by default. It must be an
  email address, because Keycloak here logs in by email and bootstrap refuses a
  value without an `@` in it.

## Reaching it

```sh
just urls
```

Start at `http://<node-ip>/`. Every browser-facing service publishes its own
host port:

| Port | Service |
|---|---|
| 80 | Traefik, which serves BothyBox on the catch-all and the `/-/api/*` data plane |
| 8100 | the sandbox origin - raw file bytes only, and nothing else may ever be routed here |
| 8090 | Keycloak, admin console at `/admin` |
| 3000 | Grafana |
| 9090 | Prometheus |
| 3100 | Loki - API only, a 404 at `/` is normal |
| 8082 | cAdvisor |
| 9100 | node-exporter |

Postgres binds to loopback only and is never routed. Reach it over an SSH
tunnel; `just urls` prints the command with the right address in it.

> [!caution] A 200 proves nothing about routing
> The portal's catch-all answers *every* unmatched request on `:80` with its own
> HTML - from any hostname, from the bare IP, for any path no other rule matched.
> A service you believe you routed can be dead while `curl` reports a cheerful
> 200 and a page full of somebody else's markup. Assert on content, never on a
> status code. `just verify` does exactly that.

## Machines that are not WSL2 Ubuntu

BothyBox is built and run on WSL2 / Ubuntu 24.04 and CI installs it on
`ubuntu-latest`. Two other shapes are coded for, and it is worth being precise
about how well each is covered.

**Ordinary Linux.** This is the case CI proves. What is genuinely WSL-specific
is not BothyBox but the host: WSL2 destroys its VM sixty seconds after the last
Windows-side client disconnects, taking Docker and every container with it, so
that box holds itself open with a Windows scheduled task. On a normal Linux
machine none of that applies. The systemd units in
[`host/`](../../host/README.md) - the nightly backup timer in particular - are
copies of host configuration that git cannot see; nothing in `just up` installs
them, so on a fresh machine the nightly backup does not exist until you install
the timer yourself.

**macOS.** BothyBox claims macOS and CI never runs there, so read this as intent
rather than as a tested guarantee. Three things are handled explicitly:

- every shell script in `scripts/` avoids bash 4 constructs because macOS ships
  bash 3.2, where an associative array or `${x,,}` fails at *parse* time and
  the error names a line that looks fine. `scripts/checks/bash32.sh` enforces it.
- `bootstrap` refuses a checkout outside `$HOME`, `/tmp`, `/private` or
  `/Volumes`, because Docker Desktop only bind-mounts from a shared root and the
  failure otherwise arrives at mount time with an error that never mentions file
  sharing.
- `PUID`/`PGID` are written from your own uid. The first macOS account is 501
  and a GitHub runner is 1001; the three services that write into bind mounts
  used to be hardcoded to `1000:1000`, which made BothyBox installable only by
  somebody who happened to *be* uid 1000. The failure was silent: the container
  starts, its writes fail, and the tier looks broken.

If you install as root, `PUID` deliberately stays 1000 and the bind-mounted
directories are chowned instead. A root process holding container control is a
straight path from "restart a container" to the host, and
`apps/bothy-ops/checks/grants.py` asserts that service is not root.

## Living with it

```sh
just upgrade       # the newest green release, via the host updater if installed; else git pull + just up
just download      # pre-fetch every image, so a later up needs no network
just doctor        # containers, Prometheus targets, disk, backup freshness
just verify        # 23 checks that the edge still routes the way it claims
just portability   # what in the tree is tied to one machine
```

`just upgrade` deliberately has no `down` in it: the upgrade CI tier asserts
that an upgrade preserves your data and does not recreate volumes, and a `down`
would quietly break that. On an installed box the same job is `bothy update`.

## Moving a checkout-run box onto the installed binary

A box that runs from this checkout (`just up`) can become an installed `full`
box without copying its databases: `bothy migrate` adopts the checkout's volumes
by name, imports the secrets from its `.env` and copies its live state (audit
logs, Settings and its master key, tokens) into the install root. The notes are
not copied: the installed Files binds the checkout's own notes folder
(`--notes-dir`, by default the checkout's `NOTES_ROOT`), so there is one copy of
them, and `--back` leaves that folder as it is. In `full` (which has a login)
that folder is editable through Files by the `editor` role, as on the
checkout: every save first copies the old bytes into the snapshot folder
`<install root>/stack/bothy-files/trash`, and that folder and the write log
(`bothy-files/audit`) are in the backup set. The host backup reads the notes
from the folder `--notes-dir` names (not the empty `stack/bothy-files/notes`
placeholder), in every mode, and `restore.sh state` puts them back there. Without a login (`mini`,
`standard`) the notes are read-only and no write route exists.

```sh
bothy migrate --from ~/stacks --dry-run   # what would be adopted, copied, stopped; changes nothing
bothy migrate --from ~/stacks             # backup, stop the checkout, install, verify; restores on failure
bothy migrate --back --from ~/stacks      # the checkout runs the box again
```

The checkout's files and data are never edited or deleted. Its containers are
stopped; the ones in its `bothy` project (the installed stack's name) are
removed after the stop, containers only, and `--back` recreates them with
`just up-apps` from the images they ran. Keycloak's realm comes with the adopted
database, so migrate adds the installed edge's sign-in redirect to the
`oauth2-proxy` client (the old one stays) and enables the `headlamp` client;
`--back` undoes both. `bothy migrate --help` lists what it refuses and what it
does not carry.

## Removing it

A checkout's containers and volumes are `just down` and, if you mean it,
`just nuke`, which deletes every data volume and is the one recipe that asks for
confirmation because it sits one keystroke from `just down` in the list. An
installed box is `bothy uninstall` (data kept) or `bothy uninstall --purge`.
The binary itself is the one file at `~/.local/bin/bothy`.

## Next

- [The `bothy` command](the-cli.md) - the binary, and what replaced the bash CLI's commands
- [The files you will actually edit](configuring.md)
- [Operating it from the console](the-console.md)
