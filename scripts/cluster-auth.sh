#!/usr/bin/env bash
# cluster-auth.sh - the host half of the `cluster` module on an INSTALLED box
# (#561; stack/modes.yml `cluster`). Run by bothy-cluster-auth.service, which
# `bothy host install --with cluster --cluster-profile P` writes, as the
# installing user and with that user's own kubeconfig: the credentials are
# minted on the host, never by a container (decided on #561).
#
#   1. the cluster side: namespace `monitoring`, the kubelet scrape identity
#      (k8s/monitoring/scraper-rbac.yaml), and kube-state-metrics (the pinned
#      helm chart, NodePort 30808) when it is not there yet
#   2. the credentials, each into the stack directory the module mounts:
#        victoriametrics/kube-auth/token  kubelet scrape token     gen-kube-prom-token.sh
#        headlamp/kube/kubeconfig         bothy-browse (`view`),   gen-headlamp-token.sh
#                                         server https://KUBE_NODE:8443
#        bothy-ops/kube/{token,ca.crt}    bothy-kube               gen-kube-token.sh
#      bothy-ops' account is bound by Roles in the namespaces its catalog acts on
#      (k8s/rbac/bothy-kube.yaml); on a cluster without them it is skipped and
#      the kube verbs answer 503, as on a checkout without `just kube-token`.
#
# The same generator scripts the dev box runs (`just kube-prom-token`,
# `headlamp-token`, `kube-token`), pointed at the installed layout by their
# path variables (scripts/lib/paths.tsv). Idempotent: the unit's timer re-runs
# it, so a rebuilt cluster gets its accounts and tokens back without a person.
#
# Environment (host.env plus the unit): BOTHY_STACK_DIR, BOTHY_ENV_FILE,
# KUBE_CONTEXT (the profile), MINIKUBE_PROFILE. KUBE_NODE and KUBE_NETWORK are
# the module's inputs, read (never sourced) from the stack's .env.
set -euo pipefail

code="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
: "${BOTHY_STACK_DIR:?not set - run through bothy-cluster-auth.service (bothy host install --with cluster)}"
: "${BOTHY_ENV_FILE:?not set - run through bothy-cluster-auth.service}"
: "${KUBE_CONTEXT:?not set - bothy host install --with cluster --cluster-profile P sets it}"

envval() { # KEY -> its value in the stack's .env (one layer of quotes stripped)
  local v
  v="$(sed -n "s/^$1=//p" "$BOTHY_ENV_FILE" | tail -n 1)"
  v="${v#\'}"; v="${v%\'}"
  printf '%s' "$v"
}
KUBE_NODE="$(envval KUBE_NODE)"
KUBE_NETWORK="$(envval KUBE_NETWORK)"
if [ -z "$KUBE_NODE" ] || [ -z "$KUBE_NETWORK" ]; then
  echo "cluster-auth: $BOTHY_ENV_FILE has no KUBE_NODE/KUBE_NETWORK - the stack has no cluster module." >&2
  echo "  bothy module add cluster --cluster-network NET --cluster-address ADDR" >&2
  exit 1
fi

export KUBE_CONTEXT KUBE_NETWORK BOTHY_LAYOUT=installed
export MINIKUBE_PROFILE="${MINIKUBE_PROFILE:-$KUBE_CONTEXT}"
export BOTHY_MONITORING_SECRETS="$BOTHY_STACK_DIR/victoriametrics"   # + /kube-auth
export BOTHY_HEADLAMP_SECRETS="$BOTHY_STACK_DIR/headlamp/kube"
export BOTHY_OPS_SECRETS="$BOTHY_STACK_DIR/bothy-ops/kube"
export HEADLAMP_KUBE_API="https://$KUBE_NODE:8443"
kc=(kubectl --context "$KUBE_CONTEXT")

command -v kubectl >/dev/null || { echo "cluster-auth: kubectl not found on PATH" >&2; exit 1; }
"${kc[@]}" get --raw /readyz >/dev/null 2>&1 \
  || { echo "cluster-auth: context $KUBE_CONTEXT does not answer - is the cluster running?" >&2; exit 1; }

# The installer made these as the installing user (stack.json mkdirs); the
# credentials inside are 0600.
for d in "$BOTHY_MONITORING_SECRETS/kube-auth" "$BOTHY_HEADLAMP_SECRETS" "$BOTHY_OPS_SECRETS"; do
  [ -d "$d" ] || { echo "cluster-auth: $d is missing - is the cluster module installed (bothy module add cluster)?" >&2; exit 1; }
  chmod 700 "$d"
done

# 1. the cluster side
"${kc[@]}" apply -f "$code/k8s/monitoring/namespace.yaml" -f "$code/k8s/monitoring/scraper-rbac.yaml"
if "${kc[@]}" -n monitoring get deployment kube-state-metrics >/dev/null 2>&1; then
  echo "cluster-auth: kube-state-metrics is installed"
else
  command -v helm >/dev/null \
    || { echo "cluster-auth: kube-state-metrics is not in the cluster and helm is not installed - install helm, or apply it yourself (NodePort 30808, k8s/monitoring/kube-state-metrics.values.yaml)" >&2; exit 1; }
  bash "$code/scripts/k8s-monitoring.sh" ksm
fi

# 2. the credentials
bash "$code/scripts/gen-kube-prom-token.sh"
bash "$code/scripts/gen-headlamp-token.sh"

missing=""
for ns in $(awk '/^  namespace: / && $2 != "bothy" {print $2}' "$code/k8s/rbac/bothy-kube.yaml" | sort -u); do
  "${kc[@]}" get namespace "$ns" >/dev/null 2>&1 || missing="$missing $ns"
done
if [ -n "$missing" ]; then
  echo "cluster-auth: bothy-ops' account skipped - its namespaces are not in this cluster:$missing (its kube verbs answer 503)"
else
  bash "$code/scripts/gen-kube-token.sh"
fi
echo "cluster-auth: done (context $KUBE_CONTEXT, node $KUBE_NODE on $KUBE_NETWORK)"
