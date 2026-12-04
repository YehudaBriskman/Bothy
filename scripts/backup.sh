#!/usr/bin/env bash
# Back up the dev stacks' stateful bits with simple rotation.
#
# WHAT, and how each is taken (docs/guide/backups.md has the table with sizes):
#   postgres/         pg_dumpall, gzipped                         keep BK_KEEP (14)
#   grafana/          SQLite online-backup API, integrity-checked keep 14
#   env/              .env, verbatim                              keep 14
#   victoriametrics/  /snapshot/create, tar of the snapshot       keep BK_KEEP_BIG (3)
#   loki/             /flush, stop, tar of /loki, start           keep 3
#   alloy/            tar of the positions volume                 keep 14
#   state/            audit logs, two trash dirs, the token store keep 14
#   notes/            git bundle of $NOTES_ROOT (+ uncommitted)   keep 14
#                     (installed: only when NOTES_ROOT is set; the files
#                     module's notes are its declared dir, in state/)
# Optional second copy of the small sets: BOTHY_BACKUP_MIRROR=/path (see below).
# Restoring: scripts/restore.sh, through `just restore-<kind> <file>`.
#
# Runs both from `just backup` and from stacks-backup.timer. systemd does not
# load ~/stacks/.env the way just does (set dotenv-load), so source it here.
#
# TWO LAYOUTS (#537). The checkout (default): the containers above by name, .env
# at the repo root, audit dirs under apps/. INSTALLED (BOTHY_LAYOUT=installed,
# set by the EnvironmentFile `bothy host install` writes): this script runs from
# <root>/host/current, and what it saves is what the modules DECLARE -
# $BOTHY_BACKUP_TSV lists each declared volume and stack directory. A declared
# victoriametrics/loki/postgres/grafana volume gets that store's own method, on
# the container that mounts it; alloy's and any other volume a read-only tar;
# declared directories go into the state archive as stack/<dir>. Nothing that is
# not declared FAILs for being absent. .env is $BOTHY_ENV_FILE.
#
# Deliberately NOT `set -e`. The old script aborted the moment one service
# failed, which is why a single bad postgres dump left redis, grafana and
# portainer un-backed-up for six days without anything looking wrong.
set -uo pipefail

# Whether NOTES_ROOT was given, before env.sh supplies the checkout's default
# ($HOME/claude-notes): an installed box keeps its notes in a declared stack dir
# (files: bothy-files/notes), so it looks for a NOTES_ROOT only when one is set.
notes_given=${NOTES_ROOT:+1}
# shellcheck disable=SC1091
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib/env.sh"
# shellcheck disable=SC1091
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib/backup-lib.sh"
# $1 still wins, because the systemd unit and a person at a prompt both pass one
# sometimes; BACKUP_ROOT is the default and comes from .env or from $HOME.
BK="${1:-$BACKUP_ROOT}"
ts=$(date +%Y%m%d-%H%M%S)
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
[ -f "$root/.env" ] && { set -a; . "$root/.env"; set +a; }
layout=${BOTHY_LAYOUT:-checkout}
env_file=${BOTHY_ENV_FILE:-$root/.env}

# EVERY artifact here is a credential store, so none of them may be world- or
# group-readable. The postgres dump is the sharp one: pg_dumpall includes the
# keycloak database, so it carries the identity provider's user table - password
# hashes for every account on the box - and it was being written 0644 by the
# default umask. The .env copies were already 600; the dumps were not, which is
# the wrong way round from how they were being thought about.
umask 077

fails=0
log()  { printf '[backup %s] %s\n' "$(date +%H:%M:%S)" "$*"; }
fail() { printf '[backup %s] FAIL: %s\n' "$(date +%H:%M:%S)" "$*" >&2; fails=$((fails + 1)); }
running() { bk_running "$1"; }

# An empty artifact is worse than no artifact: rotation counts it and would
# eventually evict a good backup with a worthless one.
keep_if_real() {  # <file> <min-bytes> <label>
  local f=$1 min=$2 label=$3 size
  size=$([ -f "$f" ] && wc -c < "$f" || echo 0)
  if [ "$size" -ge "$min" ]; then
    log "$label -> $(basename "$f") ($(du -h "$f" | cut -f1))"
  else
    fail "$label produced ${size} bytes - discarding"
    rm -f "$f"
  fi
}

