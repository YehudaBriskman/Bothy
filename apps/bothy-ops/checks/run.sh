#!/usr/bin/env bash
# Checks for bothy-ops - container actions and cluster actions.  `just ops-check`
#
# ALL BUT ONE RUN WITH THE STACK DOWN, and that one needs only a docker daemon -
# never `just up`, never a real service, never a cluster, never a credential.
# The parent integrates and deploys, and a check that cannot run before that is
# a check nobody runs first. No third-party dependency: the system python3 runs
# all of it (wiring.py needs PyYAML, which the system python3 has).
#
# Formerly two harnesses (apps/bothy-control/checks, apps/bothy-kube/checks),
# merged in 2026-09 with every assertion kept:
#
#   test_common.py       bothy_common: names (fullmatch), audit, CSRF, bodies.
#   test_guard_control   THE BOUNDARY, containers: the verb allowlist, the name
#                        rule with traversal shapes enumerated, SEVERING.
#   test_guard_kube      THE BOUNDARY, cluster: catalog format, catalog/handler
#                        parity, the namespace enum, params, type-name confirm.
#   grants.py            the socket-proxy grants are what compose.socket-proxy.yml says,
#                        and no proxy anywhere in the repo holds POST=1 with
#                        CONTAINERS=1. Static: answered BEFORE a POST=1 proxy starts.
#   test_clientaddr.py / wiring_clientaddr.py   (s1.9a) the trusted client address, the per-id
#                        failure counter, and the edge config that guarantees the header.
#   wiring.py            catalog == edge routers == UI copy == RBAC; compose,
#                        overlay, traefik networks and justfile say what they claim.
#   api_control.py       the container HTTP surface against a stand-in daemon that
#                        COUNTS what reaches it - "refused" is a positive assertion.
#   api_kube.py          the cluster HTTP surface against a stand-in apiserver over
#                        real TLS, including "no cluster" -> 503.
#   test_inventory.py    the host-side credential inventory: a .env of sentinel
#                        values, and no sentinel byte in anything written or served.
#   wiring_admin.py      the Settings admin reads: four exact GET routers behind
#                        operator, read-only mounts, no secret mounted.
#   api_admin.py         the admin HTTP surface against a stand-in Keycloak that
#                        counts requests; audit parsing, paging, refusals.
#   test_updates_catalog THE UPDATE CATALOG: unknown keys and channels refused,
#                        `auto` refused on one-way and boundary components; the
#                        version shapes and levels; every real pin resolves; and
#                        the config-only refusal fits the 300-character cap for
#                        every real container name and recipe.
#   test_discover_updates the host discovery against a fake registry: levels,
#                        image drift, CONFIG drift (the image matches and the
#                        merged compose configuration does not, read once per
#                        project), floats, a 429 fuse, the cache, the file modes.
#   wiring_updates.py    Settings > Updates: one exact GET router behind viewer,
#                        a read-only state mount, the textfile collector.
#   api_updates.py       GET /updates/status through the real handler: merged,
#                        allow-listed, refused, stale, audited, and OUTGROWN - a
#                        plan for a component a job touched since discovery last
#                        looked is not offered, nor is its group.
#   test_updater.py      THE HOST UPDATER's decisions (step 4): plans are "what
#                        runs -> what main pins" and every refusal; the spool
#                        (tampered plan ids, symlinks, junk); the strict pin
#                        edit; the global lock; the result metric; and the
#                        end-of-drain re-check - once per run, for a refused job
#                        too, with that lock proved HELD while it runs.
#   api_updates_apply.py plan / request / job through the real handler: one
#                        spool file per 202 and nothing else; every refusal -
#                        including a GROUP ask, which rides the same route.
#   test_groups.py       APPLYING A WHOLE RECIPE AT ONCE: who may be a member,
#                        the UNION of their treatments (one one-way member types
#                        the recipe's name), the scope rule over that union with
#                        every leftover named, the group id's staleness, the
#                        spool shape, a job whose snapshots all precede any pull
#                        and whose rollback is all-or-nothing, and the pause of
#                        every `auto` member a rolled-back group moved.
#   test_config_values   ONE ALLOWLISTED COMPOSE VALUE: every refusal in the
#                        catalog's config half (a credential-shaped name, a
#                        locked file, a class that may not have one, a key that
#                        also states why it cannot be edited, an unbounded
#                        pattern); the SHIPPED allowlist, whose every pattern
#                        must accept the value that is LIVE; the host locator and
#                        splice, with each refusal shown; the plan id over what
#                        the host read and NOT over the requested value; the rows
#                        (a locked one carries no value); the spool shape; and
#                        that there is no path from a config job to a data restore
#   api_updates_config   THE LIVE REFUSAL TABLE through the real handler: a
#                        non-allowlisted key 403, a value its pattern refuses
#                        400, a forged Sec-Fetch-Site 403, the `auto` actor 403,
#                        a stale plan id 409, the value it already has 409 - and
#                        NO spool file written by any of them; then one valid
#                        operator request 202 with exactly one 600-mode file and
#                        one audit line
#   api_updates_asks.py  discover / autorun through the real handler: one spool
#                        file per 202, the rate limit, the body shapes, the
#                        allow-list over the host's asks.json; every refusal.
#   test_asks.py         THE HOST HALF of those two: an ask kind survives the
#                        update loop's junk sweep, discovery's argv is fixed, the
#                        night job still keeps every gate, and the actor on the
#                        request it writes is still `auto`.
#   test_auto.py         THE AUTOMATIC CHANNEL (step 7), with a fake clock and a
#                        fake backup: the window, tonight's backup, doctor, one a
#                        night, stop at the first failure, pause after a
#                        rollback, unpause through the spool; and that the night
#                        job needs no re-check of its own - its request is drained
#                        by the same executor.
#   wiring_auto.py       the timer fires at window_start after the backup, not
#                        persistent; auto.json is read-only to bothy-ops; the
#                        alert rules query what the updater writes.
#   test_owncode.py      BOTHY UPDATING ITSELF (step 6): HEAD -> the newest green
#                        release tag, and every refusal (dirty, diverged, not
#                        green, not on main, the boundary in the diff, …); the
#                        installed/staged updater copies.
#   test_release.py      AN INSTALLED BOX (#538): the release, not git main -
#                        discovery, the release plan and every refusal, `bothy
#                        update` succeeded / rolled back / aborted / interrupted,
#                        the watch for a dead executor, the night's backup gate,
#                        and no process anywhere is git.
#   e2e_updater.py       needs docker: the executor END TO END on a throwaway
#                        compose project and registry - success, a rollback on a
#                        body canary, a pre-flight refusal, two at once, the
#                        time-series snapshot/restore, and the one-way app-db
#                        class on throwaway Grafana and Keycloak (a forced
#                        failure restores the snapshot). ~10 min. Skipped with
#                        --offline.
#   e2e_config.py        needs docker: ONE CONFIG VALUE AND A REAL REVERT, on a
#                        throwaway project whose container's BODY is its value.
#                        fast -> slow succeeds and leaves one uncommitted line
#                        (which then refuses the image plan for that file, said
#                        out loud); fast -> `wrong` is HEALTHY and fails only its
#                        canary; fast -> `crash` never comes up. Both end with
#                        the old value back in the file, `git status` CLEAN, the
#                        container healthy, and no data restored. --offline skips.
#   e2e_auto.py          needs docker: the NIGHT JOB end to end on a throwaway
#                        project - a patch picked and applied, a forced rollback
#                        that pauses, the next night skipping it. --offline skips.
#   e2e_update_alerts.py needs docker: rules.yml's update alerts loaded into a
#                        throwaway Grafana and evaluated. --offline skips.
#   test_step8.py        STEP 8's decisions: the cluster class (helm, DaemonSet,
#                        the context on every argv, a ServiceAccount refused) and
#                        the Postgres major (a new volume, typed AND noted, never
#                        auto), the dump reader, the empty-volume guard.
#   e2e_pgmajor.py       needs docker: 17 -> 18 on throwaway containers and
#                        volumes, a forced failure before and after the switch.
#   e2e_cluster.py       needs docker and minikube: a throwaway profile; the
#                        kube-state-metrics chart and the alloy DaemonSet, each
#                        rolled back, then deployed.
#   e2e_owncode.py       needs docker and a systemd user manager: BothyBox's own
#                        update END TO END on a throwaway clone and project - v1
#                        -> v2, a forced verify failure and a killed executor
#                        both restored by the rollback timer, and a release that
#                        changes the updater staged, not switched.
#   transition.py        the only one that needs docker: real proxies from the
#                        shipped grants, a real throwaway container, a real state
#                        change. Skipped with --offline.
#
# Each alone would pass while the design was broken: the guards pass with the
# proxies wide open, grants passes with the guard deleted, the API checks pass
# against a proxy that permits /containers/create. All of them have to run.
#
# ── the end-to-end suites, in groups (2026-11) ──────────────────────────────
#
# The e2e_* suites need a docker daemon and NOTHING ELSE of BothyBox's: each builds
# its own throwaway project and removes it. Run one after another they are ~20
# minutes, which made the install job 26. So CI runs them as their own jobs, one
# per GROUP, beside the install rather than after it:
#
#   (no flag)          everything, in order - what `just ops-check` runs
#   --offline          no docker daemon: skip transition.py and every e2e
#   --no-e2e           everything except the e2e groups (transition.py runs)
#   --e2e=<group>      only that group's e2e suites; an unknown group exits 2
#   --list-e2e-groups  print the groups as a JSON array and run nothing
#
# install.yml builds its matrix from --list-e2e-groups, so a suite added below
# is in CI the moment it is added here - there is no second list to forget.
set -uo pipefail
# Never read this box's real lock policy from a test (updater/lockpolicy.py).
export BOTHY_LOCKS_SOCKET=/nonexistent/bothy-locks.sock
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../bothy-common/checks/lib.sh
. "$HERE/../../bothy-common/checks/lib.sh"
bothy_init "$HERE/.."

