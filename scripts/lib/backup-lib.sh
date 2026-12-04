# shellcheck shell=bash
# Shared by scripts/backup.sh and scripts/restore.sh. Sourced, never executed.
#
# WHAT LIVES HERE: the names of the containers that hold state, the one helper
# image both scripts borrow, and a tiny HTTP client that runs INSIDE a
# container's network namespace. Everything is overridable from the
# environment, and that is not generality for its own sake: it is how the
# restore recipes are tested against THROWAWAY containers (BK_PG=bk-test-pg ...)
# without ever pointing them at the live services.

# The containers. Defaults are the container_name: values in the compose files.
: "${BK_PG:=postgres}"
: "${BK_GRAFANA:=grafana}"
: "${BK_VM:=victoriametrics}"
: "${BK_LOKI:=loki}"
: "${BK_ALLOY:=alloy}"
# What a postgres restore stops while it drops and recreates databases, and
# starts again afterwards. keycloak is the tenant of the `keycloak` database and
# caches realm data in memory, so it must not keep running across a restore.
#
# `-`, NOT `:=`, and this one matters: `:=` also replaces an EMPTY value, so
# `BK_PG_DEPENDENTS=""` - "stop nothing", what a test against a throwaway
# postgres says - silently became "stop keycloak". The first test run of
# restore.sh restarted the LIVE keycloak that way, while restoring into a
# throwaway container. Empty has to mean empty.
BK_PG_DEPENDENTS=${BK_PG_DEPENDENTS-keycloak}

# One small image for everything the stateful containers cannot do themselves:
# grafana/grafana ships no sqlite3, grafana/loki is distroless (no shell, no
# tar), and none of them should be handed a curl. python:alpine has sqlite3 (the
# module, which is SQLite's online-backup API), busybox tar and python's urllib.
# It is borrowed with `docker run --rm`, never left running.
: "${BK_HELPER_IMAGE:=python:3.13-alpine}"

# How many to keep. The small things are cheap, so two weeks; the time-series
# stores are hundreds of MB each and are history rather than configuration, so
# three nights is enough to get back past one bad day.
: "${BK_KEEP:=14}"
: "${BK_KEEP_BIG:=3}"

bk_running() { docker ps --format '{{.Names}}' | grep -qx -- "$1"; }
bk_exists()  { docker ps -a --format '{{.Names}}' | grep -qx -- "$1"; }
# The container that mounts a volume (an installed box names its containers by
# project, so the backup finds them by the volumes the modules declare, #537).
bk_volume_container() {  # <volume>
  docker ps -a --filter "volume=$1" --format '{{.Names}}' 2>/dev/null | head -1
}

# restore.sh on an INSTALLED box: its containers are bothy-<service>-1, not the
# checkout's container_name values above, so a restore with the defaults refused
# ("container 'victoriametrics' does not exist"; lab acceptance, #544). Find them
# the way backup.sh does, by the volumes $BOTHY_BACKUP_TSV declares. Only a name
# still at its checkout default is replaced, so an explicit BK_*=... wins.
bk_resolve_installed() {
  [ "${BOTHY_LAYOUT:-}" = installed ] && [ -f "${BOTHY_BACKUP_TSV:-}" ] || return 0
  local _mod _kind _name _c
  while IFS="$(printf '\t')" read -r _mod _kind _name; do
    case "$_mod" in ''|'#'*) continue ;; esac
    [ "$_kind" = volume ] || continue
    _c=$(bk_volume_container "$_name"); [ -n "$_c" ] || continue
    case "$_name" in
      *victoriametrics_data) [ "$BK_VM" = victoriametrics ] && BK_VM=$_c ;;
      *loki_data) [ "$BK_LOKI" = loki ] && BK_LOKI=$_c ;;
      *postgres_data) [ "$BK_PG" = postgres ] && BK_PG=$_c ;;
      *grafana_data) [ "$BK_GRAFANA" = grafana ] && BK_GRAFANA=$_c ;;
      *alloy_data) [ "$BK_ALLOY" = alloy ] && BK_ALLOY=$_c ;;
    esac
  done < "$BOTHY_BACKUP_TSV"
  # the postgres tenant: the compose service keycloak, whatever its container is named
  if [ "$BK_PG_DEPENDENTS" = keycloak ]; then
    _c=$(docker ps -a --filter label=com.docker.compose.service=keycloak --format '{{.Names}}' 2>/dev/null | head -1)
    [ -n "$_c" ] && BK_PG_DEPENDENTS=$_c
  fi
  return 0
}

