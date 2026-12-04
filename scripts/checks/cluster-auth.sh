#!/usr/bin/env bash
# scripts/cluster-auth.sh's pod-log reload (#591), on a fixture: the script is
# run from a copy of the host asset's layout with stub `kubectl`, `docker` and
# generator scripts first on PATH. Nothing reaches a cluster or a daemon.
#
# What it proves:
#   1. Docker that cannot be asked (permission denied) is NOT reported as
#      "Alloy is not running": the run says so, exits non-zero, and leaves the
#      reload pending;
#   2. the next run, with NOTHING changed (same token, CA, kubernetes.alloy),
#      still sends the HUP, because the reload was pending, and clears it;
#   3. a run after that, again with nothing changed, sends no HUP;
#   4. Alloy not running is not a failure, and leaves nothing pending.
# Needs bash and coreutils.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
SRC="$(cd "$HERE/../.." && pwd)"

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
ok()  { printf 'PASS  %s\n' "$1"; pass=$((pass + 1)); }
bad() { printf 'FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '      %s\n' "$2"; fail=$((fail + 1)); }

# ── the code, laid out as <root>/host/current is ────────────────────────────
CODE=$T/code
mkdir -p "$CODE/scripts" "$CODE/k8s/monitoring" "$CODE/k8s/rbac" "$CODE/stack/installed/alloy" "$CODE/scripts/lib"
cp "$SRC/scripts/cluster-auth.sh" "$CODE/scripts/"
printf 'kind: Namespace\n' > "$CODE/k8s/monitoring/namespace.yaml"
printf 'kind: List\n' > "$CODE/k8s/monitoring/scraper-rbac.yaml"
printf '// kubernetes.alloy\n' > "$CODE/stack/installed/alloy/kubernetes.alloy"
for g in gen-kube-prom-token gen-headlamp-token gen-kube-token gen-collector-token; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$CODE/scripts/$g.sh"
done
# the pod-log credential: the same bytes every run (nothing changes)
# shellcheck disable=SC2016 # the stub's own $1, expanded when it runs
printf '#!/usr/bin/env bash\nprintf tok > "$1/token"; printf ca > "$1/ca.crt"\n' > "$CODE/scripts/gen-pod-logs-token.sh"

# ── the installed stack dir ──────────────────────────────────────────────────
STACK=$T/stack
mkdir -p "$STACK/alloy/kube-logs" "$STACK/alloy/alloy" "$STACK/victoriametrics/kube-auth" "$STACK/headlamp/kube" "$STACK/bothy-ops/kube"
printf 'KUBE_NODE=192.0.2.2\nKUBE_NETWORK=lab\n' > "$STACK/.env"

# ── stubs ────────────────────────────────────────────────────────────────────
BIN=$T/bin
mkdir -p "$BIN"
cat > "$BIN/kubectl" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
# docker: DOCKER_MODE=denied | running | stopped; every HUP is logged
cat > "$BIN/docker" <<'EOF'
#!/usr/bin/env bash
case "$1" in
  ps)
    case "$DOCKER_MODE" in
      denied) echo "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock" >&2; exit 1 ;;
      running) echo "abc123" ;;
    esac ;;
  kill) echo "$*" >> "$HUP_LOG" ;;
esac
exit 0
EOF
chmod +x "$BIN/kubectl" "$BIN/docker"

HUP_LOG=$T/hups
: > "$HUP_LOG"
run() { # DOCKER_MODE -> output in $T/out, exit code echoed
  # -u BASH_ENV: a profile that puts tool shims first on PATH would hide the stubs
  env -u BASH_ENV PATH="$BIN:/usr/bin:/bin" DOCKER_MODE="$1" HUP_LOG="$HUP_LOG" BOTHY_STACK_DIR="$STACK" BOTHY_ENV_FILE="$STACK/.env" \
    BOTHY_COLLECTOR_SECRETS="$T/collector" KUBE_CONTEXT=lab bash "$CODE/scripts/cluster-auth.sh" > "$T/out" 2>&1
  echo $?
}
hups() { grep -c 'kill --signal HUP abc123' "$HUP_LOG" || true; }
PENDING=$STACK/alloy/.reload-pending

# 1. Docker cannot be asked
rc=$(run denied)
if [ "$rc" != 0 ] && grep -q "cannot ask Docker" "$T/out" && ! grep -q "Alloy is not running" "$T/out" && [ -e "$PENDING" ]; then
  ok "docker denied: named, exit $rc, reload pending"
else
  bad "docker denied: exit $rc, pending $([ -e "$PENDING" ] && echo yes || echo no)" "$(tr '\n' ' ' < "$T/out")"
fi

# 2. nothing changed, but the reload is pending: it is sent now
rc=$(run running)
if [ "$rc" = 0 ] && [ "$(hups)" = 1 ] && grep -q "Alloy reloaded" "$T/out" && [ ! -e "$PENDING" ]; then
  ok "pending reload retried on an unchanged run, then cleared"
else
  bad "pending reload: exit $rc, hups $(hups), pending $([ -e "$PENDING" ] && echo yes || echo no)" "$(tr '\n' ' ' < "$T/out")"
fi

# 3. nothing changed and nothing pending: no HUP
rc=$(run running)
if [ "$rc" = 0 ] && [ "$(hups)" = 1 ]; then
  ok "unchanged run with nothing pending sends no HUP"
else
  bad "unchanged run: exit $rc, hups $(hups)" "$(tr '\n' ' ' < "$T/out")"
fi

# 4. Alloy not running: not a failure, nothing pending
rm -f "$STACK/alloy/alloy/kubernetes.alloy"   # a change, so a reload is wanted
rc=$(run stopped)
if [ "$rc" = 0 ] && grep -q "Alloy is not running" "$T/out" && [ ! -e "$PENDING" ]; then
  ok "Alloy not running: exit 0, nothing pending"
else
  bad "Alloy not running: exit $rc" "$(tr '\n' ' ' < "$T/out")"
fi

echo "cluster-auth: $pass passed, $fail failed"
[ "$fail" = 0 ]
