#!/usr/bin/env bash
# #536: every mode can be installed from the release that will be published.
#
#   bash scripts/checks/release-modes.sh                     # CI: the manifest this tree WOULD publish
#   bash scripts/checks/release-modes.sh --manifest FILE     # release.yml: the manifest it DID generate
#
# Before this, nothing tied stack/modes.yml to the release manifest. A module
# whose image was neither built by release.yml nor pinned in a compose file
# shipped happily, and the first to notice was a user: `bothy install` failing
# on a box with no checkout, or `bothy module add` saying "run update first"
# when no update could ever bring the image.
#
# What a mode needs is read from cli/internal/install/stack/images.json, which
# `go generate` writes from modes.yml with the SAME code the binary uses (the
# default set of each mode, and every module `bothy module add` could add to
# it), and which the Go tests prove is current. Each image is looked up where
# the installer looks it up (install.Manifest.Lookup): an image this repo
# builds in `images`, any other in `third_party`. In the wrong section is
# missing: the installer would not find it there either.
#
# Without --manifest, the manifest is built with scripts/gen-release-manifest.py
# from release.yml's `images` matrix (a placeholder digest per image; CI has
# none) and the repo's compose pins: exactly the two sources the release job
# uses. Pure local: no network, no docker, no Go.
#
# Also proved here, on fixtures, so the check can fail (scripts/checks/mutants.sh
# has rows for the real files): a missing own image, a missing third-party
# image, an image in the wrong section, an addable module's image, a mode in
# modes.yml that images.json does not cover.
set -euo pipefail
cd "$(dirname "$0")/../.."
manifest=""
case "${1:-}" in
  --manifest) manifest="${2:?--manifest needs a file}" ;;
  "") ;;
  *) echo "usage: $0 [--manifest release-manifest.json]" >&2; exit 2 ;;
esac
MANIFEST="$manifest" python3 -I - <<'PY'
import importlib.util, json, os, re, sys

IMAGES = "cli/internal/install/stack/images.json"
fails = []

def mode_names(text):
    """The keys of the top-level `modes:` map of stack/modes.yml (stdlib only)."""
    m = re.search(r"^modes:[ \t]*(?:#.*)?\n(.*?)(?=^\S|\Z)", text, re.S | re.M)
    return sorted(re.findall(r"^  ([A-Za-z0-9][\w-]*):", m.group(1), re.M)) if m else []

def problems(modes_yml, need, manifest):
    """Every way `manifest` fails to satisfy the modes. [] when it satisfies all."""
    out = []
    declared = mode_names(modes_yml)
    if not declared:
        out.append("stack/modes.yml: no modes found under `modes:`")
    covered = sorted(need.get("modes", {}))
    for m in sorted(set(declared) - set(covered)):
        out.append(f"mode {m}: in stack/modes.yml but not in {IMAGES} (run `go generate ./...` in cli/)")
    for m in sorted(set(covered) - set(declared)):
        out.append(f"mode {m}: in {IMAGES} but no longer in stack/modes.yml (run `go generate ./...` in cli/)")
    for mode in covered:
        rows = need["modes"][mode]
        for kind in ("default", "addable"):
            for n in rows.get(kind) or []:
                section = "images" if n["own"] else "third_party"
                if n["image_key"] not in (manifest.get(section) or {}):
                    how = ("add it to the `images` matrix of .github/workflows/release.yml"
                           if n["own"] else "pin it by digest in its compose file")
                    other = "third_party" if n["own"] else "images"
                    where = f" (it is under {other}, where the installer does not look)" \
                        if n["image_key"] in (manifest.get(other) or {}) else ""
                    out.append(f"mode {mode}: {kind} module {n['module']}, service {n['service']}: "
                               f"image {n['image_key']!r} is not in the manifest's {section}{where} - {how}")
    return out

