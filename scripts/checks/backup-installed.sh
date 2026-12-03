#!/usr/bin/env bash
# backup.sh on an INSTALLED layout (#537), run from the host asset itself.
#
# Builds bothy-host_<version>.tar.gz from HEAD (scripts/build-host.sh), unpacks
# it to <root>/host/<version> with a `current` link - the layout `bothy host
# install` makes - and runs <root>/host/current/scripts/backup.sh with the
# environment the units get (BOTHY_LAYOUT=installed, BOTHY_BACKUP_TSV, ...).
# A stub `docker` first on PATH serves fixture volumes; nothing reaches a daemon.
#
# What it proves:
#   1. only what backup.tsv declares is backed up, and nothing undeclared FAILs
#      (postgres, grafana, victoriametrics are not declared: no line about them);
#   2. alloy's declared volume and a generic declared volume are archived from
#      the volume (read-only), the stack's .env from BOTHY_ENV_FILE, the declared
#      stack dirs as stack/<dir> in the state archive;
#   3. a DECLARED store whose container is missing is a FAIL (exit 1);
#   4. restore.sh (from the same asset) puts the state archive back byte for byte
#      under the install root;
#   4c. the files module's notes folder (a declared dir) is in the state archive,
#      and with no NOTES_ROOT set the installed box does not look for the dev
#      box's notes ($HOME/claude-notes) at all (#570); a NOTES_ROOT given on
#      purpose is still saved as the notes set;
#   5. on a CHECKOUT, an audit dir moved outside it (BOTHY_FILES_AUDIT) is
#      archived under its default name instead of FAILing, and restore puts it
#      back where the variable points.
# Needs bash, git, python3, GNU tar.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE/../.." || exit 1
SRC=$PWD

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
ok()  { printf 'PASS  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '      %s\n' "$2"; fail=$((fail + 1)); }

# ── the asset, unpacked the way `bothy host install` lays it out ────────────
# the working tree as a commit (HEAD when clean): a planted mutation is seen
C=$(git stash create 2>/dev/null); C=${C:-$(git rev-parse HEAD)}
bash scripts/build-host.sh --out "$T/dist" --commit "$C" >/dev/null || { echo "FAIL  build-host.sh"; exit 1; }
V=$(git show "$C:VERSION" | tr -d '[:space:]')
ROOT=$T/data/bothy
mkdir -p "$ROOT/host/$V" "$ROOT/stack/bothy-ops/audit" "$ROOT/stack/bothy-settings/state" "$ROOT/stack/bothy-files/notes"
tar -xzf "$T/dist/bothy-host_$V.tar.gz" -C "$ROOT/host/$V"
ln -s "$V" "$ROOT/host/current"
CODE=$ROOT/host/current
printf 'BOTHY_IMAGE_X=ghcr.io/o/x@sha256:xxxx\n' > "$ROOT/stack/.env"
printf '{"who":"ops"}\n' > "$ROOT/stack/bothy-ops/audit/actions.jsonl"
printf '{"k":"v"}\n' > "$ROOT/stack/bothy-settings/state/store.json"
printf '# a note\n' > "$ROOT/stack/bothy-files/notes/n.md"
DEVNOTES=$T/home/claude-notes   # $HOME/claude-notes: the checkout default, never read here
mkdir -p "$DEVNOTES"; printf 'dev box\n' > "$DEVNOTES/x.md"
STATE=$T/state
mkdir -p "$STATE/bothy/tokens"
printf '{"tokens":[]}\n' > "$STATE/bothy/tokens/tokens.json"
chmod 700 "$STATE/bothy/tokens"; chmod 600 "$STATE/bothy/tokens/tokens.json"

# fixture volumes, and the containers that mount them
mkdir -p "$T/vols/monitoring_alloy_data/positions" "$T/vols/bothy-extra_data"
printf 'pos\n' > "$T/vols/monitoring_alloy_data/positions/p.yml"
printf 'extra\n' > "$T/vols/bothy-extra_data/x.bin"

mkdir -p "$T/bin"
cat > "$T/bin/docker" <<EOF
#!/usr/bin/env bash
# stub: ps by volume, ps of running names, run ... -v VOL:/v:ro IMG tar -czf - -C /v .
case "\$1" in
  ps)
    case "\$*" in
      *"volume=monitoring_loki_data"*) echo bothy-loki-1 ;;
      *volume=*) : ;;
      *) : ;;  # nothing is running
    esac ;;
  run)
    vol=\$(printf '%s\n' "\$@" | sed -n 's|^\(.*\):/v:ro\$|\1|p' | head -1)
    [ -n "\$vol" ] && [ -d "$T/vols/\$vol" ] || exit 1
    tar -czf - -C "$T/vols/\$vol" . ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$T/bin/docker"

TSV=$ROOT/host/backup.tsv
printf '# module\tkind\tname\nlogs\tvolume\tmonitoring_alloy_data\nextra\tvolume\tbothy-extra_data\nops\tdir\tbothy-ops/audit\nsettings\tdir\tbothy-settings/state\nfiles\tdir\tbothy-files/notes\n' > "$TSV"

