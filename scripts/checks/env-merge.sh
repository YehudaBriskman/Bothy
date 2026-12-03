#!/usr/bin/env bash
# Settings beats .env, and nothing else about the environment changed (#318).
#
# The justfile used `set dotenv-load`; it now runs scripts/lib/env-merge.sh
# through `set dotenv-command`, which puts the values set in Settings (the
# store's rendered.env) ahead of .env. That is the most-read line in the repo -
# every recipe's environment comes from it - so this proves, on a fixture:
#
#   a  with NO store file, and with a header-only one, every recipe sees exactly
#      the environment dotenv-load gave it, and `docker compose config` of every
#      top-level compose file renders byte-identically (skipped without docker;
#      `config` needs the CLI, not a daemon)
#   b  a store value beats .env - in a recipe AND in scripts/lib/env.sh, and a
#      key stored EMPTY stays empty rather than falling back to .env
#   c  the environment still beats both
#   d  a hostile store file is never executed: a `$(...)` or backtick value is
#      loaded as literal text, and a file that is group-writable, a symlink, or
#      (as root) owned by someone else is ignored with a warning
#   e  `up`'s re-exec (`env -u K just ...`) still reads values written to .env
#      after the parent parsed it, and the updater's `--justfile/--working-directory`
#      call works from any cwd
#   f  `just config-sources` names sources, flags drift, and prints no value
#   g  bash 3.2 compatibility, through scripts/checks/bash32.sh
#
# Nothing here reads the real .env or the real store: STATE_ROOT is a temp dir
# and the fixture .env is .env.example. Compose output is compared, never shown
# (it can carry whatever gitignored files the checkout holds).
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE/../.." || exit 1
SRC=$PWD