KINDS="postgres grafana env victoriametrics loki alloy state notes"

# What the container steps cover. The checkout: everything, by container name.
# Installed: only what $BOTHY_BACKUP_TSV declares (see the top of this file).
want_pg=1; want_grafana=1; want_vm=1; want_loki=1; want_alloy=1
alloy_volume=""; gen_vols=(); stack_dirs=()
if [ "$layout" = installed ]; then
  want_pg=0; want_grafana=0; want_vm=0; want_loki=0; want_alloy=0
  if [ ! -f "${BOTHY_BACKUP_TSV:-}" ]; then
    fail "installed layout, but the declared backup set ${BOTHY_BACKUP_TSV:-(BOTHY_BACKUP_TSV unset)} is missing - run \`bothy host install\`"
  else
    while IFS="$(printf '\t')" read -r _mod _kind _name _input; do
      case "$_mod" in ''|'#'*) continue ;; esac
      case "$_name" in *[!A-Za-z0-9_./-]*|''|/*|*..*) fail "backup.tsv: refusing the name '$_name'"; continue ;; esac
      case "$_kind" in
        volume)
          _c=$(bk_volume_container "$_name")
          case "$_name" in
            *victoriametrics_data) want_vm=1; [ -n "$_c" ] && BK_VM=$_c ;;
            *loki_data) want_loki=1; [ -n "$_c" ] && BK_LOKI=$_c ;;
            *postgres_data) want_pg=1; [ -n "$_c" ] && BK_PG=$_c ;;
            *grafana_data) want_grafana=1; [ -n "$_c" ] && BK_GRAFANA=$_c ;;
            *alloy_data) want_alloy=1; alloy_volume=$_name ;;
            *) gen_vols+=("$_name") ;;
          esac ;;
        dir) stack_dirs+=("$_name") ;;
        *) fail "backup.tsv: unknown kind '$_kind' for $_name" ;;
      esac
    done < "$BOTHY_BACKUP_TSV"
  fi
  # the sets this box has: the size report and rotation name nothing else. The
  # notes folder the files module serves is a declared dir (in state); the
  # `notes` set is only for a NOTES_ROOT given on purpose (#570).
  KINDS="env state"
  [ -n "$notes_given" ] && KINDS="$KINDS notes"
  [ "$want_pg" = 1 ] && KINDS="postgres $KINDS"
  [ "$want_grafana" = 1 ] && KINDS="$KINDS grafana"
  [ "$want_vm" = 1 ] && KINDS="$KINDS victoriametrics"
  [ "$want_loki" = 1 ] && KINDS="$KINDS loki"
  [ "$want_alloy" = 1 ] && KINDS="$KINDS alloy"
  [ ${#gen_vols[@]} -gt 0 ] && KINDS="$KINDS volumes"
fi
for d in $KINDS; do mkdir -p "$BK/$d"; done
# The directories too, and on every run: `mkdir -p` leaves an existing directory
# alone, so the umask above would never reach ones already created 0755.
chmod 700 "$BK" 2>/dev/null
for d in $KINDS; do chmod 700 "$BK/$d" 2>/dev/null; done

# A service this script STOPS must be started again even if the script dies
# half-way through - a backup that leaves Loki down is worse than no backup.
restart_on_exit=""
on_exit() { for c in $restart_on_exit; do docker start "$c" >/dev/null 2>&1; done; }
trap on_exit EXIT

# The timer is Persistent=true, so a schedule missed while the box was off
# fires at the next boot - exactly when postgres is still initialising. Without
# this wait the dump comes back empty and the backup silently reports success.
if [ "$want_pg" = 1 ] && running "$BK_PG"; then
  ready=0
  for _ in $(seq 1 30); do
    if docker exec "$BK_PG" pg_isready -q -U "${POSTGRES_USER:-dev}" 2>/dev/null; then ready=1; break; fi
    sleep 2
  done
  if [ "$ready" = 1 ]; then
    # pg_dumpall, NOT `pg_dump <named list>` - deliberately, and load-bearing
    # since 2026-08-12: Keycloak's data (users, realms, clients) now lives in a
    # `keycloak` database inside this same server, created by auth/compose.yml's
    # keycloak-db-init against the running instance. A named-database list would
    # not have grown a `keycloak` entry on its own, and the identity provider
    # for the whole box would have been silently unbacked-up. `pg_dumpall` picks
    # up any new database with no edit here. Verified: the dump contains
    # `CREATE DATABASE keycloak` and its 132 public tables (realm, client,
    # user_entity). Do not narrow this to a list.
    docker exec "$BK_PG" pg_dumpall -U "${POSTGRES_USER:-dev}" 2>/dev/null | gzip > "$BK/postgres/pg-$ts.sql.gz"
    keep_if_real "$BK/postgres/pg-$ts.sql.gz" 1000 postgres
  else
    fail "postgres not ready after 60s - skipped"
  fi
elif [ "$want_pg" = 1 ]; then
  fail "postgres not running - skipped"
fi

# A redis step lived here until 2026-08-12: `redis-cli SAVE` then
# `docker cp redis:/data/dump.rdb`. Redis was retired that day (zero keys) and
# its volume deleted, so the step could only ever take the else branch and print
# "redis not running - skipped" - a FAIL, every night, for ever. That is the
# expensive kind of wrong: a warning that fires unconditionally is one nobody
# reads, and the next line of the report is the postgres dump that actually
# matters. It also made the script exit 1 nightly, so the timer's own success
# signal was useless too.
# (Its old artifacts under $BK/redis are left on disk untouched - all 88 bytes
# each, an empty RDB, which is what "zero keys" looks like. Nothing writes there
# now, so they are no longer rotated; delete them by hand whenever.)

# GRAFANA - a CONSISTENT copy, with Grafana left running.
#
# Until 2026-09 this was `docker cp grafana:/var/lib/grafana/grafana.db`: a
# plain byte copy of a live SQLite file. If Grafana wrote during the copy (it
# writes alert state on every evaluation) the result could be torn - pages from
# before and after the write - and nothing checked.
#
# The grafana image has no sqlite3 binary (checked 13.1.4) and Grafana has no
# HTTP API that backs up its own database. So a borrowed python:alpine
# container mounts the volume READ-ONLY and uses SQLite's online-backup API
# (sqlite3.Connection.backup, all pages in one step). That holds a shared lock
# through the same fcntl locks Grafana's SQLite uses - same kernel, same inode -
# so it copies one consistent state, and Grafana at worst waits milliseconds
# for a write. No stop, no downtime. `mode=ro` plus the :ro mount mean the
# helper cannot leave a root-owned -journal or -shm in Grafana's volume.
#
# The copy is integrity-checked BEFORE it is kept. One that fails the check is
# discarded, like an empty one.
if [ "$want_grafana" = 1 ] && running "$BK_GRAFANA"; then
  out="$BK/grafana/grafana-$ts.db"
  if docker run --rm --volumes-from "$BK_GRAFANA:ro" "$BK_HELPER_IMAGE" python3 -c '
import shutil, sqlite3, sys
def dashboards(c):
    # Grafana 12+ keeps dashboards in unified storage (the `resource` table);
    # older ones, and some dual-write modes, in `dashboard`. Count both.
    n = c.execute("SELECT count(*) FROM dashboard").fetchone()[0]
    try:
        n = max(n, c.execute("SELECT count(*) FROM resource WHERE \"group\" = \x27dashboard.grafana.app\x27 AND resource = \x27dashboards\x27").fetchone()[0])
    except sqlite3.OperationalError:
        pass
    return n
src = sqlite3.connect("file:/var/lib/grafana/grafana.db?mode=ro", uri=True, timeout=60)
dst = sqlite3.connect("/tmp/grafana.db")
src.backup(dst)
src.close()
ok = dst.execute("PRAGMA integrity_check").fetchone()[0]
n = dashboards(dst)
dst.close()
if ok != "ok":
    sys.exit("integrity_check: " + ok)
print("integrity_check ok, %d dashboards" % n, file=sys.stderr)
with open("/tmp/grafana.db", "rb") as f:
    shutil.copyfileobj(f, sys.stdout.buffer)
' > "$out" 2> "$out.log"; then
    log "grafana: $(cat "$out.log")"
    keep_if_real "$out" 1000 grafana
  else
    fail "grafana online backup failed: $(tr '\n' ' ' < "$out.log")"
    rm -f "$out"
  fi
  rm -f "$out.log"
elif [ "$want_grafana" = 1 ]; then
  fail "grafana not running - skipped"
fi

# A portainer step lived here until 2026-08-18, and it went the same way as the
# redis one above and for the same reason. Portainer was retired on 2026-08-17
# and deleted the next day, so this could only take the else branch: "portainer
# not running - skipped", a FAIL, every night, for ever - and it made the whole
# script exit 1, so the timer's success signal was worthless and `just backup`
# looked broken to anyone who ran it.
#
# THAT IS THE SECOND TIME. The comment above records the identical bug with
# redis and this repo still shipped it again, which is worth stating plainly:
# deleting a service means deleting its backup step in the same change, or the
# nightly report starts lying the following morning.
#
# Its old artifacts under $BK/portainer are left on disk untouched. Nothing
# writes there now, so they are no longer rotated; delete them by hand whenever.

# .env is gitignored and exists nowhere else on earth. Losing it loses every
# credential on the box, so it belongs in the backup more than anything here.
if [ -f "$env_file" ]; then
  install -m 600 "$env_file" "$BK/env/env-$ts"
  keep_if_real "$BK/env/env-$ts" 1 env
else
  fail ".env not found at $env_file"
fi

# VICTORIAMETRICS - its own snapshot API, then a tar of the snapshot.
#
# /snapshot/create flushes in-memory rows and hard-links the current parts into
# snapshots/<name>: instant, no extra disk until the live parts are merged
# away, and VM keeps scraping throughout. The snapshot is a directory of
# RELATIVE SYMLINKS into data/{small,big,indexdb}/snapshots/<name>, so the tar
# is taken with -h (follow them). What lands in the archive is data/ and
# metadata/ laid out exactly like -storageDataPath, which is what restore needs.
#
# vmbackup (the official tool) was evaluated and not used. What it adds is
# incremental uploads and object-storage targets, and this box has neither: a
# local fs:// target keeping three full copies is what a tar already is, minus
# a second image to pin and vmrestore to restore with. Revisit it if backups
# ever leave the box. Not gzipped: VM parts are already zstd-compressed.
#
# The snapshot is deleted afterwards, whatever happened. One left behind pins
# every part it links and quietly doubles the volume over the following days.
if [ "$want_vm" = 1 ] && running "$BK_VM"; then
  out="$BK/victoriametrics/vm-$ts.tar"
  # Room for it? The newest previous copy is the best estimate there is; 1 GiB
  # before there is one. Twice that, so the disk is never filled to the brim.
  prev=$(ls -1t "$BK"/victoriametrics/vm-*.tar 2>/dev/null | head -1)
  need=1073741824
  [ -n "$prev" ] && need=$(wc -c < "$prev")
  need=$(( need * 2 ))
  avail=$(df -P -B1 "$BK" | awk 'NR==2{print $4}')
  if [ "${avail:-0}" -lt "$need" ]; then
    fail "victoriametrics skipped - $(bk_human "${avail:-0}") free under $BK, want $(bk_human "$need")"
  else
    # bk_snapshot_vm (scripts/lib/backup-lib.sh) - shared with the updater's
    # pre-update snapshot. Its stderr is its report; 2 = kept, but the
    # server-side snapshot is still there.
    vm_msg=$(bk_snapshot_vm "$BK_VM" "$out" 2>&1); vm_rc=$?
    case "$vm_rc" in
      0) keep_if_real "$out" 1000 "$vm_msg" ;;
      2) keep_if_real "$out" 1000 "victoriametrics"; fail "$vm_msg" ;;
      *) fail "$vm_msg"; rm -f "$out" ;;
    esac
  fi
elif [ "$want_vm" = 1 ]; then
  fail "victoriametrics not running - skipped"
fi

# LOKI - flush, stop, tar, start. A few seconds of Loki downtime, on purpose.
#
# Loki has no snapshot API. Its filesystem store is several things that change
# independently while it runs: the WAL, the active TSDB index (built locally,
# then shipped into the store every few minutes), the compactor's state and the
# chunks. A tar of that while it runs is not a point-in-time copy - each file is
# read at a different moment, so the index can name chunks the tar never got.
# For filesystem storage the docs offer POST /flush (write every in-memory chunk
# out) and nothing stronger.
#
# So: /flush, then STOP it, which closes the WAL and index cleanly, then tar,
# then start. Measured on this box (~25 MB): a few seconds from stop to start.
# Nothing is lost across the gap - Alloy's loki.write retries with backoff and
# does not drop a batch Loki refused - and nothing alerts on Loki (it is not a
# scrape target). /ready then takes ~15s, which is Loki's own ring delay.
if [ "$want_loki" = 1 ] && running "$BK_LOKI"; then
  out="$BK/loki/loki-$ts.tar.gz"
  restart_on_exit="$restart_on_exit $BK_LOKI"
  # bk_snapshot_loki (scripts/lib/backup-lib.sh) - shared with the updater's
  # pre-update snapshot: /flush, stop, tar, start, wait for /ready.
  bk_snapshot_loki "$BK_LOKI" "$out" 2> "$BK/loki/.msg-$ts"; loki_rc=$?
  restart_on_exit=""
  while IFS= read -r m; do log "$m"; done < "$BK/loki/.msg-$ts"
  rm -f "$BK/loki/.msg-$ts"
  case "$loki_rc" in
    0) keep_if_real "$out" 1000 loki ;;
    3) keep_if_real "$out" 1000 loki; fail "loki restarted but /ready did not answer within 90s" ;;
    *) fail "loki would not stop - skipped"; rm -f "$out" ;;
  esac
elif [ "$want_loki" = 1 ]; then
  fail "loki not running - skipped"
fi

# ALLOY'S POSITIONS - how far into every log Alloy has shipped. Tiny, and a
# live tar is fine: Alloy rewrites the file whole. Restoring it is optional
# (docs/guide/backups.md); without it, the first start after a rebuild re-reads
# what json-file still holds and Loki drops the duplicates.
if [ -n "$alloy_volume" ]; then
  # installed: the declared volume itself, read-only - the same archive layout
  out="$BK/alloy/alloy-$ts.tar.gz"
  docker run --rm -v "$alloy_volume:/v:ro" "$BK_HELPER_IMAGE" tar -czf - -C /v . > "$out" 2>/dev/null
  keep_if_real "$out" 100 "alloy positions"
elif [ "$want_alloy" = 1 ] && running "$BK_ALLOY"; then
  out="$BK/alloy/alloy-$ts.tar.gz"
  docker run --rm --volumes-from "$BK_ALLOY:ro" "$BK_HELPER_IMAGE" tar -czf - -C /var/lib/alloy/data . > "$out" 2>/dev/null
  keep_if_real "$out" 100 "alloy positions"
elif [ "$want_alloy" = 1 ]; then
  fail "alloy not running - skipped"
fi

# OTHER DECLARED VOLUMES (installed layout only) - a read-only tar of each, as
# volumes/<volume>-<ts>.tar.gz. A module that needs more than a tar (a database)
# gets its own method above, by its volume's name.
for v in ${gen_vols[@]+"${gen_vols[@]}"}; do
  out="$BK/volumes/$v-$ts.tar.gz"
  if docker run --rm -v "$v:/v:ro" "$BK_HELPER_IMAGE" tar -czf - -C /v . > "$out" 2>/dev/null; then
    keep_if_real "$out" 20 "volume $v"
  else
    fail "volume $v: tar failed - skipped"; rm -f "$out"
  fi
done

# STATE - the audit logs, the two trash directories and the token store. Host directories, so a
# plain tar. The audit logs are the only record of who changed what through
# BothyBox; the trash directories are the undo for the file editor and the config
# forms. Members are stored relative to their roots - apps/... under the repo,
# bothy/... under $STATE_ROOT - so a restore can put them back anywhere.
state_args=()
# The audit dirs are BOTHY_OPS_AUDIT / BOTHY_FILES_AUDIT (scripts/lib/paths.tsv).
# Inside the checkout - the default - they are archived as before, relative to
# it. MOVED elsewhere (#537) they are archived under their DEFAULT name
# (apps/bothy-ops/audit/...), so the archive reads the same wherever the box
# keeps them and restore.sh puts them back at the variable's place. Installed:
# a dir inside a declared stack directory is already in the archive as stack/...
repo_parts=(); moved_args=(); moved_xf=()
for v in BOTHY_OPS_AUDIT BOTHY_FILES_AUDIT; do
  eval "d=\${$v}"
  case "$d" in
    "$root"/*) p="${d#"$root"/}"; [ -d "$root/$p" ] && repo_parts+=("$p") ;;
    *)
      [ -d "$d" ] || continue
      covered=0
      for sd in ${stack_dirs[@]+"${stack_dirs[@]}"}; do
        case "$d/" in "${BOTHY_STACK_DIR:-/nonexistent}/$sd"/*) covered=1 ;; esac
      done
      [ "$covered" = 1 ] && continue
      def=$(awk -F'\t' -v k="$v" '$1 == k { print $2 }' "$root/scripts/lib/paths.tsv")
      case "$d" in *[!A-Za-z0-9_./-]*) fail "state: $v=$d has characters this script will not put in a tar --transform - not backed up"; continue ;; esac
      [ -n "$def" ] || { fail "state: $v has no row in scripts/lib/paths.tsv - not backed up"; continue; }
      moved_args+=("${d#/}")
      moved_xf+=(--transform "s|^$(printf '%s' "${d#/}" | sed 's/[.]/\\./g')|$def|")
      ;;
  esac
done
# bothy/tokens is the bearer-token store (tokens.json, tokens.lock, audit.log;
# 0700 dir, 0600 files). Nothing else holds it, and a lost store means every
# minted token must be re-issued by hand (data-and-state.md R6).
state_parts=(); for p in bothy/trash bothy/config-trash bothy/tokens; do
  [ -d "$STATE_ROOT/$p" ] && state_parts+=("$p"); done
[ ${#repo_parts[@]} -gt 0 ] && state_args+=(-C "$root" "${repo_parts[@]}")
[ ${#state_parts[@]} -gt 0 ] && state_args+=(-C "$STATE_ROOT" "${state_parts[@]}")
[ ${#moved_args[@]} -gt 0 ] && state_args+=(-C / "${moved_args[@]}")
if [ ${#stack_dirs[@]} -gt 0 ]; then
  if [ "$(basename "${BOTHY_STACK_DIR:-x}")" != stack ] || [ ! -d "$BOTHY_STACK_DIR" ]; then
    fail "state: BOTHY_STACK_DIR (${BOTHY_STACK_DIR:-unset}) is not an install's stack/ directory - its declared dirs are not backed up"
  else
    # A dir a directory input relocated (#580: the notes folder bothy migrate
    # binds, NOTES_DIR in the stack's .env) is read from THAT folder - the
    # stack dir is then an empty placeholder - and stored under its stack/<dir>
    # name, so the archive reads the same either way; restore.sh puts it back
    # where the input points.
    relerr=$(mktemp); reloc=$(bk_relocated_dirs 2>"$relerr")
    while IFS= read -r e; do [ -n "$e" ] && fail "state: ${e#BAD } - stack/${e%%:*} not backed up from it"; done < "$relerr"; rm -f "$relerr"
    sd_parts=(); for sd in "${stack_dirs[@]}"; do
      rd=$(printf '%s\n' "$reloc" | sed -n "s|^$sd=||p" | head -1)
      if [ -n "$rd" ]; then
        state_args+=(-C / "${rd#/}")
        moved_xf+=(--transform "s|^$(printf '%s' "${rd#/}" | sed 's/[.]/\\./g')|stack/$sd|")
        log "state: stack/$sd is read from $rd (its directory input is set)"
      elif [ -d "$BOTHY_STACK_DIR/$sd" ]; then sd_parts+=("stack/$sd"); fi
    done
    [ ${#sd_parts[@]} -gt 0 ] && state_args+=(-C "$(dirname "$BOTHY_STACK_DIR")" "${sd_parts[@]}")
  fi
fi
if [ ${#state_args[@]} -gt 0 ]; then
  out="$BK/state/state-$ts.tar.gz"
  tar -czf "$out" ${moved_xf[@]+"${moved_xf[@]}"} "${state_args[@]}" 2>/dev/null
  keep_if_real "$out" 100 "state (audit + trash + tokens)"
else
  log "state: no audit or trash directories yet - nothing to save"
fi

# NOTES - $NOTES_ROOT is a git repo whose edits arrive from the bothy-files
# editor as well as from commits, so a bundle alone would miss exactly the
# newest work. Two artefacts: a `git bundle --all` (every branch, verified,
# restored with `git clone`), plus a tar of whatever is modified or untracked
# right now, only when there is any. Absent notes are not a fault: a fresh
# install has none. An installed box without a NOTES_ROOT has no such repo: its
# notes are the declared stack dir bothy-files/notes, in the state archive.
if [ "$layout" = installed ] && [ -z "$notes_given" ]; then
  :
elif [ -d "$NOTES_ROOT/.git" ]; then
  out="$BK/notes/notes-$ts.bundle"
  if git -C "$NOTES_ROOT" bundle create "$out" --all >/dev/null 2>&1 \
     && git -C "$NOTES_ROOT" bundle verify -q "$out" >/dev/null 2>&1; then
    keep_if_real "$out" 100 notes
  else
    fail "notes: git bundle failed for $NOTES_ROOT"
    rm -f "$out"
  fi
  dirty=$(git -C "$NOTES_ROOT" ls-files --modified --others --exclude-standard 2>/dev/null | sort -u)
  if [ -n "$dirty" ]; then
    out="$BK/notes/notes-$ts-worktree.tar.gz"
    printf '%s\n' "$dirty" | tar -czf "$out" -C "$NOTES_ROOT" --ignore-failed-read -T - 2>/dev/null
    keep_if_real "$out" 20 "notes, uncommitted ($(printf '%s\n' "$dirty" | wc -l) files)"
  fi
elif [ -d "$NOTES_ROOT" ]; then
  out="$BK/notes/notes-$ts.tar.gz"
  tar -czf "$out" -C "$NOTES_ROOT" . 2>/dev/null
  keep_if_real "$out" 20 "notes (not a git repo - tarred)"
else
  log "notes: $NOTES_ROOT does not exist - nothing to save"
fi

# The generated SECRETS are deliberately NOT here: apps/bothy-ops/secrets,
# apps/headlamp/secrets, apps/bothy-collector/secrets, monitoring/kube-auth.
# Every one is re-issued by a
# recipe (docs/guide/backups.md lists which), and four of the five are
# ServiceAccount tokens bound to ONE cluster - after a rebuild a saved copy is a
# credential for something that no longer exists. The fifth, the Keycloak
# admin-client secret, is also inside the postgres dump (Keycloak's client
# table). monitoring/kube-auth/token is uid 65534 mode 600, so this script,
# running as the user, could not read it anyway.

# ── rotation ────────────────────────────────────────────────────────────────
rotate() {  # <root> <dir> <glob> <keep>
  # shellcheck disable=SC2086  # the glob must expand
  ls -1t "$1/$2"/$3 2>/dev/null | tail -n +$(( $4 + 1 )) | xargs -r rm -f
}
# One table, applied to the primary and, when there is one, the mirror: the
# mirror never keeps more or fewer than the primary, and never loses a file the
# table does not name.
rotate_set() {  # <root>
  rotate "$1" postgres        'pg-*.sql.gz'             "$BK_KEEP"
  rotate "$1" grafana         'grafana-*.db'            "$BK_KEEP"
  rotate "$1" env             'env-*'                   "$BK_KEEP"
  rotate "$1" alloy           'alloy-*.tar.gz'          "$BK_KEEP"
  rotate "$1" state           'state-*.tar.gz'          "$BK_KEEP"
  rotate "$1" notes           'notes-*.bundle'          "$BK_KEEP"
  rotate "$1" notes           'notes-*-worktree.tar.gz' "$BK_KEEP"
  rotate "$1" notes           'notes-*[0-9].tar.gz'     "$BK_KEEP"
  rotate "$1" victoriametrics 'vm-*.tar'                "$BK_KEEP_BIG"
  rotate "$1" loki            'loki-*.tar.gz'           "$BK_KEEP_BIG"
  for v in ${gen_vols[@]+"${gen_vols[@]}"}; do
    rotate "$1" volumes "$v-[0-9]*.tar.gz" "$BK_KEEP"
  done
}
rotate_set "$BK"

# ── second copy (optional) ──────────────────────────────────────────────────
# BOTHY_BACKUP_MIRROR=/path on another device. The artifacts THIS run wrote, of
# the small sets only, copied atomically and checksummed (bk_mirror_copy), then
# the same retention as above. A refused or failed mirror is a FAIL: the point
# of setting it is that you wanted the second copy.
if [ -n "${BOTHY_BACKUP_MIRROR:-}" ]; then
  mst=$(bk_mirror_status "$BOTHY_BACKUP_MIRROR" "$BK")
  case "$mst" in
    in-git) fail "mirror $BOTHY_BACKUP_MIRROR is inside a git work tree - refused (a mirror holds secrets)" ;;
    *)
      [ "$mst" = same-device ] && log "mirror $BOTHY_BACKUP_MIRROR is on the same device as $BK - copying, but it is not a second device"
      mcopied=0
      for d in $BK_MIRROR_KINDS; do
        for f in "$BK/$d"/*"$ts"*; do
          [ -f "$f" ] || continue
          if bk_mirror_copy "$f" "$BOTHY_BACKUP_MIRROR/$d"; then mcopied=$((mcopied + 1))
          else fail "mirror: copying $(basename "$f") failed or did not match its checksum"; fi
        done
      done
      log "mirror: $mcopied file(s) -> $BOTHY_BACKUP_MIRROR"
      rotate_set "$BOTHY_BACKUP_MIRROR"
      ;;
  esac
fi

# Files 600, on every run. umask covers what this script writes, but not what an
# older version left behind: `docker cp` kept grafana.db's own 0640, so every
# grafana copy before 2026-09 was group-readable.
for d in $KINDS; do
  find "$BK/$d" -maxdepth 1 -type f ! -perm 600 -exec chmod 600 {} + 2>/dev/null
done

# ── size report ─────────────────────────────────────────────────────────────
log "sizes under $BK:"
for d in $KINDS; do
  n=$(find "$BK/$d" -maxdepth 1 -type f 2>/dev/null | wc -l)
  newest=$(ls -1t "$BK/$d" 2>/dev/null | head -1)
  printf '[backup]   %-16s %3s kept %7s   newest %7s  %s\n' "$d" "$n" \
    "$(du -sh "$BK/$d" 2>/dev/null | cut -f1)" \
    "$( [ -n "$newest" ] && du -h "$BK/$d/$newest" | cut -f1)" "$newest"
done
printf '[backup]   %-16s      %7s   (%s free on that disk)\n' "total" \
  "$(du -sh "$BK" 2>/dev/null | cut -f1)" "$(df -h "$BK" | awk 'NR==2{print $4}')"

if [ "$fails" -gt 0 ]; then
  log "done WITH $fails FAILURE(S). retained newest $BK_KEEP ($BK_KEEP_BIG for victoriametrics/loki) under $BK"
  exit 1
fi
log "done. retained newest $BK_KEEP ($BK_KEEP_BIG for victoriametrics/loki) under $BK"
