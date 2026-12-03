#!/usr/bin/env bash
# Traefik is on every network edge/compose.yml gives it - or `just doctor` says
# which one it is not on (issue #547).
#
#   a  the parser reads traefik's networks from the REAL edge/compose.yml, and
#      they are the file's own top-level networks - so a network added to one
#      and not the other, or a parser that reads nothing, fails here
#   b  the parser handles the flow, list and map forms, and does not read
#      another service's networks or the top-level block
#   c  edge_nets_check, against a stub docker: all attached is ok; a missing
#      network is named; absent and stopped containers are their own verdicts
#   d  edge_nets_doctor: a missing network is a red() naming the network and
#      `just up-edge`; a stopped Traefik is dim, not a second fault
#   e  edge_nets_reconnect connects ONLY the missing networks that exist, and
#      never removes anything
#
# No daemon: `docker` is a stub on PATH that reads its answers from the
# environment and logs what it was asked to do.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE/../.." || exit 1
# shellcheck disable=SC1091
. scripts/lib/edge-networks.sh

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
ok()  { printf 'PASS  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '      %s\n' "$2"; fail=$((fail + 1)); }
eq()  { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1" "want [$(printf '%s' "$3" | tr '\n' ' ')] got [$(printf '%s' "$2" | tr '\n' ' ')]"; fi; }

# ── a: the real file ─────────────────────────────────────────────────────────
declared=$(edge_nets_declared edge/compose.yml traefik | LC_ALL=C sort)
toplevel=$(awk '/^networks:/{on=1; next} /^[^[:space:]#]/{on=0} on && /^  [A-Za-z0-9_.-]+:/{x=$1; sub(/:$/,"",x); print x}' edge/compose.yml | LC_ALL=C sort)
if [ -z "$declared" ]; then
  bad "a  traefik's networks are read from edge/compose.yml" "read nothing"
else
  eq "a  traefik's networks are exactly edge/compose.yml's top-level networks" "$declared" "$toplevel"
fi
case " $(printf '%s' "$declared" | tr '\n' ' ') " in
  *" settingsnet "*) ok "a  settingsnet is among them (the #547 network)" ;;
  *) bad "a  settingsnet is among them (the #547 network)" "$declared" ;;
esac

# ── b: the three YAML forms, and what must not be read ───────────────────────
cat > "$T/flow.yml" <<'EOF'
services:
  other:
    networks: [nope1]
  traefik:
    image: x
    networks: [ "one", two ,three ]  # trailing comment
  after:
    networks: [nope2]
networks:
  one:
  nope3:
EOF
eq "b  flow form, quoted and spaced, other services ignored" "$(edge_nets_declared "$T/flow.yml" traefik)" "one
two
three"

cat > "$T/list.yml" <<'EOF'
services:
  traefik:
    networks:
      - one
      # a comment between items
      - "two"  # trailing
    ports: ["80:80"]
networks:
  one:
EOF
eq "b  list form" "$(edge_nets_declared "$T/list.yml" traefik)" "one
two"

cat > "$T/map.yml" <<'EOF'
services:
  traefik:
    networks:
      one:
        aliases: [x]
      two: {}
    restart: always
  other:
    networks:
      - nope
EOF
eq "b  map form, nested keys skipped" "$(edge_nets_declared "$T/map.yml" traefik)" "one
two"
eq "b  no such service reads nothing" "$(edge_nets_declared "$T/map.yml" missing)" ""

# ── the stub docker ──────────────────────────────────────────────────────────
mkdir -p "$T/bin"
cat > "$T/bin/docker" <<'EOF'
#!/usr/bin/env bash
# FAKE_STATUS: container status, or "absent". FAKE_ATTACHED / FAKE_EXISTING:
# space-separated networks. Every call is logged to $FAKE_LOG.
echo "$*" >> "$FAKE_LOG"
case "$1 $2" in
  "inspect -f")
    [ "$FAKE_STATUS" = absent ] && exit 1
    case "$3" in
      *State.Status*) echo "$FAKE_STATUS" ;;
      *Networks*) for n in $FAKE_ATTACHED; do echo "$n"; done ;;
    esac ;;
  "network inspect")
    case " $FAKE_EXISTING " in *" $3 "*) exit 0 ;; *) exit 1 ;; esac ;;
  "network connect") exit 0 ;;
  *) exit 3 ;;