OFFLINE=0
E2E=all          # all | none | list | one
E2E_WANT=""
for arg in "$@"; do
  case "$arg" in
    --offline) OFFLINE=1 ;;
    --no-e2e) E2E=none ;;
    --e2e=?*) E2E=one; E2E_WANT="${arg#--e2e=}" ;;
    --list-e2e-groups) E2E=list ;;
    *) echo "unknown flag: $arg" >&2; exit 2 ;;
  esac
done

E2E_GROUPS=""
e2e_ran=0
# e2e <group> <title> <script> [args] - one end-to-end suite, in a named group.
e2e() {
  case " $E2E_GROUPS " in *" $1 "*) ;; *) E2E_GROUPS="${E2E_GROUPS:+$E2E_GROUPS }$1" ;; esac
  case "$E2E" in
    all) ;;
    one) [ "$1" = "$E2E_WANT" ] || return 0 ;;
    *) return 0 ;;
  esac
  section "$2"
  check "$PY" "checks/$3" "${@:4}"
  e2e_ran=$((e2e_ran + 1))
}

if [ "$E2E" = all ] || [ "$E2E" = none ]; then
echo "python: $($PY -V)"

section "the shared library: names, audit, CSRF, bodies"
gate "$PY" "$BOTHY_COMMON/checks/test_common.py"

