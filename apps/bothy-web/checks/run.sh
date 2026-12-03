#!/usr/bin/env bash
# Compile the dependency-free modules and run their truth tables against them:
# the status classifier and the dependency graph out of discover.ts, the retired
# URLs out of pages/control/redirects.ts, the two Files URLs out of
# pages/files/routes.ts, the document titles out of pages/files/titles.ts and the
# reader's landing surface out of pages/files/start.ts and the per-browser
# collapsed-group state out of lib/collapse.ts, plus a pass over the box's real
# container list.
#
# There is no test runner in this app on purpose - one 13-case truth table did
# not justify pulling vitest into a static SPA's toolchain. Both modules import
# NOTHING, which is what makes these one-liners possible, and it is why anything
# worth checking here gets written as a module that imports nothing. If that ever
# stops being true, that is the moment to add a real runner.
set -euo pipefail

# `--offline` drops the one section that needs a docker daemon. Everything else
# here is a truth table over compiled, dependency-free modules and reads only the
# source tree, which is what lets CI run 290-odd assertions in a job that starts
# no containers. Without the flag the whole file was unusable there: one `curl`
# against /var/run/docker.sock at the end failed the run and took every passing
# check with it.
OFFLINE=0
[ "${1:-}" = "--offline" ] && OFFLINE=1

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WEB="$HERE/../web"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

