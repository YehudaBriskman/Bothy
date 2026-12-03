#!/usr/bin/env bash
# release.yml must make the release self-consistent, in the right order.
#
# v2026.11.1 shipped a checksums.txt written before the manifest existed, so
# `bothy install` refused its own release. The fix is an ORDER, and an order
# can be silently reshuffled by a later edit, so this proves it statically
# (the workflow cannot be run before a real release):
#
#   1. the release-manifest job needs tag, images AND cli (the file it edits
#      is only final once cli has finished uploading it; the digests it
#      records only exist once images has);
#   2. inside it: generate the manifest, THEN build the final checksums.txt with
#      scripts/append-manifest-checksum.sh, THEN upload it (--clobber), THEN
#      attest it AND the manifest, THEN verify, and only then print the pin;
#   3. the cli job prints no pin (its checksums.txt is an intermediate), and
#      the tag job's notice points at the release-manifest job;
#   4. the host-layer asset (#537) is built into the cli job's checksums.txt
#      before the attestation, attested and uploaded, and the manifest job
#      requires its line and verifies the served asset.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
python3 -I - <<'PY'
import re, sys
text = open(".github/workflows/release.yml", encoding="utf-8").read()
fails = []
def fail(m): fails.append(m)
def ok(m): print("PASS ", m)

def job(name):
    m = re.search(rf"^  {re.escape(name)}:\n(.*?)(?=^  [\w-]+:\n|\Z)", text, re.S | re.M)
    if not m: fail(f"release.yml has no `{name}:` job"); return ""
    return m.group(1)

rm, cli, tag = job("release-manifest"), job("cli"), job("tag")

# 1. needs
m = re.search(r"^    needs:\s*\[([^\]]*)\]", rm, re.M)
needs = {x.strip() for x in m.group(1).split(",")} if m else set()
missing = {"tag", "images", "cli"} - needs
if missing: fail(f"release-manifest must need tag, images and cli; missing {sorted(missing)} (has {sorted(needs)})")
else: ok("release-manifest needs tag, images and cli")

# 2. step order. A step is a "- name:" / "- uses:" item; find the first step
# whose text contains each marker.
steps = re.split(r"^      - (?=name:|uses:)", rm, flags=re.M)[1:]
def idx(pred):
    for i, s in enumerate(steps):
        if pred(s): return i
    return None
order = [
    ("generates the manifest",     lambda s: "gen-release-manifest.py" in s),
    ("builds the final checksums", lambda s: "append-manifest-checksum.sh" in s),
    ("uploads checksums.txt with --clobber",
        lambda s: "gh release upload" in s and "checksums.txt" in s and "--clobber" in s),
    ("attests checksums.txt and the manifest",
        lambda s: "attest-build-provenance" in s and "checksums.txt" in s and "release-manifest.json" in s),
    ("verifies the attestations",  lambda s: s.count("gh attestation verify") >= 2),
    ("prints the pin (summary)",   lambda s: "GITHUB_STEP_SUMMARY" in s and "BOTHY_PIN_CHECKSUMS_SHA256" in s),
]
pos = []
for label, pred in order:
    i = idx(pred)
    if i is None: fail(f"release-manifest has no step that {label}")
    pos.append(i)
if None not in pos:
    if pos != sorted(pos) or len(set(pos)) != len(pos):
        fail("release-manifest steps are out of order; want: " + " < ".join(l for l, _ in order) + f" (found at {pos})")
    else: ok("release-manifest: manifest < final checksums < upload < attest < verify < summary")

# the summary must hash the served file, not something produced earlier
summary = steps[pos[-1]] if pos and pos[-1] is not None else ""
if "sha256sum served/checksums.txt" not in summary: fail("the summary must hash served/checksums.txt (what the release serves)")
else: ok("the pin printed is the hash of the file the release serves")

# 3. the cli job does not print a pin; the tag job points at the right place
if "GITHUB_STEP_SUMMARY" in cli or "sha256sum \"$RUNNER_TEMP/dist/checksums.txt\"" in cli:
    fail("the cli job prints a checksums.txt hash: it is an intermediate file and must not be pinned")
else: ok("the cli job prints no pin")
if "release-manifest job prints" not in tag: fail("the tag job's notice must send the human to the release-manifest job's hash")
else: ok("the tag job's notice names the release-manifest job")

# 4. the host layer (#537): the cli job builds bothy-host_<v>.tar.gz into the
# checksums.txt it attests - built after the archives, before the attestation,
# attested and uploaded with them - and the manifest job refuses a final
# checksums.txt without its line and checks the served asset by it.
csteps = re.split(r"^      - (?=name:|uses:)", cli, flags=re.M)[1:]
def cidx(pred):
    for i, s in enumerate(csteps):
        if pred(s): return i
    return None
c_cli = cidx(lambda s: "run: bash scripts/build-cli.sh" in s)
c_host = cidx(lambda s: "run: bash scripts/build-host.sh --out" in s and "dist" in s)
c_att = cidx(lambda s: "attest-build-provenance" in s)
c_up = cidx(lambda s: "gh release upload" in s)
if None in (c_cli, c_host, c_att, c_up): fail("the cli job must build the host asset (scripts/build-host.sh into dist), attest and upload")
elif not (c_cli < c_host < c_att < c_up): fail(f"cli job order: want build-cli < build-host < attest < upload (found {c_cli}, {c_host}, {c_att}, {c_up})")
elif "bothy-host_*" not in csteps[c_att] or "bothy-host_*" not in csteps[c_up]: fail("the cli job must attest AND upload bothy-host_*")
else: ok("cli job: archives < host asset (into checksums.txt) < attest (both) < upload (both)")
fin = steps[pos[1]] if pos and pos[1] is not None else ""
if 'bothy-host_${V}.tar.gz' not in fin: fail("the final-checksums step must require the bothy-host line")
else: ok("release-manifest refuses a final checksums.txt without the host asset's line")
srv = steps[pos[4]] if pos and len(pos) > 4 and pos[4] is not None else ""
if "assets.host" not in srv or 'bothy-host_${V}.tar.gz" -R' not in srv: fail("the verify step must check the served host asset against the manifest, checksums.txt and its attestation")
else: ok("the served host asset is checked against assets.host, checksums.txt and its attestation")

# nothing else may rewrite checksums.txt after the manifest job's upload
if "attest-build-provenance" in cli and "checksums.txt" not in cli: fail("cli no longer attests checksums.txt")

if fails:
    print(); [print("FAIL ", f) for f in fails]; sys.exit(1)
print("\nok - release.yml orders the self-consistent release correctly")
PY
