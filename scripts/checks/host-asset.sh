#!/usr/bin/env bash
# The host-layer release asset (#537): reproducible, complete, nothing else.
#
#   1. scripts/build-host.sh twice from one commit gives the same bytes (what a person
#      rebuilding a release compares with the published sha256);
#   2. the archive holds exactly host/asset.list's paths (as committed) plus
#      HOST.json, and HOST.json's sums match the members;
#   3. it is self-sufficient: the updater, discovery, inventory and collector
#      import inside the unpacked tree with nothing from a checkout on the path,
#      and every shell script parses and finds what it sources; on an installed
#      layout (#538) discovery from the asset alone writes a release plan, no git;
#   4. every path the updater copies of itself (updater/install.py UPDATER_PATHS)
#      is in the list;
#   5. with an existing checksums.txt, the asset's line is added once, sorted.
# The unit templates' own paths are held by the Go test
# TestHostUnitsRunOnlyWhatTheAssetCarries. Needs git, python3, GNU tar.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
ok()  { printf 'PASS  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '      %s\n' "$2"; fail=$((fail + 1)); }

# The working tree as a commit (HEAD itself when it is clean, as in CI): what
# is checked is what is on disk, so a planted mutation is seen.
C=$(git stash create 2>/dev/null); C=${C:-$(git rev-parse HEAD)}
V=$(git show "$C:VERSION" | tr -d '[:space:]')
A=bothy-host_$V.tar.gz
bash scripts/build-host.sh --out "$T/a" --commit "$C" >/dev/null 2>"$T/err" || { bad "build-host.sh failed" "$(cat "$T/err")"; echo; echo "0 passed, 1 failed"; exit 1; }
sleep 1   # a build that leaked the wall clock into the archive would differ now
bash scripts/build-host.sh --out "$T/b" --commit "$C" >/dev/null 2>&1
cmp -s "$T/a/$A" "$T/b/$A" && ok "two builds of $A are byte-identical" || bad "two builds differ: the asset is not reproducible"

mkdir "$T/x"
tar -xzf "$T/a/$A" -C "$T/x"
python3 -I - "$T/x" "$V" "$C" <<'PY' && ok "the archive is exactly host/asset.list (as committed) plus HOST.json, and HOST.json matches it" || bad "archive contents"
import hashlib, json, os, subprocess, sys
root, version, commit = sys.argv[1:4]
listed = []
for line in subprocess.run(["git", "show", commit + ":host/asset.list"], capture_output=True, text=True, check=True).stdout.splitlines():
    line = line.split("#", 1)[0].strip()
    if line:
        listed.append(line)
want = set(subprocess.run(["git", "ls-tree", "-r", "--name-only", commit, "--", *listed], capture_output=True, text=True, check=True).stdout.split())
have = set()
for d, _, names in os.walk(root):
    for n in names:
        have.add(os.path.relpath(os.path.join(d, n), root).replace(os.sep, "/"))
have.discard("HOST.json")
ok = True
if have != want:
    print("  extra:", sorted(have - want)[:5], "missing:", sorted(want - have)[:5]); ok = False
doc = json.load(open(os.path.join(root, "HOST.json")))
if doc.get("version") != version or doc.get("commit") != commit:
    print("  HOST.json version/commit:", doc.get("version"), doc.get("commit")); ok = False
for f in doc["files"]:
    if hashlib.sha256(open(os.path.join(root, f["path"]), "rb").read()).hexdigest() != f["sha256"]:
        print("  sum mismatch:", f["path"]); ok = False
if {f["path"] for f in doc["files"]} != have:
    print("  HOST.json lists a different set"); ok = False
sys.exit(0 if ok else 1)
PY

# 3. self-sufficient: imported from the unpacked tree only, in a clean directory
out=$(cd "$T" && env -i PATH=/usr/bin:/bin HOME="$T" python3 -I -c '
import importlib.util, sys
root = sys.argv[1]
sys.path[:0] = [root + "/apps/bothy-ops", root + "/apps/bothy-common", root + "/apps/bothy-settings"]
import updater, updater.__main__, updates, discover_updates, inventory, livepaths  # noqa
spec = importlib.util.spec_from_file_location("collect", root + "/apps/bothy-collector/collect.py")
try:
    import yaml  # noqa: the collector needs PyYAML on the host, as it does today
    mod = importlib.util.module_from_spec(spec)
    sys.modules["collect"] = mod
    spec.loader.exec_module(mod)
except ImportError:
    print("note: PyYAML is not installed here; the collector import was not tried")
for m in list(sys.modules.values()):
    f = getattr(m, "__file__", "") or ""
    if f.startswith(root):
        continue
    if "/apps/" in f:
        sys.exit("imported from outside the asset: " + f)
' "$T/x" 2>&1); rc=$?
[ "$rc" = 0 ] && ok "updater, discovery, inventory and collector import from the asset alone${out:+ ($out)}" || bad "an import needs something outside the asset" "$out"
# 3b. #538: on an installed box the updater discovers the RELEASE from the
# unpacked asset alone - its catalog included - and never runs git. A fake
# `bothy` answers the release check; a fake `git` first on PATH would leave a mark.
mkdir -p "$T/ib/bin" "$T/ib/root"
cat >"$T/ib/bin/bothy" <<'SH'
#!/bin/sh
case "$1 $2 $3" in
  "--json update --check") echo '{"schema":1,"current":"0.1.0","latest":"0.2.0","tag":"v0.2.0","updateAvailable":true}' ;;
  "version  ") echo "bothy 0.1.0 (fake)" ;;
  *) exit 64 ;;
