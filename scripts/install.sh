#!/bin/sh
# The BothyBox installer: fetch the `bothy` binary of a pinned release, verify
# it, and put it on your PATH. Nothing else.
#
#   curl -fsSL https://raw.githubusercontent.com/BothyBox/bothy/main/scripts/install.sh -o install.sh
#   less install.sh        # it is short, and it names every path it writes
#   sh install.sh
#   bothy install --dry-run
#
# The pipe works too - `curl -fsSL … | sh` - and it is the convenience, not the
# documented path. That order is deliberate: the program this installs ends up
# holding a Docker socket, and SECURITY.md spends a section on exactly how large
# that blast radius is.
#
# ── one `bothy` (#543) ──────────────────────────────────────────────────────
#
# Until v0.3.x this file was scripts/bothy.sh, and by default it cloned the
# repository and copied a BASH script, scripts/bothy, onto PATH as `bothy`. The
# Go binary was the `--binary` option. Two programs answered to one name, and
# which one ran depended on PATH. The bash CLI is gone: everything it did either
# moved into the binary (`bothy install` replaces `bothy init`, `bothy update`
# replaces `bothy upgrade` on an installed box) or is a `just` recipe in a
# development checkout (`just upgrade`, `just download`). So this installs the
# binary, always, and is named for what it does. scripts/bothy.sh stays as a
# stub that forwards here, because its URL is in old READMEs and blog posts.
#
# ── POSIX sh, and why `set -o pipefail` is missing ──────────────────────────
#
# `curl … | sh` runs this under whatever /bin/sh is, which on Debian and Ubuntu
# is dash - and dash answers `set -o pipefail` with "Illegal option -o pipefail"
# and exits 2 on LINE ONE. So: `set -u` only, no bashisms at all, and every
# command whose failure matters is checked explicitly. shellcheck runs this file
# as `sh`, which is what keeps it honest.
set -u

# ── the pin ─────────────────────────────────────────────────────────────────
#
# THIS IS THE VERIFICATION. scripts/checks/installer-pin.sh refuses to let these
# lines drift from VERSION and the tag, and the release procedure moves all
# three in one follow-up PR after each release (.github/workflows/release.yml
# says so in its notice and prints the checksum in its summary).
#
#   BOTHY_PIN_VERSION           the release this installs by default.
#   BOTHY_PIN_SHA               the commit that release's tag names. The download
#                               is not checked against it (the archive is not a
#                               git object); it is what ties these lines to the
#                               tag, so installer-pin.sh can tell a stale or
#                               mistyped pin from a current one. It is printed.
#   BOTHY_PIN_CHECKSUMS_SHA256  the sha256 of that release's FINAL checksums.txt
#                               (after the release-manifest job added its line):
#                               the one value the download is verified against.
#                               Take it from that job's summary, never an earlier
#                               file's:  gh release download vX -p checksums.txt -O - | sha256sum
#                               installer-pin.sh requires empty or 64 lower-case hex.
#
# Two hashes stand between the network and the file system: checksums.txt must
# hash to the pin, a value that travels with THIS script and not with the
# download; then the archive must hash to its line in that (now trusted) file.
# Verifying only the second would be a checksum published beside the file it
# checks - it catches corruption, not a swapped release.
BOTHY_PIN_VERSION="v0.4.0"
BOTHY_PIN_SHA="599b22e13128fb173ba8a2c2372c4c8cc806052a"
BOTHY_PIN_CHECKSUMS_SHA256="471f6a6c5c50dad98a84e878f83e0cd784b462bd34e5dff3f81dcb79f2bffb99"

# ── settings ────────────────────────────────────────────────────────────────
#
#   BOTHY_VERSION           install another release tag. Refused unless
#                           BOTHY_CHECKSUMS_SHA256 is given with it: there is no
#                           pinned checksum for any release but the pinned one.
#   BOTHY_CHECKSUMS_SHA256  the sha256 checksums.txt must have
#   BOTHY_RELEASE_URL       fetch the archives from somewhere else (CI points it
#                           at a file:// directory). Skips the attestation step,
#                           which only means something for a GitHub download.
BIN_DIR="$HOME/.local/bin"
RELEASE_URL="${BOTHY_RELEASE_URL:-}"
SLUG="BothyBox/bothy"
DRY_RUN=0

red() { printf '\033[31m%s\033[0m\n' "$*" >&2; }
say() { printf '%s\n' "$*"; }
die() { red "$*"; exit 1; }