# bk_http <container> <METHOD> <url> - an HTTP request made from INSIDE
# <container>'s network namespace, so it needs no published port (a throwaway
# test container has none) and no curl in the target image.
#
# Basic-auth credentials, if any, are read from STDIN as `user:password` and
# never appear in any argv - the same rule doctor.sh follows with curl's
# `--config -`. Prints the body; exits non-zero on a non-2xx status.
bk_http() {  # <container> <METHOD> <url>   (stdin: optional user:password)
  docker run --rm -i --network "container:$1" "$BK_HELPER_IMAGE" python3 -c '
import base64, sys, urllib.error, urllib.request
method, url = sys.argv[1], sys.argv[2]
cred = sys.stdin.read().strip()
req = urllib.request.Request(url, method=method, data=b"" if method == "POST" else None)
if cred:
    req.add_header("Authorization", "Basic " + base64.b64encode(cred.encode()).decode())
try:
    with urllib.request.urlopen(req, timeout=60) as r:
        sys.stdout.write(r.read().decode(errors="replace"))
except urllib.error.HTTPError as e:
    sys.stdout.write(e.read().decode(errors="replace")); sys.exit(1)
except Exception as e:
    print(e, file=sys.stderr); sys.exit(2)
' "$2" "$3"
}

# VictoriaMetrics' basic-auth pair, read from the SAME files the running
# container enforces (its entrypoint reads them at start). Reading them out of
# the container rather than from monitoring/ on the host means this can never
# disagree with what VM actually checks, and a throwaway VM with no auth files
# yields an empty string, which bk_http treats as "no auth".
bk_vm_cred() {  # <container>
  local u p
  u=$(docker exec "$1" cat /etc/prometheus/prom-username.txt 2>/dev/null) || return 0
  p=$(docker exec "$1" cat /etc/prometheus/prom-password.txt 2>/dev/null) || return 0
  printf '%s:%s' "$u" "$p"
}

bk_vm_api() {  # <container> <METHOD> <path>
  bk_vm_cred "$1" | bk_http "$1" "$2" "http://127.0.0.1:8428$3"
}

# Poll until <cmd...> succeeds or <seconds> pass. Loki in particular answers
# /ready with 503 for ~15s after it starts, by design.
bk_wait() {  # <seconds> <cmd...>
  local n=$1; shift
  for _ in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}

bk_human() { numfmt --to=iec --suffix=B "$1" 2>/dev/null || echo "${1}B"; }

# ── the two time-series snapshots ───────────────────────────────────────────
#
# Functions rather than inline steps since 2026-09-19, because two callers take
# them: scripts/backup.sh (nightly) and the host updater's pre-update snapshot
# (apps/bothy-ops/updater, through scripts/snapshot.sh). One way to take each,
# so a pre-update copy is exactly what `just restore-victoriametrics` and
# `just restore-loki` already know how to put back. The WHY of each shape is
# written at the call sites in backup.sh; the mechanics live here.
#
# Both report on stderr and write only <out>. Return codes:
#   0 the artefact is good
#   1 no artefact (the caller discards <out>)
#   2 VictoriaMetrics only: the artefact is good, but the server-side snapshot
#     could not be deleted (it pins every part it links - say so loudly)
#   3 Loki only: the artefact is good, but Loki did not answer /ready in 90s