section "THE BOUNDARY: three verbs, and what a container name is"
gate "$PY" checks/test_guard_control.py

section "THE BOUNDARY: catalog, scope, names, params"
gate "$PY" checks/test_guard_kube.py

section "the socket-proxy grants are what compose.socket-proxy.yml claims"
check "$PY" checks/grants.py

section "the copies of the catalog, the edge and the compose files agree"
check "$PY" checks/wiring.py

section "containers: the HTTP surface, and what never reaches the daemon"
check "$PY" checks/api_control.py

section "cluster: the HTTP surface, and what never reaches the apiserver"
# stderr is the audit echo of ~100 requests; the assertions are on stdout.
check "$PY" checks/api_kube.py 2>/dev/null

section "admin: the credential inventory never carries a value"
gate "$PY" checks/test_inventory.py

section "admin: the Settings reads are wired as claimed"
check "$PY" checks/wiring_admin.py

section "admin: the HTTP surface, and what never reaches Keycloak"
check "$PY" checks/api_admin.py 2>/dev/null

section "updates: the catalog, and the version arithmetic behind every badge"
gate "$PY" checks/test_updates_catalog.py

section "updates: host discovery against a fake registry"
check "$PY" checks/test_discover_updates.py

section "updates: Settings > Updates is wired as claimed"
check "$PY" checks/wiring_updates.py

section "updates: the HTTP surface, merged and allow-listed"
check "$PY" checks/api_updates.py 2>/dev/null

section "updater: plans, the spool, the pin edit and the lock (host side)"
check "$PY" checks/test_updater.py

section "updates: plan, request and job - one spool file, and nothing else"
check "$PY" checks/api_updates_apply.py 2>/dev/null

section "e2e_updater.py: every section is in exactly one part, and both parts are run"
check "$PY" checks/test_e2e_parts.py

section "groups: a whole recipe at once - the union, the scope, all-or-nothing"
check "$PY" checks/test_groups.py

section "config values: the allowlist, the splice, the plan and every refusal"
check "$PY" checks/test_config_values.py

section "config values: the HTTP surface - the refusal table, one spool file"
check "$PY" checks/api_updates_config.py 2>/dev/null

section "updates: discover and autorun - one spool file, the rate limit, refusals"
check "$PY" checks/api_updates_asks.py 2>/dev/null

section "updates: the HOST half of the two asks - a fixed argv, every gate kept"
check "$PY" checks/test_asks.py

section "auto: the night window, the backup gate, one a night, pause and unpause"
check "$PY" checks/test_auto.py

section "auto: the timer, the backup, the state file and the alerts agree"
check "$PY" checks/wiring_auto.py

section "own code: BothyBox's plan for itself - a green release tag, and every refusal"
check "$PY" checks/test_owncode.py

section "an installed box: the release through bothy update, never git (#538)"
check "$PY" checks/test_release.py

section "own code: the `unreleased` fact - commits past the newest tag, and what blocks the release"
check "$PY" checks/test_unreleased.py

