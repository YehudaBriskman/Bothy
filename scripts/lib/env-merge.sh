#!/usr/bin/env bash
# The stack's environment as ONE dotenv document: Settings first, then .env.
#
#   bash scripts/lib/env-merge.sh            the merged document, on stdout
#   bash scripts/lib/env-merge.sh --sources  KEY and where it comes from, never a value
#
# PRECEDENCE (docs/plans/settings-store.md s14.1): store > .env > default, and
# the environment beats both. A key PRESENT in the store wins even when empty.
#
# WHO READS THIS. The justfile's `set dotenv-command` runs it on every `just`
# invocation and loads stdout as a dotenv file; scripts/lib/env.sh reads it the
# same way, so a recipe and a shell script see the same value for the same key.
# The environment winning is not done here - just and env.sh both keep a
# variable that is already set, and that is what makes `BOX_IP=x just verify`
# work.
#
# THE STORE'S HALF is $STATE_ROOT/bothy/settings/run/rendered.env, written by
# the settings service. Its contract is fixed and narrow, and checked line by
# line: a `#` header, then `KEY='value'` lines whose value never holds `'`, a
# newline, CR or NUL. A single-quoted dotenv value is literal - just loads
# `'$(id)'` as those five characters - so the store half cannot execute
# anything even when a value looks like code. A line outside the contract is
# dropped with a warning naming the KEY only.
#
# THE FILE IS TRUSTED ONLY IF IT COULD NOT HAVE BEEN PLANTED. It must be a
# regular file (not a link), owned by the user running this, and writable by
# nobody else. Anything less and it is IGNORED with a warning: precedence over
# .env is precedence over the database password, and a group-writable file is a
# way for somebody else to choose it.
#
# THE .env HALF passes through VERBATIM, minus the lines whose KEY the store
# already set. With no store (the service never ran) the output IS .env, line
# for line, so just parses exactly what `set dotenv-load` used to - same quoting,
# same `${VAR}` substitution, same empty values.
#
# Nothing here sources or evals either file. Bash 3.2 compatible (macOS):
# scripts/checks/bash32.sh.
set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)" || exit 1
DOTENV="$ROOT/.env"

warn() { printf 'env-merge: %s\n' "$*" >&2; }

# KEY of a dotenv line, or empty for a comment, a blank or a continuation.
# dotenvy accepts `export KEY=` and leading blanks, so this does too.
line_key() {
  local l="$1" k
  l="${l#"${l%%[![:space:]]*}"}"
  case "$l" in ''|'#'*) return 0 ;; 'export '*) l="${l#export }" ;; esac
  case "$l" in *=*) ;; *) return 0 ;; esac
  k="${l%%=*}"
  k="${k%"${k##*[![:space:]]}"}"
  case "$k" in ''|[0-9]*|*[!A-Za-z0-9_]*) return 0 ;; esac
  printf '%s' "$k"
}

# The value just (dotenvy) gives a .env line, closely enough to COMPARE: a
# quoted value is what lies between the quotes, an unquoted one stops at
# ` #` (an inline comment) and loses surrounding blanks. Not modelled: `${VAR}`
# substitution and backslash escapes, which only make --sources call a key
# "environment" or "drift" when it is not - never print anything it should not.
line_value() {
  local v="${1#*=}"
  v="${v#"${v%%[![:space:]]*}"}"
  case "$v" in
    \"*) v=${v#\"}; v=${v%%\"*} ;;
    \'*) v=${v#\'}; v=${v%%\'*} ;;
    '#'*) v="" ;;
    *) v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}" ;;
  esac
  printf '%s' "$v"
}