bk_snapshot_vm() {  # <container> <out.tar>
  local c=$1 out=$2 resp snap rc=0
  resp=$(bk_vm_api "$c" POST /snapshot/create 2>&1)
  snap=$(printf '%s' "$resp" | sed -n 's/.*"snapshot":"\([^"]*\)".*/\1/p')
  if [ -z "$snap" ]; then
    echo "victoriametrics /snapshot/create failed: $resp" >&2
    return 1
  fi
  docker exec "$c" tar -chf - -C "/victoria-metrics-data/snapshots/$snap" . > "$out" 2>/dev/null
  if tar -tf "$out" 2>/dev/null | grep -c '^\./data/' >/dev/null; then
    echo "victoriametrics: snapshot $snap" >&2
  else
    echo "victoriametrics tar of $snap is unreadable or has no data/" >&2
    rm -f "$out"
    rc=1
  fi
  if ! bk_vm_api "$c" POST "/snapshot/delete?snapshot=$snap" >/dev/null 2>&1; then
    echo "victoriametrics snapshot $snap NOT deleted - POST /snapshot/delete?snapshot=$snap" >&2
    [ "$rc" = 0 ] && rc=2
  fi
  return "$rc"
}

# The CALLER owns "start it again if we die half-way": backup.sh through its
# restart_on_exit trap, scripts/snapshot.sh through its own.
bk_snapshot_loki() {  # <container> <out.tar.gz>
  local c=$1 out=$2 t0
  bk_http "$c" POST http://127.0.0.1:3100/flush </dev/null >/dev/null 2>&1 \
    || echo "loki: /flush did not answer 2xx - continuing; the stop below closes the WAL anyway" >&2
  t0=$(date +%s)
  if ! docker stop -t 60 "$c" >/dev/null; then
    echo "loki would not stop - skipped" >&2
    return 1
  fi
  docker run --rm --volumes-from "$c:ro" "$BK_HELPER_IMAGE" tar -czf - -C /loki . > "$out" 2>/dev/null
  docker start "$c" >/dev/null
  echo "loki: stopped for $(( $(date +%s) - t0 ))s" >&2
  if ! bk_wait 90 bk_http "$c" GET http://127.0.0.1:3100/ready </dev/null; then
    echo "loki restarted but /ready did not answer within 90s" >&2
    return 3
  fi
  return 0
}

# ── the optional second location (BOTHY_BACKUP_MIRROR) ──────────────────────
#
# Everything under $BACKUP_ROOT lives on the same virtual disk as the data it
# protects (data-and-state.md R1), so one lost disk takes both. A mirror is a
# second directory, on another device, that receives the newest copy of the SMALL
# sets after every run. Used by backup.sh (writer) and doctor.sh (reader); the
# rules live here once so the two cannot disagree. Unset = feature off.
#
#   - never a git work tree: a mirror inside a repo is one `git add -A` from
#     being published. Refused, not warned about.
#   - atomic: copied to a dot-temp name, checksummed against the source, then
#     renamed. A torn or corrupt copy never carries a real name.
#   - it only ever removes what backup.sh's own rotation would remove.

# What goes to the mirror: the small sets. Not victoriametrics, loki or alloy.
# shellcheck disable=SC2034  # read by backup.sh, which sources this file
BK_MIRROR_KINDS="postgres grafana env state notes"
# Overridable so a test can inject a copier that corrupts (the checksum must bite).
: "${BK_MIRROR_CP:=cp -p}"

# bk_dev <path> - the device id of the filesystem holding <path>, or its nearest
# existing ancestor when it does not exist yet. GNU stat, then BSD.
bk_dev() {
  local p=$1
  while [ ! -e "$p" ] && [ "$p" != "/" ] && [ "$p" != "." ]; do p=$(dirname "$p"); done
  stat -c %d "$p" 2>/dev/null || stat -f %d "$p" 2>/dev/null
}