esac
SH
printf '#!/bin/sh\ntouch "%s/ib/git-ran"\nexit 1\n' "$T" >"$T/ib/bin/git"
chmod +x "$T/ib/bin/bothy" "$T/ib/bin/git"
printf '{"status":"complete","mode":"full","version":"0.1.0","updated_at":"x"}\n' >"$T/ib/root/receipt.json"
out=$(cd "$T" && env -i PATH="$T/ib/bin:/usr/bin:/bin" HOME="$T" BOTHY_LAYOUT=installed \
  BOTHY_INSTALL_ROOT="$T/ib/root" BOTHY_BIN="$T/ib/bin/bothy" BOTHY_UPDATES_STATE="$T/ib/state" \
  python3 -I "$T/x/apps/bothy-ops/discover_updates.py" --quiet 2>&1); rc=$?
if [ "$rc" = 0 ] && [ ! -e "$T/ib/git-ran" ] && python3 -I - "$T/ib/state" <<'PY'
import json, sys
p = json.load(open(sys.argv[1] + "/plans/bothy.json"))
g = json.load(open(sys.argv[1] + "/plans/grafana.json"))
sys.exit(0 if p["ok"] and p["plan"]["kind"] == "release" and p["plan"]["to"]["tag"] == "v0.2.0"
         and not g["ok"] and "follows the Bothy release" in g["reason"] else 1)
PY
then ok "installed layout: discovery from the asset alone writes a release plan, and runs no git"
else bad "installed-layout discovery from the asset" "rc=$rc git-ran=$([ -e "$T/ib/git-ran" ] && echo yes || echo no) $out"
fi

sh_ok=1
for f in $(cd "$T/x" && find . -name '*.sh' | sort) ./host/wsl/sbin/wsl-fix-mtu; do
  bash -n "$T/x/$f" 2>"$T/err" || { sh_ok=0; bad "$f does not parse" "$(cat "$T/err")"; }
  for lib in $(sed -n 's|^[[:space:]]*\. "\$(cd "\$(dirname "\${BASH_SOURCE\[0\]}")" \&\& pwd)/\(lib/[a-z-]*\.sh\)"$|\1|p' "$T/x/$f"); do
    [ -f "$(dirname "$T/x/$f")/$lib" ] || { sh_ok=0; bad "$f sources $lib, which the asset lacks"; }
  done
done
[ "$sh_ok" = 1 ] && ok "every shell script parses and finds what it sources"

# 4. the updater's own copy list is inside the asset
missing=$(python3 -I - <<'PY'
import ast, subprocess
src = open("apps/bothy-ops/updater/install.py", encoding="utf-8").read()
paths = []
for node in ast.walk(ast.parse(src)):
    if isinstance(node, ast.Assign) and any(getattr(t, "id", "") == "UPDATER_PATHS" for t in node.targets):
        paths = [e.value for e in node.value.elts]
listed = [l.split("#", 1)[0].strip() for l in open("host/asset.list", encoding="utf-8")]
listed = [l for l in listed if l]
print(" ".join(p for p in paths if not any(p == l or p.startswith(l + "/") for l in listed)) or "")
if not paths:
    print("(UPDATER_PATHS not found)")
PY
)
[ -z "$missing" ] && ok "every UPDATER_PATHS entry is in host/asset.list" || bad "host/asset.list lacks updater paths" "$missing"

# 5. checksums.txt gets one sorted line, idempotently
mkdir "$T/c"
printf '%064d  bothy_%s_linux_amd64.tar.gz\n%064d  bothy_%s_darwin_arm64.tar.gz\n' 1 "$V" 2 "$V" | LC_ALL=C sort -k2 > "$T/c/checksums.txt"
bash scripts/build-host.sh --out "$T/c" --commit "$C" >/dev/null 2>&1
bash scripts/build-host.sh --out "$T/c" --commit "$C" >/dev/null 2>&1
n=$(grep -c "  $A\$" "$T/c/checksums.txt")
sorted=$(LC_ALL=C sort -k2 "$T/c/checksums.txt")
if [ "$n" = 1 ] && [ "$sorted" = "$(cat "$T/c/checksums.txt")" ] && [ "$(wc -l < "$T/c/checksums.txt")" = 3 ] \
   && (cd "$T/c" && grep "  $A\$" checksums.txt | sha256sum -c - >/dev/null 2>&1); then
  ok "checksums.txt: one sorted, correct line for $A after two builds"
else bad "checksums.txt handling" "$(cat "$T/c/checksums.txt")"; fi

echo
echo "$pass passed, $fail failed"
[ "$fail" = 0 ]
