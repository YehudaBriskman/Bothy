#!/usr/bin/env bash
# build-host.sh - build the host-layer release asset, reproducibly (#537).
#
#   scripts/build-host.sh --out DIR [--commit SHA]
#
# Writes DIR/bothy-host_<version>.tar.gz: exactly the paths host/asset.list
# names, AS COMMITTED at <commit> (default HEAD; never the working tree, so what
# ships is a commit), plus HOST.json at the top: {schema, version, commit, files:
# [{path, sha256, mode}]}. `bothy host install` / `bothy update` verify the
# archive against its line in the release's checksums.txt, unpack it to
# <root>/host/<version>/ and point <root>/host/current at it (decision 4 of #530).
#
# If DIR/checksums.txt exists (scripts/build-cli.sh wrote it), the asset's line
# is put in it - any old line for the same name dropped, sorted by name, LC_ALL=C,
# "<64 hex>  <name>" - so the release's one checksums.txt lists it and the one
# attestation covers it.
#
# REPRODUCIBLE, and checked (scripts/checks/host-asset.sh builds twice): version
# and the file list come from the commit, every timestamp is SOURCE_DATE_EPOCH
# (default: the commit's time), entries sorted, owner 0, modes 0644/0755 from
# git's executable bit only, no gzip name/mtime header.
# Needs git, python3 and GNU tar (macOS: gtar), like build-cli.sh.
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 1

OUT=
COMMIT=${BOTHY_COMMIT:-}
die() { echo "build-host: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --out) [ $# -ge 2 ] || die "--out needs a directory"; OUT=$2; shift ;;
    --commit) [ $# -ge 2 ] || die "--commit needs a sha"; COMMIT=$2; shift ;;
    -h|--help) sed -n 2,11p "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option: $1" ;;
  esac
  shift
done
[ -n "$OUT" ] || die "--out DIR is required"

command -v python3 >/dev/null 2>&1 || die "python3 is needed for HOST.json"
tar --version 2>/dev/null | grep -q 'GNU tar' || die "GNU tar is needed (--sort, --mtime); on macOS use gtar"

[ -n "$COMMIT" ] || COMMIT=$(git rev-parse HEAD 2>/dev/null) || die "not a git checkout"
COMMIT=$(git rev-parse --verify --quiet "$COMMIT^{commit}") || die "no such commit: $COMMIT"
VERSION=$(git show "$COMMIT:VERSION" 2>/dev/null | tr -d '[:space:]')
printf '%s' "$VERSION" | grep -Eq '^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' \
  || die "VERSION at ${COMMIT:0:12} ('$VERSION') is not MAJOR.MINOR.PATCH"
EPOCH=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct "$COMMIT")}
[ -n "$EPOCH" ] || die "no timestamp: set SOURCE_DATE_EPOCH"

# The list, from the same commit: a path added to the list and to the tree in
# one change is shipped by that change's release.
paths=()
while IFS= read -r line; do
  line=${line%%#*}
  line=$(printf '%s' "$line" | tr -d '[:space:]')
  [ -n "$line" ] || continue
  case "$line" in /*|*..*) die "host/asset.list: '$line' must be a relative path inside the repo" ;; esac
  paths+=("$line")
done < <(git show "$COMMIT:host/asset.list" 2>/dev/null || die "no host/asset.list at ${COMMIT:0:12}")
[ ${#paths[@]} -gt 0 ] || die "host/asset.list names nothing"

mkdir -p "$OUT" || die "cannot create $OUT"
OUT=$(cd "$OUT" && pwd)
STAGE=$(mktemp -d) || die "mktemp failed"
trap 'rm -rf "$STAGE"' EXIT
mkdir "$STAGE/t"

# git archive refuses a pathspec that matches nothing, so a listed path that
# does not exist at the commit fails the build instead of shipping without it.
umask 022
git archive --format=tar "$COMMIT" -- "${paths[@]}" > "$STAGE/src.tar" 2> "$STAGE/err" \
  || die "git archive failed: $(head -c 300 "$STAGE/err")"
tar -xf "$STAGE/src.tar" -C "$STAGE/t" --no-same-owner --no-same-permissions || die "unpacking the archive failed"
# Modes from git's executable bit only (git archive writes 0775/0664 under its
# default tar.umask): 0755 directories and executables, 0644 everything else.
find "$STAGE/t" -type d -exec chmod 0755 {} +
find "$STAGE/t" -type f -exec chmod 0644 {} +
git ls-tree -r "$COMMIT" -- "${paths[@]}" | while read -r mode _ _ p; do
  [ "$mode" = 100755 ] && chmod 0755 "$STAGE/t/$p"
done
find "$STAGE/t" -type l | grep -q . && die "a listed path holds a symlink; the asset carries regular files only"

python3 -I - "$STAGE/t" "$VERSION" "$COMMIT" <<'PY' || die "HOST.json failed"
import hashlib, json, os, sys
root, version, commit = sys.argv[1:4]
files = []
for d, dirs, names in os.walk(root):
    dirs.sort()
    for n in sorted(names):
        p = os.path.join(d, n)
        rel = os.path.relpath(p, root).replace(os.sep, "/")
        with open(p, "rb") as fh:
            files.append({"path": rel, "sha256": hashlib.sha256(fh.read()).hexdigest(),
                          "mode": "0755" if os.stat(p).st_mode & 0o100 else "0644"})
files.sort(key=lambda f: f["path"])
doc = {"schema": 1, "version": version, "commit": commit, "files": files}
with open(os.path.join(root, "HOST.json"), "w", encoding="utf-8") as fh:
    fh.write(json.dumps(doc, indent=2, sort_keys=True) + "\n")
PY
chmod 0644 "$STAGE/t/HOST.json"
find "$STAGE/t" -exec touch -h -d "@$EPOCH" {} +

name="bothy-host_${VERSION}.tar.gz"
top=$(cd "$STAGE/t" && find . -mindepth 1 -maxdepth 1 | sed 's|^\./||' | LC_ALL=C sort)
# shellcheck disable=SC2086  # $top is a list of top-level names without spaces
(cd "$STAGE/t" && tar --sort=name --mtime="@$EPOCH" --owner=0 --group=0 --numeric-owner \
    --format=gnu -cf - $top | gzip -n -9 > "$OUT/$name") || die "tar failed"

if command -v sha256sum >/dev/null 2>&1; then
  sum=$(sha256sum "$OUT/$name" | cut -d' ' -f1)
else
  sum=$(shasum -a 256 "$OUT/$name" | cut -d' ' -f1)
fi
if [ -f "$OUT/checksums.txt" ]; then
  { grep -v "  $name\$" "$OUT/checksums.txt" || true; printf '%s  %s\n' "$sum" "$name"; } \
    | LC_ALL=C sort -k2 > "$STAGE/sums" || die "updating checksums.txt failed"
  cat "$STAGE/sums" > "$OUT/checksums.txt" || die "updating checksums.txt failed"
  echo "== $OUT/checksums.txt lists $name"
fi
echo "== $OUT/$name ($(wc -c < "$OUT/$name") bytes, ${#paths[@]} listed paths, commit ${COMMIT:0:12})"
echo "$sum  $name"