# bk_sha256 <file>
bk_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1
  else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# bk_in_git <path> - 0 when <path> (or its nearest existing ancestor) is inside a
# git work tree or a .git directory, found by walking up; needs no git binary.
bk_in_git() {
  local p=$1
  while [ ! -d "$p" ] && [ "$p" != "/" ] && [ "$p" != "." ]; do p=$(dirname "$p"); done
  p=$(cd -P "$p" 2>/dev/null && pwd) || return 1
  while :; do
    [ -e "$p/.git" ] && return 0
    [ "$p" = "/" ] && return 1
    p=$(dirname "$p")
  done
}

# bk_mirror_status <mirror> <backup-root> - prints one word, returns 0 only for ok.
#   unset | in-git | same-device | ok
bk_mirror_status() {
  local m=$1 b=$2
  [ -n "$m" ] || { echo unset; return 1; }
  if bk_in_git "$m"; then echo in-git; return 1; fi
  if [ "$(bk_dev "$m")" = "$(bk_dev "$b")" ]; then echo same-device; return 1; fi
  echo ok
}

# bk_mirror_copy <src-file> <dest-dir> - atomic and verified. 0 = the copy exists
# under its real name and its sha256 equals the source's.
bk_mirror_copy() {
  local src=$1 dir=$2 base tmp
  base=$(basename "$src")
  mkdir -p "$dir" && chmod 700 "$dir" || return 1
  tmp="$dir/.$base.tmp.$$"
  # shellcheck disable=SC2086  # BK_MIRROR_CP is a command with its own flags
  if ! $BK_MIRROR_CP "$src" "$tmp"; then rm -f "$tmp"; return 1; fi
  if [ "$(bk_sha256 "$src")" != "$(bk_sha256 "$tmp")" ]; then rm -f "$tmp"; return 2; fi
  chmod 600 "$tmp" && mv -f "$tmp" "$dir/$base"
}

# A declared stack dir that a DIRECTORY INPUT can relocate (#580): backup.tsv's
# 4th column names the input (files: bothy-files/notes  NOTES_DIR), and when the
# stack's .env ($BOTHY_ENV_FILE) sets it, the data is in THAT folder - the
# person's own notes, bound in place of the stack dir (bothy migrate). Prints
# "<dir>=<folder>" per relocated dir; a value that is not a clean absolute path
# of safe characters, or not a directory, is reported on stderr and skipped
# (the caller then falls back to the stack dir, which is what the box mounts
# only when the input is unset - so a skipped one is worth a FAIL).
bk_relocated_dirs() {
  [ "${BOTHY_LAYOUT:-}" = installed ] && [ -f "${BOTHY_BACKUP_TSV:-}" ] || return 0
  local _mod _kind _name _in _v
  while IFS="$(printf '\t')" read -r _mod _kind _name _in; do
    case "$_mod" in ''|'#'*) continue ;; esac
    [ "$_kind" = dir ] && [ -n "$_in" ] || continue
    case "$_in" in *[!A-Z0-9_]*) continue ;; esac
    [ -f "${BOTHY_ENV_FILE:-}" ] || continue
    _v=$(sed -n "s/^$_in=//p" "$BOTHY_ENV_FILE" | tail -1)
    _v=${_v#\'}; _v=${_v%\'}
    [ -n "$_v" ] || continue
    case "$_v" in
      /*[!A-Za-z0-9_./@+-]*|*/../*|*/..|*//*) echo "BAD $_name: $_in=$_v is not a path this script will archive" >&2; continue ;;
      /?*) ;;
      *) echo "BAD $_name: $_in=$_v is not absolute" >&2; continue ;;
    esac
    [ -d "$_v" ] || { echo "BAD $_name: $_in=$_v is not a directory" >&2; continue; }
    printf '%s=%s\n' "$_name" "$_v"
  done < "$BOTHY_BACKUP_TSV"
}