command -v just >/dev/null 2>&1 || { echo "SKIP  just is not installed"; exit 0; }

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
ok()  { printf 'PASS  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '      %s\n' "$2"; fail=$((fail + 1)); }

# ── the fixture: the real justfile and scripts/lib, .env.example as .env ──────
F=$T/repo
mkdir -p "$F/scripts/lib"
cp "$SRC"/scripts/lib/*.sh "$F/scripts/lib/"
# .env.example ships the secrets BLANK, and compose then refuses to render the
# files that require them - with an error naming whichever missing variable it
# met first, which varies run to run. A fixture value per blank key makes every
# render that can succeed succeed, so the comparison is of real output.
sed -E 's/^([A-Za-z_][A-Za-z0-9_]*)=[[:space:]]*(#.*)?$/\1=fixture-\1/' "$SRC/.env.example" > "$F/.env"
# Two recipes only this check uses, appended to BOTH justfiles.
extra='
_envdump:
    @env | LC_ALL=C sort

_compose file:
    @cd "$SRC_REPO" && docker compose -f {{file}} config 2>&1; echo "rc=$?"

_reexec:
    @printf "\nPOSTGRES_DB=written-after-parse\n" >> .env
    @env -u POSTGRES_DB just _envdump | grep "^POSTGRES_DB="
'
{ cat "$SRC/justfile"; printf '%s\n' "$extra"; } > "$F/justfile"
# The OLD behaviour, for comparison: the same file with dotenv-load back.
grep -q '^set dotenv-command := ' "$F/justfile" || { bad "the justfile sets dotenv-command"; exit 1; }
sed 's/^set dotenv-command := .*/set dotenv-load := true/' "$F/justfile" > "$T/justfile.old"
mkdir -p "$T/old"
cp "$T/justfile.old" "$T/old/justfile"
cp "$F/.env" "$T/old/.env"

ST=$T/state
RUN="$ST/bothy/settings/run"
mkdir -p "$RUN"
R="$RUN/rendered.env"

# A clean environment, so the caller's own exports cannot leak in or mask.
clean() { env -i HOME="$HOME" PATH="$PATH" STATE_ROOT="$ST" SRC_REPO="$SRC" "$@"; }
# PWD is the one variable that differs by design (two fixture directories).
dump_new() { (cd "$F" && clean "$@" just _envdump 2>"$T/err") | grep -v '^PWD='; }
dump_old() { (cd "$T/old" && clean just _envdump 2>/dev/null) | grep -v '^PWD='; }
val() { grep "^$1=" | head -1 | cut -d= -f2-; }
envsh() { (cd "$F" && clean "${@:2}" bash -c '. scripts/lib/env.sh 2>/dev/null; printf "%s" "${'"$1"'-UNSET}"'); }

ENV_KEYS=$(grep -oE '^[A-Za-z_][A-Za-z0-9_]*=' "$F/.env" | tr -d = | LC_ALL=C sort -u)

same_env() {   # label
  local o n diffk
  o=$(dump_old); n=$(dump_new)
  if [ "$o" = "$n" ]; then
    ok "$1: every recipe variable identical to dotenv-load ($(printf '%s\n' "$ENV_KEYS" | wc -l | tr -d ' ') .env keys)"
  else
    diffk=$(diff <(printf '%s\n' "$o") <(printf '%s\n' "$n") | grep -oE '^[<>] [A-Za-z_][A-Za-z0-9_]*=' | cut -c3- | tr -d = | sort -u | tr '\n' ' ')
    bad "$1: recipe environment differs from dotenv-load" "keys: $diffk"
  fi
  [ ! -s "$T/err" ] && ok "$1: no warning printed" || bad "$1: unexpected stderr" "$(head -3 "$T/err")"
}

# Every top-level compose file a recipe names (overlays like compose.admin.yml
# need their base, so only `compose.yml` itself), and only those that exist.
COMPOSE_FILES=$(grep -oE -- '-f [A-Za-z0-9/._-]+/compose\.yml' justfile | cut -c4- | LC_ALL=C sort -u \
  | while IFS= read -r f; do [ -f "$f" ] && printf '%s\n' "$f"; done)
same_compose() {   # label
  local f o n
  if ! docker compose version >/dev/null 2>&1; then
    echo "SKIP  $1: docker compose is not installed"; return 0
  fi
  for f in $COMPOSE_FILES; do
    o=$(cd "$T/old" && clean just _compose "$f" 2>/dev/null)
    n=$(cd "$F" && clean just _compose "$f" 2>/dev/null)
    # Never print either: it holds whatever the checkout's env_files hold.
    if [ "$o" = "$n" ]; then ok "$1: compose config identical for $f (${o##*rc=})"
    else bad "$1: compose config differs for $f"; fi
  done
}

echo "── a: no store, or an empty one, changes nothing ───────────────────"
same_env "no rendered.env"
same_compose "no rendered.env"
printf '# rendered by bothy-settings\n' > "$R"; chmod 600 "$R"
same_env "header-only rendered.env"
same_compose "header-only rendered.env"
# The env.sh side of the same promise: every .env key the shell sees is what
# the old in-place reader gave (it stripped one layer of quotes, nothing more).
# The reader env.sh had before #318, kept here as the reference.
cat > "$T/oldreader.sh" <<'OLD'
while IFS= read -r line; do
  case "$line" in ''|'#'*) continue ;; esac
  key=${line%%=*}
  val=${line#*=}
  case "$key" in *[!A-Za-z0-9_]*|'') continue ;; esac
  case "$val" in
    \"*\") val=${val#\"}; val=${val%\"} ;;
    \'*\') val=${val#\'}; val=${val%\'} ;;
  esac
  eval ": \"\${$key:=\$val}\"" 2>/dev/null && eval "export $key" 2>/dev/null
done < .env
printf '%s' "${!1-UNSET}"
OLD
mism=""
for k in $ENV_KEYS; do
  want=$(cd "$T/old" && clean bash "$T/oldreader.sh" "$k")
  [ "$want" = "$(envsh "$k")" ] || mism="$mism$k "
done
[ -z "$mism" ] && ok "env.sh: every .env key unchanged with an empty store" || bad "env.sh differs with an empty store" "keys: $mism"

echo
echo "── b: Settings beats .env ──────────────────────────────────────────"
{ printf '# rendered by bothy-settings\n'
  printf "GRAFANA_USER=''\n"
  printf "POSTGRES_USER='from-store'\n"
  printf "ZZ_STORE_ONLY='only in the store'\n"
} > "$R"; chmod 600 "$R"
out=$(dump_new)
[ "$(printf '%s\n' "$out" | val POSTGRES_USER)" = from-store ] && ok "recipe: store value beats .env" || bad "recipe: store value beats .env"
[ "$(printf '%s\n' "$out" | val ZZ_STORE_ONLY)" = "only in the store" ] && ok "recipe: a store-only key is exported" || bad "recipe: a store-only key is exported"
printf '%s\n' "$out" | grep -q '^GRAFANA_USER=$' && ok "recipe: a key stored EMPTY stays empty (not .env's value)" || bad "recipe: a key stored EMPTY stays empty"
[ "$(envsh POSTGRES_USER)" = from-store ] && ok "env.sh: store value beats .env" || bad "env.sh: store value beats .env" "got $(envsh POSTGRES_USER)"
[ "$(envsh GRAFANA_USER)" = "" ] && ok "env.sh: a key stored EMPTY stays empty" || bad "env.sh: a key stored EMPTY stays empty"
[ "$(envsh POSTGRES_DB)" = "$(dump_old | val POSTGRES_DB)" ] && ok "env.sh: keys the store lacks still come from .env" || bad "env.sh: keys the store lacks still come from .env"