# ---- the check fails when it should: fixtures --------------------------------
YML = "schema: 2\nmodes:\n  mini:   # x\n    title: Bivvy\n  full:\n    title: F\nmodules:\n  edge:\n    core: true\n"
NEED = {"schema": 1, "modes": {
    "mini": {"default": [{"service": "traefik", "module": "edge", "image_key": "traefik", "own": False},
                         {"service": "bothy-web", "module": "web", "image_key": "bothy-web", "own": True}],
             "addable": [{"service": "node-exporter", "module": "node-metrics", "image_key": "node-exporter", "own": False}]},
    "full": {"default": [{"service": "traefik", "module": "edge", "image_key": "traefik", "own": False}], "addable": []}}}
GOOD = {"images": {"bothy-web": {}}, "third_party": {"traefik": {}, "node-exporter": {}}}
if mode_names(YML) != ["full", "mini"]:
    fails.append(f"self-test: mode_names read {mode_names(YML)} from the fixture, want ['full', 'mini']")
if (p := problems(YML, NEED, GOOD)):
    fails.append(f"self-test: a satisfying manifest was refused: {p}")
def must_fail(why, yml=YML, need=NEED, manifest=GOOD, want=""):
    p = problems(yml, need, manifest)
    if not p or want not in " ".join(p):
        fails.append(f"self-test: accepted {why} (got {p})")
must_fail("a missing own image", manifest={"images": {}, "third_party": GOOD["third_party"]}, want="'bothy-web'")
must_fail("a missing third-party image", manifest={"images": GOOD["images"], "third_party": {"node-exporter": {}}}, want="'traefik'")
must_fail("a missing image of an addable module", manifest={"images": GOOD["images"], "third_party": {"traefik": {}}}, want="addable module node-metrics")
must_fail("an own image only under third_party", manifest={"images": {}, "third_party": {**GOOD["third_party"], "bothy-web": {}}}, want="where the installer does not look")
must_fail("a mode images.json does not cover", need={"schema": 1, "modes": {"mini": NEED["modes"]["mini"]}}, want="mode full")
must_fail("a modes.yml with no modes", yml="schema: 2\nmodules: {}\n", want="no modes")

# ---- the real modes against the real (or would-be) manifest ------------------
need = json.load(open(IMAGES, encoding="utf-8"))
modes_yml = open("stack/modes.yml", encoding="utf-8").read()
src = os.environ.get("MANIFEST")
if src:
    manifest = json.load(open(src, encoding="utf-8"))
    what = src
else:
    spec = importlib.util.spec_from_file_location("gen", "scripts/gen-release-manifest.py")
    gen = importlib.util.module_from_spec(spec); spec.loader.exec_module(gen)
    rel = open(".github/workflows/release.yml", encoding="utf-8").read()
    jm = re.search(r"^  images:\n(.*?)(?=^  \w[\w-]*:\n|\Z)", rel, re.S | re.M)
    own = re.findall(r"^\s+- image:\s*(\S+)", jm.group(1), re.M) if jm else []
    try:
        manifest = gen.build("0.0.0", "0" * 40, [f"{n}=ghcr.io/o/{n}@sha256:{'0' * 64}" for n in own],
                             ".", ["linux/amd64", "linux/arm64"])
    except gen.Fail as e:
        fails.append(f"the would-be manifest cannot be built: {e}"); manifest = {}
    what = "the manifest this tree would publish (release.yml images matrix + compose pins)"
fails += problems(modes_yml, need, manifest)

if fails:
    print("FAIL  a mode cannot be installed from the release:")
    for f in fails: print("  " + f)
    sys.exit(1)
for mode in sorted(need["modes"]):
    r = need["modes"][mode]
    fmt = lambda ns: ", ".join(f"{n['image_key']} ({'images' if n['own'] else 'third_party'})" for n in ns) or "none"
    print(f"PASS  mode {mode}: default {fmt(r['default'])}; addable {fmt(r['addable'])}")
print(f"PASS  every mode in stack/modes.yml is satisfied by {what}; self-tests pass")
PY