run_installed() {  # <backup dir>
  (cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BOTHY_LAYOUT=installed \
    BOTHY_INSTALL_ROOT="$ROOT" BOTHY_STACK_DIR="$ROOT/stack" BOTHY_ENV_FILE="$ROOT/stack/.env" \
    BOTHY_BACKUP_TSV="$TSV" STATE_ROOT="$STATE" BACKUP_ROOT="$1" \
    BOTHY_OPS_AUDIT="$ROOT/stack/bothy-ops/audit" BOTHY_WEB_DATA="$ROOT/stack/bothy-web/data" \
    bash "$CODE/scripts/backup.sh")
}

BK=$T/bk
out=$(run_installed "$BK" 2>&1); rc=$?
[ "$rc" = 0 ] && ok "installed: exit 0 with only declared sets" || bad "installed: exit $rc" "$(printf '%s' "$out" | grep -i fail | head -5)"
if printf '%s' "$out" | grep -Eqi 'postgres|grafana|victoriametrics not|loki not'; then
  bad "installed: an undeclared store was mentioned" "$(printf '%s' "$out" | grep -Ei 'postgres|grafana|victoriametrics not|loki not' | head -3)"
else ok "installed: nothing undeclared is mentioned"; fi
a=$(ls "$BK"/alloy/alloy-*.tar.gz 2>/dev/null | head -1)
[ -n "$a" ] && tar -xzOf "$a" ./positions/p.yml | grep -qx pos && ok "alloy's declared volume archived from the volume" || bad "alloy archive missing or wrong"
x=$(ls "$BK"/volumes/bothy-extra_data-*.tar.gz 2>/dev/null | head -1)
[ -n "$x" ] && tar -xzOf "$x" ./x.bin | grep -qx extra && ok "a generic declared volume archived as volumes/<name>-<ts>.tar.gz" || bad "generic volume archive missing or wrong"
e=$(ls "$BK"/env/env-* 2>/dev/null | head -1)
[ -n "$e" ] && cmp -s "$e" "$ROOT/stack/.env" && ok ".env came from BOTHY_ENV_FILE" || bad ".env not taken from the stack"
s=$(ls "$BK"/state/state-*.tar.gz 2>/dev/null | head -1)
members=$(tar -tzf "$s" 2>/dev/null | grep -v '/$' | sort)
want=$(printf '%s\n' bothy/tokens/tokens.json stack/bothy-files/notes/n.md stack/bothy-ops/audit/actions.jsonl stack/bothy-settings/state/store.json)
[ "$members" = "$want" ] && ok "state: declared dirs as stack/<dir> (audit once, the files module's notes), tokens" || bad "state members" "$(printf '%s' "$members" | tr '\n' ' ')"
# 4c. no NOTES_ROOT: no line about notes, no notes set, nothing of the dev box's notes
if printf '%s' "$out" | grep -q 'notes:' || [ -e "$BK/notes" ] || printf '%s' "$members" | grep -q claude-notes; then
  bad "installed: looked for the checkout's notes" "$(printf '%s' "$out" | grep 'notes' | head -2)"
else ok "installed without NOTES_ROOT: the dev box's notes are not looked for"; fi
out=$(cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BOTHY_LAYOUT=installed \
  BOTHY_INSTALL_ROOT="$ROOT" BOTHY_STACK_DIR="$ROOT/stack" BOTHY_ENV_FILE="$ROOT/stack/.env" \
  BOTHY_BACKUP_TSV="$TSV" STATE_ROOT="$STATE" BACKUP_ROOT="$T/bkn" NOTES_ROOT="$DEVNOTES" \
  bash "$CODE/scripts/backup.sh" 2>&1)
n=$(ls "$T"/bkn/notes/notes-*.tar.gz 2>/dev/null | head -1)
[ -n "$n" ] && tar -xzOf "$n" ./x.md | grep -qx 'dev box' && ok "installed with NOTES_ROOT set: that folder is saved as the notes set" \
  || bad "a NOTES_ROOT given on purpose was not saved" "$(printf '%s' "$out" | grep notes | head -2)"

# 3. a declared store with no running container FAILs
printf 'logs\tvolume\tmonitoring_loki_data\n' >> "$TSV"
out=$(run_installed "$T/bk2" 2>&1); rc=$?
if [ "$rc" = 1 ] && printf '%s' "$out" | grep -q 'FAIL: loki not running'; then ok "a declared store that is not running is a FAIL"
else bad "declared-but-down loki: exit $rc" "$(printf '%s' "$out" | tail -3)"; fi

# 4. restore from the same asset puts the state back under the install root
R2=$T/restored/bothy
(cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BACKUP_ROOT="$T/bk3" STATE_ROOT="$T/rstate" \
  BOTHY_STACK_DIR="$R2/stack" bash "$CODE/scripts/restore.sh" state "$s" --yes) > "$T/r.out" 2>&1; rc=$?