echo
echo "── c: the environment beats both ───────────────────────────────────"
[ "$(dump_new POSTGRES_USER=from-env | val POSTGRES_USER)" = from-env ] && ok "recipe: environment beats the store" || bad "recipe: environment beats the store"
[ "$(dump_new POSTGRES_DB=from-env | val POSTGRES_DB)" = from-env ] && ok "recipe: environment beats .env" || bad "recipe: environment beats .env"
[ "$(envsh POSTGRES_USER POSTGRES_USER=from-env)" = from-env ] && ok "env.sh: environment beats the store" || bad "env.sh: environment beats the store"

echo
echo "── d: a hostile store file is never executed, and an unsafe one is ignored ──"
PWN=$T/pwned
{ printf '# rendered\n'
  printf "A_DOLLAR='\$(touch %s.1)'\n" "$PWN"
  printf "A_TICK='\`touch %s.2\`'\n" "$PWN"
  printf "A_BRACE='\${HOME}'\n"
  printf "BAD LINE='x'\n"
  printf "A_QUOTE='a'b'\n"
  printf 'A_UNQUOTED=$(touch %s.3)\n' "$PWN"
  printf "POSTGRES_USER='from-store'\n"
} > "$R"; chmod 600 "$R"
out=$(dump_new)
[ "$(printf '%s\n' "$out" | val A_DOLLAR)" = "\$(touch $PWN.1)" ] && ok "recipe: \$(...) loaded as literal text" || bad "recipe: \$(...) loaded as literal text"
[ "$(printf '%s\n' "$out" | val A_TICK)" = "\`touch $PWN.2\`" ] && ok "recipe: a backtick loaded as literal text" || bad "recipe: a backtick loaded as literal text"
[ "$(printf '%s\n' "$out" | val A_BRACE)" = "\${HOME}" ] && ok "recipe: \${VAR} in a store value is not substituted" || bad "recipe: \${VAR} in a store value is not substituted"
printf '%s\n' "$out" | grep -qE '^(A_QUOTE|A_UNQUOTED)=' && bad "lines outside the KEY='value' contract are dropped" || ok "lines outside the KEY='value' contract are dropped"
grep -q 'A_QUOTE' "$T/err" && ok "a dropped line is named by KEY in a warning" || bad "a dropped line is named by KEY in a warning"
envsh A_DOLLAR >/dev/null; envsh A_TICK >/dev/null
[ "$(envsh A_DOLLAR)" = "\$(touch $PWN.1)" ] && ok "env.sh: \$(...) loaded as literal text" || bad "env.sh: \$(...) loaded as literal text"
if ls "$PWN".* >/dev/null 2>&1; then bad "nothing in the store file ran"; else ok "nothing in the store file ran"; fi

unsafe() {   # label - the store's POSTGRES_USER must NOT be used, and a warning must name why
  local got
  got=$(dump_new | val POSTGRES_USER)
  if [ "$got" = "$(dump_old | val POSTGRES_USER)" ] && grep -q "ignoring" "$T/err"; then
    ok "$1: ignored, with a warning; .env's value used"
  else
    bad "$1: ignored, with a warning; .env's value used"
  fi
  [ "$(envsh POSTGRES_USER)" = "$(dump_old | val POSTGRES_USER)" ] && ok "$1: env.sh ignores it too" || bad "$1: env.sh ignores it too"
}
chmod 620 "$R"; unsafe "group-writable rendered.env"
chmod 602 "$R"; unsafe "world-writable rendered.env"
chmod 600 "$R"
mv "$R" "$T/elsewhere.env"; ln -s "$T/elsewhere.env" "$R"; unsafe "a symlinked rendered.env"
rm -f "$R"; mv "$T/elsewhere.env" "$R"
if [ "$(id -u)" = 0 ] && id nobody >/dev/null 2>&1; then
  chown nobody "$R"; unsafe "a rendered.env owned by another user"; chown 0 "$R"
