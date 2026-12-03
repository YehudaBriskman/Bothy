# shellcheck shell=bash
# Is Traefik on every network edge/compose.yml gives it? (issue #547)
#
# Docker joins a container to its networks when the container is CREATED, and
# at no other time. A network added to edge/compose.yml reaches the running
# Traefik only when something recreates it (`just up-edge`). Until then the
# route to the service behind that network answers 502 in a few milliseconds -
# Traefik cannot resolve the name - while the service itself is healthy.
#
# That is exactly what happened with settingsnet (#516, deployed 2026-12-02):
# `just up-apps` ran `just network`, which created settingsnet, and started
# bothy-settings on it. Nothing recreated Traefik, so it never joined, and
# Settings > Locks answered 502 until `just up-edge` ran the next day.
#
# Three callers: `just doctor` (edge_nets_doctor reports it), `just network`
# (edge_nets_reconnect repairs it in place), and scripts/checks/edge-networks.sh.
# Bash 3.2: no arrays of arrays, no ${x,,}, no mapfile.

# edge_nets_declared <compose-file> [service]
# The networks <service> (default traefik) is given, one per line. Reads the
# flow form `networks: [a, b]`, the list form (`- a`) and the map form (`a:`).
edge_nets_declared() {
  awk -v want="${2:-traefik}" '
    /^[^[:space:]#]/ { svc = ""; inlist = 0 }
    /^  [A-Za-z0-9_.-]+:[[:space:]]*$/ { svc = $1; sub(/:$/, "", svc); inlist = 0; next }
    svc == want && /^    networks:/ {
      rest = $0
      sub(/^    networks:[[:space:]]*/, "", rest)
      sub(/[[:space:]]*#.*$/, "", rest)
      if (rest ~ /^\[/) {
        gsub(/[][[:space:]"'\'']/, "", rest)
        n = split(rest, a, ",")
        for (i = 1; i <= n; i++) if (a[i] != "") print a[i]
      } else {
        inlist = 1
      }
      next
    }
    inlist && /^      -/ {
      x = $0
      sub(/^      -[[:space:]]*/, "", x); sub(/[[:space:]]*(#.*)?$/, "", x); gsub(/["'\'']/, "", x)
      if (x != "") print x
      next
    }
    inlist && /^      [A-Za-z0-9_.-]+:/ { x = $1; sub(/:$/, "", x); print x; next }
    inlist && /^      / { next }
    inlist && /^    [^[:space:]]/ { inlist = 0 }
  ' "$1"
}

# edge_nets_check <compose-file> [container]
# One verdict per line:
#   unreadable            the compose file gave the service no networks
#   absent                no such container
#   not-running <status>  it exists and is not running
#   missing <network>     declared, and the container is not on it (one per network)
#   ok <n>                on all n declared networks
edge_nets_check() {
  local compose="$1" ctr="${2:-traefik}" declared st attached n net bad=0
  declared=$(edge_nets_declared "$compose" "$ctr")
  if [ -z "$declared" ]; then echo unreadable; return 0; fi
  st=$(docker inspect -f '{{.State.Status}}' "$ctr" 2>/dev/null) || { echo absent; return 0; }
  if [ "$st" != running ]; then echo "not-running $st"; return 0; fi
  attached=$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{"\n"}}{{end}}' "$ctr" 2>/dev/null)
  n=0
  for net in $declared; do
    n=$((n + 1))
    if ! printf '%s\n' "$attached" | grep -qxF -- "$net"; then
      echo "missing $net"; bad=1
    fi
  done
  [ "$bad" = 0 ] && echo "ok $n"
  return 0
}

# edge_nets_doctor <compose-file> [container] [label]
# Reports through the CALLER's green/red/dim (scripts/doctor.sh defines them,
# and red() counts the fault). A stopped or absent Traefik is dim here: the
# containers section above it already reports that as the fault, once.
edge_nets_doctor() {
  local compose="$1" ctr="${2:-traefik}" label="${3:-$1}" verdict word arg
  verdict=$(edge_nets_check "$compose" "$ctr")
  while read -r word arg; do
    case "$word" in
      unreadable)  red "could not read the networks $label gives $ctr" ;;
      absent)      dim "$ctr does not exist - its networks are not checked" ;;
      not-running) dim "$ctr is $arg - its networks are not checked" ;;
      missing)     red "$ctr is not on $arg, which $label gives it - routes over $arg answer 502; run 'just up-edge'" ;;
      ok)          green "$ctr is on all $arg networks $label gives it" ;;
    esac
  done <<< "$verdict"
}

# edge_nets_reconnect <compose-file> [container]
# `docker network connect` for each declared network the running container is
# not on, when that network exists. Repairs the #547 state without recreating
# Traefik; `just up-edge` remains the full fix. Never removes anything.
edge_nets_reconnect() {
  local compose="$1" ctr="${2:-traefik}" word net
  edge_nets_check "$compose" "$ctr" | while read -r word net; do
    [ "$word" = missing ] || continue
    if ! docker network inspect "$net" >/dev/null 2>&1; then
      echo "note: $ctr is not on $net and $net does not exist - run 'just up-edge'"
    elif docker network connect "$net" "$ctr" >/dev/null 2>&1; then
      echo "reconnected $ctr to $net - it was not on it; 'just up-edge' recreates it cleanly"
    else
      echo "note: could not connect $ctr to $net - run 'just up-edge'"
    fi
  done
}