# STATE_ROOT: the environment, else .env, else the XDG default - the same three
# env.sh and apps/bothy-settings/hostclient.py resolve.
state_root() {
  local line k v
  if [ -n "${STATE_ROOT:-}" ]; then printf '%s' "$STATE_ROOT"; return 0; fi
  if [ -f "$DOTENV" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      k=$(line_key "$line")
      [ "$k" = STATE_ROOT ] || continue
      v=$(line_value "$line")
      # The three spellings of "my home" a .env plausibly carries.
      case "$v" in
        \~/*) v="$HOME/${v#\~/}" ;;
        '$HOME/'*) v="$HOME/${v#\$HOME/}" ;;
        '${HOME}/'*) v="$HOME/${v#\$\{HOME\}/}" ;;
      esac
      if [ -n "$v" ]; then printf '%s' "$v"; return 0; fi
    done < "$DOTENV"
  fi
  printf '%s' "$HOME/.local/state"
}

RENDERED="$(state_root)/bothy/settings/run/rendered.env"

# Is RENDERED one this user wrote and nobody else can have? Warns when not.
rendered_trusted() {
  [ -e "$RENDERED" ] || [ -L "$RENDERED" ] || return 1
  if [ -L "$RENDERED" ] || [ ! -f "$RENDERED" ]; then
    warn "ignoring $RENDERED: not a regular file"; return 1
  fi
  if [ ! -O "$RENDERED" ]; then
    warn "ignoring $RENDERED: owned by another user"; return 1
  fi
  # `-perm -020` is POSIX (GNU and BSD find alike); `/022` and `+022` are not.
  if [ -n "$(find "$RENDERED" -prune \( -perm -020 -o -perm -002 \) -print 2>/dev/null)" ]; then
    warn "ignoring $RENDERED: writable by group or others"; return 1
  fi
  if [ ! -r "$RENDERED" ]; then
    warn "ignoring $RENDERED: not readable"; return 1
  fi
  return 0
}

# The store lines that meet the contract, kept two ways: STORE_LINES verbatim
# (newline-separated) and STORE_KEYS as " K1 K2 " for a substring test - bash
# 3.2 has no associative arrays.
STORE_LINES=""
STORE_KEYS=" "
CR=$(printf '\r')
if rendered_trusted; then
  n=0
  while IFS= read -r line || [ -n "$line" ]; do
    n=$((n + 1))
    case "$line" in ''|'#'*) continue ;; esac
    key="${line%%=*}"
    rest="${line#*=}"
    ok=1
    case "$line" in *=*) ;; *) ok=0 ;; esac
    case "$key" in ''|[0-9]*|*[!A-Za-z0-9_]*) ok=0; key="" ;; esac
    case "$rest" in *"$CR"*) ok=0 ;; esac
    case "$rest" in
      \'*\') inner=${rest#\'}; inner=${inner%\'}
             case "$inner" in *\'*) ok=0 ;; esac ;;
      *) ok=0 ;;
    esac
    if [ "$ok" = 0 ]; then
      warn "$RENDERED line $n${key:+ ($key)} is not KEY='value' - skipped"
      continue
    fi
    case "$STORE_KEYS" in *" $key "*) warn "$RENDERED repeats $key - the first wins"; continue ;; esac
    STORE_KEYS="$STORE_KEYS$key "
    STORE_LINES="$STORE_LINES$line
"
  done < "$RENDERED"
fi

in_store() { case "$STORE_KEYS" in *" $1 "*) return 0 ;; esac; return 1; }

store_value() {
  local line
  while IFS= read -r line; do
    [ "${line%%=*}" = "$1" ] || continue
    line="${line#*=}"; line="${line#\'}"; printf '%s' "${line%\'}"; return 0
  done <<EOF
$STORE_LINES
EOF
}

if [ "${1:-}" != "--sources" ]; then
  printf '# bothy env-merge: Settings (%s), then .env\n' "$RENDERED"
  printf '%s' "$STORE_LINES"
  if [ -f "$DOTENV" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      k=$(line_key "$line")
      if [ -n "$k" ] && in_store "$k"; then continue; fi
      printf '%s\n' "$line"
    done < "$DOTENV"
  fi
  exit 0
fi

# ── --sources: one row per key in the union, source only, never a value ──────
#
# It runs INSIDE a recipe, where just has already exported the merged values,
# so the original environment is gone. "environment" therefore means: the
# process holds a value DIFFERENT from what the files would give. A variable
# set to the same value it would have had anyway is reported as its file.
SEEN=" "
rows=""
drift=""
add_row() { rows="$rows$(printf '%-34s %s' "$1" "$2")
"; }
classify() {   # key, file value, file label
  local cur
  # Indirect expansion, not eval: KEY is validated, but nothing here needs eval.
  if [ -n "${!1+x}" ] && cur="${!1}" && [ "$cur" != "$2" ]; then
    add_row "$1" environment
  else
    add_row "$1" "$3"
  fi
}
while IFS= read -r line; do
  [ -n "$line" ] || continue
  k="${line%%=*}"
  SEEN="$SEEN$k "
  classify "$k" "$(store_value "$k")" store
done <<EOF
$STORE_LINES
EOF
if [ -f "$DOTENV" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    k=$(line_key "$line")
    [ -n "$k" ] || continue
    v=$(line_value "$line")
    if in_store "$k"; then
      # Compared, never printed: neither value leaves this process.
      [ "$(store_value "$k")" = "$v" ] || drift="$drift$k
"
      continue
    fi
    case "$SEEN" in *" $k "*) continue ;; esac
    SEEN="$SEEN$k "
    classify "$k" "$v" .env
  done < "$DOTENV"
fi
printf '%-34s %s\n' KEY SOURCE
printf '%s' "$rows" | LC_ALL=C sort
while IFS= read -r k; do
  [ -n "$k" ] || continue
  printf 'WARNING  %s differs between Settings and .env - Settings wins; remove it from .env or make them agree\n' "$k"
done <<EOF
$(printf '%s' "$drift" | LC_ALL=C sort -u)
EOF
exit 0