usage() {
  cat <<'EOF'
install.sh - install the `bothy` command from a pinned BothyBox release

  sh install.sh              download the release's `bothy` for this os/arch,
                             verify it against the checksum pinned in this
                             file, and put it in ~/.local/bin
  sh install.sh --dry-run    say exactly what that would do, and touch nothing
  sh install.sh --bin-dir D  install into D instead (must be inside $HOME)
  sh install.sh --help       this

It never uses sudo, never starts anything, and writes one path: the `bothy`
binary. Installing BothyBox itself is the next step, and yours to type:

  bothy install --dry-run    what an install would do
  bothy install              mini; --mode standard | full | custom for more

  BOTHY_VERSION           install another release (needs BOTHY_CHECKSUMS_SHA256)
  BOTHY_CHECKSUMS_SHA256  the sha256 that release's checksums.txt must have
  BOTHY_RELEASE_URL       fetch the archives from somewhere else

A development checkout (git clone, then `just up`) does not need this.
EOF
}

# ── nothing outside $HOME ───────────────────────────────────────────────────
#
# Not a style rule. This is a script people are invited to pipe into a shell,
# and "what can it touch" has to be answerable by reading it.
inside_home() {
  case "$1" in
    "$HOME"/*) return 0 ;;
    *) return 1 ;;
  esac
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d' ' -f1
  else
    die "need sha256sum or shasum to verify the download"
  fi
}

# ── the bash CLI an older installer left here ───────────────────────────────
#
# The old default put the bash scripts/bothy at ~/.local/bin/bothy. It is
# recognised by its own second line and MOVED ASIDE (not deleted: it is the
# person's file, and moving it back is one command). Any other script at that
# path is somebody else's, and is refused rather than overwritten.
OLD_CLI_MARK="# The BothyBox CLI."
check_target() {
  t="$BIN_DIR/bothy"
  [ -f "$t" ] || return 0
  [ "$(head -c 2 "$t")" = '#!' ] || return 0   # a binary: an earlier install of this
  if [ "$(sed -n 2p "$t")" = "$OLD_CLI_MARK" ]; then
    OLD_CLI=1
    return 0
  fi
  die "$t is a script this installer did not write; not replacing it. Move it away, or use --bin-dir."
}

install_binary() {
  for c in curl tar; do
    command -v "$c" >/dev/null 2>&1 || die "missing: $c - this installer needs curl and tar"
  done
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "no release binary for $(uname -s) from this script; download the .zip from the release page and check it against checksums.txt" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "no release binary for $(uname -m)" ;;
  esac
  name="bothy_${VER#v}_${os}_${arch}.tar.gz"

  want_sums="${BOTHY_CHECKSUMS_SHA256:-}"
  if [ -z "$want_sums" ] && [ "$VER" = "$BOTHY_PIN_VERSION" ]; then
    want_sums="$BOTHY_PIN_CHECKSUMS_SHA256"
  fi
  if [ -z "$want_sums" ]; then
    die "no CLI checksum is pinned for $VER, so there is nothing to verify a download against. Give BOTHY_CHECKSUMS_SHA256 with BOTHY_VERSION. Nothing was installed."
  fi

  OLD_CLI=0
  check_target

  base="${RELEASE_URL:-https://github.com/$SLUG/releases/download/$VER}"
  if [ "$DRY_RUN" = 1 ]; then
    say "dry run - nothing will be written"
    say "  version     $VER"
    [ "$VER" = "$BOTHY_PIN_VERSION" ] && say "  commit      $BOTHY_PIN_SHA"
    say "  fetch       $base/$name"
    say "  verify      checksums.txt = $want_sums, then the archive against it"
    say "  install     $BIN_DIR/bothy"
    [ "$OLD_CLI" = 1 ] && say "  move aside  $BIN_DIR/bothy (the old bash CLI) -> $BIN_DIR/bothy.bash-cli.old"
    exit 0
  fi

  work=$(mktemp -d) || die "mktemp failed"
  trap 'rm -rf "$work"' EXIT INT TERM
  say "== fetching $VER for $os/$arch =="
  curl -fsSL "$base/checksums.txt" -o "$work/checksums.txt" || die "could not download $base/checksums.txt"
  got=$(sha256_of "$work/checksums.txt")
  if [ "$got" != "$want_sums" ]; then
    red "VERIFICATION FAILED"
    say "  checksums.txt should be $want_sums"
    say "  it is                 $got"
    say "Nothing was installed."
    exit 1
  fi
  say "  checksums.txt matches the pin"

  # Exact name, two spaces: `grep name` would also match a longer file name.
  # scripts/checks/append-manifest-checksum.sh holds this parser to its test.
  want=$(sed -n "s/^\\([0-9a-f]\\{64\\}\\)  $name\$/\\1/p" "$work/checksums.txt")
  [ -n "$want" ] || die "$name is not listed in the verified checksums.txt"
  curl -fsSL "$base/$name" -o "$work/$name" || die "could not download $base/$name"
  got=$(sha256_of "$work/$name")
  if [ "$got" != "$want" ]; then
    red "VERIFICATION FAILED"
    say "  $name should be $want"
    say "  it is $got"
    say "Nothing was installed."
    exit 1
  fi
  say "  $name matches checksums.txt"

  if [ -z "$RELEASE_URL" ] && command -v gh >/dev/null 2>&1; then
    # gh refuses every API call without a login, and verify reads the
    # attestation API, so a logged-out gh fails here for a reason that has
    # nothing to do with the file. Name that case; it still refuses (#541:
    # a fresh guest with gh installed and no login hit the generic message).
    if ! gh attestation verify "$work/$name" -R "$SLUG" >/dev/null 2>&1; then
      gh auth token >/dev/null 2>&1 \
        || die "the sha256 matched, but gh is not logged in, so gh attestation verify cannot read the attestation - not installing. Run \`gh auth login\` (or set GH_TOKEN) and run this again."
      die "the sha256 matched but gh attestation verify did not - not installing. Run it by hand to see why."
    fi
    say "  build provenance verified (gh attestation verify)"
  else
    say "  attestation check skipped (needs gh and the default download source)"
  fi

  # Only the one file the archive is documented to hold.
  [ "$(tar -tzf "$work/$name")" = bothy ] || die "$name does not contain exactly one file, bothy"
  mkdir "$work/x" || die "mktemp dir failed"
  tar -xzf "$work/$name" -C "$work/x" bothy || die "could not extract $name"

  mkdir -p "$BIN_DIR" || die "cannot create $BIN_DIR"
  if [ "$OLD_CLI" = 1 ]; then
    mv -f "$BIN_DIR/bothy" "$BIN_DIR/bothy.bash-cli.old" || die "could not move the old bash CLI aside"
    say "  moved the old bash CLI to $BIN_DIR/bothy.bash-cli.old"
  fi
  # Beside the target and renamed into place, so a running or half-written
  # file is never what `bothy` resolves to.
  tmpbin="$BIN_DIR/.bothy.new.$$"
  cp "$work/x/bothy" "$tmpbin" || die "could not write $tmpbin"
  chmod 755 "$tmpbin" || die "could not chmod $tmpbin"
  mv -f "$tmpbin" "$BIN_DIR/bothy" || die "could not write $BIN_DIR/bothy"
  say ""
  say "== installed =="
  say "  $BIN_DIR/bothy  ($("$BIN_DIR/bothy" version 2>/dev/null | head -1))"
  case ":${PATH:-}:" in
    *":$BIN_DIR:"*) ;;
    *) say "  $BIN_DIR is not on your PATH. Add it to keep \`bothy\`." ;;
  esac
}

# ── why it stops here ───────────────────────────────────────────────────────
#
# IT PRINTS `bothy install`; IT DOES NOT RUN IT. An install starts containers,
# one of which reaches a Docker socket - root-equivalent on the machine, as
# SECURITY.md says in the first line of its socket-proxy section. A pipe from a
# URL to `sh` should not be able to reach that in one step, and
# `bothy install --dry-run` shows everything it would do before it does it.
next_steps() {
  say ""
  say "Nothing is running yet, and nothing has been started for you. Next:"
  say ""
  say "  bothy install --dry-run      what an install would do, changing nothing"
  say "  bothy install                the mini mode; --mode standard | full | custom"
  say ""
  say "\`bothy install --help\` lists the modes and what each needs."
}

main() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --dry-run) DRY_RUN=1 ;;
      # Accepted and ignored: `sh bothy.sh --binary` is in older instructions,
      # and the binary is now the only thing this installs.
      --binary) ;;
      --bin-dir)
        [ $# -ge 2 ] || { red "--bin-dir needs a directory"; exit 1; }
        BIN_DIR="$2"; shift ;;
      -h|--help) usage; exit 0 ;;
      *) red "unknown option: $1"; say ""; usage; exit 1 ;;
    esac
    shift
  done

  [ -n "${HOME:-}" ] || die "HOME is not set - this installer writes only inside it and cannot find it"
  # `sudo sh install.sh` leaves a root-owned file in the invoking user's
  # ~/.local/bin, and the next ordinary install cannot overwrite it. Refused
  # rather than warned: no step here needs a privilege.
  if [ "$(id -u)" = 0 ] && [ -n "${SUDO_USER:-}" ]; then
    die "Do not run this with sudo. It writes only inside \$HOME and needs no privileges."
  fi
  inside_home "$BIN_DIR" || die "--bin-dir must be inside \$HOME (got $BIN_DIR). This installer never writes elsewhere."

  VER="${BOTHY_VERSION:-$BOTHY_PIN_VERSION}"
  install_binary
  next_steps
}

main "$@"