# One invocation per module, not one with two inputs: with two, tsc's rootDir
# becomes their common ancestor and it reproduces the source tree's directories
# under --outDir, so the outputs stop being where the checks import them from.
(cd "$WEB" && npx tsc src/lib/discover.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/discover.js" "$OUT/discover.mjs"
(cd "$WEB" && npx tsc src/pages/control/redirects.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/redirects.js" "$OUT/redirects.mjs"
(cd "$WEB" && npx tsc src/pages/files/routes.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/routes.js" "$OUT/files-routes.mjs"
(cd "$WEB" && npx tsc src/pages/files/titles.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/titles.js" "$OUT/titles.mjs"
(cd "$WEB" && npx tsc src/pages/files/start.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/start.js" "$OUT/start-mod.mjs"
(cd "$WEB" && npx tsc src/pages/files/guide.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/guide.js" "$OUT/guide-mod.mjs"
(cd "$WEB" && npx tsc src/lib/contract.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/contract.js" "$OUT/contract.mjs"
# projects.ts and actions.ts, compiled for the declared-actions check: it asserts
# a property the two produce JOINTLY - which declared nodes carry a container, and
# therefore which verbs a row offers - and neither file can be asked that alone.
#
# projects.ts carries a TYPE-only import from discover.ts. tsc erases it from the
# output, so the .mjs really does import nothing at runtime, but it still COMPILES
# discover.ts alongside and drops a second discover.js here. Nothing imports it -
# the copy the checks use was renamed to discover.mjs four lines up - but it is
# worth knowing about before somebody reads this directory and wonders which of
# the two is live.
(cd "$WEB" && npx tsc src/lib/projects.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/projects.js" "$OUT/projects-mod.mjs"
# `--types vite/client` for THIS one only. actions.ts reads `import.meta.env.DEV`
# to keep a dev tab from acting on the live daemon, and without vite's ambient
# types a bare tsc fails with TS2339 on `env` - which under `set -e` and the
# >/dev/null above is an empty log and an exit 2. It types the compile; it changes
# nothing about the emitted module, and the check below never calls act().
(cd "$WEB" && npx tsc src/lib/actions.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler \
  --types vite/client --outDir "$OUT" >/dev/null)
mv "$OUT/actions.js" "$OUT/actions-mod.mjs"
# kube-actions.ts, for the cluster-tier check. Same vite/client note as actions.ts.
(cd "$WEB" && npx tsc src/lib/kube-actions.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler \
  --types vite/client --outDir "$OUT" >/dev/null)
mv "$OUT/kube-actions.js" "$OUT/kube-actions-mod.mjs"
# actions.ts and kube-actions.ts import lib/http.ts (the shared apiFetch, 2026-09),
# which imports nothing. tsc emits it next to them as http.js, but keeps the
# source's extensionless specifier './http', which the bundler resolves and node
# does not - so the specifier is pointed at the renamed module here. The checks
# never call apiFetch; this only lets the modules that import it load.
mv "$OUT/http.js" "$OUT/http.mjs"
sed -i.bak "s#from './http';#from './http.mjs';#" "$OUT/actions-mod.mjs" "$OUT/kube-actions-mod.mjs"
rm -f "$OUT/actions-mod.mjs.bak" "$OUT/kube-actions-mod.mjs.bak"
# cluster.ts, the Cluster page's pure logic. It carries TYPE-only imports from
# kube-actions.ts, which tsc erases from the output but still follows - so it
# needs the same vite/client types, and it drops a second kube-actions.js here
# that nothing imports (the checks use kube-actions-mod.mjs above).
(cd "$WEB" && npx tsc src/lib/cluster.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler \
  --types vite/client --outDir "$OUT" >/dev/null)
mv "$OUT/cluster.js" "$OUT/cluster-mod.mjs"
(cd "$WEB" && npx tsc src/lib/collapse.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/collapse.js" "$OUT/collapse.mjs"
# The Settings registry and its per-browser preferences - both import nothing.
(cd "$WEB" && npx tsc src/lib/settings-index.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/settings-index.js" "$OUT/settings-index.mjs"
(cd "$WEB" && npx tsc src/lib/prefs.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/prefs.js" "$OUT/prefs.mjs"
(cd "$WEB" && npx tsc src/lib/notifications.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/notifications.js" "$OUT/notifications-mod.mjs"
(cd "$WEB" && npx tsc src/lib/customThemes.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/customThemes.js" "$OUT/user-themes-mod.mjs"
# tree.ts is the one module here that is not import-free: it carries a TYPE-only
# import, which tsc erases from the output but still uses to compute rootDir - so
# this one lands at $OUT/pages/files/ rather than at the top. Moved rather than
# forced with --rootDir, which makes tsc error on the very import it is about to
# erase.
(cd "$WEB" && npx tsc src/pages/files/tree.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/pages/files/tree.js" "$OUT/wikilinks-mod.mjs"
# The SAME module, under a second name, for the lazy-tree table below. A copy
# rather than a second compile: two compiles of one file would be two chances for
# the checks to disagree about which build they are asserting on.
cp "$OUT/wikilinks-mod.mjs" "$OUT/lazy-tree-mod.mjs"
# lib/ansi.ts - imports nothing - for the log-escape truth table below.
(cd "$WEB" && npx tsc src/lib/ansi.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/ansi.js" "$OUT/ansi.mjs"
# lib/motion.ts, the JS copy of the motion tokens - imports nothing - for the
# design-tokens check, which asserts it equals the CSS copy.
(cd "$WEB" && npx tsc src/lib/motion.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/motion.js" "$OUT/motion.mjs"
# lib/df.ts - the disk measurement's four states, its budget and its cadence.
# Imports nothing, like the rest, which is what lets § D of loading-states.mjs
# assert the WORDS the panel says in each state rather than that a component
# renders something.
(cd "$WEB" && npx tsc src/lib/df.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/df.js" "$OUT/df.mjs"
cp "$HERE/design-tokens.mjs" "$OUT/"
cp "$HERE/status-classifier.mjs" "$HERE/relations.mjs" "$HERE/redirect-table.mjs" \
   "$HERE/titles-table.mjs" "$HERE/theme-contract.mjs" "$HERE/user-themes.mjs" \
   "$HERE/wikilinks.mjs" "$HERE/lazy-tree.mjs" "$HERE/repo-roots.mjs" "$HERE/grouping.mjs" \
   "$HERE/start-table.mjs" "$HERE/declared-actions.mjs" \
   "$HERE/collapsed-groups.mjs" "$HERE/placement.mjs" "$HERE/kube-actions.mjs" "$HERE/cluster.mjs" \
   "$HERE/settings.mjs" "$HERE/a11y-contract.mjs" "$HERE/log-escapes.mjs" \
   "$HERE/notifications.mjs" \
   "$HERE/loading-states.mjs" "$OUT/"

echo "── truth table ─────────────────────────────────────────"
node "$OUT/status-classifier.mjs"

echo
echo "── relations ───────────────────────────────────────────"
node "$OUT/relations.mjs"

echo
echo "── redirects and the two Files URLs ────────────────────"
node "$OUT/redirect-table.mjs"

echo
echo "── document titles ─────────────────────────────────────"
node "$OUT/titles-table.mjs"

echo
echo "── what /files opens on ────────────────────────────────"
# The Start surface: the shelf of BothyBox's own docs, the root front page and the
# recents list. Told where the repository is, because the first section asserts
# that every path the shelf names is still on disk - the check that turns a
# renamed document from "a card that opens No such file" into a red line here.
node "$OUT/start-table.mjs" "$WEB/../../.."

echo
echo "── where this repo is, asked of docker not assumed ─────"
# The two functions that replaced a hardcoded home directory. Every case here is
# a SECOND MACHINE - a different checkout path, a sibling directory that is a
# prefix of it, nothing mounted yet - which is precisely what could not be tested
# while the value was a literal.
node "$OUT/repo-roots.mjs"

echo
echo "── what a declared project can be acted on ─────────────"
# The two modules that decide, between them, whether a stopped project can be
# started from the console - and the line they must hold: a verb is only ever
# offered on a container docker has actually reported. A declared name docker
# does not know would have to be CREATED, and /containers/create is the one call
# the two-proxy split in apps/bothy/compose.socket-proxy.yml exists to refuse.
node "$OUT/declared-actions.mjs"

echo
echo "── an escape in a log line never reaches the pane ──────"
# lib/ansi.ts: a pod that thinks it is writing to a terminal emits SGR codes,
# and they used to arrive as literal text in the log panes (CL-13).
node "$OUT/log-escapes.mjs"

echo
echo "── what a cluster workload can be acted on ─────────────"
# lib/kube-actions.ts + lib/projects.ts: the namespace scope, the confirm levels,
# and the collector's namespace/deployment surviving into the node. The catalog
# is the GENERATED fixture (scripts/gen-ops-wiring.py), not a hand copy.
node "$OUT/kube-actions.mjs" "$WEB/src/lib/kube-catalog.dev.json"

echo
echo "── what the Cluster page draws, and for whom ───────────"
# lib/cluster.ts: topology edges and status colours, role gating per action,
# and the client mirrors of the ConfigMap-value and image allowlists.
node "$OUT/cluster.mjs" "$WEB/src/lib/kube-catalog.dev.json"

echo
echo "── what a system IS vs where it is SHOWN ───────────────"
# The split between derived identity and display grouping, and the two things
# keyed off it whose failure is silent: the accent seed and the systems URL.
node "$OUT/grouping.mjs"

echo
echo "── which section and subgroup a group is shown in ──────"
# placement.yml > dev.portal.section/.subgroup labels > the default from the
# kind. A wrong answer is a card under the wrong heading, which nothing reports.
node "$OUT/placement.mjs"

echo
echo "── which group state survives a reload, and under what ─"
# The key a collapsed group is filed under, and the prune that keeps stale ones
# from accumulating forever. Both fail silently: a key that moves loses a layout
# with no error, and a prune given the wrong list eats live state the same way.
node "$OUT/collapsed-groups.mjs"

echo
echo "── the Settings registry, its routes and its preferences ─"
# lib/settings-index.ts == pages/settings/routes.tsx == each page's blocks, the
# search, and every hand-editable preference falling back to its default.
node "$OUT/settings.mjs" "$WEB/src"

echo
echo "── where an alert goes, and whether it arrives ─────────"
# The two alerting provisioning files parsed, the SMTP failures classified, and
# the three-valued verdict. Both halves fail silently otherwise: a regex parser
# over reshaped YAML returns `[]`, which renders as "this box has no contact
# point" and is entirely plausible; and a two-valued verdict would report the
# absence of a failure as a delivery receipt, which Grafana's log cannot support.
node "$OUT/notifications.mjs" "$WEB/src" "$WEB/../../.."

echo
echo "── this box, right now ─────────────────────────────────"
if [ "$OFFLINE" = 1 ]; then
  # SAID OUT LOUD rather than silently skipped. A suite that quietly drops a
  # section reads as "everything passed" in a log, which is the failure mode
  # this repo keeps rediscovering.
  echo "  SKIPPED (--offline): needs a docker daemon"
else
curl -s --unix-socket /var/run/docker.sock "http://localhost/containers/json?all=1" > "$OUT/containers.json"
# Through merge(), NOT through a bare statusOf() per container - and that is the
# point of this section rather than a detail of it. Two of the seven statuses are
# decided from WHOLE-LIST facts (is this service declared a one-shot; is anything
# of its project still running), so a loop that classifies each container on its
# own reports the answer the app would give if merge() had resolved nothing. It
# did exactly that for the first hour this section existed: every dormant
# container on the box printed as `stopped`, and the table looked fine.
node --input-type=module -e "
import { readFileSync } from 'node:fs';
// merge() builds an open-this URL from location.hostname for anything with a
// published port. Browser global, node runtime - and the import has to be
// dynamic so the stub is in place before the module body runs.
globalThis.location ??= { hostname: 'box.example' };
const { merge, exitCodeOf, exitedAgoSecs } = await import('$OUT/discover.mjs');
const cs = JSON.parse(readFileSync('$OUT/containers.json'));
const nodes = merge([], [], cs).filter((n) => n.container);
const age = (t) => { const s = exitedAgoSecs(t); return s == null ? '-' : s >= 86400 ? \`\${Math.round(s / 86400)}d\` : s >= 3600 ? \`\${Math.round(s / 3600)}h\` : \`\${Math.round(s / 60)}m\`; };
const n = {};
for (const x of nodes) (n[x.status] ??= []).push(x.container.name);
for (const [k, v] of Object.entries(n).sort()) console.log(\`  \${k.padEnd(9)} \${String(v.length).padStart(2)}  \${v.slice(0, 6).join(', ')}\`);
console.log('');
const W = [36, 11, 6, 6, 22, 9];
console.log('  ' + ['container', 'state', 'exit', 'ago', 'project', 'status'].map((h, i) => h.padEnd(W[i])).join(''));
for (const x of nodes.slice().sort((a, b) => a.status.localeCompare(b.status) || a.container.name.localeCompare(b.container.name))) {
  const L = x.container.labels || {};
  console.log('  '
    + x.container.name.padEnd(W[0])
    + String(x.container.state).padEnd(W[1])
    + String(exitCodeOf(x.container.statusText) ?? '-').padEnd(W[2])
    + age(x.container.statusText).padEnd(W[3])
    + (L['com.docker.compose.project'] || '-').padEnd(W[4])
    + x.status);
}
"
fi

echo
echo "── every theme keeps the palette's contract ────────────"
# Reads index.css, hl.css and src/themes/*.css directly. Runs against the two
# SHIPPED palettes as well as the named themes, on purpose: a rule that fails on
# BothyBox's own colours is a wrong rule, and this is where that gets found out.
#
# The rules it applies come from lib/contract.ts, compiled above and shared with
# the in-app theme editor. This is the only check that reads the source tree, so
# it is run from $OUT (where the compiled contract is) and told where the tree
# is, rather than inferring a sibling that is not there.
node "$OUT/theme-contract.mjs" "$WEB/src"

echo
echo "── the design audit's accessibility blockers stay fixed ─"
# the 2026-09 design audit, batch 1: status text never in a fill colour
# (and its -fg ratios computed from the tokens, both themes), one modal
# primitive, sort headers that are buttons, a focus ring that reshapes nothing.
# Reads the source tree and imports the compiled contract, like the check above.
node "$OUT/a11y-contract.mjs" "$WEB/src"

echo
echo "── the design audit's tokens and shared primitives hold ──"
# the 2026-09 design audit, batch 2: one Button, a press state, the
# --hit floor, a closed rem type scale with the root left to the browser, motion
# tokens that agree between CSS and lib/motion.ts with no literals, the four-step
# elevation ladder and a scrim that darkens, Button contrast in every palette,
# and a token reference generated from the code.
node "$OUT/design-tokens.mjs" "$WEB/src" "$WEB/../../.."

echo
echo "── what the app shows while it is waiting ──────────"
# The skeletons, the plate over them, and the links a loading or broken page
# offers. Three faults it exists for, all found on 2026-09-23: a Loader laid
# bare over a skeleton so the orb printed onto a grey bar; four pages standing
# under a skeleton shaped like a different page; and the quick-links strip
# offering :9090 on every cold load, months after VictoriaMetrics replaced
# Prometheus. The port index is built from the compose files, and a service
# behind a `profiles:` key does not count - which is why grepping the repo for
# 9090 would have said the link was fine.
node "$OUT/loading-states.mjs" "$WEB/src" "$WEB/../../.."

echo
echo "── a theme dropped in by hand is read correctly ────────"
# lib/customThemes.ts parses a .css file somebody wrote into
# apps/bothy-web/data/themes. Getting `appearance` wrong there is not cosmetic:
# it decides which base palette the pre-paint script stamps, so a light theme
# would render its first frame on the dark base.
node "$OUT/user-themes.mjs"

echo
echo "── the tree, built from the listings that arrived ──────"
# /tree lists ONE folder now, so buildTree takes a MAP of folder -> children and is
# called again on every arrival. Three new failures are all silent: a listing that
# lands before its parent's, a rebuild that drops what was already loaded, and
# "nobody opened this" rendered as "this is empty". It also holds the DELETED
# per-node files/bytes rollups, which could only exist while the client held every
# file under every folder.
node "$OUT/lazy-tree.mjs"

echo
echo "── a wikilink finds the right document ─────────────────"
# `[[dns]]` carries no directory and no extension, so resolving one is a SEARCH
# with a precedence order. Get the order wrong and the failure is not an error -
# it is a link that quietly opens the wrong note.
node "$OUT/wikilinks.mjs"

echo
echo "── every colour comes from a token ─────────────────────"
# Reads the source tree directly - no compile step, because it is looking at the
# text rather than at behaviour. Runs regardless of whether there is a build.
node "$HERE/stray-colour.mjs"

echo
echo "── what the markdown reader actually renders ───────────"
# THE ONE CHECK THAT CANNOT USE THE BARE-tsc TRICK. Every module above imports
# nothing, which is what makes a one-line compile possible. md.tsx imports React,
# lucide, the highlighter and the path resolver, and returns ELEMENTS - so this
# renders it for real with react-dom/server and asserts on the HTML string.
#
# Built with its own tsconfig because node_modules lives under web/ and this file
# does not, and INTO the project rather than /tmp, because node resolves `react`
# by walking up from the output. Then .js -> .mjs with relative specifiers
# rewritten, since node needs the extension and tsc does not emit it.
#
# No new dependency: react-dom is already here. The rule this repo set - "one
# 13-case truth table did not justify pulling vitest into a static SPA" - still
# holds; this is what it looks like to honour it and still test a component.
MDOUT="$WEB/.mdcheck-tmp"
rm -rf "$MDOUT"
(cd "$WEB" && npx tsc -p ../checks/tsconfig.md-render.json --outDir .mdcheck-tmp >/dev/null)
find "$MDOUT" -name '*.js' -exec bash -c 'mv "$1" "${1%.js}.mjs"' _ {} \;
find "$MDOUT" -name '*.mjs' -exec sed -i "s|from '\(\.\{1,2\}/[^']*\)'|from '\1.mjs'|g" {} \;
node "$MDOUT/checks/md-render.mjs"
rm -rf "$MDOUT"

echo
echo "── what the Control landing asks for, and in what order ─"
# pages/control/home.ts: the Needs-attention ordering, the summaries behind the
# health strip, and the role gate that keeps a viewer's tab from ever requesting
# the operator-only backup and audit reads. Imports nothing, like the rest.
(cd "$WEB" && npx tsc src/pages/control/home.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/home.js" "$OUT/control-home-mod.mjs"
# lib/ui-names.ts: what a link to a published UI is called (Quick links and the
# Overview's "Open a UI" both read it through uiPorts). Imports nothing.
(cd "$WEB" && npx tsc src/lib/ui-names.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/ui-names.js" "$OUT/ui-names-mod.mjs"
cp "$HERE/control-home.mjs" "$OUT/"
node "$OUT/control-home.mjs"

echo
echo "── the inbox: read, dismissed, and what counts as new ──"
# lib/inbox.ts imports nothing. A dismissal that outlived a change, or a prune
# on a partial poll, shows nothing wrong on the page - see inbox.mjs.
(cd "$WEB" && npx tsc src/lib/inbox.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$OUT" >/dev/null)
mv "$OUT/inbox.js" "$OUT/inbox-mod.mjs"
cp "$HERE/inbox.mjs" "$OUT/"
node "$OUT/inbox.mjs"

echo
echo "── which roles a token carries, and who is an admin ────"
# lib/me.ts imports nothing; `--types vite/client` for the same reason as
# actions.ts above (fetchMe reads import.meta.env.DEV). The checks never fetch.
(cd "$WEB" && npx tsc src/lib/me.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler \
  --types vite/client --outDir "$OUT" >/dev/null)
mv "$OUT/me.js" "$OUT/me-mod.mjs"
cp "$HERE/roles.mjs" "$OUT/"
node "$OUT/roles.mjs" "$WEB/src"

echo
echo "── the inbox's storage: the settings service, else this browser ──"
# lib/inbox-store.ts imports lib/inbox.ts and lib/http.ts, both import-free. tsc
# emits all three into a directory of their own; the two extensionless
# specifiers are pointed at the renamed copies, as for actions.ts above. The check
# drives the REAL apiFetch over a stubbed fetch - see inbox-store.mjs.
ISO="$OUT/inbox-store"
(cd "$WEB" && npx tsc src/lib/inbox-store.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$ISO" >/dev/null)
mv "$ISO/inbox-store.js" "$ISO/inbox-store-mod.mjs"
mv "$ISO/inbox.js" "$ISO/inbox-store-inbox.mjs"
mv "$ISO/http.js" "$ISO/inbox-store-http.mjs"
sed -i.bak -e "s#from './inbox';#from './inbox-store-inbox.mjs';#" \
  -e "s#from './http';#from './inbox-store-http.mjs';#" "$ISO/inbox-store-mod.mjs"
rm -f "$ISO/inbox-store-mod.mjs.bak"
cp "$HERE/inbox-store.mjs" "$ISO/"
node "$ISO/inbox-store.mjs"

echo
echo "── a .env key written to Settings: fresh if_version, the right route ─"
# lib/settings-env.ts imports only lib/http.ts; compiled and renamed as above.
SEV="$OUT/settings-env"
(cd "$WEB" && npx tsc src/lib/settings-env.ts --ignoreConfig \
  --module esnext --target es2022 --moduleResolution bundler --outDir "$SEV" >/dev/null)
mv "$SEV/settings-env.js" "$SEV/settings-env-mod.mjs"
mv "$SEV/http.js" "$SEV/settings-env-http.mjs"
sed -i.bak -e "s#from './http';#from './settings-env-http.mjs';#" "$SEV/settings-env-mod.mjs"
rm -f "$SEV/settings-env-mod.mjs.bak"
cp "$HERE/settings-env.mjs" "$SEV/"
node "$SEV/settings-env.mjs"

echo
echo "── a brand asset is small, vector, and follows the theme ─"
# Reads web/public directly, so it needs no build. The logo that prompted this
# was 1467 KB of baked bitmap in an SVG wrapper, and half of it was hard white -
# invisible on a light theme. Both are invisible in a diff: the file is one line.
node "$HERE/brand-assets.mjs"

echo
echo "── one mark: two SVGs, a component, four rasters ─────"
# Reads web/public, components/Brand.tsx and the repo-root generator - no build
# and no browser. The mark is drawn twice on purpose (a 2px stroke fills in at
# 16px; a filled mark cannot inherit currentColor at 13% opacity on seven
# themes), and until 2026-10-07 nothing compared the two, three comments and a
# brand document said there was only one set of numbers, and a FOURTH copy under
# web/scripts/ was still drawing the old mark over three shipped icons. This
# holds the shared geometry, pins every declared difference to the table in
# docs/brand/foundations/logo-and-app-icons.md, decodes each committed PNG and
# measures it against the SVG it came from, and refuses a fifth copy.
node "$HERE/mark-geometry.mjs"

echo
echo "── the CSP and the inline script must agree ────────────"
# Needs web/dist, so it runs after a build. Skipped rather than failed when there
# is none: an unbuilt tree is not a broken policy.
if [ -f "$HERE/../web/dist/index.html" ]; then
  node "$HERE/csp_hash.mjs"
else
  echo "  SKIP: no web/dist - run npm run build first"
fi
