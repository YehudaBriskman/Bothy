#!/usr/bin/env bash
# Every check here must be able to FAIL.
#
# ── why this exists ──────────────────────────────────────────────────────────
#
# This repo's expensive bugs have not been in the product. They have been in the
# checks, and every one of them was silent, because a check that cannot fail
# reads exactly like a check that passes:
#
#   · `curl | grep -q` under `pipefail` failed 2 runs in 3 - a SIGPIPE race, so
#     the suite reported "the sandbox split is broken" when it was not.
#   · The portability baseline keyed on `file:line`, so inserting a line anywhere
#     produced six false positives and the real signal was ignored for a while.
#   · The placeholder check was wrong in BOTH directions at once: it flagged
#     compose's own default as a placeholder, and a retired service's key.
#   · A regex matched the file it was written in, so it could never go quiet.
#   · `checks/run.sh` in three suites did `cd "$HERE/.."` with no `|| exit`, so a
#     failed cd ran every check below against whatever directory the caller was in.
#
# The habit that caught these was proving, by hand, that a new check fails when
# the thing it guards is broken. That habit is not durable - it depends on
# whoever wrote the check remembering. This file makes it mechanical.
#
# ── how it works ─────────────────────────────────────────────────────────────
#
# For each row: apply a mutation that BREAKS something real, run the check that
# claims to guard it, and require a NON-ZERO exit. Then revert. A row that
# passes means the check noticed. A row that FAILS means the check is decorative,
# which is worse than not having it.
#
# The mutations are not arbitrary damage. Each is either a bug this repo actually
# shipped, or the precise inversion of a rule a comment states.
#
# ── safety ───────────────────────────────────────────────────────────────────
#
# It edits tracked files and reverts with `git checkout --`, so it REFUSES to run
# on a dirty tree - otherwise a revert would discard your work. The trap restores
# every file it touched on any exit, including Ctrl-C.
#
# Everything here runs with the stack DOWN. Nothing starts a container, so it
# can gate a PR.
#
# ── sharding ─────────────────────────────────────────────────────────────────
#
# It WAS a two-minute job. By 2026-10-09 it was 230-odd rows, about a hundred of
# them a full portal check at ~12 s each, and it ran into its 15-minute timeout
# on every push. GitHub reports that as "cancelled", not failed, so for two days
# the required check looked like somebody had pressed a button while every row it
# did reach passed.
#
# MUTANTS_SHARD=k/n runs every n-th row starting at the k-th (1-based). CI runs n
# of them side by side, each under its own short timeout, so adding a row costs a
# fraction of a minute instead of moving the whole job toward a cliff. Unset, it
# runs every row, which is what you want locally.
#
# ── on a pull request: the rows the change can affect (2026-11) ──────────────
#
# MUTANTS_CHANGED=<file of paths> runs only the rows that diff can reach - the
# mutated file changed, a path the check names changed, or anything in the app a
# check under apps/<app>/ belongs to. scripts/ci-changes.sh holds that rule and
# scripts/checks/ci-changes.sh table-tests it. A push to main never sets it, so
# main runs every row before release.yml will tag anything.
#
# Shards are taken over the SELECTED rows, so four shards of a 30-row selection
# are four even quarters, not one shard holding all of them.
#
# MUTANTS_COUNT=1 plants nothing: it prints `rows=<n> seconds=<estimate>` for
# the selection and exits, so CI can size the shard matrix before starting it.
set -uo pipefail

