#!/bin/sh
# DEPRECATED NAME. The installer is scripts/install.sh (#543).
#
# This file stays because its URL is published - older READMEs, the guide, blog
# posts - and a URL people curl must keep working:
#
#   https://raw.githubusercontent.com/BothyBox/bothy/main/scripts/bothy.sh
#
# It does nothing itself. It says the name changed, then hands every argument to
# install.sh, which downloads the `bothy` binary of the pinned release, verifies
# it and puts it on PATH. The old default - clone the repository and copy the
# bash CLI scripts/bothy onto PATH - is gone with that CLI: a development
# checkout is `git clone` and `just up`, and everything else is the binary.
#
# Which install.sh: the one beside this file when it is run from a checkout
# (`sh scripts/bothy.sh`); otherwise the one on main, fetched from the same place
# and the same branch this file was fetched from - so it adds no trust this file
# did not already need. The pin and both verifications live in install.sh; read
# that one, not this one.
set -u

URL="${BOTHY_INSTALLER_URL:-https://raw.githubusercontent.com/BothyBox/bothy/main/scripts/install.sh}"

printf '\033[33m%s\033[0m\n' "scripts/bothy.sh is now scripts/install.sh - this name forwards to it and will be removed. It installs the bothy binary; it no longer clones." >&2
[ -z "${BOTHY_DIR:-}${BOTHY_SHA:-}${BOTHY_REPO_URL:-}" ] \
  || printf '%s\n' "  BOTHY_DIR, BOTHY_SHA and BOTHY_REPO_URL are ignored: the installer no longer clones (for a checkout: git clone, then just up)" >&2

# Only a path that IS a checkout's scripts/bothy.sh trusts its neighbour. Under
# `curl … | sh`, $0 is `sh`, and an install.sh that happens to sit in the
# current directory belongs to somebody else.
case "$0" in
  scripts/bothy.sh|*/scripts/bothy.sh)
    here=$(dirname "$0")
    if [ -f "$here/install.sh" ]; then
      exec sh "$here/install.sh" "$@"
    fi ;;
esac

command -v curl >/dev/null 2>&1 || { printf '%s\n' "missing: curl - fetch $URL yourself and run it with sh" >&2; exit 1; }
work=$(mktemp -d) || exit 1
trap 'rm -rf "$work"' EXIT INT TERM
curl -fsSL "$URL" -o "$work/install.sh" || { printf '%s\n' "could not download $URL" >&2; exit 1; }
sh "$work/install.sh" "$@"
