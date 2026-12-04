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
#        alloy/kube-logs/{token,ca.crt}   bothy-pod-logs           gen-pod-logs-token.sh
#        <config>/secrets/collector/kubeconfig  bothy-collector    gen-collector-token.sh
#      bothy-ops' account is bound by Roles in the module's --cluster-namespaces
#      (KUBE_NAMESPACES; the generated k8s/rbac/bothy-kube.namespace.yaml,
#      rendered here for each, #576). Without the input, or with a namespace the
#      cluster lacks, it is skipped and the kube verbs answer 503, as on a
#      checkout without `just kube-token`. The one ConfigMap its Role may read
#      and patch is --cluster-configmap (KUBE_CONFIGMAP, #582); without it the
#      Role has no configmaps rule at all (the template's tagged lines are
#      dropped - never an empty resourceNames, which RBAC reads as every name).
#   3. pod logs (#576): with the `logs` module in the set, the stack's Alloy
#      reads every pod's log through the API server. Its half of the config
#      (stack/installed/alloy/kubernetes.alloy) is copied in HERE, after its
#      credential exists, and Alloy is told to reload (SIGHUP): Alloy refuses to
#      start on a config whose CA file is missing, so the module cannot ship that
#      file before this has run.
#
# The same generator scripts the dev box runs (`just kube-prom-token`,
# `headlamp-token`, `kube-token`), pointed at the installed layout by their
# path variables (scripts/lib/paths.tsv). Idempotent: the unit's timer re-runs
# it, so a rebuilt cluster gets its accounts and tokens back without a person.
#
# Environment (host.env plus the unit): BOTHY_STACK_DIR, BOTHY_ENV_FILE,
# BOTHY_COLLECTOR_SECRETS, KUBE_CONTEXT (the profile), MINIKUBE_PROFILE.
# KUBE_NODE, KUBE_NETWORK, KUBE_NAMESPACES and KUBE_CONFIGMAP are the module's inputs, read
# (never sourced) from the stack's .env.
set -euo pipefail
reload_failed=""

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
KUBE_NAMESPACES="$(envval KUBE_NAMESPACES)"
KUBE_CONFIGMAP="$(envval KUBE_CONFIGMAP)"
# The installer checked it (kind k8s-name); a hand-edited .env is read the way
# bothy-ops reads it (guard.configmaps_from_env): not one name is no ConfigMap.
if [ -n "$KUBE_CONFIGMAP" ] && ! [[ "$KUBE_CONFIGMAP" =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]]; then
  echo "cluster-auth: KUBE_CONFIGMAP in $BOTHY_ENV_FILE is not a Kubernetes name - no ConfigMap is granted" >&2
  KUBE_CONFIGMAP=""
fi
if [ -n "$KUBE_CONFIGMAP" ]; then
  cm_sed="s/__CONFIGMAP__/$KUBE_CONFIGMAP/g; s/  # __CONFIGMAP_RULE__\$//"
else
  cm_sed="/# __CONFIGMAP_RULE__\$/d; s/__CONFIGMAP__/(none)/g"
fi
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

# bothy-ops: Roles in the --cluster-namespaces, and only those
if [ -z "$KUBE_NAMESPACES" ]; then
  echo "cluster-auth: bothy-ops' account skipped - the cluster module has no --cluster-namespaces (its kube verbs answer 503)"