else
  echo "SKIP  a rendered.env owned by another user (needs root to chown)"
fi

echo
echo "── e: up's re-exec, and the updater's call shape ───────────────────"
printf '# rendered\n' > "$R"; chmod 600 "$R"
cp "$F/.env" "$T/env.bak"
got=$(cd "$F" && clean just _reexec 2>/dev/null)
[ "$got" = "POSTGRES_DB=written-after-parse" ] && ok "a nested just re-reads .env written after the parent parsed it" || bad "a nested just re-reads .env written after the parent parsed it" "got: $got"
cp "$T/env.bak" "$F/.env"
got=$(cd / && clean just --justfile "$F/justfile" --working-directory "$F" _envdump 2>/dev/null | val POSTGRES_DB)
[ -n "$got" ] && [ "$got" = "$(dump_old | val POSTGRES_DB)" ] && ok "just --justfile X --working-directory X works from another cwd" || bad "just --justfile X --working-directory X works from another cwd"
mkdir -p "$F/sub"
got=$(cd "$F/sub" && clean just _envdump 2>/dev/null | val POSTGRES_DB)
[ -n "$got" ] && ok "just from a subdirectory still finds the merge script" || bad "just from a subdirectory still finds the merge script"

echo
echo "── f: just config-sources ──────────────────────────────────────────"
{ printf '# rendered\n'
  printf "POSTGRES_USER='secret-store-value-1'\n"
  printf "POSTGRES_DB='%s'\n" "$(dump_old | val POSTGRES_DB)"
  printf "ZZ_STORE_ONLY='secret-store-value-2'\n"
} > "$R"; chmod 600 "$R"
out=$(cd "$F" && clean BOX_IP=203.0.113.9 just config-sources 2>&1)
row() { printf '%s\n' "$out" | awk -v k="$1" '$1 == k { print $2; exit }'; }
[ "$(row POSTGRES_USER)" = store ] && ok "a stored key reads store" || bad "a stored key reads store" "got $(row POSTGRES_USER)"
[ "$(row ZZ_STORE_ONLY)" = store ] && ok "a store-only key is listed" || bad "a store-only key is listed"
[ "$(row GRAFANA_USER)" = .env ] && ok "an .env-only key reads .env" || bad "an .env-only key reads .env" "got $(row GRAFANA_USER)"
[ "$(row BOX_IP)" = environment ] && ok "an overridden key reads environment" || bad "an overridden key reads environment" "got $(row BOX_IP)"
printf '%s\n' "$out" | grep -q 'WARNING  POSTGRES_USER ' && ok "drift between store and .env is flagged" || bad "drift between store and .env is flagged"
printf '%s\n' "$out" | grep -q 'WARNING  POSTGRES_DB ' && bad "an agreeing key is not flagged as drift" || ok "an agreeing key is not flagged as drift"
n=$(printf '%s\n' "$out" | grep -c '^POSTGRES_USER ')
[ "$n" = 1 ] && ok "one row per key" || bad "one row per key" "POSTGRES_USER rows: $n"
leak=""
for v in secret-store-value-1 secret-store-value-2 203.0.113.9 "$(dump_old | val POSTGRES_PASSWORD)" "$(dump_old | val POSTGRES_USER)"; do
  [ -n "$v" ] && printf '%s\n' "$out" | grep -qF -- "$v" && leak="${leak}[a value] "
done
[ -z "$leak" ] && ok "no value is printed" || bad "no value is printed" "$leak"
ENV_ONLY=$(printf '%s\n' "$ENV_KEYS" | grep -vxE 'POSTGRES_USER|POSTGRES_DB' | head -1)
[ -n "$(row "$ENV_ONLY")" ] && ok "every .env key gets a row (e.g. $ENV_ONLY)" || bad "every .env key gets a row" "$ENV_ONLY missing"

echo
echo "── g: bash 3.2 ─────────────────────────────────────────────────────"
if bash scripts/checks/bash32.sh >/dev/null 2>&1; then ok "no bash 4 syntax (scripts/checks/bash32.sh)"; else bad "no bash 4 syntax (scripts/checks/bash32.sh)"; fi

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
