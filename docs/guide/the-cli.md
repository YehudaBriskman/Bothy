# The `bothy` command

There is one `bothy`: a single static Go binary, built from [`cli/`](../../cli/)
and published with every release. It installs BothyBox on a machine, updates
and removes it, changes its modules, and talks to a running box. It needs no
git, no `just` and no checkout.

Until #543 there were two programs answering to that name - this binary, and a
bash script, `scripts/bothy`, that cloned the repository and handed most of
what you typed to its `justfile`. Which one ran depended on your `PATH`. The bash
script is gone; [what happened to its commands](#what-happened-to-the-bash-cli)
is below.

## Getting it

```sh
curl -fsSL https://raw.githubusercontent.com/BothyBox/bothy/main/scripts/install.sh -o install.sh
less install.sh
sh install.sh
```

[`scripts/install.sh`](../../scripts/install.sh) downloads the binary of the
release pinned in the script, checks the release's `checksums.txt` against a
sha256 written into the script, checks the archive against that file, verifies
the build provenance with `gh attestation verify` when `gh` is installed, and
puts `bothy` in `~/.local/bin`. It never uses sudo and starts nothing.
`sh install.sh --dry-run` says what it would fetch and where it would write.
[Installing BothyBox](installing.md) has the rest, including the manual download.

## What it does

`bothy --help` lists everything. In outline:

| Command | What it does |
|---|---|
| `bothy install [--mode MODE]` | install BothyBox on this machine from this binary's release: `mini` (the default), `standard`, `full` or `custom`. `--dry-run` prints the plan and changes nothing. |
| `bothy update` | move the binary and the installed box to the newest release; a failure rolls back. `--check` only asks. |
| `bothy uninstall` | remove it; the data stays unless `--purge` and you type the phrase |
| `bothy module list` / `add` / `remove`, `bothy mode set MODE` | change what an installed box runs |
| `bothy host install` / `status` / `remove` | the backup and collector units of an installed box |
| `bothy migrate --from DIR` | move a box that runs from a git checkout onto an installed release, and back |
| `bothy context add NAME URL`, `bothy status`, `bothy update status`, ... | read a running box over its API, from this machine or another |
| `bothy version` | the binary's release and commit, and the box's when one is configured |

## In a development checkout, use `just`

A box that runs from a git checkout (`git clone`, then `just up`) is not
managed by `bothy`. Every operation there is a `just` recipe, and `just --list`
shows them all with a one-line description each. `bothy update` run inside a
checkout says so, rather than leaving the missing receipt to explain it.

## What happened to the bash CLI

| You used to type | Now |
|---|---|
| `sh bothy.sh` (clone, copy the bash CLI) | `sh install.sh` (the binary). The old URL still works: `scripts/bothy.sh` forwards to `install.sh` with a one-line notice. |
| `bothy init [dir]` | `bothy install` for an installed box, or `git clone` then `just up` for a checkout |
| `bothy upgrade` | `bothy update` on an installed box; `just upgrade` in a checkout (through the host updater when it is installed, exactly as before) |
| `bothy download` | `just download` in a checkout. An installed box pulls what its release names. |
| `bothy self-update` | `bothy update` updates the binary too; running `sh install.sh` again also works |
| `bothy version` | `bothy version`; in a checkout, `cat VERSION` and `git describe` |
| `bothy doctor --pre` | `bothy install --dry-run` checks Docker; in a checkout, `just bootstrap`'s preflight names what is missing |
| `bothy up`, `bothy doctor`, `bothy backup`, ... | `just up`, `just doctor`, `just backup`, ... - the bash CLI only ever ran these |

Re-running the installer on a machine that still has the bash CLI at
`~/.local/bin/bothy` moves that file to `~/.local/bin/bothy.bash-cli.old` and
installs the binary in its place. Any other script at that path is left alone,
and the installer stops.

## Next

- [Installing BothyBox](installing.md) - both paths, and what gets generated
- [Upgrading](upgrading.md) - what an upgrade touches, and what it deliberately does not