SHARD_K=1 SHARD_N=1
if [ -n "${MUTANTS_SHARD:-}" ]; then
  if ! [[ "$MUTANTS_SHARD" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] \
     || [ "${BASH_REMATCH[1]}" -gt "${BASH_REMATCH[2]}" ]; then
    echo "MUTANTS_SHARD must be k/n with 1 <= k <= n, got '$MUTANTS_SHARD'"
    exit 2
  fi
  SHARD_K=${BASH_REMATCH[1]} SHARD_N=${BASH_REMATCH[2]}
fi

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

# shellcheck source=../ci-changes.sh
. scripts/ci-changes.sh
CHANGED=""
SELECTIVE=0
if [ -n "${MUTANTS_CHANGED:-}" ]; then
  CHANGED=$(cat "$MUTANTS_CHANGED") || { echo "MUTANTS_CHANGED=$MUTANTS_CHANGED cannot be read"; exit 2; }
  # An empty list would select nothing and pass. Refuse it rather than guess.
  [ -n "$CHANGED" ] || { echo "MUTANTS_CHANGED is empty - unset it to run every row"; exit 2; }
  SELECTIVE=1
fi
COUNT_ONLY="${MUTANTS_COUNT:-0}"
selected=0
estimate=0

if ! git diff --quiet || ! git diff --cached --quiet; then
  echo "REFUSING TO RUN: the working tree is dirty."
  echo "This applies mutations and reverts them with \`git checkout --\`, which"
  echo "would discard your changes. Commit or stash first."
  exit 1
fi

TOUCHED=()
restore() {
  # `git checkout --` on a list that may be empty is an error, so guard it. Runs
  # on EVERY exit path, Ctrl-C included: a mutation left behind is a booby trap
  # for whatever runs next in the same tree.
  if [ ${#TOUCHED[@]} -gt 0 ]; then
    git checkout -- "${TOUCHED[@]}" 2>/dev/null || true
  fi
}
trap restore EXIT INT TERM

pass=0
fail=0
row=0

# Replace an exact substring in a file. Python rather than sed because the
# anchors below contain regex metacharacters, backticks and ${...} - escaping all
# of that for sed is how a mutation silently becomes a no-op, and a no-op
# mutation makes the check look like it failed to catch something it was never
# shown.
plant() {
  MUT_FILE="$1" MUT_OLD="$2" MUT_NEW="$3" python3 - <<'PY'
import os, sys
p, old, new = os.environ["MUT_FILE"], os.environ["MUT_OLD"], os.environ["MUT_NEW"]
s = open(p, encoding="utf-8").read()
if old not in s:
    sys.exit(f"anchor not found in {p}: {old[:70]!r}")
open(p, "w", encoding="utf-8").write(s.replace(old, new, 1))
PY
}

# mutant <label> <file> <old> <new> -- <check command...>
mutant() {
  local label="$1" file="$2" old="$3" new="$4"; shift 5   # shift past the `--`

  row=$((row + 1))
  # A row this pull request cannot reach. Decided before sharding, so the
  # shards split the selection evenly.
  if [ "$SELECTIVE" = 1 ] && ! row_relevant "$CHANGED" "$file" "$@"; then
    return
  fi
  selected=$((selected + 1))

  # The shard matrix is sized from this. A portal row runs the whole portal
  # harness (~12 s measured); the rest take ~3 s.
  if [ "$COUNT_ONLY" = 1 ]; then
    case " $* " in
      *" apps/bothy-web/checks/run.sh "*) estimate=$((estimate + 12)) ;;
      *) estimate=$((estimate + 3)) ;;
    esac
    return
  fi

  # Another shard's row. Skipped BEFORE anything is planted, so a shard never
  # touches a file it is not going to check.
  if [ $(( (selected - 1) % SHARD_N )) -ne $((SHARD_K - 1)) ]; then
    return
  fi

  TOUCHED+=("$file")

  if ! plant "$file" "$old" "$new"; then
    printf 'ERROR  %-46s could not apply the mutation\n' "$label"
    fail=$((fail + 1))
    return
  fi

  # The check is EXPECTED to fail, so its output is noise on success and the only
  # thing worth reading on failure. Captured either way, printed only when the
  # check did not notice.
  local out rc
  out=$("$@" 2>&1); rc=$?

  git checkout -- "$file"

  if [ "$rc" -ne 0 ]; then
    printf 'PASS   %-46s caught it (exit %d)\n' "$label" "$rc"
    pass=$((pass + 1))
  else
    printf 'FAIL   %-46s DID NOT NOTICE - this check is decorative\n' "$label"
    printf '       the mutation applied cleanly and %s still exited 0\n' "$*"
    echo "$out" | tail -5 | sed 's/^/       | /'
    fail=$((fail + 1))
  fi
}

WEB_CHECKS=(bash apps/bothy-web/checks/run.sh --offline)

echo "── the derivation that replaced a hardcoded home directory ─────────"
# The prefix trap: without the trailing slash a sibling checkout whose path
# merely STARTS with this one is filed as part of it.
mutant "asDir loses its trailing slash" \
  apps/bothy-web/web/src/lib/discover.ts \
  'const asDir = (p: string): string => (p.endsWith('"'"'/'"'"') ? p : `${p}/`);' \
  'const asDir = (p: string): string => p;' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── identity is not display grouping ────────────────────────────────"
# A system's derived `system` and its displayed `group` are two fields precisely
# so that `dev.portal.group` cannot move a bookmarked URL or an accent colour.
# Collapse them back into one and every symptom is silent: the Overview looks
# right, and only the person who opens an old /control/systems/ link finds out.
mutant "a display label moves the identity too" \
  apps/bothy-web/web/src/lib/discover.ts \
  '    return {
      system,
      group: p.group' \
  '    return {
      system: labels['"'"'dev.portal.group'"'"'] ?? system,
      group: p.group' \
  -- "${WEB_CHECKS[@]}"

# The other half: makeNode() honoured dev.portal.group and allPorts() ignored it,
# so a system assembled with that label listed its services and none of its
# ports. Both read one classify() now; make the ports table read past it again.
mutant "the ports table stops honouring the label" \
  apps/bothy-web/web/src/lib/discover.ts \
  '        system: cls.system,
        group: cls.group,' \
  '        system: cls.system,
        group: cls.system,' \
  -- "${WEB_CHECKS[@]}"

# THE THIRD THING KEYED OFF A GROUP, after the accent seed and the bookmarked
# URL: which groups you collapsed, remembered per browser. Key it on the display
# name and the first `dev.portal.group` - or the first renamed compose project -
# silently expands every group somebody had closed and strands a dead entry in
# localStorage under the old name. Nothing errors, and the person it happens to
# has no reason to connect the two.
mutant "collapsed groups are filed under the display name" \
  apps/bothy-web/web/src/lib/discover.ts \
  'primaryIdentity(group, [...identities].sort())' \
  'group' \
  -- "${WEB_CHECKS[@]}"

# The prune that keeps stale keys from accumulating for the life of a browser
# profile, pointed at the wrong moment. The portal polls, and a poll that fails
# renders zero nodes - which reaches pruneCollapsed() as an empty `live` list and
# is indistinguishable from "the box has no services". Without the guard, one
# failed poll erases a layout, and the erase is written straight back to disk.
mutant "a failed poll prunes every collapsed group" \
  apps/bothy-web/web/src/lib/collapse.ts \
  'if (live.length === 0) return [...stored];' \
  'if (live.length < 0) return [...stored];' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── the palette contract ────────────────────────────────────────────"
# Every colour must come from a token. A literal in a component is invisible in
# one theme and wrong in the other four.
mutant "a raw hex lands in a component" \
  apps/bothy-web/web/src/components/SystemName.tsx \
  'export function SystemName({' \
  'const MUTANT_TINT = '"'"'#ff00ff'"'"';

export function SystemName({' \
  -- "${WEB_CHECKS[@]}"

# A theme that omits a required token does not fall back to something sensible -
# the rule renders with an empty value and the syntax highlighting disappears.
mutant "a theme drops a required syntax token" \
  apps/bothy-web/web/src/themes/tokyo-night.css \
  '  --hl-kw:' \
  '  --mutant-removed-hl-kw:' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── could anyone but its author run this ────────────────────────────"
# The baseline must only ever shrink. This is the check that made the SPA
# installable; if it stops noticing a new absolute path, that work rots.
#
# ASSEMBLED, for the same reason as BASH4_SUFFIX below and found the same way:
# written out in full, this payload is itself a hardcoded home path, so
# portability.sh flagged THIS FILE. Accepting it into the baseline was the
# obvious fix and the wrong one - the file whose job is to plant a home path
# would become the one file allowed to contain one for real. HOME_RE needs
# `/home/<name>/` contiguous, so splitting it costs nothing at runtime.
HOME_PREFIX='/home/'
mutant "a home directory is hardcoded again" \
  apps/bothy-web/web/src/lib/config.ts \
  'export const PROJECT_TITLE_FIELD' \
  'const MUTANT_PATH = '"'$HOME_PREFIX"'someone/stacks/'"'"';

export const PROJECT_TITLE_FIELD' \
  -- ./scripts/checks/portability.sh

# The third portability kind, and the one that was added because it had already
# happened. monitoring/prometheus.yml named the maintainer's email as the
# username the Prometheus self-scrape authenticates with, while the users map it
# authenticates against is generated from $DEV_LOGIN_USER - so the self-scrape
# 401'd on every install but one, and reported itself as a target that was
# merely DOWN.
#
# ASSEMBLED for the same reason as HOME_PREFIX above: written out whole, this
# payload is a real address in a tracked file, so portability.sh would flag
# THIS file - and the first draft of this very comment tripped it, by spelling
# out the shape of an address in prose. The pattern needs the local part, the
# at-sign and the domain contiguous, so splitting the payload at the at-sign
# costs nothing at runtime and keeps the check honest about its own source.
AT_SIGN='@'
mutant "a person's email is hardcoded in a config" \
  monitoring/prometheus.yml \
  '      password_file: /etc/prometheus/prom-password.txt' \
  '      username: someone'"$AT_SIGN"'realdomain.io
      password_file: /etc/prometheus/prom-password.txt' \
  -- ./scripts/checks/portability.sh

echo
echo "── the picture and the source it came from ─────────────────────────"
# docs/ARCHITECTURE.md shows six generated SVGs. The mermaid that produced them
# lives beside them in docs/diagrams/*.mmd, and NOBODY LOOKS AT THE SOURCE - so
# the failure mode is editing the .mmd, forgetting `just diagrams`, and shipping
# a document that confidently draws the old architecture. It looks healthy. That
# is exactly the silent kind this file exists for.
#
# THE ANCHOR IS THE DIRECTION KEYWORD, not any of the node text, and that is
# deliberate: `flowchart TB` is the first line of every one of these and will
# still be there after the boxes are all renamed, whereas an anchor quoting a
# label rots the first time somebody rewords it and `plant` then reports "anchor
# not found" - which reads as a broken harness rather than a rotted row.
#
# ASSEMBLED, like BASH4_SUFFIX and HOME_PREFIX above and found the same way: this
# row's whole job is to plant mermaid, and mermaid written out in full here is a
# mermaid graph living in a tracked file that is not a .mmd. diagrams.sh does not
# scan for that today, but the check it would grow to do so is the obvious next
# one ("no stray mermaid outside docs/diagrams"), and the payload that trips it
# would be this line. Splitting the keyword costs nothing at runtime.
FLOW_KW='flowchart'
mutant "a diagram source drifts from its SVG" \
  docs/diagrams/request-path.mmd \
  "$FLOW_KW TB" \
  "$FLOW_KW LR" \
  -- bash scripts/checks/diagrams.sh

# The regression this was written for, replayed: point a doc at a screenshot
# that was deleted two commits ago. `overview.png` exists, `portal-overview.png`
# is one of three that went in 2500aa0 while ARCHITECTURE.md kept naming them.
mutant "a doc points at a file that was deleted" \
  docs/ARCHITECTURE.md \
  'assets/overview.png' \
  'assets/portal-overview.png' \
  -- bash scripts/checks/doc-links.sh

# The regression this was written for is the one that already happened twice: a
# gated router is added in edge/dynamic/ and SECURITY.md's count is not. The
# mutation runs it the other way round - ungate one router - because it is the
# same disagreement and it does not need a router invented to plant it. Either
# direction means the security document no longer describes the boundary.
#
# THE ANCHOR IS THE `middlewares:` LINE, not the bare gate name. Every one of
# these files discusses its gates at length in the prose above the rules, so
# `sso-viewer` alone hits a COMMENT first - and the check strips comments before
# counting, exactly as it should. The mutation then applies cleanly, changes
# nothing the check looks at, and reports the check as decorative. Caught here
# on the first run; it is the no-op this file's own header warns about.
mutant "a gated router stops matching SECURITY.md's count" \
  edge/dynamic/bothy-config.yml \
  'middlewares: [bothy-config-strip, config-deidentify, sso-viewer, sso-errors]' \
  'middlewares: [bothy-config-strip, config-deidentify, sso-errors]' \
  -- bash scripts/checks/router-gates.sh

# THE OTHER THREE DOCUMENTS. Guarding SECURITY.md left README.md, the guide's
# roles page and ARCHITECTURE.md each carrying their own stale copy of the same
# number while this row was green - which is the point of the rows below: they
# mutate the copies, not the original. Each anchor is real prose from the
# document, never a comment; a comment anchor would apply cleanly, change
# nothing the check reads, and report the check as decorative.
#
# THESE THREE ANCHORS CARRY THE COUNT, so they move whenever a gated router is
# added - the same edit as the documents. A stale anchor here does not fail
# quietly: plant() cannot find it, and the row is reported as ERROR rather than
# PASS. That is the right direction to be wrong in, and it is how the two asks
# of 2026-10-06 (48 -> 50) were caught.
mutant "README's router table loses a tier's routers" \
  README.md \
  '| `edge/dynamic/bothy-updates.yml` | 7 |' \
  '| `edge/dynamic/bothy-updates.yml` | 6 |' \
  -- bash scripts/checks/router-gates.sh

mutant "the guide's router sentence goes stale" \
  docs/guide/roles.md \
  '61 routers carry a role requirement, across 6 files' \
  '60 routers carry a role requirement, across 6 files' \
  -- bash scripts/checks/router-gates.sh

# The prose two lines above a table the check already held. Written out in
# words, which is why it was never compared to anything until 2026-09-23.
mutant "SECURITY.md's spelled-out count leaves its own table" \
  SECURITY.md \
  'Sixty-one role-gated routers, in six files.' \
  'Sixty role-gated routers, in six files.' \
  -- bash scripts/checks/router-gates.sh

# A role gating few routers (`admin`: 0 until the lock policy, 1 since) is still a row.
# A document that forgets the row is one the first admin-gated router can be
# added under without anybody recounting - so dropping it must fail, and the
# anchor is the row itself in the security document.
mutant "SECURITY.md forgets the admin row" \
  SECURITY.md \
  '> | `admin` | 1 |' \
  '> | `admin-tbd` | 1 |' \
  -- bash scripts/checks/router-gates.sh

# The exact sentence that was wrong: "Only three tiers are behind single
# sign-on", in the page a new reader opens first, two tiers after it stopped
# being true.
mutant "the guide undercounts the tiers behind SSO" \
  docs/guide/index.md \
  'Only 6 tiers are behind single sign-on' \
  'Only 3 tiers are behind single sign-on' \
  -- bash scripts/checks/router-gates.sh

echo
echo "── facts a document states about the tree ──────────────────────────"
# The bug this replays verbatim: SECURITY.md's power table said `bothy-ops` could
# take "five cluster actions" while catalog.toml declared twenty-nine, in the
# cell a reader uses to size the blast radius of the `operator` role.
mutant "a document undercounts the cluster actions" \
  SECURITY.md \
  '**29 cluster actions** with a namespaced token' \
  '**5 cluster actions** with a namespaced token' \
  -- bash scripts/checks/doc-facts.sh

# "A container nothing browses: publish nothing, join devnet" ended with five
# containers to copy, four of which had been moved OFF devnet precisely because
# being reachable there IS authorisation for a socket proxy that has no auth of
# any kind. The recipe was telling a reader to undo the boundary.
mutant "the devnet recipe offers an isolated backend to copy" \
  docs/guide/services.md \
  'name. This is the correct default for exporters and sidecars - `oauth2-proxy`' \
  'name. This is the correct default for exporters and sidecars - `bothy-ops`' \
  -- bash scripts/checks/doc-facts.sh

# The foot-gun warnings. `consequenceOf` is an exact-match lookup on the live
# container name and a miss FAILS OPEN - no warning, no error, just a missing
# sentence before an action that takes the page away. This mutation is the rename
# that moves `container_name:` and forgets this map: the key count is unchanged, so
# only the half that holds every key to the compose files can catch it. Anchored on
# the map line, not on the paragraph above it.
mutant "a SELF key stops naming a live container" \
  apps/bothy-web/web/src/lib/actions.ts \
  "  'bothy-socket-read': 'BothyBox reads Docker" \
  "  'bothy-control-socket-read': 'BothyBox reads Docker" \
  -- bash scripts/checks/doc-facts.sh

# And the count itself, which until 2026-10-06 was uncheckable: the map held nine
# dead migration aliases against eight live keys, so the guide's "Eight" described
# the box correctly and the map not at all.
mutant "the guide miscounts the foot-gun warnings" \
  docs/guide/the-console.md \
  '**Foot-gun warnings.** Eight containers carry a sentence' \
  '**Foot-gun warnings.** Nine containers carry a sentence' \
  -- bash scripts/checks/doc-facts.sh

# `just urls` is the authority four documents defer to instead of keeping their
# own port table. Moving one port there is both failures at once: the published
# port is now unlisted, and the listed port is now published by nothing.
# The confirm level, in the direction that reads as a guard rail existing when it
# does not. This is one of the five that were actually wrong on 2026-10-07 - the
# table said `set-image` needed the deployment's name typed, and the catalog has
# said `click` since design decision 7. Anchored on the table row, which is an
# executable line of the document in the only sense that matters here: the check
# parses it, so an edit that reworded it away would fail rather than go quiet.
mutant "SECURITY.md overstates a confirm level" \
  SECURITY.md \
  '`set-image` (click), `rollback-to-revision` (click)' \
  '`set-image` (type-name), `rollback-to-revision` (type-name)' \
  -- bash scripts/checks/doc-facts.sh

# And the other direction, which is the one a runbook trips over: the table
# promising one click where the service will stop and ask for the name.
mutant "SECURITY.md understates a confirm level" \
  SECURITY.md \
  '`delete-job` (type-name)' \
  '`delete-job` (click)' \
  -- bash scripts/checks/doc-facts.sh

# `scale` is the only action with an `escalate`, and the escalation is the half
# that matters: scaling to 1..3 is undone by scaling back, scaling to 0 stops the
# workload and only the manifest decides whether anything restarts it. A table
# that states the base level and omits the escalation understates it, so dropping
# the clause has to fail - a level that is "click" is not wrong enough on its own.
mutant "the table drops \`scale\`'s escalation at 0" \
  SECURITY.md \
  '`scale` 0..3 (click; the name typed to scale to 0)' \
  '`scale` 0..3 (click)' \
  -- bash scripts/checks/doc-facts.sh

# The completeness half. An action lands in catalog.toml, nobody adds it to the
# table, and the only thing that used to notice was the action COUNT - which is
# exactly how "five cluster actions" survived to twenty-nine. Deleting a row's id
# from the Changes cell is that omission, with the count left correct.
mutant "an operator action vanishes from the rule 6 table" \
  SECURITY.md \
  ', `run-template` (type-name) |' \
  ' |' \
  -- bash scripts/checks/doc-facts.sh

# The ConfigMap key count, which unlike the others does NOT only grow: the
# widening from 3 to 22 was a product decision and a reversible one, so the
# document can now be wrong in either direction.
mutant "SECURITY.md miscounts the allowlisted ConfigMap keys" \
  SECURITY.md \
  'change only the **22 allowlisted keys**' \
  'change only the **3 allowlisted keys**' \
  -- bash scripts/checks/doc-facts.sh

echo
echo "── the key allowlist and the Role it needs ─────────────────────────"
# Lock 2 (the key allowlist) and lock 3 (the generated Role) have to agree on
# whether a key can be changed at all, and nothing held them together until
# 2026-10-07. The widening showed why it matters: the Role ALREADY granted
# `configmaps: patch`, so all 67 refusals came from the allowlist and none from
# the cluster. Emptying the table leaves a patch verb nothing can reach - the
# kind of grant a reader of SECURITY.md counts against this tier and nobody can
# account for. Anchored on the first key's table header, an executable line.
mutant "the key allowlist empties and the Role keeps patch" \
  apps/bothy-ops/catalog.toml \
  '[configmap_keys.LOG_LEVEL]' \
  '[configmap_keys_disabled.LOG_LEVEL]' \
  -- python3 apps/bothy-ops/checks/wiring.py

# And the half that would draw 22 Edit buttons whose every save is a 502 naming
# the Role: a pattern that is "a number" rather than a bounded range. 5400 is as
# much an outage as "abc" - the pod starts, and the solve answers long after the
# gateway 504'd the caller.
mutant "a pattern stops being a bounded range" \
  apps/bothy-ops/catalog.toml \
  'pattern = "[1-9]|[1-9][0-9]|[1-4][0-9]{2}|5[0-6][0-9]|570"' \
  'pattern = "[0-9]+"' \
  -- python3 apps/bothy-ops/checks/wiring.py

# #582: an installed box's editable ConfigMap is --cluster-configmap, and a value
# that is not one Kubernetes name is NO ConfigMap. Without the name check an
# empty KUBE_CONFIGMAP (the input not given) would allow a ConfigMap named "",
# and a hand-edited `a,b` or `kube-root-ca.crt` would be taken as given.
mutant "KUBE_CONFIGMAP is taken without the name check" \
  apps/bothy-ops/guard.py \
  'if not names.K8S_NAME.fullmatch(name):' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_guard_kube.py

# And the UI half: the cluster card's namespaces are the catalog's. A copy of the
# dev box's two coming back draws an installed box rows it cannot act on.
mutant "the cluster card holds the dev box's namespaces again" \
  apps/bothy-web/web/src/components/control-home/ClusterCard.tsx \
  'const scope = useKubeNamespaces();' \
  "const scope = ['thales-dev', 'thales-pre-prod'];" \
  -- python3 apps/bothy-ops/checks/wiring.py

# ── the v1 control-plane API (read-only slice) ──────────────────────────────
# T3: the gate that refuses every method but GET. Without it a POST to a read path is served as a
# read - and, in a later slice, would reach whatever the write handler is. Anchored on the guard.
mutant "a viewer's POST to /v1 is served" \
  apps/bothy-ops/v1api.py \
  'if method != "GET":' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/api_v1_contract.py

# settings.get reads metadata. The value of a secret must not be reachable from the code path even
# when the reader hands one back: the check plants a reader that does, and looks for the sentinel.
mutant "settings.get returns a secret's value" \
  apps/bothy-ops/v1api.py \
  'if not m.is_secret and m.set:' \
  'if m.set:' \
  -- python3 apps/bothy-ops/checks/api_v1_contract.py

# T5: control characters and ANSI at the API boundary. A job error with a clear-screen and an OSC
# title must not reach a terminal, or a model, as bytes.
mutant "the API stops stripping ANSI and control characters" \
  apps/bothy-ops/opscatalog.py \
  'return _CONTROL.sub("", _ANSI.sub("", text))' \
  'return text' \
  -- python3 apps/bothy-ops/checks/api_v1_contract.py

# ...and the typing half: a schema's `untrusted` field goes out as a bare string, unmarked.
mutant "the API stops typing untrusted fields" \
  apps/bothy-ops/opscatalog.py \
  'if "untrusted" in _types(schema):
        text = value' \
  'if False:
        text = value' \
  -- python3 apps/bothy-ops/checks/api_v1_contract.py

# T1: the catalog and what is generated from it. A tool renamed in operations.toml and not
# regenerated is the drift the generator exists to stop; the CI step is exactly this command.
mutant "operations.toml and the generated files diverge" \
  apps/bothy-ops/operations.toml \
  'tool = "bothy_job_get"' \
  'tool = "bothy_job_fetch"' \
  -- python3 scripts/gen-ops-v1.py --check

# Slice 1 is read-only because ONE switch says so; with it off the loader accepts a write op.
mutant "the read-only switch of the operation catalog is off" \
  apps/bothy-ops/opscatalog.py \
  'READ_ONLY_SLICE = True' \
  'READ_ONLY_SLICE = False' \
  -- python3 apps/bothy-ops/checks/test_v1_catalog.py

# D42: exposure is data. The channel check is what makes a socket-only op unreachable over the edge
# (and a session-only op unreachable on the socket); without it the catalog field is decoration.
mutant "the exposure check of an op is removed" \
  apps/bothy-ops/v1api.py \
  'if who_is.kind not in op["exposure"]:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/api_v1_contract.py

# ...and the generator half: every op routed, whatever it lists, would put socket-only ops on the edge.
mutant "the generator routes an op that is not edge-exposed" \
  scripts/gen-ops-v1.py \
  'return any(x in caller.EDGE_EXPOSURES for x in e["exposure"])' \
  'return True' \
  -- python3 apps/bothy-ops/checks/test_v1_catalog.py

# D41: the role comes from the credential, never a request field. A socket adapter that believed
# X-Bothy-Role would let any caller on opsnet name itself operator.
mutant "a Caller's role is taken from a header the client sets" \
  apps/bothy-ops/caller.py \
  'return Caller("socket", SOCKET_ROLE)' \
  'return Caller("socket", _headers.get("X-Bothy-Role", SOCKET_ROLE))' \
  -- python3 apps/bothy-ops/checks/test_v1_catalog.py

# The token adapter must vouch only for what the store verified; one that accepted any well-formed
# bearer would be a login for everyone.
mutant "the token adapter accepts any bearer" \
  apps/bothy-ops/caller.py \
  '        rec = store.verify(presented.strip(), source=peer)' \
  '        rec = {"role": "operator", "ops": ["*"], "id": "x", "kind": "cli"}' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# ── bearer tokens (D43, slice 2A): the store, the adapter, the host-only mint ─
# The role of a token Caller is the RECORD's. A header-supplied role would let any holder of a viewer
# token name itself operator.
mutant "a token's role is taken from a request header" \
  apps/bothy-ops/caller.py \
  'return Caller("token", rec["role"], tuple(rec["ops"]), rec["id"], rec["kind"])' \
  'return Caller("token", headers.get("X-Bothy-Role", rec["role"]), tuple(rec["ops"]), rec["id"], rec["kind"])' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# The secret is compared in constant time. `==` answers the same on every input a test can send, so
# test_tokens.py reads the source for it (a static check, said so there); this row proves that check bites.
mutant "the secret digest is compared with ==" \
  apps/bothy-ops/tokenstore.py \
  'match = hmac.compare_digest(got, rec["digest"] if rec else _DUMMY)' \
  'match = got == (rec["digest"] if rec else _DUMMY)' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

mutant "an expired token is accepted" \
  apps/bothy-ops/tokenstore.py \
  'elif now >= rec["expires"]:' \
  'elif False:' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

mutant "a revoked token is accepted" \
  apps/bothy-ops/tokenstore.py \
  'elif rec.get("revoked_at") is not None:' \
  'elif False:' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# A token file anyone on the box can read is a store of every digest and, with write, of every login.
mutant "a group/world-readable token file still loads" \
  apps/bothy-ops/tokenstore.py \
  '    if st.st_mode & 0o077:
        raise StoreError(f"token file mode' \
  '    if False:
        raise StoreError(f"token file mode' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

mutant "a loose state directory still loads" \
  apps/bothy-ops/tokenstore.py \
  '    if st.st_mode & 0o077:
        raise StoreError(f"state directory mode' \
  '    if False:
        raise StoreError(f"state directory mode' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

mutant "a symlinked token file is followed" \
  apps/bothy-ops/tokenstore.py \
  'os.open(os.path.join(state, FILE), os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)' \
  'os.open(os.path.join(state, FILE), os.O_RDONLY | os.O_CLOEXEC)' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# Stored as plaintext, the file IS the credential.
mutant "tokenctl stores the secret, not its digest" \
  apps/bothy-ops/tokenctl.py \
  '"digest": ts.digest_of(secret)}' \
  '"digest": secret}' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# No oracle: a distinct message for a distinct failure tells a prober which half it got right.
mutant "an expired token gets its own error message" \
  apps/bothy-ops/caller.py \
  '    except tokenstore.Denied:
        raise Unauthenticated(GENERIC) from None' \
  '    except tokenstore.Denied:
        raise Unauthenticated("token expired or revoked") from None' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

mutant "failed verifications are no longer rate limited" \
  apps/bothy-ops/tokenstore.py \
  '        if self.limiter.blocked(source, now):' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# Edge session + bearer is ambiguous: a bearer must not borrow a session's standing, nor the reverse.
mutant "an edge identity beside a bearer is accepted" \
  apps/bothy-ops/caller.py \
  '            raise Unauthenticated("ambiguous credentials: an edge session and a bearer token")' \
  '            pass' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# The op allow-list and the client kind are the record's; without them a valid token is a key to every op.
mutant "a token's op allow-list is ignored" \
  apps/bothy-ops/v1api.py \
  'if "*" not in who_is.scopes and op["id"] not in who_is.scopes:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

mutant "an mcp token is served an op not offered to mcp" \
  apps/bothy-ops/v1api.py \
  'if who_is.token_kind not in op["callers"]:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

# ── the client behind the edge (s1.9a): the failed-bearer limit must key on the real client ───────
# The flaw: keyed on the TCP peer, every client behind Traefik shared one bucket. These rows are its
# regressions and the ways the fix itself could be turned into a hole.
mutant "the limiter is keyed on the TCP peer again (shared bucket)" \
  apps/bothy-ops/v1api.py \
  'clientaddr.source(peer, h.headers))' \
  'peer)' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

mutant "every source shares one limiter bucket" \
  apps/bothy-ops/tokenstore.py \
  '        source = (source or "-")[:64]' \
  '        source = "-"' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

mutant "a header from a peer that is not the trusted proxy is honoured" \
  apps/bothy-ops/clientaddr.py \
  '    if fields and trusted(peer, now):' \
  '    if fields:' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

mutant "with no trusted proxy configured the header is honoured" \
  apps/bothy-ops/clientaddr.py \
  '    if not (_nets or _names):
        return False' \
  '    if not (_nets or _names):
        return True' \
  -- python3 apps/bothy-ops/checks/test_clientaddr.py

mutant "the last of two X-Forwarded-For fields is trusted" \
  apps/bothy-ops/clientaddr.py \
  'a = parse_one(fields[0]) if len(fields) == 1 else None' \
  'a = parse_one(fields[-1])' \
  -- python3 apps/bothy-ops/checks/test_clientaddr.py

mutant "IPv6 clients are keyed by the full address, not the /64" \
  apps/bothy-ops/clientaddr.py \
  'ipaddress.ip_network(f"{a}/64", strict=False)' \
  'ipaddress.ip_network(f"{a}/128", strict=False)' \
  -- python3 apps/bothy-ops/checks/test_clientaddr.py

# A per-id gate on the success path would let anyone who knows a (public) id lock its owner out.
mutant "a token id with many wrong secrets is refused even with the right one" \
  apps/bothy-ops/tokenstore.py \
  '        if reason is not None:
            self._deny(reason, m.group(1) if m else "-", source, now)' \
  '        if reason is not None or len(self.id_failures._d.get(m.group(1), ())) >= 10:
            self._deny(reason or "bad-secret", m.group(1) if m else "-", source, now)' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

mutant "the per-id counter is read on the verify path" \
  apps/bothy-ops/tokenstore.py \
  '        self._touch(rec, now)
        return {k: v for k, v in rec.items() if k != "digest"}' \
  '        self.id_failures.size()
        self._touch(rec, now)
        return {k: v for k, v in rec.items() if k != "digest"}' \
  -- python3 apps/bothy-ops/checks/test_clientaddr.py

# The edge half (static: there is no live Traefik in CI).
mutant "the web entrypoint trusts forwarded headers from everyone" \
  edge/compose.yml \
  '      - --entrypoints.web.address=:80
' \
  '      - --entrypoints.web.address=:80
      - --entrypoints.web.forwardedHeaders.insecure=true
' \
  -- python3 apps/bothy-ops/checks/wiring_clientaddr.py

mutant "the client-address middleware stops deleting X-Real-Ip" \
  edge/dynamic/bothy-v1-client.yml \
  '          X-Real-Ip: ""' \
  '          X-Real-Ip: "0.0.0.0"' \
  -- python3 apps/bothy-ops/checks/wiring_clientaddr.py

mutant "a token router is generated without the client-address middleware" \
  scripts/gen-ops-v1.py \
  'client = ["v1-client-address"] if "token" in e["exposure"] else []' \
  'client = []' \
  -- python3 apps/bothy-ops/checks/wiring_clientaddr.py

mutant "bothy-ops trusts every peer as a proxy" \
  apps/bothy-ops/compose.yml \
  '      BOTHY_TRUSTED_PROXIES: "@traefik"' \
  '      BOTHY_TRUSTED_PROXIES: "0.0.0.0/0"' \
  -- python3 apps/bothy-ops/checks/wiring_clientaddr.py

mutant "a valid token on a socket-only op is served" \
  apps/bothy-ops/v1api.py \
  'if who_is.kind not in op["exposure"]:' \
  'if who_is.kind not in op["exposure"] + ["token"]:' \
  -- python3 apps/bothy-ops/checks/api_v1_tokens.py

# D43: minting is never an API. The service must not import the mint script.
mutant "the service imports the host-only mint script" \
  apps/bothy-ops/app.py \
  'import tokenstore  # noqa: E402' \
  'import tokenstore  # noqa: E402
import tokenctl  # noqa: E402' \
  -- python3 apps/bothy-ops/checks/test_tokens.py

# T8: an unchanged VERSION is what release.yml waits for. Skipping that test would blame CI (or
# nothing) for a release that was never going to be cut.
mutant "unreleased stops saying the version was not bumped" \
  apps/bothy-ops/updater/owncode.py \
  'if main_v is None or main_v == tag_v:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_unreleased.py

mutant "\`just urls\` names a port nothing publishes" \
  justfile \
  'http://$IP:3000' \
  'http://$IP:3009' \
  -- bash scripts/checks/doc-facts.sh

# The third copy of VERSION, and the one most people read. The anchor carries no
# version number on purpose - a mutant that has to be edited at every release is
# a mutant that breaks the release.
mutant "the README release badge drifts from VERSION" \
  README.md \
  'badge/release-v' \
  'badge/release-v9' \
  -- bash scripts/checks/version.sh

echo
echo "── one log shipper, one version ────────────────────────────────────"
# THE MUTATION IS #232 MERGING ALONE: grafana/alloy moved in monitoring/compose.yml
# and not in k8s/monitoring/alloy.yaml. It is not invented damage - it is the
# half-merge those two PRs make available every time Alloy releases, because a
# group cannot span the `docker-compose` and `docker` ecosystems and never will.
#
# THE ANCHOR IS THE `image:` LINE, which is real content. That version is also
# discussed in the prose above the service in the same file and in comments in
# three others, and alloy-pins.sh strips comments before matching - so anchoring
# on a sentence about v1.19.2 would apply cleanly, change nothing the check
# reads, and report the check as decorative. That is this file's own warning, and
# it is the mistake the router-gates row above was caught making.
# The anchor is the CURRENT pin, and it has to be re-read at every bump - which
# is the one maintenance cost of anchoring on a version string. It said v1.19.2
# for exactly as long as the tree did; after #232/#235 the mutation stopped
# applying at all, and `plant` reports that as ERROR rather than passing it off
# as caught. The substitute version just has to differ from the pin.
mutant "Alloy moves in compose but not in the manifest" \
  monitoring/compose.yml \
  'image: grafana/alloy:v1.22.0' \
  'image: grafana/alloy:v1.23.0' \
  -- bash scripts/checks/alloy-pins.sh

# The cluster e2e's constants, one row per source they are copied from. Each is
# the real Dependabot batch of 2026-10-05 landing without its companion edit.
mutant "VictoriaMetrics moves but the e2e constant does not" \
  monitoring/compose.yml \
  'image: victoriametrics/victoria-metrics:v1.157.0' \
  'image: victoriametrics/victoria-metrics:v1.158.0' \
  -- bash scripts/checks/e2e-pins.sh

mutant "the kube-state-metrics chart moves but the e2e constant does not" \
  k8s/monitoring/Chart.yaml \
  'version: 9.1.0' \
  'version: 9.2.0' \
  -- bash scripts/checks/e2e-pins.sh

# A rollback test whose two versions are equal passes by asserting nothing: it
# "rolls back" to the version it is already on and every assertion holds.
mutant "the e2e rollback target equals the version it upgrades to" \
  apps/bothy-ops/checks/e2e_cluster.py \
  'KSM_OLD, KSM_NEW = "9.0.1", "9.1.0"' \
  'KSM_OLD, KSM_NEW = "9.1.0", "9.1.0"' \
  -- bash scripts/checks/e2e-pins.sh

# The fixture was a literal while the constant moved, so the plan the test built
# named a version the tree had stopped pinning. Writing it out again is the
# regression; deriving it is what makes the fourth copy stop being a copy.
mutant "the e2e fixture writes the version out instead of deriving it" \
  apps/bothy-ops/checks/e2e_cluster.py \
  '"current": {"tag": ALLOY_NEW.split(":")[1],' \
  '"current": {"tag": "v1.19.2",' \
  -- bash scripts/checks/e2e-pins.sh

echo
echo "── the updater e2e split: every section in exactly one part ─────────"
# Two parallel CI jobs carry one script. A section that moves into the wrong
# block runs in both jobs (or neither) and every assertion in it still passes.
mutant "a section of the updater e2e lands in both parts" \
  apps/bothy-ops/checks/e2e_updater.py \
  '    if PART in ("b", "all"):' \
  '    if PART in ("a", "b", "all"):' \
  -- python3 apps/bothy-ops/checks/test_e2e_parts.py

mutant "run.sh stops running the second updater e2e part" \
  apps/bothy-ops/checks/run.sh \
  'e2e_updater.py --part=b' \
  'e2e_updater.py --part=a' \
  -- python3 apps/bothy-ops/checks/test_e2e_parts.py

echo
echo "── the grant that would make a browser root ────────────────────────"
# THE most dangerous single character in this repository. The socket-proxy
# image's granular ALLOW_* lines are `allow` rules with a broad `^/containers`
# rule below them and no deny in between, so POST=1 together with CONTAINERS=1
# permits every POST under /containers - /containers/create included, and a
# create with a bind mount of / is root on this box. BothyBox runs two proxies
# (apps/bothy/compose.socket-proxy.yml) precisely so that neither one holds both flags.
#
# This row plants the pair on the WRITE proxy: the exact edit somebody reaching
# for "start a service from a compose file" (#91) would make, because it is the
# one that would appear to work.
mutant "the write socket proxy is granted CONTAINERS" \
  apps/bothy/compose.socket-proxy.yml \
  'CONTAINERS:     0' \
  'CONTAINERS:     1' \
  -- bash apps/bothy-ops/checks/run.sh --offline

# THE SAME PAIR, ON A PROXY THAT DOES NOT EXIST YET - and this is the row the
# one above cannot stand in for. Every named assertion in grants.py asks about
# `socket-read` and `socket-write`; a THIRD proxy added in another file walks
# past all of them, which is why that check now sweeps every compose file in the
# tree by image rather than by service name.
#
# The mutation plants a fourth proxy holding POST=1 and CONTAINERS=1 into the
# portal's socket-proxy file. Revert the sweep to the two named services and this
# row goes red while the row above stays green.
mutant "a fourth socket proxy appears with both flags" \
  apps/bothy/compose.socket-proxy.yml \
  '
services:
' \
  '
services:
  socket-proxy-run:
    image: tecnativa/docker-socket-proxy:0.3.0
    environment:
      POST:       1
      CONTAINERS: 1
      EXEC:       0
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    networks: [socketnet]
' \
  -- bash apps/bothy-ops/checks/run.sh --offline

# EXEC on the read-only proxy - the one Traefik can reach. An exec into a
# container that holds /var/run/docker.sock is a host root shell, and both
# proxies hold it - so EXEC=0 is written out on each. The first occurrence in
# the file is bothy-socket-read's (the portal's proxy until 2026-09 merged it
# with the control read proxy), which both the named assertions and the
# repo-wide sweep must catch.
mutant "exec creeps on to the read socket proxy" \
  apps/bothy/compose.socket-proxy.yml \
  'EXEC:           0   # container exec == root on this box' \
  'EXEC:           1   # container exec == root on this box' \
  -- bash apps/bothy-ops/checks/run.sh --offline

echo
echo "── a declared project can still be acted on ────────────────────────"
# The regression this shipped with: `withDeclared` drops the discovered node for
# every container a project declares, so a declared node carrying `container:
# null` DELETES the restart/stop/start control from its own containers - and a
# stopped one then has no way back. Nothing errors; the cell is simply empty.
mutant "a declared service loses its container" \
  apps/bothy-web/web/src/lib/projects.ts \
  'container: liveContainer(svc, live),' \
  'container: null,' \
  -- "${WEB_CHECKS[@]}"

# The inverse, and the one with teeth: resolving a declared NAME to whatever
# container looks close enough. Compose numbers its containers (`cvops-api-1`),
# so a loose match would aim a verb at a container nobody named - and a name that
# matches nothing must resolve to nothing, because the only way to start a
# container that does not exist is /containers/create.
mutant "a declared name is matched loosely" \
  apps/bothy-web/web/src/lib/projects.ts \
  'return svc.container ? live.get(svc.container) ?? null : null;' \
  'if (!svc.container) return null;
  const want = svc.container;
  return live.get(want) ?? [...live.entries()].find(([k]) => k.startsWith(want))?.[1] ?? null;' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── the path boundary ───────────────────────────────────────────────"
# THE containment check. Resolve first, compare after. Deleting it is the whole
# directory-traversal class in one line, and 30 unit cases exist to catch it.
mutant "resolve() stops containing paths" \
  apps/bothy-common/bothy_common/safepath.py \
  'if candidate != real_root and not candidate.startswith(real_root + os.sep):' \
  'if False:' \
  -- bash apps/bothy-files/checks/run.sh --offline

# One file, every root (#540): a root's rules apply through every root whose
# directory contains it. Without the loop, ~/projects/bothy/.env is served through
# `projects` and `home` while `stacks/.env` is refused - three names for one file
# and only one of them guarded. Both the unit fixture and the HTTP check plant it.
mutant "a nested root's deny rules stop applying through its parent" \
  apps/bothy-common/bothy_common/safepath.py \
  '            _refuse_by_root_rules(k, rel.split("/"), via=root_key)' \
  '            pass' \
  -- bash apps/bothy-files/checks/run.sh --offline

# Nesting is read from the mount table, and two mounts are nested only when they
# are on the SAME filesystem. Dropping that test nests unrelated trees; the unit
# fixture's "different filesystems are NOT nested" case is the one that notices.
mutant "nesting stops checking the filesystem id" \
  apps/bothy-common/bothy_common/safepath.py \
  '    if dev != odev:
        return None
    if path == opath:' \
  '    if path == opath:' \
  -- bash apps/bothy-files/checks/run.sh --offline

# The shipped list itself: the stack's own .env is the row that matters most.
mutant "the shipped stacks root stops refusing its live .env" \
  apps/bothy-files/policy.toml \
  '  ".env", ".env.*",' \
  '  ".env.*",' \
  -- bash apps/bothy-files/checks/run.sh --offline

# A directory listed as a folder has to BE a folder. resolve() answers for a PATH
# and does not check the type, which is how listing `README.md` as a folder used to
# reach os.walk and come back empty - a folder that renders as empty rather than as
# refused, which reads as a missing file.
mutant "a file can be listed as a folder again" \
  apps/bothy-common/bothy_common/safepath.py \
  '    if not os.path.isdir(res.abspath):' \
  '    if False:' \
  -- bash apps/bothy-files/checks/run.sh --offline

# resolve() per entry, in the one-level listing. prune_dirs only filters
# DIRECTORIES, so a top-level dot FILE walks straight past it - which is exactly how
# .bash_history was being served the first time the `home` root was surveyed. The
# unit corpus plants one for this row.
mutant "the lazy listing stops resolving its entries" \
  apps/bothy-common/bothy_common/safepath.py \
  '            res = resolve(root_key, os.path.relpath(e.path, real))
        except PathRefused:
            continue' \
  '            res = Resolved(root_key=root_key, root_dir=real, abspath=e.path,
                           relpath=os.path.relpath(e.path, real),
                           git_root=None, git_relpath=None)
        except PathRefused:
            continue' \
  -- bash apps/bothy-files/checks/run.sh --offline

# ...and in the name search, where it matters more: find() resolves only the names
# that MATCH, which is what makes it 17x faster than filtering collect(), so the
# property that has to survive is that everything it RETURNS still went through
# resolve(). Same planted .bash_history catches it.
mutant "the name search stops resolving what it returns" \
  apps/bothy-common/bothy_common/safepath.py \
  '                res = resolve(root_key, os.path.relpath(full, real))
            except PathRefused:
                continue' \
  '                res = Resolved(root_key=root_key, root_dir=real, abspath=full,
                               relpath=os.path.relpath(full, real),
                               git_root=None, git_relpath=None)
            except PathRefused:
                continue' \
  -- bash apps/bothy-files/checks/run.sh --offline

# The symlink skip, in the listing. resolve() returns the path a name RESOLVES to,
# so a symlink's row carries the TARGET's path - which a tree builder then files
# under a parent nobody asked about, and which is a duplicate of the row the target
# already has. Dropping it is how a listing of `docs` describes something that is
# not in docs.
mutant "a lazy listing follows a symlink" \
  apps/bothy-common/bothy_common/safepath.py \
  '        if e.is_symlink():
            continue' \
  '        if False:
            continue' \
  -- bash apps/bothy-files/checks/run.sh --offline

# The same skip in the name search, where the symptom is a hit list carrying the
# same file twice under two names.
mutant "the name search follows symlinks" \
  apps/bothy-common/bothy_common/safepath.py \
  '            if os.path.islink(full):
                continue
            try:
                res = resolve(root_key, os.path.relpath(full, real))' \
  '            if False:
                continue
            try:
                res = resolve(root_key, os.path.relpath(full, real))' \
  -- bash apps/bothy-files/checks/run.sh --offline

# The bound that REPLACED MAX_LISTING, and the half that makes it a replacement
# rather than the same mistake: a search that stops has still seen the whole tree
# and says so. Stop silently and "no results" is indistinguishable from "I gave up",
# which is exactly how the 4,000-row listing made 15,000 files look absent.
mutant "a bounded search stops saying it was bounded" \
  apps/bothy-common/bothy_common/safepath.py \
  '                stopped = {"reason": "too many matches", "limit": limit,
                           "scanned": scanned}
                break' \
  '                break' \
  -- bash apps/bothy-files/checks/run.sh --offline

echo
echo "── the tree the browser builds out of those listings ───────────────"
# The listings that have already arrived, dropped on the next rebuild. It looks
# exactly like a collapse - the rows are gone, nothing errors - and it is the
# obvious wrong simplification of "rebuild from the map".
mutant "a rebuild keeps only the newest listing" \
  apps/bothy-web/web/src/pages/files/tree.ts \
  'const dirs = [...loaded.keys()].sort((a, b) => a.split('"'"'/'"'"').length - b.split('"'"'/'"'"').length);' \
  'const dirs = [...loaded.keys()].slice(-1);' \
  -- "${WEB_CHECKS[@]}"

# "Nobody has opened this folder" and "this folder is empty" are the same empty
# children array. Mark everything loaded and the reader is told a directory is
# empty when it has simply not been asked for - the one state the eager tree never
# had to express.
mutant "an unopened folder claims to be empty" \
  apps/bothy-web/web/src/pages/files/tree.ts \
  'return { name, path, dir, entry: null, children: [], loaded: !dir };' \
  'return { name, path, dir, entry: null, children: [], loaded: true };' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── what a browser can make the host updater do ─────────────────────"
# The update request is the one route whose effect lands on the HOST. Its gate is
# `operator`; the executor re-checks the plan id against a plan it recomputes;
# it refuses a component outside the classes it handles; and a rollback edits
# a pin line only when the line still reads exactly what the plan recorded.
# Each row removes one of those, as a well-meaning simplification would.
mutant "the update request is gated on viewer" \
  edge/dynamic/bothy-updates.yml \
  'middlewares: [bothy-updates-strip, updates-deidentify, sso-operator, sso-errors]' \
  'middlewares: [bothy-updates-strip, updates-deidentify, sso-viewer, sso-errors]' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

mutant "the executor trusts the request's plan id" \
  apps/bothy-ops/updater/spool.py \
  'if p.get("id") != doc["planId"]:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

mutant "a request names a class the updater skips" \
  apps/bothy-ops/updater/spool.py \
  'if classes.get(comp.cls, comp.id) is None:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

mutant "a rollback edits a line it did not read" \
  apps/bothy-ops/updater/pins.py \
  'lines[pin.line - 1] != pin.text:' \
  'False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

# Step 7, the automatic channel: the unpause is the second route that asks the
# host for something, and the night job's gates are the only thing between a
# merged patch and an unattended deploy.
mutant "the unpause is gated on viewer" \
  edge/dynamic/bothy-updates.yml \
  'rule: "Path(`/-/api/updates/unpause`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-operator, sso-errors]' \
  'rule: "Path(`/-/api/updates/unpause`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-viewer, sso-errors]' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

# 2026-10-06, the two asks. The first two rows are the gates. The next two are the
# HOST's copies of a refusal bothy-ops also makes - the copies that hold when the
# asking process is the thing that is wrong. The last two are the wiring, and the
# `entries()` one is the row this set exists for: removing an ask kind from
# OTHER_KINDS reads as tidying up, and the update loop then deletes every ask as
# junk, so both controls go quiet with no error anywhere.
mutant "check-for-updates is gated on viewer" \
  edge/dynamic/bothy-updates.yml \
  'rule: "Path(`/-/api/updates/discover`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-operator, sso-errors]' \
  'rule: "Path(`/-/api/updates/discover`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-viewer, sso-errors]' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

mutant "the night-job button is gated on viewer" \
  edge/dynamic/bothy-updates.yml \
  'rule: "Path(`/-/api/updates/autorun`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-operator, sso-errors]' \
  'rule: "Path(`/-/api/updates/autorun`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-viewer, sso-errors]' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

mutant "the host stops rate-limiting discovery" \
  apps/bothy-ops/updater/asks.py \
  'if age is not None and age < updates.DISCOVER_MIN_SECONDS:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_asks.py

mutant "an ask may name the night job as its asker" \
  apps/bothy-ops/updater/asks.py \
  'if not isinstance(who, str) or not 0 < len(who) <= 200 or who == updates.AUTO_ACTOR:' \
  'if not isinstance(who, str) or not 0 < len(who) <= 200:' \
  -- python3 apps/bothy-ops/checks/test_asks.py

mutant "the drain loop stops claiming discoveries" \
  apps/bothy-ops/updater/executor.py \
  '            _hook(cfg, "asks", "drain_discover")' \
  '' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

mutant "an ask kind is removed as junk by the update loop" \
  apps/bothy-ops/updater/spool.py \
  'OTHER_KINDS = (UNPAUSE_FILE, DISCOVER_FILE, AUTORUN_FILE)' \
  'OTHER_KINDS = (UNPAUSE_FILE,)' \
  -- python3 apps/bothy-ops/checks/test_asks.py

# 2026-10-09, the re-check at the end of a drain. The bug these guard is the one
# the owner photographed: a job applied, refused or rolled back, nothing looked at
# the box again until the six-hourly timer, and the page drew an Update button the
# host was certain to refuse. Each row is an inversion of one sentence of that fix,
# and each is anchored on an executable line, not a comment - the checks strip
# comments, so a comment anchor is a silent no-op.
mutant "a drain that did work never looks again" \
  apps/bothy-ops/updater/executor.py \
  '        if done and rediscover:' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

mutant "the re-check runs once per job, not per run" \
  apps/bothy-ops/updater/executor.py \
  '            _auto_hook(cfg, "sync_pauses")
            done += 1' \
  '            _auto_hook(cfg, "sync_pauses")
            done += 1
            log(_rediscover(cfg))' \
  -- python3 apps/bothy-ops/checks/test_updater.py

mutant "a re-check that failed is recorded as ok" \
  apps/bothy-ops/updater/asks.py \
  '    _audit(cfg, "-", "-", "rediscover", "ok" if rc == 0 else "failed", f"{took}ms {detail}")' \
  '    _audit(cfg, "-", "-", "rediscover", "ok", f"{took}ms {detail}")' \
  -- python3 apps/bothy-ops/checks/test_updater.py

# The read half. Without it the host fix is right and the SCREEN is still wrong:
# the page reloads when the job turns terminal, which is before the re-check lands.
mutant "a plan the job already used is offered again" \
  apps/bothy-ops/updates.py \
  '        if cid in unlooked:' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/api_updates.py

mutant "the re-check window is measured the wrong way round" \
  apps/bothy-ops/updates.py \
  '        if not ended or (since is not None and ended <= since):' \
  '        if not ended or (since is not None and ended >= since):' \
  -- python3 apps/bothy-ops/checks/api_updates.py

mutant "a touched member leaves its group offering Apply" \
  apps/bothy-ops/updates.py \
  '        if g["deployable"] and unlooked.intersection(g["candidates"]):' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/api_updates.py

echo
echo "── the Apply button that could never work (2026-10-11) ─────────────"
# `just up-auth` is one `docker compose up`, so applying keycloak alone is refused
# by executor.compose_scope while oauth2-proxy (class `boundary`) and
# keycloak-db-init (a pin of `postgres`) are behind. The host refused it from the
# first press; the ROW drew Apply anyway, so the owner pressed it three times. Each
# row below is one half of the host saying so BEFORE the click.

mutant "a blocker with no plan of its own stops counting" \
  apps/bothy-ops/updates.py \
  '            if mp and mp.get("deployable"):' \
  '            if True:' \
  -- python3 apps/bothy-ops/checks/api_updates.py

# Drift is what makes a service LEFT OVER by the recipe. Without it every mate the
# updater cannot move blocks forever, including one already in sync - which would
# take the button off a row that can legitimately act.
mutant "a blocker already in sync still blocks" \
  apps/bothy-ops/updates.py \
  '            if not (md and (md["drift"] or md["configDrift"])):' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/api_updates.py

# The join is the compose FILE, because the scope rule is about the compose
# PROJECT: `postgres` is applied by `just up-data` and still owns
# `auth/compose.yml:keycloak-db-init`. Join on the recipe and that blocker vanishes
# - which is the half of the owner's refusal a recipe join would have missed.
mutant "the blocker join keys on the service, not the file" \
  apps/bothy-ops/updates.py \
  '            by_file.setdefault(f, []).append(c.id)' \
  '            by_file.setdefault(name, []).append(c.id)' \
  -- python3 apps/bothy-ops/checks/api_updates.py

# The read half. Without it the host is right and the SCREEN still offers the
# press. No web check asserts a button's ABSENCE, so wiring_updates.py holds it.
mutant "the action cell draws Apply on a blocked row" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '  if (!p || !p.deployable || !canAct || (r.blockedBy?.length ?? 0) > 0) {' \
  '  if (!p || !p.deployable || !canAct) {' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

# And a row with no button and no reason is the 2026-10-07 defect again: the
# product states what must happen and offers no way to do it.
mutant "a blocked row loses the reason it cannot act" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '      {p?.deployable && (r.blockedBy?.length ?? 0) > 0 && (' \
  '      {false && (' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

mutant "a missed night is caught up at boot" \
  host/systemd/bothy-updater-auto.timer \
  'Persistent=false' \
  'Persistent=true' \
  -- python3 apps/bothy-ops/checks/wiring_auto.py

mutant "the night job ignores a failed backup" \
  apps/bothy-ops/updater/auto.py \
  'if props.get("Result") != "success" or props.get("ExecMainStatus") != "0":' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_auto.py

mutant "the night job ignores a pause" \
  apps/bothy-ops/updater/auto.py \
  'if cid in st["paused"]:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_auto.py

# `plant` replaces the FIRST occurrence, and this line appears in all five write
# handlers, so each anchor carries enough of its own handler to be unique. It was
# NOT, until 2026-10-07: the group writer was added above request_update() and
# silently took the mutation, leaving request_update's check intact and this row
# passing with nothing broken - the decorative-check failure this file exists for.
mutant "bothy-ops may write as the night job" \
  apps/bothy-ops/updates.py \
  'if flat(who) == AUTO_ACTOR:
        # The night job'"'"'s name (updater/auto.py).' \
  'if False:
        # The night job'"'"'s name (updater/auto.py).' \
  -- python3 apps/bothy-ops/checks/api_updates_apply.py

mutant "bothy-ops may ask for a GROUP as the night job" \
  apps/bothy-ops/updates.py \
  'if flat(who) == AUTO_ACTOR:
        raise Refused(f"{AUTO_ACTOR!r} is the automatic channel'"'"'s name, not a person'"'"'s", status=403)
    doc = _read_group(gid)' \
  'if False:
        raise Refused(f"{AUTO_ACTOR!r} is the automatic channel'"'"'s name, not a person'"'"'s", status=403)
    doc = _read_group(gid)' \
  -- python3 apps/bothy-ops/checks/api_updates_apply.py

echo
echo "── one allowlisted compose value (2026-10-11) ──────────────────────"
# This is the first power in BothyBox where a VALUE from the browser reaches a file
# on the host. SECURITY.md rule 8 says what bounds it, and every bound is one
# line of code; each row below removes exactly one, as a well-meaning
# simplification would. Every anchor is an EXECUTABLE line unique to its own
# function - the checks strip comments, so a comment anchor is a silent no-op,
# and `plant()` replaces the FIRST match, so a short recurring line is a hostage
# to file order.

# ── the catalog: what the allowlist may never be allowed to say ──
# A row cannot both offer an Edit button and state why it has none. catalog.toml's
# [configmap_reasons] header records the Kubernetes tier getting exactly this
# wrong on the first draft, where an `SSO_.*` wildcard swallowed an editable key.
mutant "a key may be editable AND say why it cannot be" \
  apps/bothy-ops/updates.py \
  '            if hit is not None:' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# One of four independent refusals a secret meets, and the only one that holds
# whatever any pattern says.
mutant "a credential-shaped key name is allowlistable" \
  apps/bothy-ops/updates.py \
  '            if _SECRETISH.fullmatch(key):' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# The socket-proxy ACL and edge/dynamic/, locked by FILE so that no component,
# class or pattern can reach them. CONTAINERS=0 is what makes POST=1 safe.
mutant "a locked file becomes allowlistable" \
  apps/bothy-ops/updates.py \
  '            if rel in CONFIG_DENY_FILES or any(rel.startswith(p) for p in CONFIG_DENY_PREFIXES):' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# The order-of-magnitude rule in its generic form: without this, `[0-9]+` is a
# legal pattern and a retention of 100000000000 days is a legal value.
mutant "a pattern stops being bounded at all" \
  apps/bothy-ops/updates.py \
  '        if rx.fullmatch(bad):' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# The catch-all answers for everything no named category claims. Declared
# anywhere but last it answers for the named ones too, and every locked row then
# shows the vaguest sentence in the table.
mutant "the catch-all reason may be declared anywhere" \
  apps/bothy-ops/updates.py \
  '    if not out[-1].catch_all:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# ── the plan ──
# [config_keys]' second hard-won rule: a pattern that refuses the RUNNING value
# draws an Edit button on a row that no value can satisfy, which is worse than
# not allowlisting the key. Enforced at plan time so it is a sentence, not a dead
# control.
mutant "a pattern that refuses the live value still draws an Edit button" \
  apps/bothy-ops/updater/configvalue.py \
  '    bad = value_ok(ck, site.value)
    if bad:' \
  '    bad = value_ok(ck, site.value)
    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# ── the host, which trusts bothy-ops for nothing ──
# THE bound on the one field of any spool request that is not a lookup key. This
# is the copy that holds when bothy-ops is the thing that is wrong, and it reads
# the pattern out of the HOST's catalog rather than out of the request.
mutant "the host stops re-checking the value against its own pattern" \
  apps/bothy-ops/updater/spool.py \
  '    bad = configvalue.value_ok(ck, doc["value"])' \
  '    bad = ""' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

mutant "the night job may ask for a config value" \
  apps/bothy-ops/updater/spool.py \
  '    if doc.get("requestedBy") == updates.AUTO_ACTOR:
        raise Invalid("a config value is never automatic:' \
  '    if False:
        raise Invalid("a config value is never automatic:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# A row's identity is (service, key), not key. A component may pin two services
# that set the same key - Keycloak pins `keycloak` and `keycloak-init`, which
# share four - and by key alone the locked row shadows the editable one. This was
# a real bug, found by writing the check rather than by reading the code.
mutant "a config row is looked up by key alone" \
  apps/bothy-ops/updater/configvalue.py \
  '        if isinstance(r, dict) and r.get("key") == key and r.get("service") == service:' \
  '        if isinstance(r, dict) and r.get("key") == key:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

mutant "the executor trusts the request's config plan id" \
  apps/bothy-ops/updater/executor.py \
  '            if fresh_c["id"] != cp.get("id"):' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# ── the splice, which is the whole reason a comment survives a write ──
#
# THE THREE ASSERTIONS ON THE RESULT. None is reachable by a value the guard at
# the top of splice() accepts, so each is reached with a WRONG SPAN - the one
# fault that guard cannot see. A fourth assertion (every value in the file
# compared structurally, as yamlpatch does) was written and REMOVED: for a
# one-line splice it cannot fire independently of these, this harness found that
# its row could not fail, and composeenv.py's header records the reasoning so
# nobody re-adds it.
mutant "the splice stops checking the span wrote where the key is" \
  apps/bothy-ops/updater/composeenv.py \
  '    if got.value != value:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

mutant "the splice stops checking the span is on the line it recorded" \
  apps/bothy-ops/updater/composeenv.py \
  '    if got.line != site.line:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

mutant "the splice stops asserting it changed one line and only that one" \
  apps/bothy-ops/updater/composeenv.py \
  '    if len(b_lines) != len(a_lines) or not set(differing) <= {site.line - 1}:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# A `${...}` pointer is where every secret in these compose files lives, and
# writing a literal over it hard-codes one box's answer and stops `.env` being
# read for that key at all.
mutant "a .env pointer becomes spliceable" \
  apps/bothy-ops/updater/composeenv.py \
  '    if "${" in value or "$(" in value:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# A quoted scalar's SOURCE is longer than its value, so splicing at
# start + len(value) eats the closing quote and leaves a file that does not parse.
#
# The anchor reads composeenv.QUOTES rather than the literal, and the constant
# exists for that: the literal carries a single AND a double quote, which no
# single-quoted shell argument can express, so this row reported ERROR - "could
# not apply the mutation" - and proved nothing at all until 2026-10-11.
mutant "a quoted scalar becomes spliceable" \
  apps/bothy-ops/updater/composeenv.py \
  '    if value[0] in QUOTES or value[-1] in QUOTES:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# pins.replace()'s rule, for a different kind of line: between reading a value
# and writing it, somebody may have edited the file in Files.
mutant "the write no longer checks the line still reads what was read" \
  apps/bothy-ops/updater/composeenv.py \
  '    if site.text != expect_text:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# ── the revert, which is the whole design ──
# The value written back is the OLD one. Written back as the NEW one the revert is
# a no-op that reports success, which is the worst of the available failures: the
# page says `rolled_back` over a box still running the value that broke it.
mutant "the revert writes the value that failed back again" \
  apps/bothy-ops/updater/configvalue.py \
  '                             self._line_now(), self.value, self.old)' \
  '                             self._line_now(), self.value, self.value)' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# The flag that tells the revert there is anything to put back. Never set, the
# revert says "the file was never written" over a file that was.
mutant "the revert believes the file was never written" \
  apps/bothy-ops/updater/configvalue.py \
  '        self.edited = True' \
  '        self.edited = False' \
  -- python3 apps/bothy-ops/checks/test_config_values.py

# ── the HTTP surface ──
# A locked row is a key name and a sentence. 14 of this repository's environment
# names are `${...}` pointers into the gitignored `.env`, and the source text of
# one names the variable and its fallback - and this answer goes to a `viewer`.
mutant "a locked config row serves its value" \
  apps/bothy-ops/updates.py \
  '        locked = {**out, "editable": False,' \
  '        locked = {**out, "editable": False, "value": r.get("value"),' \
  -- python3 apps/bothy-ops/checks/api_updates_config.py

mutant "bothy-ops stops matching the value against the pattern" \
  apps/bothy-ops/updates.py \
  '    if not re.fullmatch(ck.pattern, value):' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/api_updates_config.py

# The allowlist consulted by COMPONENT instead of by key: every key of a
# component that has one editable key becomes editable, under that key's pattern.
mutant "the allowlist is consulted by component, not by key" \
  apps/bothy-ops/updates.py \
  '    ck = CATALOG.config_keys.get(f"{cid}.{key}")' \
  '    ck = next((k for k in CATALOG.config_keys.values() if k.component == cid), None)' \
  -- python3 apps/bothy-ops/checks/api_updates_config.py

mutant "bothy-ops may write a config request as the night job" \
  apps/bothy-ops/updates.py \
  '    if flat(who) == AUTO_ACTOR:
        # No channel chooses a config value' \
  '    if False:
        # No channel chooses a config value' \
  -- python3 apps/bothy-ops/checks/api_updates_config.py

echo
echo "── what BothyBox will deploy of itself (step 6) ───────────────────────"
# BothyBox updating itself moves the checkout and restarts the UI that asked. What
# keeps it to reviewed code is four refusals in the plan and one fact about where
# the updater runs. Each row removes one, as a "why is it refusing?" fix would.
mutant "BothyBox deploys a release CI did not pass" \
  apps/bothy-ops/updater/owncode.py \
  'if not ci.get("green"):' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_owncode.py

mutant "BothyBox deploys a tag that is not on main" \
  apps/bothy-ops/updater/owncode.py \
  '    rc, _ = git(cfg.repo, "merge-base", "--is-ancestor", sha, "refs/remotes/origin/main")
    if rc != 0:' \
  '    rc, _ = git(cfg.repo, "merge-base", "--is-ancestor", sha, "refs/remotes/origin/main")
    if False:' \
  -- python3 apps/bothy-ops/checks/test_owncode.py

mutant "BothyBox moves (and may reset) a dirty checkout" \
  apps/bothy-ops/updater/owncode.py \
  'if rc != 0 or dirty:' \
  'if rc != 0:' \
  -- python3 apps/bothy-ops/checks/test_owncode.py

mutant "the updater runs from the checkout it moves" \
  host/systemd/bothy-updater.service \
  '/.local/lib/bothy-updater/current/apps/bothy-ops' \
  '/stacks/apps/bothy-ops' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

echo
echo "── the cluster add-ons and the Postgres major (step 8) ─────────────"
# The cluster class acts with the operator's kubeconfig on a NAMED context and
# never as a ServiceAccount (rule 6); the Postgres major is never a click, never
# the night job, and never onto the old or an empty volume. Each row removes one.
mutant "the cluster class acts as a ServiceAccount (bothy-ops' token)" \
  apps/bothy-ops/updater/k8s.py \
  'if user.startswith("system:serviceaccount:"):' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_step8.py

mutant "a kubectl argv relies on the current context" \
  apps/bothy-ops/updater/k8s.py \
  'argv = ["kubectl", "--context", _ctx(cfg), f"--request-timeout={REQUEST_TIMEOUT}"]' \
  'argv = ["kubectl", f"--request-timeout={REQUEST_TIMEOUT}"]' \
  -- python3 apps/bothy-ops/checks/test_step8.py

mutant "a Postgres major runs on the OLD volume" \
  apps/bothy-ops/updater/pgmajor.py \
  'if new_key == old_key:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_step8.py

mutant "the executor runs a Postgres major without a note" \
  apps/bothy-ops/updater/spool.py \
  'if p.get("requiresNote") and not (isinstance(doc.get("note"), str) and doc["note"].strip()):' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_step8.py

mutant "the night job may run a Postgres major" \
  apps/bothy-ops/updater/pgmajor.py \
  'if doc.get("requestedBy") == "auto":' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_step8.py

mutant "bothy-ops queues a Postgres major without a note" \
  apps/bothy-ops/updates.py \
  '    if p["requiresNote"]:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/api_updates_apply.py

mutant "up-data starts Postgres on an empty new volume" \
  scripts/pg-volume-guard.sh \
  '[ -z "$others" ] && exit 0' \
  'exit 0' \
  -- python3 apps/bothy-ops/checks/test_step8.py

echo
echo "── applying a whole recipe at once, without loosening the rule ─────"
# The group exists because `just up-monitoring` is ONE `docker compose up`, so a
# project with two merged pins waiting can never be applied one component at a
# time - the scope check, rightly, refuses both. Every row here is a way the group
# could become a hole in that check instead of the action it is missing.

mutant "the group is the LOOSEST of its members, not the strictest" \
  apps/bothy-ops/updater/groups.py \
  'confirm = "type-name" if (one_way or worst == "major") else "click"' \
  'confirm = "click"' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the group stops checking the scope of its union" \
  apps/bothy-ops/updater/groups.py \
  'others = [s for s in pj["want"] if s not in mine and pj["have"].get(s) != pj["want"][s]]' \
  'others = []' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "one component counts as a group" \
  apps/bothy-ops/updater/groups.py \
  'MIN_MEMBERS = 2' \
  'MIN_MEMBERS = 1' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the auth boundary joins a compose group" \
  apps/bothy-ops/updater/groups.py \
  'GROUP_CLASSES = frozenset({"stateless", "timeseries", "app-db"})' \
  'GROUP_CLASSES = frozenset({"stateless", "timeseries", "app-db", "boundary"})' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "a helm chart or a manifest joins a compose group" \
  apps/bothy-ops/updater/groups.py \
  'if c.cls in GROUP_CLASSES and c.source == "image":' \
  'if c.cls in GROUP_CLASSES or c.source != "image":' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the group pulls before it has snapshotted every member" \
  apps/bothy-ops/updater/groups.py \
  '            self.step("snapshot", self.snapshot)
            self.step("pull", lambda: self.pull(pulled))' \
  '            self.step("pull", lambda: self.pull(pulled))
            self.step("snapshot", self.snapshot)' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "a group rollback keeps the members that worked" \
  apps/bothy-ops/updater/groups.py \
  '            for x in self.execs:
                for q in x.pins:' \
  '            for x in self.execs[:1]:
                for q in x.pins:' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the night job may ask for a group" \
  apps/bothy-ops/updater/spool.py \
  'if doc.get("requestedBy") == updates.AUTO_ACTOR:' \
  'if False:' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the two request shapes are told apart by a key, not by kind" \
  apps/bothy-ops/updater/spool.py \
  'return isinstance(doc, dict) and doc.get("kind") == GROUP_KIND' \
  'return False' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "a rolled-back group leaves its auto members free for tonight" \
  apps/bothy-ops/updater/auto.py \
  'for cid in ([e.get("component")] + [m for m in ms if isinstance(m, str)]):' \
  'for cid in [e.get("component")]:' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "the scope refusal goes back to naming a shell" \
  apps/bothy-ops/updater/executor.py \
  'instead=groups.instead(self.comp, self.cfg))' \
  'instead=None)' \
  -- python3 apps/bothy-ops/checks/test_groups.py

mutant "bothy-ops queues a group with a click when a member is one-way" \
  apps/bothy-ops/updates.py \
  '        if confirm != gid:' \
  '        if False:' \
  -- python3 apps/bothy-ops/checks/api_updates_apply.py

mutant "a group ask gets a router of its own" \
  edge/dynamic/bothy-updates.yml \
  '    bothy-updates-autorun:' \
  '    bothy-updates-apply-group:
      rule: "Path(`/-/api/updates/apply-group`) && Method(`POST`)"
      entryPoints: [web]
      priority: 110
      service: bothy-updates
      middlewares: [bothy-updates-strip, updates-deidentify, sso-operator, sso-errors]

    bothy-updates-autorun:' \
  -- python3 apps/bothy-ops/checks/wiring_updates.py

echo
echo "── the box saying when it runs config main no longer declares ───────"
# The failure this guards is TWO TRUE SENTENCES that together lie. Grafana ran the
# image `main` pins and a merged compose configuration `main` no longer declares,
# and the product said `drift: None` and `nothing to deploy: grafana runs what
# main pins` - the first because drift classified on image identity alone, the
# second because the image matched. Nothing anywhere said the box was running
# configuration that is not in the repository (2026-10-08).
#
# Every row here is a way that could become quiet again. Note the anchors: the
# config comparison and the drift loop test the same two things one method apart,
# so the condition is a NAMED local - `plant()` replaces the first match, and two
# identical lines in one file make a mutation a hostage to method order.

mutant "discovery stops asking whether the config changed" \
  apps/bothy-ops/discover_updates.py \
  'e["configDrift"] = self.config_drift(c, refs, e)' \
  'e["configDrift"] = None' \
  -- python3 apps/bothy-ops/checks/test_discover_updates.py

mutant "config drift becomes a louder copy of image drift" \
  apps/bothy-ops/discover_updates.py \
  'image_explains_it = bool(r.get("image")) and not same_image(r["image"], ref)' \
  'image_explains_it = False' \
  -- python3 apps/bothy-ops/checks/test_discover_updates.py

mutant "the merged config is rendered once per component, not per project" \
  apps/bothy-ops/discover_updates.py \
  'if name not in self._by_project:' \
  'if True:' \
  -- python3 apps/bothy-ops/checks/test_discover_updates.py

mutant "a project that could not be READ is reported as drift" \
  apps/bothy-ops/discover_updates.py \
  'note(f"the merged compose configuration could not be compared: {err}")' \
  'said.append(f"the merged compose configuration could not be compared: {err}")' \
  -- python3 apps/bothy-ops/checks/test_discover_updates.py

mutant "the config-drift metric is exported as always zero" \
  apps/bothy-ops/discover_updates.py \
  'lines += [f'"'"'bothy_update_config_drift{{component="{cid}"}} {1 if comps[cid].get("configDrift") else 0}'"'"'' \
  'lines += [f'"'"'bothy_update_config_drift{{component="{cid}"}} 0'"'"'' \
  -- python3 apps/bothy-ops/checks/test_discover_updates.py

mutant "bothy-ops drops config drift from what it serves" \
  apps/bothy-ops/updates.py \
  '        "configDrift": _s(d.get("configDrift"), 300),' \
  '        "configDrift": None,' \
  -- python3 apps/bothy-ops/checks/api_updates.py

mutant "the summary stops counting config drift" \
  apps/bothy-ops/updates.py \
  '        "configDrift": sum(1 for r in rows if r["discovered"] and r["discovered"]["configDrift"]),' \
  '        "configDrift": 0,' \
  -- python3 apps/bothy-ops/checks/api_updates.py

mutant "the refusal collapses back into 'nothing to deploy'" \
  apps/bothy-ops/updater/plans.py \
  '            if isinstance(e.get("configDrift"), str) and e["configDrift"]:' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

# THE REFUSAL THIS WHOLE AREA RESTS ON, and nothing proved it could fail until
# now (added 2026-10-11, while deciding NOT to make `boundary` deployable).
# `updates.load_catalog()` refuses `auto` on the auth boundary in its own clause,
# BEFORE the generic AUTO_CLASSES test, so that the refusal survives anyone
# widening AUTO_CLASSES. Delete the clause and a boundary component is still
# refused - by the generic test, with the generic sentence - which is why the
# check keys on the WORDS: losing them loses the reason, and the reason is the
# only thing that tells a reader this was a decision rather than an omission.
mutant "the auth boundary loses its own refusal of \`auto\`" \
  apps/bothy-ops/updates.py \
  '            if cls == "boundary":' \
  '            if False:' \
  -- python3 apps/bothy-ops/checks/test_updates_catalog.py

mutant "the config-only refusal grows past the cap that cuts its end off" \
  apps/bothy-ops/updater/plans.py \
  'image pins only, so this one is by hand, after a backup")' \
  'image pins only, so this one is by hand, after a backup. The version it pins, the version it runs and the digest behind both are in the row above this one.")' \
  -- python3 apps/bothy-ops/checks/test_updates_catalog.py

mutant "a dirty pin file stops saying how far it reaches" \
  apps/bothy-ops/updater/plans.py \
  'reach = f", which refuses the plan for all {len(also)} components pinned in it" if len(also) > 1 else ""' \
  'reach = ""' \
  -- python3 apps/bothy-ops/checks/test_updater.py

mutant "a config-only leftover goes back to relaying 'nothing to deploy'" \
  apps/bothy-ops/updater/groups.py \
  "            said.append(f\"{s} ({c.id}: {shorts.get(c.id) or refusals.get(c.id) or 'no deployable plan'})\")" \
  "            said.append(f\"{s} ({c.id}: {refusals.get(c.id) or 'no deployable plan'})\")" \
  -- python3 apps/bothy-ops/checks/test_groups.py

# cadvisor ran the pinned tag without the pin's digest, was called "a downgrade",
# and took the whole of `just up-monitoring` out of the updater's reach.
mutant "a repin of the same bytes is refused as a downgrade again" \
  apps/bothy-ops/updater/plans.py \
  '    if level is None and repinned:' \
  '    if False:' \
  -- python3 apps/bothy-ops/checks/test_updater.py

# `config --hash` over the files is not what `up` labels a service that has an
# env_file with, so grafana read as "would be recreated" for ever.
mutant "the config hash is taken from the files, not the rendered configuration" \
  apps/bothy-ops/updater/hostio.py \
  '"config", "--hash", "*"], env=env, cwd=repo, stdin=rendered)' \
  '"config", "--hash", "*"], env=env, cwd=repo)' \
  -- python3 apps/bothy-ops/checks/test_groups.py

echo
echo "── the shell layer macOS has to parse ──────────────────────────────"
# bash 4 syntax is a PARSE error on the bash 3.2 macOS ships: the script does not
# run at all, and the error names a line that looks fine.
#
# THE PAYLOAD IS ASSEMBLED, NOT WRITTEN OUT, and that is not fussiness. Spelled
# literally, `${PATH,,}` here is itself bash 4 syntax on a non-comment line, so
# bash32.sh flagged THIS FILE the first time it ran - the same self-matching
# regex this repo has already been bitten by once. The alternative was to exempt
# mutants.sh from the scan, which would mean the one file guaranteed to contain
# bash 4 syntax is the one file never checked for it. Split across a variable,
# the pattern exists at runtime and not in the source.
BASH4_SUFFIX=',,'
mutant "bash 4 syntax creeps back in" \
  scripts/doctor.sh \
  'set -uo pipefail' \
  'set -uo pipefail
mutant_lower="${PATH'"$BASH4_SUFFIX"'}"' \
  -- bash scripts/checks/bash32.sh

# There was a second row here, planting the same line in scripts/bothy - the bash
# CLI, which had no extension and so proved bash32.sh selects by SHEBANG, not by
# suffix. #543 retired that CLI; no extensionless script is left in bash32.sh's
# scope to plant in, so the row went with it. The shebang finder stays, for the
# next one.

echo
echo "── what \`curl | sh\` would actually install ─────────────────────────"
# scripts/install.sh (scripts/bothy.sh until #543) pins a release: its version,
# the commit its tag names, and the sha256 of its checksums.txt. The commit id is
# a THIRD copy of what VERSION and the git tag already say, and the way it goes
# wrong is a stale or mistyped constant that nothing in the tree looks wrong next
# to: the pin is left behind at an old release and every install silently
# succeeds with the wrong code.
#
# ANCHORED ON THE ASSIGNMENT, NOT ON THE VALUE, and that is the whole reason
# this row does not need editing at every release. A mutation whose anchor is
# `…="25d6ef4…"` stops applying the day the pin is bumped, and `plant` then
# reports "anchor not found" - which reads as the harness being broken rather
# than as a row that has rotted. Prefixing a digit models the realistic slip
# (one character in a forty-character constant) and applies to whatever the pin
# happens to be.
mutant "the installer's pinned sha drifts" \
  scripts/install.sh \
  'BOTHY_PIN_SHA="' \
  'BOTHY_PIN_SHA="0' \
  -- bash scripts/checks/installer-pin.sh

# The OLD name, scripts/bothy.sh, is a stub that forwards to install.sh (#543).
# A pin copied back into it is a second pin the release procedure never moves.
mutant "the old installer name grows a pin of its own" \
  scripts/bothy.sh \
  'set -u
' \
  'set -u
BOTHY_PIN_VERSION="v0.0.1"
' \
  -- bash scripts/checks/installer-pin.sh

echo
echo "── every mode installs from its release (#536) ─────────────────────"
# scripts/checks/release-modes.sh joins three files that nothing else joins:
# stack/modes.yml (which modes exist), cli/internal/install/stack/images.json
# (what each mode and each addable module needs, generated from modes.yml) and
# the release manifest (release.yml's own images + the compose pins). One row
# per way the join breaks: a mode's own image leaves the publish list; an
# opt-in module needs an image no release carries (what `bothy module add`
# would answer with "run update first", forever); a mode is declared that the
# generated list does not cover.
mutant "a mode's own image leaves the release's publish list" \
  .github/workflows/release.yml \
  '- image: bothy-files' \
  '- image: bothy-filez' \
  -- bash scripts/checks/release-modes.sh

mutant "an addable module needs an image no release carries" \
  cli/internal/install/stack/images.json \
  '"image_key": "node-exporter"' \
  '"image_key": "node-exporter-unpublished"' \
  -- bash scripts/checks/release-modes.sh

mutant "a mode is declared that the release check does not cover" \
  stack/modes.yml \
  $'modes:\n  mini:' \
  $'modes:\n  uncovered:\n    title: Uncovered\n  mini:' \
  -- bash scripts/checks/release-modes.sh

echo
echo "── what the app shows while it is waiting ──────────────────────────"
# Four rows, one per fault found on 2026-09-23, each anchored on REAL MARKUP
# rather than on a comment. A check that strips comments - and this one does,
# first thing - will happily "pass" a mutation planted in prose, and a no-op
# mutation makes a decorative check look vigilant.

# 1. The plate is what gives the loader a clear area over a skeleton. Make it
#    translucent and the orb is back on the grey bars with a blur over them,
#    which is the original defect wearing the fix's name. Decision 4 also
#    reserves translucent material for the top bar and the palette.
mutant "the loader's plate goes translucent" \
  apps/bothy-web/web/src/components/ui/Loader.css \
  '.ui-loader-plate {
  background: var(--surface-4);' \
  '.ui-loader-plate {
  background: color-mix(in oklab, var(--surface-4) 70%, transparent);
  backdrop-filter: blur(12px);' \
  -- "${WEB_CHECKS[@]}"

# 2. The Skeleton is the one Loader in the app that is laid OVER content, so it
#    is the one call site that must pass `plate`. Dropping the prop restores the
#    exact screenshot this batch started from.
mutant "the skeleton's loader loses its plate" \
  apps/bothy-web/web/src/components/states.tsx \
  'label={label} plate className="skel-orb"' \
  'label={label} className="skel-orb"' \
  -- "${WEB_CHECKS[@]}"

# 3. The defect itself: the Control landing standing under the Overview's
#    skeleton - a status line and chip rows reserved for a page that is a health
#    strip over a card grid. Nothing in the tree related a page to its shape
#    until the register in checks/loading-states.mjs, which is why this went
#    unnoticed through a whole design batch.
mutant "a page is pointed at another page's skeleton" \
  apps/bothy-web/web/src/pages/control/ControlHome.tsx \
  '<Skeleton variant="control"' \
  '<Skeleton variant="overview"' \
  -- "${WEB_CHECKS[@]}"

# 4. The quick-links strip inventing a link to a port nothing listens on. The
#    port index is built from the compose files and skips anything behind a
#    `profiles:` key - `prometheus` is still IN monitoring/compose.yml under
#    `legacy-prometheus`, so a check that merely grepped the repo for 9090 would
#    have called this link fine.
mutant "a fallback link points at a retired service" \
  apps/bothy-web/web/src/pages/Overview.tsx \
  "{ key: 'victoriametrics', label: 'Metrics', port: 8428 }," \
  "{ key: 'prometheus', label: 'Prometheus', port: 9090 }," \
  -- "${WEB_CHECKS[@]}"

echo
echo "── what the page does NOT wait for ─────────────────────────────────"
# 2026-10-11. The disk measurement (/-/api/docker/system/df) was the fifth member
# of loadAll's allSettled, which made its 8s budget a FIRST-PAINT budget - and
# api.ts said so in capitals, as the reason the budget could not be generous:
#
#   "allSettled waits for all five, and `data` starts empty, so this call gates
#    FIRST PAINT - a long budget here would mean the whole page waits on the one
#    request the comment below calls least critical."
#
# Then the call outgrew 8s on a box that had merely got bigger (a 41.6 GB
# minikube volume holding 31 GB of dead build cache), and the Overview told its
# owner "Volume sizes could not be read". Eight rows, one per property of the
# fix, each anchored on an EXECUTABLE line unique to its own function - the check
# strips comments first, so prose is a no-op, and `plant()` replaces the first
# match, so a short recurring anchor is a hostage to file order.

# 1. The measurement back inside the gate. This is the shape of the original
#    design, not a straw man: one more getJSON in the allSettled, and the page is
#    grey until the slowest of five answers instead of the slowest of four.
mutant "the disk measurement rejoins the first paint" \
  apps/bothy-web/web/src/lib/api.ts \
  "      getJSON<Container[]>('/-/api/docker/containers/json?all=1', ac.signal)," \
  "      getJSON<Container[]>('/-/api/docker/containers/json?all=1', ac.signal),
      getJSON<SystemDf>('/-/api/docker/system/df', ac.signal)," \
  -- "${WEB_CHECKS[@]}"

# 2. The budget shrinks back to a first-paint-sized number. 8s was ~4.7x the 1.7s
#    this call measured when the number was chosen, and 1.7x the 4.6s it measures
#    now - the whole point of moving it out of the gate is that the budget stops
#    being a number anybody has to be clever about.
mutant "the generous budget goes back to 8s" \
  apps/bothy-web/web/src/lib/df.ts \
  'export const DF_TIMEOUT = 30_000;' \
  'export const DF_TIMEOUT = 8000;' \
  -- "${WEB_CHECKS[@]}"

# 3. The cadence quickens to the discovery poll's. This is the 2026-10-07
#    incident exactly: a /system/df every 10s kept dockerd busy, every container
#    healthcheck on this box runs through `docker exec` on that same daemon, and
#    Traefik went unhealthy four times in a row while routing perfectly.
mutant "the measurement joins the ten-second loop" \
  apps/bothy-web/web/src/lib/df.ts \
  'export const DF_EVERY = 120_000;' \
  'export const DF_EVERY = 10_000;' \
  -- "${WEB_CHECKS[@]}"

# 4. A measurement per alt-tab. The tempting one-word change: the visibility
#    handler measures instead of asking whether a measurement is DUE. On a page
#    that lives in a background tab for days this is a new poll by the back door,
#    paced by how often somebody looks at the window.
mutant "becoming visible measures instead of asking" \
  apps/bothy-web/web/src/lib/data.tsx \
  'const onVisible = () => { if (!document.hidden) pulse(); };' \
  'const onVisible = () => { if (!document.hidden) run(); };' \
  -- "${WEB_CHECKS[@]}"

# 5. THE DECISION lib/df.ts exists to hold: a failed attempt keeps the last good
#    measurement, and the panel draws it with its age. Clearing it is what turns a
#    slow daemon into an empty panel - which is the state the owner reported.
mutant "a failed attempt throws away the last good answer" \
  apps/bothy-web/web/src/lib/df.ts \
  "  ...s, phase: 'failed', attemptedAt: now, failure," \
  "  ...s, phase: 'failed', value: null, at: null, attemptedAt: now, failure," \
  -- "${WEB_CHECKS[@]}"

# 6. A state that says nothing. "Its failure is nearly silent by design" is how
#    the budget came to be outgrown unnoticed for days, so every state owes a
#    sentence about where its numbers came from - including the one where there
#    are none yet.
mutant "a state stops saying where its numbers came from" \
  apps/bothy-web/web/src/lib/df.ts \
  "provenance: 'never measured', canMeasure: true," \
  "provenance: '', canMeasure: true," \
  -- "${WEB_CHECKS[@]}"

# 7. One sentence for every failure - the second half of the reported bug. The
#    panel printed "the daemon did not answer in time" for a timeout, an HTTP 500
#    and a dead proxy alike, so the one state that tells you what to go and look
#    at told you something that was only sometimes true.
mutant "an HTTP 500 is reported as a timeout" \
  apps/bothy-web/web/src/lib/df.ts \
  "  if (typeof o.status === 'number') return { kind: 'status', status: o.status };" \
  "  if (typeof o.status === 'number') return { kind: 'timeout', afterMs: budgetMs };" \
  -- "${WEB_CHECKS[@]}"

# 8. THE BUG ITSELF, replanted: "No persistent volumes." reached before the panel
#    has asked whether it has a measurement at all. diskVolumes() returns [] for
#    a null df, so on a box with fourteen volumes holding 2.1 GB this printed a
#    confident statement of something the page did not know.
mutant "an unmeasured box is declared to have no volumes" \
  apps/bothy-web/web/src/pages/Overview.tsx \
  '  if (!report.hasNumbers) {' \
  '  if (!rows.length && !orphanRows.length) return <p className="ov-uicol-empty">No persistent volumes.</p>;
  if (!report.hasNumbers) {' \
  -- "${WEB_CHECKS[@]}"

# 9. And the same silence one file over: the system page summarised four states
#    as " · sizes unavailable", which is true of three of them and useless in all
#    four.
mutant "the system page goes back to one phrase for four states" \
  apps/bothy-web/web/src/pages/ProjectDetail.tsx \
  'Data <span className="sub">{fmtBytes(totalBytes)} · {disk.provenance}</span>' \
  'Data <span className="sub">{fmtBytes(totalBytes)}{df ? "" : " · sizes unavailable"}</span>' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── the two statuses that are allowed to be quiet ───────────────────"
# `done` and `dormant` exist to STOP the page shouting, which makes every one of
# them a way to hush something real. Each row below is the precise inversion of a
# rule the classifier states, and each is anchored on the executable line rather
# than on the comment above it - a mutation planted in a comment applies cleanly,
# changes nothing, and reports the check as decorative when the check is fine.
# That no-op has already cost this repo a run.
#
# `done` needs a DECLARATION. Drop it and every clean exit on the box is a
# success story, prometheus and promtail included.
mutant "done is inferred from exit 0 alone" \
  apps/bothy-web/web/src/lib/discover.ts \
  "      if (code === 0 && ctx.oneShot) return 'done';" \
  "      if (code === 0) return 'done';" \
  -- "${WEB_CHECKS[@]}"

# `dormant` needs BOTH halves. Without the sibling test, age alone reaches
# prometheus - parked on purpose six days ago, and parked for good reason.
mutant "dormant forgets to ask about siblings" \
  apps/bothy-web/web/src/lib/discover.ts \
  '      if (ago != null && ago >= DORMANT_AFTER_SECONDS && ctx.projectAlive === false) {' \
  '      if (ago != null && ctx.projectAlive === false) {' \
  -- "${WEB_CHECKS[@]}"

# Without the age test, every container in a switched-off project is history the
# moment the last sibling stops - including the one that crashed on the way out,
# thirty seconds ago.
mutant "dormant forgets to ask how old it is" \
  apps/bothy-web/web/src/lib/discover.ts \
  '      if (ago != null && ago >= DORMANT_AFTER_SECONDS && ctx.projectAlive === false) {' \
  '      if (ago != null && ago >= 0 && ctx.projectAlive === false) {' \
  -- "${WEB_CHECKS[@]}"

# The threshold itself. A day is still "a while ago" to a reader and is nowhere
# near a fortnight, which is the whole argument in the constant's comment.
mutant "the fortnight becomes a day" \
  apps/bothy-web/web/src/lib/discover.ts \
  'export const DORMANT_AFTER_SECONDS = 14 * 86_400;' \
  'export const DORMANT_AFTER_SECONDS = 1 * 86_400;' \
  -- "${WEB_CHECKS[@]}"

# THE RULE THAT MUST NOT WEAKEN, planted as the tempting version of it: "it
# exited non-zero in a project where nothing is running, so it probably does not
# matter". A crash five minutes ago is an alarm whatever owns it.
mutant "a crash in a dead project is quietly filed as history" \
  apps/bothy-web/web/src/lib/discover.ts \
  "      return code === 0 || code === 143 ? 'stopped' : 'down';" \
  "      return code === 0 || code === 143 ? 'stopped' : (ctx.projectAlive === false ? 'dormant' : 'down');" \
  -- "${WEB_CHECKS[@]}"

# Absence of evidence becoming evidence of absence, in one character. `undefined`
# means nobody resolved the fact; `!undefined` is true, so every caller that does
# not pass the whole-list facts would start producing dormant containers.
mutant "not knowing counts as abandoned" \
  apps/bothy-web/web/src/lib/discover.ts \
  '      if (ago != null && ago >= DORMANT_AFTER_SECONDS && ctx.projectAlive === false) {' \
  '      if (ago != null && ago >= DORMANT_AFTER_SECONDS && !ctx.projectAlive) {' \
  -- "${WEB_CHECKS[@]}"

# Every bare `docker run` container filed under one project. `thales-scc` is up
# and `mpeg-redis` has been dead six weeks; put them in the same bucket and the
# live one vouches for the dead one forever.
mutant "unlabelled containers all share one project" \
  apps/bothy-web/web/src/lib/discover.ts \
  "  return container.Labels?.['com.docker.compose.project'] || \`container:\${container.Id}\`;" \
  "  return container.Labels?.['com.docker.compose.project'] || 'unmanaged';" \
  -- "${WEB_CHECKS[@]}"

# A crash loop is a project being run right now, badly. Stop counting it as alive
# and the loop's siblings start going dormant around it.
mutant "a crash loop no longer keeps its project alive" \
  apps/bothy-web/web/src/lib/discover.ts \
  "    if (s === 'running' || s === 'restarting') out.add(projectKeyOf(c));" \
  "    if (s === 'running') out.add(projectKeyOf(c));" \
  -- "${WEB_CHECKS[@]}"

# The wire. statusOf() is pure and takes both facts as arguments, so every truth
# -table row passes whether or not merge() resolves them - which is exactly how
# the live section of run.sh printed a perfectly healthy table while reporting
# every dormant container on the box as `stopped`.
mutant "merge stops handing the classifier its whole-list facts" \
  apps/bothy-web/web/src/lib/discover.ts \
  '    status: statusOf(container, kind, { oneShot: completesOnPurpose, projectAlive }),' \
  '    status: statusOf(container, kind),' \
  -- "${WEB_CHECKS[@]}"

# The clock the threshold reads. A 0 where a null belongs reads as "it stopped
# just now" and keeps a six-week-old corpse out of `dormant` for good - the same
# shape as the parseUptime bug that put unparseable containers at the top of
# "recently started" as "0s ago".
mutant "an unreadable exit time becomes zero instead of null" \
  apps/bothy-web/web/src/lib/discover.ts \
  '  return m ? humanDurationSecs(m[1]) : null;' \
  '  return m ? humanDurationSecs(m[1]) ?? 0 : 0;' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── batch A: the footprint rule, on the pages that had not adopted it ─"
# Every row here is anchored on the DECLARATION, never on the comment above it.
# A mutation planted in prose applies cleanly, changes nothing, and reports a
# healthy check as decorative - a no-op this repo has paid for twice, and both
# of the checks these rows guard strip comments before they read anything.

# A1. The defect as it shipped: the counts are `auto`, so the `1fr` is the BAR,
# and in a 1320px column that is ~1100px of 8px ribbon for one ratio. Nothing
# about the page looks broken afterwards, which is why it survived two batches.
mutant "the health strip's bar spans the page again" \
  apps/bothy-web/web/src/pages/Overview.css \
  '  display: grid; grid-template-columns: auto minmax(7.5rem, 20rem);' \
  '  display: grid; grid-template-columns: auto minmax(7.5rem, 1fr);' \
  -- "${WEB_CHECKS[@]}"

# ...and the half of the cap that is not the cap. A grid stretches `auto` tracks
# and only `auto` tracks, so dropping this leaves the bar 20rem wide and pinned
# to the right edge: the same full-width line, drawn the other way round.
mutant "the capped bar drifts to the right edge" \
  apps/bothy-web/web/src/pages/Overview.css \
  '  justify-content: start;
  align-items: center; gap: var(--sp-4);' \
  '  align-items: center; gap: var(--sp-4);' \
  -- "${WEB_CHECKS[@]}"

# A2. A stored primary is read back as itself instead of being checked against
# the list this build draws. The preference then persists perfectly and reaches
# nothing: a renamed tile leaves a strip with a primary no tile matches, which
# looks exactly like the preference having been lost.
mutant "a stored primary tile is trusted unchecked" \
  apps/bothy-web/web/src/lib/prefs.ts \
  '    (typeof v === '"'"'string'"'"' && (allowed as readonly string[]).includes(v) ? (v as T) : null);' \
  '    (typeof v === '"'"'string'"'"' ? (v as T) : null);' \
  -- "${WEB_CHECKS[@]}"

# ...and the other end of the same wire: the list and the page disagreeing about
# an id. Nothing throws, nothing looks broken, and the pin simply never lights.
mutant "a quick-view tile id drifts from the one the strip renders" \
  apps/bothy-web/web/src/components/QuickView.tsx \
  '        id="net"' \
  '        id="eth"' \
  -- "${WEB_CHECKS[@]}"

# The toggle. Without the clear, "no primary" - the state every browser starts
# in - becomes unreachable the moment anybody presses anything.
mutant "the primary can be moved but never cleared" \
  apps/bothy-web/web/src/lib/prefs.ts \
  '  return current === id ? null : id;' \
  '  return id;' \
  -- "${WEB_CHECKS[@]}"

# A3. A third hand-rolled `.seg-toggle` appearing somewhere. That is the whole
# regression: the class still exists and still looks fine, so nothing is visibly
# wrong - a screen reader just hears N unrelated toggles again and the arrow keys
# do nothing. The registry's two survivors each have a stated reason; a third has
# to earn one.
mutant "a third hand-rolled .seg-toggle appears" \
  apps/bothy-web/web/src/pages/Overview.tsx \
  '    <div className="ov-ui">' \
  '    <div className="ov-ui seg-toggle">' \
  -- "${WEB_CHECKS[@]}"

# A4. The declaration that made the Control landing ragged, planted back. Every
# card sizes to its own content again: Needs attention ends ~260px down and
# Quick links ~530px beside it, and the row stops reading as a row.
mutant "the Control landing's cards size to their own content again" \
  apps/bothy-web/web/src/pages/control/controlHome.css \
  '  align-items: stretch; grid-auto-rows: var(--tile);' \
  '  align-items: start;' \
  -- "${WEB_CHECKS[@]}"

# The trap the Overview's own comment records: a cap INSIDE a tile fights the
# tile. `.ch-scroll` carried exactly this one before the tile arrived, which is
# why Needs attention was the only card that did not run away.
mutant "a max-height comes back inside a tile" \
  apps/bothy-web/web/src/pages/control/controlHome.css \
  '.ch-scroll { margin: 0 calc(var(--sp-4) * -1); padding: 0 var(--sp-4); }' \
  '.ch-scroll { max-height: calc(var(--sp-16) * 5); margin: 0 calc(var(--sp-4) * -1); padding: 0 var(--sp-4); }' \
  -- "${WEB_CHECKS[@]}"

# A second copy of the tile constant. Nothing looks broken and nothing throws:
# the two dashboards simply stop lining up with each other, which is how the two
# content widths came to disagree.
mutant "the tile unit is declared a second time, per page" \
  apps/bothy-web/web/src/pages/Overview.css \
  '.overview .ov-body {' \
  '.overview { --tile: 20rem; }
.overview .ov-body {' \
  -- "${WEB_CHECKS[@]}"

# A5. The bug exactly as it shipped: a gutter with a width and no height. The
# glyph then overflows it by a pixel each side and this app's two menus align
# their rows differently - nothing errors, nothing is obviously wrong, and it
# survived every design batch so far.
mutant "the menu gutter loses its height again" \
  apps/bothy-web/web/src/components/ui/Menu.css \
  '  width: var(--icon-sm); height: var(--icon-sm); color: var(--fg-subtle); }' \
  '  width: var(--icon-sm); color: var(--fg-subtle); }' \
  -- "${WEB_CHECKS[@]}"

# The other half: a size typed at a menu call site instead of MENU_ICON. This is
# the literal that was there (UserMenu passed "md" into a 14px gutter), planted
# somewhere else so the binding is what is being tested rather than one file.
mutant "a menu item types its own glyph size" \
  apps/bothy-web/web/src/pages/control/ClusterTabs.tsx \
  'icon: <SizedIcon icon={Icon} size={MENU_ICON} />' \
  'icon: <SizedIcon icon={Icon} size="md" />' \
  -- "${WEB_CHECKS[@]}"

# And an `.ico` box rendered by hand, which is how a container and its glyph got
# to be set independently in the first place.
mutant "an .ico container is rendered by hand again" \
  apps/bothy-web/web/src/components/ServiceRow.tsx \
  '          <IconBox size="sm">{(g) => <ServiceIcon node={node} size={g} />}</IconBox>' \
  '          <span className="ico sm"><ServiceIcon node={node} size="md" /></span>' \
  -- "${WEB_CHECKS[@]}"

# A6. An icon-only toggle with no accessible name. On screen it is identical -
# a chevron - and to a screen reader it is "button", which is the whole reason
# the plan said the actions must become icon buttons WITH a real name.
mutant "the row's disclosure toggle loses its name" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '            aria-label={open ? `Hide the detail for ${r.title}` : `Show the detail for ${r.title}`}
' \
  '' \
  -- "${WEB_CHECKS[@]}"

# ...and the pointer from the toggle to the region. ui/Disclosure keeps its
# region in the DOM while collapsed precisely so this resolves in the state a
# screen reader most needs it; without the attribute that costs nothing and buys
# nothing.
mutant "the toggle stops naming the region it opens" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '            aria-controls={bodyId}
' \
  '' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── one mark: two SVGs, a component, four rasters ───────────────────"
# The Cube is drawn in public/favicon.svg, copied into icon-maskable.svg and Brand.tsx, and rasterised into four
# PNGs. EVERY ANCHOR HERE IS MARKUP OR AN EXECUTABLE LINE, never a comment: the check strips comments first, so a
# comment anchor would change nothing and report a decorative check as working.
mutant "the component's lid leaves the favicon's" \
  apps/bothy-web/web/src/components/Brand.tsx \
  "const LID = 'M32 6L56 18L32 30L8 18Z';" \
  "const LID = 'M32 7L56 18L32 30L8 18Z';" \
  -- "${WEB_CHECKS[@]}"

mutant "the app icon is redrawn and the favicon is not" \
  apps/bothy-web/web/public/icon-maskable.svg \
  'd="M32 6L56 18L32 30L8 18Z"' \
  'd="M32 7L56 18L32 30L8 18Z"' \
  -- "${WEB_CHECKS[@]}"

# A second copy of the paths: a generator that re-declares the geometry is a second source of truth.
mutant "a generator starts carrying its own copy of the mark" \
  scripts/gen-icons.py \
  'JOBS = [' \
  'LID = "M32 6L56 18L32 30L8 18Z"

JOBS = [' \
  -- "${WEB_CHECKS[@]}"

# The raster half: the SVG changes and the committed PNGs do not.
mutant "the rasters stop matching the SVG they came from" \
  apps/bothy-web/web/public/icon-maskable.svg \
  'translate(6.4 6.4) scale(.8)' \
  'translate(12.8 12.8) scale(.6)' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── the dashboards keep to the data-visualisation standard ──────────"
# Four rules from docs/brand/patterns/dataviz.md, each one a defect this repo
# actually shipped and none of which produces an error, a warning or a visibly
# broken page. Every anchor below is a DATA line in a JSON or YAML file, which
# matters here: scripts/checks/dashboards.sh reads the files whole and strips
# nothing, but the habit this directory enforces is to anchor on something the
# check can actually see, and a comment would not be.
DASH_CHECK=(bash scripts/checks/dashboards.sh)

# What 110 panels of Node Exporter Full did: colour assigned by a series' INDEX,
# so filtering one mount out repaints every mount after it.
mutant "a panel colours series by rank again" \
  monitoring/dashboards/node-exporter-full.json \
  '"mode": "palette-classic-by-name"' \
  '"mode": "palette-classic"' \
  -- "${DASH_CHECK[@]}"

# What the Cadvisor import did to its CPU and both memory panels: a missing
# sample drawn as zero, which is a cliff that never happened, on exactly the
# panels somebody opens when a container is behaving oddly.
mutant "a missing sample is drawn as zero again" \
  monitoring/dashboards/cadvisor.json \
  '"nullPointMode": "null"' \
  '"nullPointMode": "null as zero"' \
  -- "${DASH_CHECK[@]}"

# What traefik.json did for a year: #4d9bff and #9fabbe, neither of them in
# docs/brand/reference/tokens.md. A near-token reads as deliberate and is
# invisible in one of the five themes.
mutant "an off-token hex lands in a dashboard" \
  monitoring/dashboards/traefik.json \
  '"fixedColor": "text"' \
  '"fixedColor": "#4d9bff"' \
  -- "${DASH_CHECK[@]}"

# The landing page, which is the one failure here with NO symptom: Grafana logs
# an unresolvable home-dashboard path and falls back to the stock Home page -
# which is precisely the state the setting was added to fix, so the fallback is
# indistinguishable from the bug.
mutant "the landing page points at nothing" \
  monitoring/compose.yml \
  'GF_USERS_DEFAULT_HOME_DASHBOARD_PATH: /var/lib/grafana/dashboards/box-health.json' \
  'GF_USERS_DEFAULT_HOME_DASHBOARD_PATH: /var/lib/grafana/dashboards/box-healht.json' \
  -- "${DASH_CHECK[@]}"

echo
echo "── D1/D2/D3: the sentence, the hint, and the slot that cannot move ──"
# Anchored on executable lines inside the FUNCTION each one is about, never on a
# comment: every check below strips comments before it reads anything, so a
# mutation planted in prose applies cleanly, changes nothing, and reports a
# healthy check as decorative. `plant()` also replaces only the FIRST occurrence
# of its anchor, so each anchor here is a line that appears once in the tree.

# D1. The defect exactly as the owner met it. The sentence and the per-component
# list were ONE string, every writer of a refusal caps a reason at 300 characters,
# and the cap landed mid-word: Settings > Updates said "...grafana: noth". Glue
# them back together and nothing errors - the page simply truncates a reason the
# host wrote perfectly well, which is the state that had the owner asking twice.
mutant "the group refusal glues its list back onto the sentence" \
  apps/bothy-ops/updater/groups.py \
  '                          f"something to apply; a group is for two or more (one is its own row)."[:300],
                          per=[{"component": cid, "reason": r} for cid, r in sorted(refusals.items())])' \
  '                          f"something to apply; a group is for two or more (one is its own row). "
                          + "; ".join(f"{cid}: {r}" for cid, r in sorted(refusals.items()))[:300])' \
  -- python3 apps/bothy-ops/checks/test_groups.py

# ...and the other end of the same wire. The host writes the list; bothy-ops has
# to let it through its allowlist, and dropping a field there is the quietest
# possible failure: the page renders, with nothing behind the hint.
mutant "bothy-ops drops the per-component half of a refusal" \
  apps/bothy-ops/updates.py \
  '                        "skipped": [{"component": s["component"], "reason": _s(s.get("reason"), 300) or ""}
                                    for s in (doc.get("skipped") or [])[:16]' \
  '                        "skipped": [{"component": s["component"], "reason": _s(s.get("reason"), 300) or ""}
                                    for s in []' \
  -- python3 apps/bothy-ops/checks/api_updates_apply.py

# ...and the group file itself. write_all is where the two halves are recorded,
# and a group that is NOT deployable is the state this box is in most of the time.
mutant "the group file records the sentence and forgets the list" \
  apps/bothy-ops/updater/groups.py \
  '                   "skipped": [{"component": s["component"], "reason": str(s["reason"])[:300]}
                               for s in getattr(e, "per", [])][:16],' \
  '                   "skipped": [],' \
  -- python3 apps/bothy-ops/checks/test_groups.py

# D2. Hover-only, which is the request misread. It looks identical on a desktop
# with a mouse and is unreachable by keyboard and on the owner's phone - the exact
# failure the brief called out as non-negotiable.
mutant "the hint stops opening on focus" \
  apps/bothy-web/web/src/components/ui/InfoHint.tsx \
  '          onFocus={show}' \
  '          onFocus={() => {}}' \
  -- "${WEB_CHECKS[@]}"

# A tap is eaten. pointerenter and click arrive in the same gesture on a touch
# screen, so honouring pointerenter for every pointer type opens the panel and
# then the click toggles it shut again: on a phone the hint does nothing at all,
# and on the desktop it is perfect. This is the defect that disqualified
# components/Tooltip.tsx for this job, planted back.
mutant "the hint honours hover for every pointer, so a tap closes it again" \
  apps/bothy-web/web/src/components/ui/InfoHint.tsx \
  '          onPointerEnter={(e) => { if (e.pointerType === '"'"'mouse'"'"') show(); }}' \
  '          onPointerEnter={() => show()}' \
  -- "${WEB_CHECKS[@]}"

# The accessible name. On screen it is identical - a 12px glyph - and to a screen
# reader it is "button", with no text beside it to recover from.
mutant 'a hint is named "more info" instead of what it reveals' \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  'label="Why a recipe is applied as a whole"' \
  'label="more info"' \
  -- "${WEB_CHECKS[@]}"

# Two hints with one name. A page of eight identical "Details" is one name as far
# as somebody tabbing through it is concerned, and it reads fine on screen.
mutant "two hints on one page share a name" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  'label="What Apply does, step by step"' \
  'label="How Update and Apply differ"' \
  -- "${WEB_CHECKS[@]}"

# A control inside a hint. Focus never enters the panel - that is what lets it be
# a description rather than a destination - so a link in there is unreachable by
# keyboard while looking completely normal to a mouse.
mutant "a hint holds a link nothing can reach" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '            <p>Discovery reads the pins and asks upstream. It pulls nothing and restarts nothing.</p>' \
  '            <p>Discovery reads the pins and asks upstream. <a href="/x">What it asks</a></p>' \
  -- "${WEB_CHECKS[@]}"

# THE D2 FAILURE MODE ITSELF: the hint is added and the paragraph is left where it
# was. Every individual diff looks like an improvement, the page gets busier one
# hint at a time, and the thing the owner actually asked for never happens.
mutant "a paragraph that moved behind a hint is left on the surface too" \
  apps/bothy-web/web/src/pages/settings/Updates.tsx \
  '      <p className="upd-legend">
        <b>Apply</b> makes this box run what <span className="mono">main</span> already pins.' \
  '      <p className="upd-legend">
        <b>Apply</b> makes this box run what <span className="mono">main</span> already pins. <b>Available</b>
        is what is newer <i>upstream</i>; to get that, merge its Dependabot PR first.' \
  -- "${WEB_CHECKS[@]}"

# ── what is happening, down the side of the page and in every corner ────────
#
# Rewritten 2026-10-08 with the thing it guards. The three rows these replace
# pinned `.upd-top`, a two-column grid whose LEFT cell was the Controls block -
# so they asserted "the right side" of a row and the owner had asked for the side
# of the PAGE. The no-shift half is restated unchanged, because it is the half
# that fails invisibly: nothing looks wrong until a job runs, which is the one
# moment nobody is taking screenshots.
#
# Every anchor below is an executable line unique to the function or rule it
# belongs to. `plant()` replaces the FIRST match, so a short recurring anchor is
# a hostage to file order - and a comment is not an anchor at all, because the
# checks strip comments before they look.

# THE JUMP, PUT STRAIGHT BACK. An absolutely positioned child contributes no
# height, which is the whole no-shift guarantee; in normal flow the card grows as
# its steps arrive and pushes every block below it down.
mutant "the activity card goes back into the page flow" \
  apps/bothy-web/web/src/components/UpdateActivity.css \
  '  position: absolute; inset: var(--sp-4) var(--sp-4) var(--sp-6);
  overflow-y: auto; overscroll-behavior: contain;' \
  '  overflow-y: auto; overscroll-behavior: contain;' \
  -- "${WEB_CHECKS[@]}"

# ...and the slot itself disappearing when nothing is running, which is the shape
# the jump had before: no rail, then a rail.
mutant "the activity slot is only drawn once a job exists" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  '          : <RestingJob last={d?.history?.[0] ?? null} />}' \
  '          : null}' \
  -- "${WEB_CHECKS[@]}"

# ...and the narrow case losing its reserved height, so the band grows from one
# line to a panel the moment a job starts - the same jump, on the device the owner
# actually reads this on.
mutant "below 1340px the reserved band sizes to its content" \
  apps/bothy-web/web/src/components/UpdateActivity.css \
  '    width: auto; height: var(--upd-rail-h);' \
  '    width: auto;' \
  -- "${WEB_CHECKS[@]}"

# THE RESERVE IS THE OTHER HALF, and it is on the PAGE rather than on the rail:
# without it the rail is a floating column over the content it was supposed to sit
# beside, and the blocks under it are unreadable exactly while a job runs.
mutant "the page stops reserving the rail's column" \
  apps/bothy-web/web/src/components/settings/settings.css \
  '  padding-right: calc(var(--upd-rail-w) + var(--sp-8));' \
  '  padding-right: var(--sp-8);' \
  -- "${WEB_CHECKS[@]}"

# ...and the rail's containing block moved back onto the SCROLLER, which is the
# bug the owner reported on 2026-10-09: an absolutely positioned child of a
# scroll container scrolls with its content, so the rail slid up and out of view
# on the way down the page - exactly when a running job is worth watching. The
# row that stood here mutated `.set-main`'s own rule and passed, because the
# check it ran against asserted the bug as the requirement. Both halves are
# planted now: the pane losing its position, and the scroller gaining one.
mutant "the rail is positioned against nothing, so it lands on the viewport" \
  apps/bothy-web/web/src/components/settings/settings.css \
  '.set-shell:has(.upd-rail) { position: relative; }' \
  '.set-shell:has(.upd-rail) { position: static; }' \
  -- "${WEB_CHECKS[@]}"

mutant "the scroller becomes the containing block again, and the rail scrolls away" \
  apps/bothy-web/web/src/components/settings/settings.css \
  '.set-shell:has(.upd-rail) { position: relative; }' \
  '.set-shell:has(.upd-rail) { position: relative; }
.set-shell .set-main:has(.upd-rail) { position: relative; }' \
  -- "${WEB_CHECKS[@]}"

# THE DOCK'S MOUNT POINT IS THE WHOLE POINT. RouteFade keeps two <main>s alive for
# ~120ms per navigation, so a live surface inside a page is duplicated and then
# unmounted every time you move - which looks perfect on the page that started the
# job and nowhere else. The shell is the only mount that survives a route change.
mutant "the activity dock is not mounted in the shell" \
  apps/bothy-web/web/src/components/AppShell.tsx \
  '      <UpdateActivityDock />' \
  '' \
  -- "${WEB_CHECKS[@]}"

# ...and the loop armed from the shell, which is a request on every app load for
# a tab that may never open Settings. Every read of the job route writes an audit
# line on the host; that is why the sidebar's behind count is TTL'd to 15 minutes.
mutant "something other than the Updates page arms the poll" \
  apps/bothy-web/web/src/components/AppShell.tsx \
  '      <UpdateActivityDock />' \
  '      <UpdateActivityDock />{adoptJob(rememberedJob())}' \
  -- "${WEB_CHECKS[@]}"

# THE RESUME'S TWO BOUNDS. Without the stored-id guard every tab that ever opens
# the app reads the job route on load, for nothing; without the seed it reads the
# same job twice on every reload. Both are audit lines on the host, which is the
# one cost this surface was told to respect.
mutant "the resume reads the job route with nothing to resume" \
  apps/bothy-web/web/src/lib/updates.ts \
  '  const id = rememberedJob();
  if (!id) return;' \
  "  const id = rememberedJob() ?? 'f'.repeat(32);" \
  -- "${WEB_CHECKS[@]}"

mutant "the resume re-reads the job it was just handed" \
  apps/bothy-web/web/src/lib/updates.ts \
  '  followJob(id, j);' \
  '  followJob(id);' \
  -- "${WEB_CHECKS[@]}"

# ...and a job that ended while the tab was away being raised in the corner on
# every reload until somebody dismisses it - a stale outcome following you round
# the app, which is the thing that makes a persistent surface feel like a toast.
mutant "a job that finished while the tab was away comes back as a dock" \
  apps/bothy-web/web/src/lib/updates.ts \
  '  if (feed.id || isTerminal(j.state)) return;' \
  '  if (feed.id) return;' \
  -- "${WEB_CHECKS[@]}"

# ...and the loop never stopping, which is an audit line every two seconds for as
# long as the tab is open, on a job that finished hours ago.
mutant "the job poll keeps running after the job is over" \
  apps/bothy-web/web/src/lib/updates.ts \
  '      again = !isTerminal(j.state);' \
  '      again = true;' \
  -- "${WEB_CHECKS[@]}"

# AN IDLE ORB IS A PERPETUAL LOOP FOR AN IDLE THING, which the brand forbids and
# the owner asked against in the same words ("nothing at all when idle").
mutant "the dock is drawn when nothing is running" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  '  if (!feed.id) return null;' \
  '  if (!feed.id && false) return null;' \
  -- "${WEB_CHECKS[@]}"

# ...and drawn on Settings > Updates as well, where the rail already is it: two
# surfaces for one job, and two live regions announcing it.
mutant "the dock is drawn on the page whose rail already is it" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  "  if (loc.pathname.startsWith('/settings/updates')) return null;" \
  '' \
  -- "${WEB_CHECKS[@]}"

# "HOVER ALONE IS NOT AN AFFORDANCE" - both halves of it. Without the focus
# handler a keyboard cannot open it at all; without the pointerType gate a touch
# tap is eaten by a hover that opens and shuts in the same gesture, which is the
# defect that disqualified components/Tooltip.tsx for the detail hint.
mutant "the dock no longer opens on focus" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  "        onFocus={(e) => { if (e.currentTarget.matches(':focus-visible')) setOpen(true); }}" \
  '        onFocus={() => {}}' \
  -- "${WEB_CHECKS[@]}"

# ...and the one that puts the tap-eaten defect back in a second costume: opening
# on EVERY focus, so a tap focuses the button, focus opens the panel, and the
# click's toggle shuts it again in the same gesture. Nothing happens on a phone,
# and nothing looks wrong on a desktop. Shipped once on the way to this commit,
# and found by the browser check rather than by reading it.
mutant "the dock opens on a pointer's focus as well as a keyboard's" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  "        onFocus={(e) => { if (e.currentTarget.matches(':focus-visible')) setOpen(true); }}" \
  '        onFocus={() => setOpen(true)}' \
  -- "${WEB_CHECKS[@]}"

# ...and the narrow page keeping a 21rem gutter for a rail that is now a band
# across the top: at 390px that leaves the content SIX PIXELS wide and every
# block below it is a vertical strip of single letters. One line, invisible in a
# diff, and also shipped once on the way here.
mutant "the narrow page still reserves the rail's column" \
  apps/bothy-web/web/src/components/settings/settings.css \
  '  .set-shell .set-body:has(> .upd-rail) { max-width: 1080px; padding-right: var(--sp-8); }' \
  '' \
  -- "${WEB_CHECKS[@]}"

mutant "hover opens the dock for a finger too" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  "        onPointerEnter={(e) => { if (e.pointerType === 'mouse') setOpen(true); }}" \
  '        onPointerEnter={() => setOpen(true)}' \
  -- "${WEB_CHECKS[@]}"

# ...and Escape, which has to close it AND put focus back where it came from.
mutant "Escape stops closing the dock" \
  apps/bothy-web/web/src/components/UpdateActivity.tsx \
  "    if (e.key !== 'Escape' || !open) return;" \
  '    if (!open) return;' \
  -- "${WEB_CHECKS[@]}"

# IT EXPANDS BY TRANSFORM, NOT BY SIZE. motion.md forbids animating width or
# height, and index.css records the exact bug: the top nav's label used to tween
# `max-width`, which relaid out the whole bar every frame and pushed its
# neighbour ~60px sideways under the pointer.
mutant "the dock's panel tweens its width open" \
  apps/bothy-web/web/src/components/UpdateActivity.css \
  '  transition: opacity var(--dur-fast) var(--ease), scale var(--dur) var(--spring),' \
  '  transition: width var(--dur) var(--ease), opacity var(--dur-fast) var(--ease), scale var(--dur) var(--spring),' \
  -- "${WEB_CHECKS[@]}"

# THE EIGHT PIXELS BETWEEN THE CIRCLE AND THE CARD. Without the bridge the
# pointer is over neither for part of the journey, the dock gets pointerleave,
# and the card shuts before the hand arrives - so a mouse can open it and never
# press anything in it. Nothing about that is visible in a screenshot.
mutant "the gap to the dock's panel stops being bridged" \
  apps/bothy-web/web/src/components/UpdateActivity.css \
  "  content: ''; position: absolute; left: 0; right: 0; top: 100%; height: var(--sp-2);" \
  "  content: ''; position: absolute; left: 0; right: 0; top: 100%; height: 0;" \
  -- "${WEB_CHECKS[@]}"

# AND THE ENTRANCE STARTS FROM A VISIBLE RESTING STATE. A panel whose default is
# `opacity: 0` is one that stays invisible forever the first time whatever was
# meant to turn it on does not run - the Reveal component's failure, which
# shipped a near-blank page twice (motion.md's dead ends).
mutant "the dock's panel rests at opacity 0" \
  apps/bothy-web/web/src/components/UpdateActivity.css \
  '  transform-origin: bottom right;' \
  '  opacity: 0; transform-origin: bottom right;' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── 1C: the Settings nav folds, and the default is not a constant ───"
# Thirteen sections in six groups that could not fold. Every failure below is
# silent on screen: a nav that opens everything looks like the nav we had, a nav
# that opens nothing looks like a nav with no current page, and a key that
# collides with SettingBlock's folds blocks on four pages with no error anywhere.

# THE RULE ITSELF. groupOpen() is the one place the default lives; make it a
# constant and the owner's complaint is back, with the preference still working
# perfectly underneath.
mutant "every group is open again, whatever page you are on" \
  apps/bothy-web/web/src/lib/prefs.ts \
  '  return typeof said === '"'"'boolean'"'"' ? said : id === active;' \
  '  return typeof said === '"'"'boolean'"'"' ? said : true;' \
  -- "${WEB_CHECKS[@]}"

# The canonicalisation. Writing an opinion that EQUALS the default is how the
# store silently fills up with non-choices - and then, because the default moves
# with the page, those non-choices start meaning something on the next page.
mutant "a group records an opinion that is only the default" \
  apps/bothy-web/web/src/lib/prefs.ts \
  '  if (want === (id === active)) delete next[id];' \
  '  if (false) delete next[id];' \
  -- "${WEB_CHECKS[@]}"

# Arriving clears a FOLD, never an opening. Flip the comparison and a group you
# folded once swallows every later arrival into it: the page changes, the
# breadcrumb changes, and the nav shows no "you are here" at all.
mutant "arriving clears the wrong opinion, so a fold swallows the page" \
  apps/bothy-web/web/src/lib/prefs.ts \
  '  if (active === null || stored[active] !== false) return stored;' \
  '  if (active === null || stored[active] === false) return stored;' \
  -- "${WEB_CHECKS[@]}"

# The hand-editable value, fed straight into aria-expanded and `inert`. A
# non-boolean through the parse is a group that is neither open nor shut.
mutant "a hand-edited group value is trusted unchecked" \
  apps/bothy-web/web/src/lib/prefs.ts \
  "typeof e[1] === 'boolean'" \
  "typeof e[1] !== 'undefined'" \
  -- "${WEB_CHECKS[@]}"

# THE KEY COLLISION, which is the expensive one. bothy-settings-nav-v1 is taken
# and holds BLOCK state despite its name; a nav value lands there as a list of
# collapsed blocks called `you`, `look`, `data`, and folds things on four pages.
mutant "the nav state moves into SettingBlock's key" \
  apps/bothy-web/web/src/lib/prefs.ts \
  "export const SETTINGS_GROUPS_KEY = 'bothy-settings-groups-v1';" \
  "export const SETTINGS_GROUPS_KEY = 'bothy-settings-nav-v1';" \
  -- "${WEB_CHECKS[@]}"

# ...and the key left out of the list of what this browser holds, which is the
# only place it can be seen or cleared.
mutant "a new key stops being listed as something this browser holds" \
  apps/bothy-web/web/src/lib/prefs.ts \
  "  { key: SETTINGS_GROUPS_KEY, what: 'Groups of the Settings menu you folded open or shut', resettable: true }," \
  '' \
  -- "${WEB_CHECKS[@]}"

mutant "the key loses its row and its Reset in Remembered layout" \
  apps/bothy-web/web/src/pages/settings/Layout.tsx \
  '      key: SETTINGS_GROUPS_KEY,' \
  "      key: 'bothy-settings-groups-v1'," \
  -- "${WEB_CHECKS[@]}"

# TWO COPIES, ONE STATE. Nav is rendered in the aside and in the drawer. Give one
# of them its own state and the two diverge the moment somebody uses a phone -
# which is the one width nobody screenshots.
mutant "the drawer's nav gets a copy of the state instead of the state" \
  apps/bothy-web/web/src/components/settings/SettingsShell.tsx \
  '<Nav {...nav} onNavigate={() => setDrawer(false)} />' \
  '<Nav groups={{}} activeGroup={null} onToggle={() => {}} onNavigate={() => setDrawer(false)} />' \
  -- "${WEB_CHECKS[@]}"

# ...and the ids they build. Both navs are in the DOM while the drawer is open,
# so a shared literal prefix makes every aria-controls name whichever region the
# browser finds first - the OTHER nav's.
mutant "both navs build their region ids off one literal prefix" \
  apps/bothy-web/web/src/components/settings/SettingsShell.tsx \
  '  const uid = useId();' \
  "  const uid = 'set-nav';" \
  -- "${WEB_CHECKS[@]}"

# The arrival guard. Without the ref the effect runs on every change of `groups`,
# so folding the group you are standing in is undone in the same frame: the
# toggle flips and springs straight back, and it reads as a broken control.
mutant "the arrival effect runs on every render and undoes the fold" \
  apps/bothy-web/web/src/components/settings/SettingsShell.tsx \
  '    if (arrived.current === activeGroup) return;
    arrived.current = activeGroup;
' \
  '' \
  -- "${WEB_CHECKS[@]}"

# The toggle stops naming the region it opens. ui/Disclosure keeps that region in
# the DOM while shut precisely so this resolves in the state a screen reader most
# needs it; on screen the two are identical.
mutant "the group toggle stops naming the region it opens" \
  apps/bothy-web/web/src/components/settings/SettingsShell.tsx \
  '              aria-expanded={open} aria-controls={panelId}' \
  '              aria-expanded={open}' \
  -- "${WEB_CHECKS[@]}"

# The fold itself, animated in the wrong stylesheet. grid-template-rows is
# permitted in ui/Disclosure.css and nowhere else, because that is the one place
# the browser resolves it without a layout pass per frame per group below it.
mutant "the nav fold animates a layout property in settings.css" \
  apps/bothy-web/web/src/components/settings/settings.css \
  '.set-nav-list .set-nav-items {' \
  '.set-nav-list .set-nav-items { transition: grid-template-rows var(--dur) var(--ease);' \
  -- "${WEB_CHECKS[@]}"

# ── where an alert goes, and whether it arrives (2026-10-11) ────────────────
# Built because this box had been failing to deliver every alert email for days
# with nothing on screen saying so. Each row below is a way that page could go
# back to being reassuring and wrong.

# THE HONESTY ROW, and the most important one here. Grafana logs a notification
# FAILURE at its default level and no success at all, so "no failures" is the
# absence of bad news, not a delivery receipt. Paint it green and the page
# reports a box that cannot send mail as a box that can.
mutant "the page paints no-failures as a success" \
  apps/bothy-web/web/src/pages/settings/Notifications.tsx \
  "  'no-failures': { status: 'unknown', head: 'Grafana tried, and recorded no failure.' }," \
  "  'no-failures': { status: 'up', head: 'Alert email is working.' }," \
  -- "${WEB_CHECKS[@]}"

# ...and the same lie told one layer down, by collapsing the three-valued verdict
# into two. `idle` and `no-failures` are different facts: nothing fired, versus
# something fired and no failure was recorded.
mutant "the verdict collapses from three values to two" \
  apps/bothy-web/web/src/lib/notifications.ts \
  "  const verdict: DeliveryVerdict = failures > 0 ? 'failing' : attempts > 0 ? 'no-failures' : 'idle';" \
  "  const verdict: DeliveryVerdict = failures > 0 ? 'failing' : 'idle';" \
  -- "${WEB_CHECKS[@]}"

# The DOUBLE escaping. Grafana quotes the SMTP reply inside its own quoted err=
# value, so a newline arrives as a doubled backslash-n. Matching one backslash
# leaves the other, and the remedy renders with a stray slash mid-sentence.
mutant "the SMTP error is unescaped one backslash at a time" \
  apps/bothy-web/web/src/lib/notifications.ts \
  '.replace(/\\+n/g,' \
  '.replace(/\\n/g,' \
  -- "${WEB_CHECKS[@]}"

# The recipient in contactpoints.yml is $ALERT_EMAIL_TO - a VARIABLE Grafana
# substitutes at start-up. Stop recognising it and the page prints the literal
# string as though it were an inbox somebody could write to.
mutant "an unexpanded env reference is printed as if it were an address" \
  apps/bothy-web/web/src/lib/notifications.ts \
  '  return value != null && /^\$\{?[A-Z_][A-Z0-9_]*\}?$/.test(value.trim());' \
  '  return false;' \
  -- "${WEB_CHECKS[@]}"

# THE REAL FILES. These parsers are regexes over YAML, so a reshaped file does
# not throw - it returns an empty list, and the page says "this box has no
# contact point", which is wrong and entirely plausible. The check parses the
# committed files for exactly this reason; this row proves it would notice.
mutant "contactpoints.yml is reshaped and the parser quietly returns nothing" \
  monitoring/provisioning/alerting/contactpoints.yml \
  "      - uid: email_default" \
  "      - id: email_default" \
  -- "${WEB_CHECKS[@]}"

# A route pointing at a contact point that does not exist is the quietest break
# in the whole chain: Grafana provisions it happily and the alert goes nowhere.
mutant "a notification policy routes to a contact point that does not exist" \
  monitoring/provisioning/alerting/policies.yml \
  "    receiver: email
    group_by:" \
  "    receiver: emial
    group_by:" \
  -- "${WEB_CHECKS[@]}"

# ── the two traps in checks/settings.mjs (2026-10-11) ───────────────────────
# Both of these were live, and both would have been paid for by whoever added the
# NEXT settings section rather than by whoever wrote the hole.

# TRAP 1. The registry allows `[a-z-]+` in a section id; this parser read
# `([a-z]+)`. So `api-tokens` registers, routes, and renders - and then fails an
# assertion three lines down that says "routes.tsx serves exactly the registry's
# sections", naming neither the regex nor the hyphen. The regex is exercised on a
# synthetic hyphenated line BECAUSE no real id carries a hyphen yet: without that
# self-test this mutation would pass every assertion in the file.
mutant "the routes.tsx parser stops reading a hyphenated section id" \
  apps/bothy-web/checks/settings.mjs \
  'const ROUTED_RE = /^\s{2}([a-z-]+): ([A-Z]\w+Settings),$/gm;' \
  'const ROUTED_RE = /^\s{2}([a-z]+): ([A-Z]\w+Settings),$/gm;' \
  -- "${WEB_CHECKS[@]}"

# TRAP 2, both of its edit sites. icons.tsx ends in `ICONS[name] ?? Info`, so an
# icon name that does not resolve draws the Info glyph - the one "About & health"
# already wears. Two identical icons in the nav looks deliberate, and nothing
# said otherwise until this check existed.
mutant "a section names an icon nobody registered" \
  apps/bothy-web/web/src/lib/settings-index.ts \
  "group: 'operations', icon: 'activity'," \
  "group: 'operations', icon: 'activityy'," \
  -- "${WEB_CHECKS[@]}"

mutant "the icon table loses the entry a section asks for" \
  apps/bothy-web/web/src/components/settings/icons.tsx \
  '  activity: Activity,
' \
  '' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── the release waits for proof about the exact commit ──────────────"
# scripts/release-decision.sh is what release.yml asks before tagging. Each row
# is a way that rule has been, or could quietly become, "tag it anyway".
RELEASE_CHECK=(bash scripts/checks/release-decision.sh)

# A skipped or cancelled run is evidence of nothing. Count one as a pass and a
# commit whose install never ran gets tagged - the defect this rule replaced.
mutant "a skipped run counts as success" \
  scripts/release-decision.sh \
  'if [ "$conclusion" != success ]; then' \
  'if [ "$conclusion" != success ] && [ "$conclusion" != skipped ]; then' \
  -- "${RELEASE_CHECK[@]}"

# Block beats wait. Reversed, a red install hides behind a slower upgrade.
mutant "a failure hides behind a running workflow" \
  scripts/release-decision.sh \
  'if [ -n "$blocks" ]; then
  echo "block:$blocks"
elif [ -n "$waits" ]; then
  echo "wait:$waits"' \
  'if [ -n "$waits" ]; then
  echo "wait:$waits"
elif [ -n "$blocks" ]; then
  echo "block:$blocks"' \
  -- "${RELEASE_CHECK[@]}"

# A caller that forgot to ask about one workflow must not read as all-green.
mutant "a required workflow nobody asked about" \
  scripts/release-decision.sh \
  '*) echo "release-decision: no evidence line for $wf" >&2; exit 2 ;;' \
  '*) ;;' \
  -- "${RELEASE_CHECK[@]}"

# An unknown status is not "probably fine".
mutant "an unknown status passes" \
  scripts/release-decision.sh \
  '      blocks="$blocks $wf=status:$status"' \
  '      :' \
  -- "${RELEASE_CHECK[@]}"

echo
echo "── a failure artifact holds no secret, or holds nothing ────────────"
# scripts/redact-logs.py runs before install and upgrade upload their logs from
# a public repository. Its refusal was decorative once already.
REDACT_CHECK=(bash scripts/checks/redact-logs.sh)

# The original bug's shape: refuse, but leave the logs where the upload finds them.
mutant "a refusal leaves the logs in place" \
  scripts/redact-logs.py \
  '    for p in list(logdir.iterdir()) if logdir.is_dir() else []:' \
  '    for p in []:' \
  -- "${REDACT_CHECK[@]}"

# "The redaction ran" is not "the secret is gone".
mutant "the redaction is never verified" \
  scripts/redact-logs.py \
  '    if leaked:
        refuse(' \
  '    if False:
        refuse(' \
  -- "${REDACT_CHECK[@]}"

# Shortest first leaves a fragment of a longer secret around a placeholder.
mutant "secrets are replaced shortest first" \
  scripts/redact-logs.py \
  'key=lambda kv: -len(kv[1]))' \
  'key=lambda kv: len(kv[1]))' \
  -- "${REDACT_CHECK[@]}"

# The unanchored regex that read 37 "keys" of prose out of a comment.
mutant "the key list is read from a comment" \
  scripts/redact-logs.py \
  '    if len(keys) < MIN_KEYS or not all(re.fullmatch(r"[A-Z][A-Z0-9_]*", k) for k in keys):' \
  '    if not keys:' \
  -- "${REDACT_CHECK[@]}"

echo
echo "── a pull request skips only what it cannot reach ──────────────────"
# scripts/ci-changes.sh picks the rows above that a PR runs, and whether a PR
# is documentation only. Each row is a way it could skip something it must not.
CHANGES_CHECK=(bash scripts/checks/ci-changes.sh)

mutant "markdown inside an app counts as documentation" \
  scripts/ci-changes.sh \
  '    apps/*) return 1 ;;
    docs/*' \
  '    docs/*' \
  -- "${CHANGES_CHECK[@]}"

mutant "the last path of an unterminated list is dropped" \
  scripts/ci-changes.sh \
  'while IFS= read -r p || [ -n "$p" ]; do' \
  'while IFS= read -r p; do' \
  -- "${CHANGES_CHECK[@]}"

mutant "editing mutants.sh no longer runs every row" \
  scripts/ci-changes.sh \
  'scripts/checks/mutants.sh|scripts/ci-changes.sh|' \
  'scripts/ci-changes.sh|' \
  -- "${CHANGES_CHECK[@]}"

# The prefix trap asDir's row is about, in a second place.
mutant "an app's prefix loses its trailing slash" \
  scripts/ci-changes.sh \
  'app="apps/${app%%/*}/"' \
  'app="apps/${app%%/*}"' \
  -- "${CHANGES_CHECK[@]}"

mutant "an empty change list selects no row" \
  scripts/ci-changes.sh \
  '[ -n "$changed" ] || return 0' \
  '[ -n "$changed" ] || return 1' \
  -- "${CHANGES_CHECK[@]}"

mutant "a checkout that is not a merge is diffed anyway" \
  scripts/ci-changes.sh \
  "git rev-parse -q --verify 'HEAD^2' >/dev/null 2>&1 || return 3" \
  ':' \
  -- "${CHANGES_CHECK[@]}"

echo
echo "── bothy-settings: the store library (docs/plans/settings-store.md) ──"
# Each row runs ONE test file through the harness (`--only`), so a row costs a few
# seconds rather than the whole suite. The first run builds apps/bothy-settings/.venv.
S=apps/bothy-settings

# Record s5: the associated data binds a value to its module and key, so a ciphertext
# copied onto another row fails to open instead of silently answering as that row.
# Dropping the module from the AAD is the "swapped row" attack the tests must refuse.
mutant "the value AAD stops binding the module" \
  $S/bothy_settings/crypto.py \
  'b"bothy/v1/value\x00" + store_id + b"\x00" + module.encode() + b"\x00" + key.encode()' \
  'b"bothy/v1/value\x00" + store_id + b"\x00" + b"\x00" + key.encode()' \
  -- bash $S/checks/run.sh --only test_primitives

# GCM is catastrophic under a repeated (key, nonce): the guard exists so a broken or
# patched random source is a refusal and not a quiet break. Disabling the comparison
# is the exact failure it is there for.
mutant "the nonce-reuse guard stops comparing" \
  $S/bothy_settings/crypto.py \
  'if n in self._seen:' \
  'if False:' \
  -- bash $S/checks/run.sh --only test_primitives

# The key file is the one thing that decrypts a copy of the store. A group- or
# world-readable one must be refused, not used with a warning.
mutant "a group-readable key file is accepted" \
  $S/bothy_settings/keyfile.py \
  '        if st.st_mode & 0o077:
            raise KeyFileModeError(f"{path} has mode' \
  '        if False:
            raise KeyFileModeError(f"{path} has mode' \
  -- bash $S/checks/run.sh --only test_primitives

# Record s6.1: the key DIRECTORY is 0700 and ours. A readable or group-writable one lets
# another user see where the key is, or rename it away and plant their own.
mutant "a key directory open to group or other is accepted" \
  $S/bothy_settings/keyfile.py \
  '    if st.st_mode & 0o077:
        raise KeyFileModeError(f"key directory' \
  '    if False:
        raise KeyFileModeError(f"key directory' \
  -- bash $S/checks/run.sh --only test_primitives

# A second hard link keeps the key alive after it is "deleted".
mutant "a key file with a second hard link is accepted" \
  $S/bothy_settings/keyfile.py \
  'if st.st_nlink != 1:' \
  'if False:' \
  -- bash $S/checks/run.sh --only test_primitives

# A tampered row must be an AuthFailure whatever length its nonce has; AESGCM alone raises
# ValueError for lengths outside 8..128.
mutant "open_ stops checking the nonce length" \
  $S/bothy_settings/crypto.py \
  ' or len(nonce) != NONCE_LEN' \
  '' \
  -- bash $S/checks/run.sh --only test_primitives

# A rolled-back change must leave no log line: the log is what an operator trusts
# about what happened. Logging at the moment of the audit append, rather than after
# COMMIT, writes a line for a change the database then refused.
mutant "an audit line is logged before the commit" \
  $S/bothy_settings/store.py \
  '        self._pending_log.append(rec)' \
  '        auditlog.emit(rec)' \
  -- bash $S/checks/run.sh --only test_leaks

# The independent copy of the audit trail must not depend on the host configuring logging.
mutant "the audit line needs the host to configure logging" \
  $S/bothy_settings/auditlog.py \
  '    if not logger.hasHandlers():' \
  '    if False:' \
  -- bash $S/checks/run.sh --only test_logging

# DEK rotation that keeps the old DEK is a rotation in name only: a leaked DEK stays good.
mutant "DEK rotation reuses the old DEK" \
  $S/bothy_settings/store.py \
  '                dek = crypto.new_key()
                nonce, ct = crypto.seal(dek, raw,' \
  '                dek = crypto.open_(kek, bytes(r["wrap_nonce"]), bytes(r["wrapped_dek"]), crypto.aad_wrap(self._store_id, r["module"], r["key"], r["kek_id"]))
                nonce, ct = crypto.seal(dek, raw,' \
  -- bash $S/checks/run.sh --only test_hardening

# Restore checks everything it can BEFORE touching the live store: the audit chain...
mutant "restore stops verifying the backup's audit chain" \
  $S/bothy_settings/store.py \
  '        if not v.ok:
            raise RestoreError(f"the backup' \
  '        if False:
            raise RestoreError(f"the backup' \
  -- bash $S/checks/run.sh --only test_hardening

# ...and that the store keys inside it unwrap (a file that hashes right but cannot be opened).
mutant "restore stops unwrapping the backup's audit key" \
  $S/bothy_settings/store.py \
  '            audit_key = _unwrap_store_key(kek, kek_id, store_id, "audit_key", _meta(src, "store_key.audit_key"))' \
  '            audit_key = b"\x00" * 32' \
  -- bash $S/checks/run.sh --only test_hardening

# The old -wal must not survive the swap: a WAL replayed onto a different database is corruption.
mutant "restore keeps the old -wal" \
  $S/bothy_settings/store.py \
  '        for ext in ("-wal", "-shm"):  # whatever is left belongs to the OLD file' \
  '        for ext in ():  # whatever is left belongs to the OLD file' \
  -- bash $S/checks/run.sh --only test_hardening

# The audit trail is append-only, and its head is what makes the END of it count.
mutant "the audit-update trigger is gone" \
  $S/bothy_settings/schema.py \
  'CREATE TRIGGER audit_no_update BEFORE UPDATE ON audit' \
  'CREATE TRIGGER audit_no_update BEFORE UPDATE OF zz ON audit' \
  -- bash $S/checks/run.sh --only test_store

mutant "the audit-delete trigger is gone" \
  $S/bothy_settings/schema.py \
  'CREATE TRIGGER audit_no_delete BEFORE DELETE ON audit' \
  'CREATE TRIGGER audit_no_delete BEFORE DELETE ON audit WHEN 0' \
  -- bash $S/checks/run.sh --only test_store

mutant "the audit head stops being compared to the chain's end" \
  $S/bothy_settings/audit.py \
  '    elif head_id != last_id or not hmac.compare_digest(head_mac, prev_mac):' \
  '    elif False:' \
  -- bash $S/checks/run.sh --only test_hardening

mutant "an emptied audit table passes with a non-empty head" \
  $S/bothy_settings/audit.py \
  '        if head_id != 0:' \
  '        if False:' \
  -- bash $S/checks/run.sh --only test_hardening

# delete-then-put must keep counting, or a stale if_version overwrites a value it never saw.
mutant "a delete resets the version counter" \
  $S/bothy_settings/store.py \
  '    n = max(current, floor) + 1' \
  '    n = current + 1' \
  -- bash $S/checks/run.sh --only test_hardening

# One bad row must not abort an export (record s13.2).
mutant "one unreadable row aborts the export" \
  $S/bothy_settings/store.py \
  '                except (DecryptError, WrongKeyError):
                    self._read_denied(r["module"], r["key"], actor, surface)
                    bad.append(f"{r['"'"'module'"'"']}.{r['"'"'key'"'"']}")
                    continue' \
  '                except (DecryptError, WrongKeyError):
                    self._read_denied(r["module"], r["key"], actor, surface)
                    raise' \
  -- bash $S/checks/run.sh --only test_hardening

# A state path with %, # or ? must be opened as itself.
mutant "a read-only URI is built from the unquoted path" \
  $S/bothy_settings/store.py \
  '    return Path(os.path.abspath(path)).as_uri() + "?mode=ro"' \
  '    return f"file:{os.path.abspath(path)}?mode=ro"' \
  -- bash $S/checks/run.sh --only test_hardening

# Restore must check the backup against its .sha256 BEFORE touching anything.
mutant "restore stops checking the backup's hash" \
  $S/bothy_settings/store.py \
  'if hashlib.sha256(raw).hexdigest() != want:' \
  'if False:' \
  -- bash $S/checks/run.sh --only test_backup

# A read the audit chain cannot detect being cut is not an audit log.
mutant "the audit chain stops comparing its MAC" \
  $S/bothy_settings/audit.py \
  'not hmac.compare_digest(mac, r[11])' \
  'False' \
  -- bash $S/checks/run.sh --only test_store

# Record s9.3: the host-only socket serves the service's own uid and nobody else.
# Dropping the comparison lets root, or any uid that reaches the path, read it.
mutant "the settings socket stops checking the peer uid" \
  $S/sockserve.py \
  'if uid is not None and uid == self.allowed_uid:' \
  'if True:' \
  -- bash $S/checks/run.sh --only test_socket

# The socket's one line that decides what leaves it refuses a secret's field.
mutant "the settings socket answers for a secret field" \
  $S/sockserve.py \
  'if m.is_secret:' \
  'if False:' \
  -- bash $S/checks/run.sh --only test_socket

# Per-person inbox state (SECURITY.md rule 9). Whose document it is comes from the
# identity header ONLY: actor()'s "unknown" fallback would put every caller the
# edge failed to identify into one shared document.
mutant "the inbox keys on actor()'s unknown fallback" \
  $S/server.py \
  '        who = (self.headers.get("X-Auth-Request-Email") or self.headers.get("X-Auth-Request-User") or "").strip()' \
  '        who = self.actor()' \
  -- bash $S/checks/run.sh --only test_server

# A viewer is the lowest role and these routes admit one: without the cap on
# people, anyone with a login could grow the store without bound.
mutant "the user-state cap on people is gone" \
  $S/bothy_settings/store.py \
  '                if mine == 0 and c.execute' \
  '                if False and c.execute' \
  -- bash $S/checks/run.sh --only test_store

# The browser's whole state unioned into the server's on recovery, instead of
# only what the person did (the reviewer's finding on #520): a notice another
# device un-dismissed is dismissed again, and a pruned mark comes back, so a
# notice that recurs is shown as already read.
mutant "the inbox replays the browser's whole state on recovery" \
  apps/bothy-web/web/src/lib/inbox-store.ts \
  '  const display = (q: Queued[] = queue()) => transient.reduce((s, op) => op(s), q.reduce(applyAction, base));' \
  '  const display = (q: Queued[] = queue()) => transient.reduce((s, op) => op(s), q.reduce(applyAction, { read: { ...state.read, ...base.read }, dismissed: { ...state.dismissed, ...base.dismissed }, seen: base.seen }));' \
  -- "${WEB_CHECKS[@]}"

# A click written to the queue only after its PUT: a tab closed mid-request loses it.
mutant "the inbox queues a click only after sending it" \
  apps/bothy-web/web/src/lib/inbox-store.ts \
  '      persist(next, [...queue(), { ...a, id: newId() }]);' \
  '      persist(next, queue());' \
  -- "${WEB_CHECKS[@]}"

# The fallback, removed: on a box without the route every click is lost on reload.
mutant "the inbox stops falling back to this browser" \
  apps/bothy-web/web/src/lib/inbox-store.ts \
  "      if (backend !== 'server') fallBack();" \
  '      throw new Error("no server");' \
  -- "${WEB_CHECKS[@]}"

echo
echo "── a backup is only real if it restores ────────────────────────────"
# scripts/checks/backup-restore.sh runs the real backup.sh / restore.sh on a
# fixture. Each row removes one thing it claims to prove.
BKR_CHECK=(bash scripts/checks/backup-restore.sh)

# The token store out of the state set: the loss R6 records.
mutant "the token store is not backed up" \
  scripts/backup.sh \
  'for p in bothy/trash bothy/config-trash bothy/tokens; do' \
  'for p in bothy/trash bothy/config-trash; do' \
  -- "${BKR_CHECK[@]}"

# An archive made under a looser umask must not widen the token store.
mutant "restore keeps the archive's token file modes" \
  scripts/restore.sh \
  '    find "$state_t/bothy/tokens" -type f -exec chmod 600 {} +' \
  '    :' \
  -- "${BKR_CHECK[@]}"

# Restore trusting member names writes wherever the archive says.
mutant "restore accepts members outside apps/ and bothy/" \
  scripts/restore.sh \
  '      *) die "$src has a member outside apps/, bothy/ and stack/: $m - not a state-*.tar.gz" ;;' \
  '      *) ;;' \
  -- "${BKR_CHECK[@]}"

# "Copied" is not "copied right".
mutant "the mirror copy is not checksummed" \
  scripts/lib/backup-lib.sh \
  '  if [ "$(bk_sha256 "$src")" != "$(bk_sha256 "$tmp")" ]; then rm -f "$tmp"; return 2; fi' \
  '  :' \
  -- "${BKR_CHECK[@]}"

# Same device is not a second copy: doctor must say amber, not green.
mutant "a mirror on the same device counts as a second copy" \
  scripts/lib/backup-lib.sh \
  '  if [ "$(bk_dev "$m")" = "$(bk_dev "$b")" ]; then echo same-device; return 1; fi' \
  '  :' \
  -- "${BKR_CHECK[@]}"

# A mirror inside a repo is one `git add -A` from being published.
mutant "a mirror inside a git work tree is allowed" \
  scripts/lib/backup-lib.sh \
  '  if bk_in_git "$m"; then echo in-git; return 1; fi' \
  '  :' \
  -- "${BKR_CHECK[@]}"

echo
echo "── the updater on an installed box (#538) ─────────────────────────"
# No checkout, so no git; the release, not a pin; bothy update's own rollback.
REL_CHECK=(python3 apps/bothy-ops/checks/test_release.py)

mutant "an installed box runs git after all" \
  apps/bothy-ops/updater/hostio.py \
  'if os.path.basename(argv[0]) == "git" and _layout_installed():' \
  'if False:' \
  -- "${REL_CHECK[@]}"

mutant "a third-party component gets its own plan on an installed box" \
  apps/bothy-ops/updater/plans.py \
  '        raise release.follows_release(comp.id)' \
  '        pass' \
  -- "${REL_CHECK[@]}"

mutant "a release bothy update rolled back is offered again" \
  apps/bothy-ops/updater/release.py \
  '    if b and norm(b.get("tag")) == to:' \
  '    if False:' \
  -- "${REL_CHECK[@]}"

mutant "a receipt left in-progress is recorded as a success" \
  apps/bothy-ops/updater/release.py \
  '    if after["status"] != "complete":' \
  '    if False:' \
  -- "${REL_CHECK[@]}"

mutant "the installed night job reads the checkout's backup unit" \
  apps/bothy-ops/updater/auto.py \
  '    if cfg.installed:
        return INSTALLED_BACKUP_UNIT, "state"' \
  '    if False:
        return INSTALLED_BACKUP_UNIT, "state"' \
  -- "${REL_CHECK[@]}"

echo
echo "── the host layer (#537) ───────────────────────────────────────────"
# scripts/checks/host-asset.sh and backup-installed.sh, and release-order.sh's
# host rows. Each row removes one thing they claim to prove.
HA_CHECK=(bash scripts/checks/host-asset.sh)
BKI_CHECK=(bash scripts/checks/backup-installed.sh)

# The wall clock in the archive: two builds of one commit stop matching.
mutant "the host asset's timestamps follow the build, not the commit" \
  scripts/build-host.sh \
  'EPOCH=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct "$COMMIT")}' \
  'EPOCH=$(date +%s)' \
  -- "${HA_CHECK[@]}"

# A listed path left out of the asset: the units would run nothing.
mutant "the host asset drops a listed path" \
  host/asset.list \
  'apps/bothy-ops/livepaths.py' \
  '' \
  -- "${HA_CHECK[@]}"

# The catalog left out of the asset: an installed box's updater cannot plan.
mutant "the host asset drops the update catalog" \
  host/asset.list \
  'apps/bothy-ops/updates.toml' \
  '' \
  -- "${HA_CHECK[@]}"

# On an installed box an undeclared store must not FAIL every night (the
# redis/portainer lesson in backup.sh, a third time).
mutant "an installed box FAILs for stores its modules do not declare" \
  scripts/backup.sh \
  '  want_pg=0; want_grafana=0; want_vm=0; want_loki=0; want_alloy=0' \
  '  :' \
  -- "${BKI_CHECK[@]}"

# The #537 FAIL itself: a moved audit dir not backed up.
mutant "a moved audit dir is skipped" \
  scripts/backup.sh \
  '      moved_args+=("${d#/}")' \
  '      continue' \
  -- "${BKI_CHECK[@]}"

# #570: an installed box with no NOTES_ROOT looks for the dev box's notes again.
mutant "an installed box looks for the checkout's notes" \
  scripts/backup.sh \
  'if [ "$layout" = installed ] && [ -z "$notes_given" ]; then' \
  'if false; then' \
  -- "${BKI_CHECK[@]}"

# A moved audit dir restored into the checkout instead of where it lives now.
mutant "restore ignores where a moved audit dir lives" \
  scripts/restore.sh \
  '    [ -n "$d" ] && [ -n "$def" ] && [ "$d" != "$root/$def" ] && moved+=("$def=$d")' \
  '    :' \
  -- "${BKI_CHECK[@]}"

# The host asset built but never attested: `bothy host install` would verify a
# checksums.txt line whose file nobody vouched for.
mutant "release.yml stops attesting the host asset" \
  .github/workflows/release.yml \
  '            ${{ runner.temp }}/dist/bothy-host_*' \
  '' \
  -- bash scripts/checks/release-order.sh

echo
echo "── edge networks (#547) ────────────────────────────────────────────"
EN_CHECK=(bash scripts/checks/edge-networks.sh)

# The #547 state itself: a declared network Traefik is not on, read as fine.
mutant "a network traefik is missing is not reported" \
  scripts/lib/edge-networks.sh \
  '      echo "missing $net"; bad=1' \
  '      :' \
  -- "${EN_CHECK[@]}"

# A parser that reads nothing would make every box green forever.
mutant "the flow-form network list is not read" \
  scripts/lib/edge-networks.sh \
  '        for (i = 1; i <= n; i++) if (a[i] != "") print a[i]' \
  '        n = 0' \
  -- "${EN_CHECK[@]}"

# Substring is not membership: settingsnetx is not settingsnet.
mutant "a network matches by substring" \
  scripts/lib/edge-networks.sh \
  '    if ! printf '"'"'%s\n'"'"' "$attached" | grep -qxF -- "$net"; then' \
  '    if ! printf '"'"'%s\n'"'"' "$attached" | grep -qF -- "$net"; then' \
  -- "${EN_CHECK[@]}"

# A stopped traefik is already the containers section's fault; counting it
# again here would report one problem as two.
mutant "a stopped traefik is a second fault" \
  scripts/lib/edge-networks.sh \
  '      not-running) dim "$ctr is $arg - its networks are not checked" ;;' \
  '      not-running) red "$ctr is $arg - its networks are not checked" ;;' \
  -- "${EN_CHECK[@]}"

# Reconnect must touch only networks that exist; connecting a missing one
# would fail, and creating it here would bypass `just network`'s flags.
mutant "reconnect tries a network that does not exist" \
  scripts/lib/edge-networks.sh \
  '    if ! docker network inspect "$net" >/dev/null 2>&1; then' \
  '    if false; then' \
  -- "${EN_CHECK[@]}"

echo
echo "── the check harness itself ────────────────────────────────────────"
# Three suites shipped `cd "$HERE/.."` with no `|| exit`, so a failed cd ran
# every check below against the caller's directory. shellcheck at -S warning is
# what found it, which is why warnings are fatal there rather than advisory.
#
# SKIPPED OUT LOUD when shellcheck is absent. A row that quietly disappears on a
# box without the tool turns "7 caught" into "6 caught" and nothing says which
# one stopped running - the silent-cap failure this repo has a rule against.
if command -v shellcheck >/dev/null 2>&1; then
  mutant "an unguarded cd returns to the harness" \
    scripts/checks/bash32.sh \
    'cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1' \
    'cd "$(dirname "${BASH_SOURCE[0]}")/../.."' \
    -- bash -c 'shellcheck -x -S warning scripts/checks/bash32.sh'
else
  echo "SKIP   an unguarded cd returns to the harness    shellcheck is not installed"
fi

echo
if [ "$COUNT_ONLY" = 1 ]; then
  echo "rows=$selected seconds=$estimate"
  exit 0
fi
[ "$SELECTIVE" = 1 ] && echo "selected $selected of $row row(s) for this change"
[ "$SHARD_N" -gt 1 ] && echo "shard $SHARD_K/$SHARD_N of $selected row(s)"
# A shard that ran nothing is a mis-sized matrix, not a pass.
if [ $((pass + fail)) -eq 0 ]; then
  echo "NO ROWS RAN - shard $SHARD_K/$SHARD_N is empty"
  exit 1
fi
if [ "$fail" -eq 0 ]; then
  echo "$pass mutation(s) planted, every one caught."
else
  echo "$pass caught, $fail NOT CAUGHT - see above. A check that cannot fail is"
  echo "worse than no check: it reads as a clean bill of health."
fi
exit $((fail > 0 ? 1 : 0))