section "v1 catalog: operations.toml, and everything generated from it (T1)"
check "$PY" checks/test_v1_catalog.py

section "v1 API: the contract, the goldens, read-only, untrusted text, no secret (T2 T3 T5 T7)"
check "$PY" checks/api_v1_contract.py 2>/dev/null

section "bearer tokens: the store, tokenctl (host-only), the caller adapter (D43)"
check "$PY" checks/test_tokens.py 2>/dev/null

section "bearer tokens through the real /v1 handler: served, forbidden, refused alike"
check "$PY" checks/api_v1_tokens.py 2>/dev/null

section "the client behind the edge: trusted address, per-id counter, edge config (s1.9a)"
check "$PY" checks/test_clientaddr.py 2>/dev/null
check "$PY" checks/wiring_clientaddr.py 2>/dev/null

section "step 8: the cluster class and the Postgres major - plans and every refusal"
check "$PY" checks/test_step8.py

if [ "$OFFLINE" = 1 ]; then
  echo
  echo "(--offline: skipping the checks that need a docker daemon)"
  finish
fi

section "a real container really transitions"
# Builds its own network, its own pair of socket proxies and its own disposable
# alpine container, and removes all of it in a finally block. It never acts on a
# container this box runs - the names carry a random suffix. Roughly 45s: a
# stop or restart on a PID 1 that ignores SIGTERM costs the full StopTimeout.
check "$PY" checks/transition.py
fi

# ── the e2e groups ───────────────────────────────────────────────────────────
# Grouped by measured time on a runner (2026-11-04), so the slowest group sets
# the wall clock: updater ~9 min; config, auto and alerts ~5.5; own code,
# the Postgres major and the cluster ~5.

# Its own registry, images, compose projects (-p bothy-updater-test*), git repo
# and state dirs, all removed in a finally block. Never the live stack.
#
# SPLIT IN TWO (2026-11): one script, two parts, each doing the ~15 s setup (registry,
# images, repo) and then its own sections - 1-5 (updater, time-series) and 6-7
# (Grafana, Keycloak), ~4.5 min each on a runner rather than 9. Nothing in a part
# reads what an earlier part left. checks/test_e2e_parts.py holds that every section
# is in exactly one part and that both parts are run here.
e2e updater "the host updater, end to end: pre-flight, rollback, concurrency, time-series" e2e_updater.py --part=a
e2e updater-app-db "the host updater, end to end: the one-way app-db class (Grafana, Keycloak)" e2e_updater.py --part=b

# Its own compose project (-p bothy-config-e2e), its own busybox image, its own
# git repo and state dirs, all removed in a finally block. Never the live stack.
# ~2 min. This is the check that proves the design rather than a decision: that
# the host puts the value back by itself cannot be asserted statically.
e2e config-and-night "a config value changed and a REAL REVERT, end to end" e2e_config.py

# The night job against the same kind of throwaway registry and project: a patch
# picked and applied, a forced rollback that pauses, the next night skipping it.
e2e config-and-night "the automatic channel, end to end, on a throwaway project" e2e_auto.py

# The repo's alerting provisioning, unchanged, in the live Grafana image against a
# throwaway VictoriaMetrics fed the updater's series: loads, fires, pends.
e2e config-and-night "the update alert rules, in a throwaway grafana" e2e_update_alerts.py

# Its own git repo (origin, dev, live), compose project (-p bothy-owncode-test,
# no host ports), images, state and updater lib; the rollback timer is a real
# `systemd-run --user` unit, compressed to 8 s. All removed in a finally block.
e2e own-code-and-majors "BothyBox updating itself, end to end, on a throwaway clone" e2e_owncode.py

# Its own compose projects, network and volumes (bothy-pgmajor-e2e*): 17 seeded,
# main moved to 18 AND a new volume; a failure before and after the switch, each
# back on the old volume with every row; then 18. Never the live postgres.
e2e own-code-and-majors "the Postgres major, end to end, on throwaway containers and volumes" e2e_pgmajor.py

# `minikube start -p bothy-cluster-e2e` into a TEMPORARY kubeconfig, a throwaway
# VictoriaMetrics and Loki on its network; helm and DaemonSet, each rolled back
# then deployed. Deleted at the end. Never thales-scc. Skips without minikube.
e2e own-code-and-majors "the cluster class, end to end, on a throwaway minikube profile" e2e_cluster.py

case "$E2E" in
  list)
    printf '['
    sep=""
    for g in $E2E_GROUPS; do printf '%s"%s"' "$sep" "$g"; sep=","; done
    printf ']\n'
    exit 0 ;;
  one)
    if [ "$e2e_ran" = 0 ]; then
      echo "no e2e group named '$E2E_WANT' - the groups are: $E2E_GROUPS" >&2
      exit 2
    fi ;;
esac

finish