esac
EOF
chmod +x "$T/bin/docker"
PATH="$T/bin:$PATH"
export FAKE_LOG="$T/log" FAKE_STATUS FAKE_ATTACHED FAKE_EXISTING
ALL="devnet socketnet filesnet opsnet settingsnet"
run() { FAKE_STATUS=$1 FAKE_ATTACHED=$2 FAKE_EXISTING=${3:-$ALL}; : > "$FAKE_LOG"; }

# ── c: the verdicts ──────────────────────────────────────────────────────────
run running "$ALL bridge"
eq "c  on every network (and one more) is ok" "$(edge_nets_check edge/compose.yml traefik)" "ok 5"
run running "devnet filesnet opsnet socketnet"
eq "c  the #547 state names settingsnet" "$(edge_nets_check edge/compose.yml traefik)" "missing settingsnet"
run running "devnet"
eq "c  every missing network is named" "$(edge_nets_check edge/compose.yml traefik)" "missing socketnet
missing filesnet
missing opsnet
missing settingsnet"
run running "devnet socketnet filesnet opsnet settingsnetx"
eq "c  a network whose name merely contains it does not count" "$(edge_nets_check edge/compose.yml traefik)" "missing settingsnet"
run exited ""
eq "c  a stopped container" "$(edge_nets_check edge/compose.yml traefik)" "not-running exited"
run absent ""
eq "c  no container" "$(edge_nets_check edge/compose.yml traefik)" "absent"
eq "c  a compose file without the service" "$(edge_nets_check "$T/map.yml" nosuch)" "unreadable"

# ── d: what doctor prints, and what it counts ────────────────────────────────
faults=0
red()   { faults=$((faults + 1)); echo "RED $*"; }
green() { echo "GREEN $*"; }
dim()   { echo "DIM $*"; }
# Not in a $(...) subshell: the fault count must survive, as in doctor.sh.
doc() { faults=0; edge_nets_doctor edge/compose.yml traefik edge/compose.yml > "$T/out"; out=$(cat "$T/out"); }

run running "devnet filesnet opsnet socketnet"; doc
if [ "$faults" = 1 ] && printf '%s' "$out" | grep -q "^RED traefik is not on settingsnet" && printf '%s' "$out" | grep -qF "just up-edge"; then
  ok "d  a missing network is ONE fault naming it and 'just up-edge'"
else
  bad "d  a missing network is ONE fault naming it and 'just up-edge'" "faults=$faults: $out"
fi
run running "$ALL"; doc
if [ "$faults" = 0 ] && printf '%s' "$out" | grep -q "^GREEN traefik is on all 5 networks"; then ok "d  all attached is green"
else bad "d  all attached is green" "faults=$faults: $out"; fi
run exited ""; doc
if [ "$faults" = 0 ] && printf '%s' "$out" | grep -q "^DIM traefik is exited"; then ok "d  a stopped traefik is dim, not a second fault"
else bad "d  a stopped traefik is dim, not a second fault" "faults=$faults: $out"; fi
run absent ""; doc
if [ "$faults" = 0 ] && printf '%s' "$out" | grep -q "^DIM traefik does not exist"; then ok "d  no traefik is dim, not a second fault"
else bad "d  no traefik is dim, not a second fault" "faults=$faults: $out"; fi

# ── e: reconnect ─────────────────────────────────────────────────────────────
run running "devnet filesnet" "devnet filesnet opsnet settingsnet"
out=$(edge_nets_reconnect edge/compose.yml traefik)
connects=$(grep '^network connect' "$FAKE_LOG" | LC_ALL=C sort)
eq "e  connects exactly the missing networks that exist" "$connects" "network connect opsnet traefik
network connect settingsnet traefik"
if printf '%s' "$out" | grep -q "socketnet does not exist"; then ok "e  a missing network that does not exist is reported, not created"
else bad "e  a missing network that does not exist is reported, not created" "$out"; fi
if grep -qE '^network (rm|remove|prune|create|disconnect)' "$FAKE_LOG"; then bad "e  removes, disconnects or creates nothing" "$(cat "$FAKE_LOG")"
else ok "e  removes, disconnects or creates nothing"; fi
run running "$ALL"
edge_nets_reconnect edge/compose.yml traefik >/dev/null
if grep -q '^network connect' "$FAKE_LOG"; then bad "e  all attached connects nothing" "$(cat "$FAKE_LOG")"; else ok "e  all attached connects nothing"; fi
run exited ""
edge_nets_reconnect edge/compose.yml traefik >/dev/null
if grep -q '^network connect' "$FAKE_LOG"; then bad "e  a stopped traefik is left alone" "$(cat "$FAKE_LOG")"; else ok "e  a stopped traefik is left alone"; fi

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
