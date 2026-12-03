#!/usr/bin/env bash
# Every live-state path is one variable, and its default is today's place (#531).
#
# scripts/lib/paths.tsv names each path a running box writes and git does not
# hold. The compose files carry each default inline (${VAR:-./audit}), the
# shell reads the table in scripts/lib/env.sh, python in apps/bothy-ops/livepaths.py.
# Three copies of one fact, so three things are checked:
#
#   1. The table parses: VARIABLE<TAB>relative path<TAB>meaning, names unique.
#   2. RENDERING, not reading: every compose stack is rendered twice - with the
#      variables unset, and with each set to the table's default as an absolute
#      path - and the two must be byte-identical. That proves the inline default
#      IS the table's default from wherever compose resolves it (a file's own
#      directory, or the first -f file's for an overlay), which a string compare
#      cannot. Every ${BOTHY_*} a compose file uses for a path must be a row.
#   3. No script or recipe names a row's default path in code. A new one would
#      be a live path the binary install cannot move. Comments are fine.
#
# Needs the docker CLI (compose `config` only - no daemon, no container).
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1
ROOT=$(pwd)
TABLE=scripts/lib/paths.tsv
fails=0
ok() { printf 'PASS  %s\n' "$*"; }
bad() { printf 'FAIL  %s\n' "$*"; fails=$((fails + 1)); }

# ── 1. the table ────────────────────────────────────────────────────────────
vars=(); defs=()
while IFS="$(printf '\t')" read -r v d m; do
  case "$v" in ''|'#'*) continue ;; esac
  case "$v" in BOTHY_[A-Z_]*) ;; *) bad "$TABLE: '$v' is not a BOTHY_ name"; continue ;; esac
  [ -n "$d" ] && [ -n "$m" ] || { bad "$TABLE: $v needs a default and a meaning"; continue; }
  case "$d" in /*|*..*) bad "$TABLE: $v's default must be relative to the repo, without .. (got $d)"; continue ;; esac
  for x in "${vars[@]+"${vars[@]}"}"; do [ "$x" = "$v" ] && bad "$TABLE: $v twice"; done
  vars+=("$v"); defs+=("$d")
done < "$TABLE"
[ ${#vars[@]} -gt 0 ] && ok "the table names ${#vars[@]} live paths" || bad "the table is empty"

# ── 2. rendering ────────────────────────────────────────────────────────────
STACKS=(
  "edge/compose.yml"
  "auth/compose.yml"
  "apps/bothy/compose.yml apps/bothy-ops/compose.admin.yml apps/bothy-ops/compose.cluster.yml"
  "data/postgres/compose.yml"
  "monitoring/compose.yml monitoring/compose.cluster.yml"
  "apps/headlamp/compose.yml"
)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
render() { # $1 = out file, rest = compose files; env from .env.example only
  # The placeholders: required values a fresh clone has not generated yet. Both
  # renders get the same ones, so they cannot make a difference appear or vanish.
  local out=$1; shift; local fargs=(); for f in "$@"; do fargs+=(-f "$f"); done
  env -i PATH="$PATH" HOME="$HOME" BOTHY_REVISION=x BOTHY_IMAGE_TAG=x \
    HEADLAMP_OAUTH2_CLIENT_SECRET=placeholder HEADLAMP_OAUTH2_COOKIE_SECRET=xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx \
    "${setvars[@]+"${setvars[@]}"}" \
    docker compose --env-file .env.example "${fargs[@]}" config > "$out" 2> "$out.err"
}
if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
  bad "docker compose is not available - the rendering half cannot run"
else
  setall=(); for i in "${!vars[@]}"; do setall+=("${vars[$i]}=$ROOT/${defs[$i]}"); done
  for s in "${STACKS[@]}"; do
    # shellcheck disable=SC2086 # the stack is a list of files on purpose
    set -- $s
    setvars=(); render "$tmp/a.yml" "$@" || { bad "$1: does not render ($(head -c 200 "$tmp/a.yml.err"))"; continue; }
    setvars=("${setall[@]}"); render "$tmp/b.yml" "$@" || { bad "$1: does not render with the variables set"; continue; }
    if cmp -s "$tmp/a.yml" "$tmp/b.yml"; then
      ok "$1: unset and table defaults render identically"
    else
      bad "$1: an inline default differs from $TABLE:"; diff "$tmp/a.yml" "$tmp/b.yml" | head -6 | sed 's/^/      /'
    fi
  done
fi
used=$(git ls-files '*compose*.yml' | xargs rg -o --no-filename '\$\{(BOTHY_[A-Z_]+):-[.~/]' -r '$1' 2>/dev/null | sort -u)
for u in $used; do
  found=0; for v in "${vars[@]}"; do [ "$v" = "$u" ] && found=1; done
  [ $found = 1 ] && ok "compose path variable $u is a row" || bad "compose uses \${$u:-<path>} but $TABLE has no row for it"
done

# ── 3. no script names a default path in code ──────────────────────────────
for i in "${!vars[@]}"; do
  d=${defs[$i]}
  # monitoring/ holds tracked config too; only its secret files are live.
  case "$d" in monitoring) pat='monitoring/(prom-username\.txt|prom-password\.txt|prometheus-web\.yml|oci-auth\.env|kube-auth)' ;;
               *) pat="$(printf '%s' "$d" | sed 's/[.]/\\./g')" ;; esac
  hits=$(git ls-files justfile 'scripts/*.sh' 'scripts/lib/*.sh' \
           | rg -v '^scripts/checks/' \
           | xargs rg -n "$pat" 2>/dev/null \
           | rg -v '^[^:]+:[0-9]+:\s*#' \
           | rg -v '^[^:]+:[0-9]+:.*\becho\b.*#' || true)
  if [ -n "$hits" ]; then
    bad "${vars[$i]}: scripts name '$d' in code - use \$${vars[$i]} (scripts/lib/env.sh):"
    printf '%s\n' "$hits" | head -5 | sed 's/^/      /'
  else
    ok "${vars[$i]}: no script names its default in code"
  fi
done

echo
if [ "$fails" -gt 0 ]; then echo "$fails problem(s)."; exit 1; fi
echo "ok - every live-state path is one variable"