else
  missing=""
  nslist="$(printf '%s' "$KUBE_NAMESPACES" | tr ',' ' ')"
  for ns in $nslist; do
    "${kc[@]}" get namespace "$ns" >/dev/null 2>&1 || missing="$missing $ns"
  done
  if [ -n "$missing" ]; then
    echo "cluster-auth: bothy-ops' account skipped - its namespaces are not in this cluster:$missing (its kube verbs answer 503)"
  else
    work="$(mktemp -d)"
    trap 'rm -rf "$work"' EXIT
    for ns in $nslist; do
      # the installer checked each one (a Kubernetes name, no '/', '&' or '\')
      sed -e "s/__NAMESPACE__/$ns/g" -e "$cm_sed" "$code/k8s/rbac/bothy-kube.namespace.yaml" >> "$work/rbac.yaml"
      printf -- '---\n' >> "$work/rbac.yaml"
      sed -e "s/__NAMESPACE__/$ns/g" -e "$cm_sed" "$code/scripts/lib/bothy-kube-probes.namespace.sh" >> "$work/probes.sh"
    done
    BOTHY_KUBE_RBAC="$work/rbac.yaml" BOTHY_KUBE_PROBES="$work/probes.sh" bash "$code/scripts/gen-kube-token.sh"
  fi
fi

# 3. pod logs - only when the stack runs Alloy (the module's overlay made the dir)
logs="$BOTHY_STACK_DIR/alloy/kube-logs"
if [ -d "$logs" ]; then
  # (missing before the first run: that is a change too - pipefail must not stop us)
  before="$({ cat "$logs/token" "$logs/ca.crt" "$BOTHY_STACK_DIR/alloy/alloy/kubernetes.alloy" 2>/dev/null || true; } | sha256sum)"
  bash "$code/scripts/gen-pod-logs-token.sh" "$logs"
  install -m 644 "$code/stack/installed/alloy/kubernetes.alloy" "$BOTHY_STACK_DIR/alloy/alloy/kubernetes.alloy"
  after="$(cat "$logs/token" "$logs/ca.crt" "$BOTHY_STACK_DIR/alloy/alloy/kubernetes.alloy" | sha256sum)"
  # A reload that could not be sent is remembered (#591): the next run finds
  # the hashes unchanged and would never send it, so pod logs stayed off until
  # a person sent the HUP. The marker sits beside the mounted dirs, not in one.
  pending="$BOTHY_STACK_DIR/alloy/.reload-pending"
  if [ "$before" != "$after" ] || [ -e "$pending" ]; then
    # The stack's Alloy, found by its compose labels (this stack dir's project).
    # A failing `docker ps` is NOT "not running" (a user manager started before
    # the user joined the docker group gets "permission denied"): say so, keep
    # the reload pending, and fail the unit so `systemctl --user status` shows it.
    derr="$(mktemp)"
    if ! ids="$(docker ps -q --filter "label=com.docker.compose.project.working_dir=$BOTHY_STACK_DIR" \
                            --filter label=com.docker.compose.service=alloy 2>"$derr")"; then
      : > "$pending"
      echo "cluster-auth: cannot ask Docker for the stack's Alloy ($(head -n 1 "$derr")) - the pod-log reload is pending and the next run retries it" >&2
      reload_failed=1
    elif [ -n "$ids" ]; then
      # shellcheck disable=SC2086 # one id per word
      if docker kill --signal HUP $ids >/dev/null 2>&1; then
        rm -f "$pending"
        echo "cluster-auth: Alloy reloaded (pod logs)"
      else
        : > "$pending"
        echo "cluster-auth: the HUP to Alloy failed - the pod-log reload is pending and the next run retries it" >&2
        reload_failed=1
      fi
    else
      rm -f "$pending"
      echo "cluster-auth: Alloy is not running - it reads pod logs when it starts"
    fi
    rm -f "$derr"
  fi
else
  echo "cluster-auth: no Alloy in the stack (the logs module) - pod logs skipped"
fi
# 4. the collector's own kubeconfig (its host timer reads the cluster with it,
#    never with the person's admin credential), its context named for this one
BOTHY_COLLECTOR_KUBE_API="https://$KUBE_NODE:8443" bash "$code/scripts/gen-collector-token.sh"

if [ -n "${reload_failed:-}" ]; then
  echo "cluster-auth: done, except the pod-log reload (pending; retried on the next run)" >&2
  exit 1
fi
echo "cluster-auth: done (context $KUBE_CONTEXT, node $KUBE_NODE on $KUBE_NETWORK)"