if [ "$rc" = 0 ] && cmp -s "$R2/stack/bothy-ops/audit/actions.jsonl" "$ROOT/stack/bothy-ops/audit/actions.jsonl" \
   && cmp -s "$R2/stack/bothy-settings/state/store.json" "$ROOT/stack/bothy-settings/state/store.json" \
   && cmp -s "$T/rstate/bothy/tokens/tokens.json" "$STATE/bothy/tokens/tokens.json"; then
  ok "restore.sh puts stack/ and bothy/ back byte for byte"
else bad "restore of the installed archive: exit $rc" "$(tail -3 "$T/r.out")"; fi
(cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BACKUP_ROOT="$T/bk3" STATE_ROOT="$T/rstate" \
  bash "$CODE/scripts/restore.sh" state "$s" --yes) > "$T/r2.out" 2>&1
[ $? = 2 ] && grep -q "set BOTHY_STACK_DIR" "$T/r2.out" && ok "restore refuses stack/ members with nowhere to put them" || bad "stack/ members restored with no target"

# 4b. restore.sh on the installed layout finds the container by its declared
# volume (bothy-loki-1), not the checkout's name `loki`; an explicit BK_LOKI wins.
# The stub lists no container as existing, so the refusal names what it resolved.
: > "$T/loki.tar.gz"
rinst() { (cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BOTHY_LAYOUT=installed \
  BOTHY_BACKUP_TSV="$TSV" BACKUP_ROOT="$T/bk4" STATE_ROOT="$STATE" "$@" \
  bash "$CODE/scripts/restore.sh" loki "$T/loki.tar.gz" --yes) 2>&1; }
out=$(rinst)
printf '%s' "$out" | grep -q "container 'bothy-loki-1' does not exist" \
  && ok "installed restore resolves loki to its project container" || bad "installed restore did not resolve loki" "$(printf '%s' "$out" | tail -2)"
out=$(rinst BK_LOKI=my-loki)
printf '%s' "$out" | grep -q "container 'my-loki' does not exist" \
  && ok "an explicit BK_LOKI still wins" || bad "explicit BK_LOKI overridden" "$(printf '%s' "$out" | tail -2)"

# 5. a checkout whose audit dir moved outside it
C=$T/checkout
mkdir -p "$C/scripts/lib" "$C/apps/bothy-ops/audit" "$T/elsewhere/files-audit"
cp "$SRC"/scripts/backup.sh "$SRC"/scripts/restore.sh "$C/scripts/"
cp "$SRC"/scripts/lib/env.sh "$SRC"/scripts/lib/env-merge.sh "$SRC"/scripts/lib/backup-lib.sh "$SRC"/scripts/lib/paths.tsv "$C/scripts/lib/"
printf 'X=1\n' > "$C/.env"
printf 'ops\n' > "$C/apps/bothy-ops/audit/a.jsonl"
printf 'moved\n' > "$T/elsewhere/files-audit/w.jsonl"
printf '#!/bin/sh\nexit 1\n' > "$T/bin/docker"
out=$(cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STATE_ROOT="$T/cstate" NOTES_ROOT="$T/none" \
  BOTHY_FILES_AUDIT="$T/elsewhere/files-audit" bash "$C/scripts/backup.sh" "$T/cbk" 2>&1)
if printf '%s' "$out" | grep -q 'outside the checkout'; then bad "the moved audit dir still FAILs" "$(printf '%s' "$out" | grep outside)"
else ok "a moved audit dir no longer FAILs"; fi
s=$(ls "$T"/cbk/state/state-*.tar.gz 2>/dev/null | head -1)
members=$(tar -tzf "$s" 2>/dev/null | grep -v '/$' | sort | tr '\n' ' ')
[ "$members" = "apps/bothy-files/audit/w.jsonl apps/bothy-ops/audit/a.jsonl " ] \
  && ok "it is archived under its default name" || bad "moved audit members" "$members"
mkdir -p "$T/newplace"
(cd / && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" BACKUP_ROOT="$T/cbk" STATE_ROOT="$T/cstate" \
  BK_APPS_TARGET="$T/capps" BOTHY_FILES_AUDIT="$T/newplace/audit" bash "$C/scripts/restore.sh" state "$s" --yes) > "$T/r3.out" 2>&1; rc=$?
if [ "$rc" = 0 ] && [ "$(cat "$T/newplace/audit/w.jsonl" 2>/dev/null)" = moved ] && [ ! -e "$T/capps/apps/bothy-files" ] \
   && [ "$(cat "$T/capps/apps/bothy-ops/audit/a.jsonl" 2>/dev/null)" = ops ]; then
  ok "restore puts a moved audit dir where its variable points"
else bad "restore of a moved audit dir: exit $rc" "$(tail -3 "$T/r3.out")"; fi

echo
echo "$pass passed, $fail failed"
[ "$fail" = 0 ]
