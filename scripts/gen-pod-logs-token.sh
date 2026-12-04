#!/usr/bin/env bash
# gen-pod-logs-token.sh DIR - the installed box's pod-log reader credential (#576).
#
# Applies k8s/monitoring/pod-logs-rbac.yaml (ServiceAccount monitoring/bothy-pod-logs:
# get/list/watch pods and get pods/log, nothing else) and writes its token and the
# cluster CA into DIR as `token` and `ca.crt` (0600, replaced by rename), where the
# stack's Alloy reads them (stack/installed/alloy/kubernetes.alloy). Run by
# scripts/cluster-auth.sh with DIR = <stack>/alloy/kube-logs; the dev box ships pod
# logs with the in-cluster DaemonSet instead (k8s/monitoring/alloy.yaml) and never
# runs this.
#
# Environment: KUBE_CONTEXT (no default: the person's own context).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
dir="${1:?usage: gen-pod-logs-token.sh DIR}"
: "${KUBE_CONTEXT:?not set - scripts/cluster-auth.sh sets it}"
kc=(kubectl --context "$KUBE_CONTEXT")

[ -d "$dir" ] || { echo "gen-pod-logs-token: $dir is missing" >&2; exit 1; }
"${kc[@]}" apply -f "$root/k8s/monitoring/pod-logs-rbac.yaml"

tok=""
for _ in $(seq 1 40); do
  tok="$("${kc[@]}" -n monitoring get secret bothy-pod-logs-token -o jsonpath='{.data.token}' 2>/dev/null || true)"
  [ -n "$tok" ] && break
  sleep 0.5   # the token controller fills the Secret a moment after it is created
done
[ -n "$tok" ] || { echo "the token controller never populated monitoring/bothy-pod-logs-token" >&2; exit 1; }

umask 077
chmod 700 "$dir"
printf '%s' "$tok" | base64 -d > "$dir/token.tmp"
"${kc[@]}" -n monitoring get secret bothy-pod-logs-token -o jsonpath='{.data.ca\.crt}' | base64 -d > "$dir/ca.crt.tmp"
chmod 600 "$dir/token.tmp" "$dir/ca.crt.tmp"
mv -f "$dir/token.tmp" "$dir/token"
mv -f "$dir/ca.crt.tmp" "$dir/ca.crt"
echo "wrote $dir/token and $dir/ca.crt (mode 600)"
