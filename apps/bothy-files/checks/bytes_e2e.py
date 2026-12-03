#!/usr/bin/env python3
import atexit, io, os, re, shutil, sys, zipfile, tarfile, requests

# Probe files are removed even when an assertion above them raises.
#
# Without this, an abort left `_viewer-probe.svg` untracked in ~/claude-notes -
# and git_ops.py REFUSES to run against a dirty tree, so the damage surfaced on
# the NEXT run of the suite, in a different file, which is the hardest ordering
# to diagnose. run.sh deliberately has no `set -e` so every suite runs, which
# compounds it rather than stopping.
HERE = os.path.dirname(os.path.abspath(__file__))

_PROBES: list[str] = []
def _probe(path: str) -> str:
    _PROBES.append(path)
    return path
atexit.register(lambda: [os.remove(p) for p in _PROBES if os.path.exists(p)])

# One resolver for the whole suite - checks/env.py. These were literals in
# twelve files, which put this node's tailnet address in a public repo and
# made the suite unrunnable by anyone but its author.
from env import BASE, NOTES, PROJECTS, SANDBOX
fails = 0


def check(label, ok, detail=""):
    global fails
    if not ok:
        fails += 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<54} {detail}")


s = requests.Session()
r = s.get(f"{BASE}/oauth2/start", params={"rd": "/"}, allow_redirects=True, timeout=10)
m = re.search(r'action="([^"]+)"', r.text)
s.post(m.group(1).replace("&amp;", "&"),
       data={"username": os.environ["DEV_LOGIN_USER"],
             "password": os.environ["DEV_LOGIN_PASSWORD"]},
       allow_redirects=True, timeout=10)

print("── /raw: real bytes ────────────────────────────────────────────────")
r = s.get(f"{SANDBOX}/-/api/files/raw",
          params={"root": "stacks", "path": "docs/assets/overview.png"}, timeout=30)
check("a PNG is served inline as image/png",
      r.status_code == 200 and r.headers["Content-Type"] == "image/png"
      and "inline" in r.headers["Content-Disposition"])
check("the bytes are a REAL png (magic intact)",
      r.content[:8] == b"\x89PNG\r\n\x1a\n", f"{len(r.content)} bytes")
check("Content-Length matches the body", int(r.headers["Content-Length"]) == len(r.content))

r2 = s.get(f"{SANDBOX}/-/api/files/raw",
           params={"root": "stacks", "path": "docs/assets/overview.png",
                   "download": "1"}, timeout=30)
check("?download=1 downgrades to attachment",
      "attachment" in r2.headers["Content-Disposition"]
      and r2.headers["Content-Type"] == "application/octet-stream")

print("\n── /raw: the guards still hold ─────────────────────────────────────")
# The two SECRET rows moved from 403 to 200 on 2026-08-17, and that is the whole
# of what [sensitive] in policy.toml changed. They stay in this table rather than
# being deleted, because "the raw endpoint serves a credential file" is exactly
# the assertion someone will want to re-read the day they wonder whether it was
# deliberate.
#
# Everything else in this table is a BOUNDARY and did not move: traversal, the
# object store, and a directory where a file is expected. Those are what make the
# two 200s safe to have here at all.
# PLANTED, not borrowed. This named a real key inside one of this box's own
# projects - army/monorepo-inherited/apps/site-relay-app/cert/key.pem - so the
# row passed here and 403'd on every other machine, including a fresh install
# where ~/projects is empty. "a private key, now SERVED: got 403" then reads as
# the policy having changed back, when the truth is that no such file exists.
#
# THE CONTENTS ARE PLAIN TEXT, and deliberately not a PEM. The policy decides by
# NAME - `*.pem` is what [sensitive] matches - so the bytes were never part of
# the assertion. The first version wrote a real BEGIN PRIVATE KEY header for
# realism, and this repo's own scanner immediately flagged the check file itself:
#
#   FAIL  NEW  stacks:apps/bothy-files/checks/bytes_e2e.py - contains a private key block
#
# Correct, and the right lesson: a public repository should not carry a literal
# PEM header for the sake of a test that does not read it. Registered with
# _probe so the atexit above removes it however this run ends.
_KEY = _probe(f"{PROJECTS}/_bytes_probe_key.pem")
os.makedirs(PROJECTS, exist_ok=True)
with open(_KEY, "w") as _fh:
    _fh.write("planted by bytes_e2e.py - the policy matches on the .pem NAME, not on these bytes\n")

for label, root, path, want in [
    # The stack's own .env is live state, refused through every root (#540).
    ("the stack's .env, REFUSED", "stacks", ".env", 403),
    ("a private key, now SERVED", "projects", "_bytes_probe_key.pem", 200),
    ("traversal", "stacks", "../../etc/passwd", 403),
    ("the repo .git", "stacks", ".git/config", 403),
    ("a directory, not a file", "stacks", "docs", 403),
]:
    rr = s.get(f"{SANDBOX}/-/api/files/raw", params={"root": root, "path": path}, timeout=15)
    check(label, rr.status_code == want, f"got {rr.status_code}")

print("\n── Range: implemented narrowly, and each refusal is its own path ───")
# Range was deliberately NOT implemented at first, and that was right while
# nothing inline needed it. Video changed the balance. Each case below is a
# separate branch of the parser, so each gets its own assertion - a single
# "ranges work" check would pass with three of them broken.
PNG = {"root": "stacks", "path": "docs/assets/overview.png"}
full = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG, timeout=30)
size = len(full.content)

r = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG,
          headers={"Range": "bytes=0-99"}, timeout=30)
check("a first-N range returns 206", r.status_code == 206, f"got {r.status_code}")
check("...with exactly those bytes", len(r.content) == 100 and r.content == full.content[:100])
check("...and a correct Content-Range",
      r.headers.get("Content-Range") == f"bytes 0-99/{size}", r.headers.get("Content-Range"))

r = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG,
          headers={"Range": "bytes=-100"}, timeout=30)
check("a SUFFIX range returns the LAST bytes",
      r.status_code == 206 and r.content == full.content[-100:], f"got {r.status_code}")

r = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG,
          headers={"Range": f"bytes={size-50}-"}, timeout=30)
check("an open-ended range runs to EOF",
      r.status_code == 206 and r.content == full.content[-50:], f"got {r.status_code}")

for label, hdr in [("multi-range", "bytes=0-10,20-30"),
                   ("a non-byte unit", "items=0-9"),
                   ("garbage", "bytes=abc"),
                   ("a start past EOF", f"bytes={size+10}-"),
                   ("a reversed range", "bytes=50-10")]:
    rr = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG,
               headers={"Range": hdr}, timeout=30)
    check(f"{label} is refused with 416", rr.status_code == 416, f"got {rr.status_code}")

# A zero-length file has no "last N bytes". The suffix branch returned before
# the validation, so it produced (0, -1) -> `206 Content-Range: bytes 0--1/0`,
# which is not a parseable field value. Any empty file in a repo reaches it.
empty = _probe(f"{NOTES}/_empty-probe.md")
open(empty, "w").close()
r = s.get(f"{SANDBOX}/-/api/files/raw",
          params={"root": "notes", "path": "_empty-probe.md"},
          headers={"Range": "bytes=-100"}, timeout=20)
check("a suffix range on an EMPTY file is 416, not 206",
      r.status_code == 416, f"got {r.status_code} {r.headers.get('Content-Range','')}")
r = s.get(f"{SANDBOX}/-/api/files/raw",
          params={"root": "notes", "path": "_empty-probe.md"}, timeout=20)
check("...and the empty file still serves normally", r.status_code == 200 and r.content == b"",
      f"got {r.status_code}")
os.remove(empty)

# The fd double-close: a refused Range closed the descriptor inline AND in the
# finally. A second close does not reliably raise - it succeeds and closes
# whatever file inherited the number, which on a threaded server is another
# request's file. Fire the refusals repeatedly while reading a real file, and
# require every read to come back whole.
import concurrent.futures as _cf
def _bad_range(_):
    return s.get(f"{SANDBOX}/-/api/files/raw", params=PNG,
                 headers={"Range": "bytes=nonsense"}, timeout=30).status_code
def _good_read(_):
    rr = s.get(f"{SANDBOX}/-/api/files/raw", params=PNG, timeout=30)
    return rr.status_code == 200 and len(rr.content) == size
with _cf.ThreadPoolExecutor(max_workers=8) as ex:
    bads = list(ex.map(_bad_range, range(12)))
    goods = list(ex.map(_good_read, range(12)))
check("12 refused Ranges all return 416", all(b == 416 for b in bads), str(set(bads)))
check("...and 12 concurrent full reads are all INTACT",
      all(goods), f"{sum(goods)}/12 correct")

print("\n── the new viewers ─────────────────────────────────────────────────")
# SVG and HTML are served INLINE now - on the sandbox origin only, which is what
# makes it safe. checks/sandbox_escape.mjs proves the containment; this only
# proves the content type is right.
import tempfile
probe = _probe(f"{NOTES}/_viewer-probe.svg")
open(probe, "w").write('<svg xmlns="http://www.w3.org/2000/svg"><text>x</text></svg>')
r = s.get(f"{SANDBOX}/-/api/files/raw",
          params={"root": "notes", "path": "_viewer-probe.svg"}, timeout=20)
check("an SVG is served inline as image/svg+xml",
      r.status_code == 200 and r.headers.get("Content-Type") == "image/svg+xml"
      and "inline" in r.headers.get("Content-Disposition", ""),
      f"{r.status_code} {r.headers.get('Content-Type')}")
check("...carrying the CSP that contains it",
      "sandbox" in (r.headers.get("Content-Security-Policy") or ""),
      r.headers.get("Content-Security-Policy"))
os.remove(probe)

print("\n── /archive: zip ───────────────────────────────────────────────────")
r = s.get(f"{SANDBOX}/-/api/files/archive",
          params={"root": "notes", "format": "zip"}, timeout=60)
check("notes archives as a zip", r.status_code == 200, f"got {r.status_code}")
if r.status_code == 200:
    check("entry/skip counts are reported in headers",
          "X-Files-Entries" in r.headers,
          f"{r.headers.get('X-Files-Entries')} entries, "
          f"{r.headers.get('X-Files-Skipped')} skipped")
    z = zipfile.ZipFile(io.BytesIO(r.content))
    names = z.namelist()
    check("it is a valid zip that opens", len(names) > 0, f"{len(names)} entries")
    prefixes = {n.split("/")[0] for n in names}
    check("every entry sits under ONE top-level dir (no tarbomb)",
          len(prefixes) == 1, str(prefixes))
    check("no entry escapes with ..", not any(".." in n.split("/") for n in names))
    check("no entry is absolute", not any(n.startswith("/") for n in names))
    check("SKIPPED.txt is present and first",
          names[0].endswith("SKIPPED.txt"), names[0])
    check("no .env in the archive",
          not any(os.path.basename(n) == ".env" for n in names))
    check("no .git/ in the archive", not any("/.git/" in n for n in names))
    # Content actually survives. COMPARED AGAINST THE FILE ON DISK, not against a
    # size threshold: this was `len(body) > 100`, which is a statement about how
    # long THIS box's notes README happens to be. On a fresh install that file is
    # the 58-byte one bootstrap writes, so the check failed with "a member's bytes
    # are intact: README.md 58 bytes" - which reads as corruption when the bytes
    # were perfectly intact and merely fewer than someone expected.
    #
    # Byte equality is also the stronger assertion. A length test passes on a
    # truncated file, on a re-encoded one, and on the wrong file of the right
    # size; this one fails on all three.
    _member = [n for n in names if n.endswith("README.md")][0]
    body = z.read(_member)
    with open(f"{NOTES}/{_member.split('/', 1)[1]}", "rb") as _fh:
        on_disk = _fh.read()
    check("a member's bytes are intact", body == on_disk,
          f"{_member} {len(body)} bytes vs {len(on_disk)} on disk")

print("\n── /archive: tar.gz ────────────────────────────────────────────────")
r = s.get(f"{SANDBOX}/-/api/files/archive",
          params={"root": "notes", "format": "tgz"}, timeout=60)
check("notes archives as tar.gz", r.status_code == 200, f"got {r.status_code}")
if r.status_code == 200:
    t = tarfile.open(fileobj=io.BytesIO(r.content), mode="r:gz")
    ms = t.getmembers()
    check("it is a valid tar that opens", len(ms) > 0, f"{len(ms)} entries")
    check("modes are forced to 0644, uid/gid 0",
          all(m.mode == 0o644 and m.uid == 0 and m.gid == 0 for m in ms))
    check("no symlink entries", not any(m.issym() or m.islnk() for m in ms))

print("\n── /archive: caps ──────────────────────────────────────────────────")
# BOTH SIDES OF THIS ARE PLANTED. They used to lean on ~/projects being one
# particular person's: "over 2000 entries" and a subtree literally named
# army/Tals/auth. On a fresh install that root is empty, so the cap was never
# reached (200 instead of 413) and the subtree 404'd - two failures that say
# nothing about caps.
#
# The count comes from safepath.ARCHIVE_MAX_ENTRIES rather than from a literal
# 2001, so raising the cap cannot leave this check quietly passing for the wrong
# reason. The subtree is small and separate, because the claim is that scoping
# gets you UNDER the cap the whole root exceeds.
_cap = int(re.search(r"^ARCHIVE_MAX_ENTRIES\s*=\s*([\d_]+)",
                     open(f"{HERE}/../../bothy-common/bothy_common/safepath.py").read(), re.M).group(1).replace("_", ""))
_over = f"{PROJECTS}/_archive_cap_probe"
_sub = f"{PROJECTS}/_archive_sub_probe"
shutil.rmtree(_over, ignore_errors=True); shutil.rmtree(_sub, ignore_errors=True)
os.makedirs(_over, exist_ok=True); os.makedirs(_sub, exist_ok=True)
for _i in range(_cap + 1):
    with open(f"{_over}/f{_i}.md", "w") as _fh:
        _fh.write("x\n")
for _n in ("a.md", "b.md"):
    with open(f"{_sub}/{_n}", "w") as _fh:
        _fh.write("small enough to archive\n")
atexit.register(lambda: (shutil.rmtree(_over, ignore_errors=True),
                         shutil.rmtree(_sub, ignore_errors=True)))

r = s.get(f"{SANDBOX}/-/api/files/archive",
          params={"root": "projects", "format": "zip"}, timeout=120)
check(f"the whole projects root is REFUSED by the entry cap ({_cap})",
      r.status_code == 413, f"got {r.status_code}")
if r.status_code == 413:
    check("and the refusal is actionable JSON, nothing streamed",
          "limit" in r.json(), str(r.json())[:90])

r = s.get(f"{SANDBOX}/-/api/files/archive",
          params={"root": "projects", "path": "_archive_sub_probe", "format": "zip"}, timeout=60)
check("but a SUBTREE of projects archives fine",
      r.status_code == 200, f"got {r.status_code}")

print("\n── /archive: a big file comes out WHOLE ────────────────────────────")
# The regression this guards: the zip writer read each member whole, so a 25 MB
# per-file cap kept it inside the container's 256 MB, and a 357 MB release disk
# downloaded as a 3.6 MB zip of its text files, the four image tars only named
# in SKIPPED.txt. 300 MB is past the old cap AND past what the container could
# hold in memory, so a writer that buffers again fails here by OOM, not by luck.
# Sparse, so the probe costs no disk; zeros deflate, so it costs no bandwidth.
_big = f"{PROJECTS}/_archive_big_probe"
shutil.rmtree(_big, ignore_errors=True); os.makedirs(_big)
_BIG = 300 * 1024 * 1024
with open(f"{_big}/image.tar", "wb") as _fh:
    _fh.truncate(_BIG)
atexit.register(lambda: shutil.rmtree(_big, ignore_errors=True))
for _fmt in ("zip", "tgz"):
    r = s.get(f"{SANDBOX}/-/api/files/archive",
              params={"root": "projects", "path": "_archive_big_probe", "format": _fmt}, timeout=300)
    check(f"a 300 MB file archives as {_fmt}", r.status_code == 200, f"got {r.status_code}")
    if r.status_code != 200:
        continue
    check(f"and the {_fmt} says it skipped nothing", r.headers.get("X-Files-Skipped") == "0",
          f"X-Files-Skipped {r.headers.get('X-Files-Skipped')}")
    if _fmt == "zip":
        _z = zipfile.ZipFile(io.BytesIO(r.content))
        _sizes = {i.filename.split("/", 1)[1]: i.file_size for i in _z.infolist()}
        check("the zip carries all 300 MB of it", _sizes.get("image.tar") == _BIG, str(_sizes))
        check("and it reads back intact", _z.testzip() is None)
    else:
        _t = tarfile.open(fileobj=io.BytesIO(r.content))
        _sizes = {m.name.split("/", 1)[1]: m.size for m in _t.getmembers()}
        check("the tar.gz carries all 300 MB of it", _sizes.get("image.tar") == _BIG, str(_sizes))

print("\n── CSRF: the hole the sandbox origin opens ─────────────────────────")
# A text/plain POST is a CORS-"simple" request and skips the preflight entirely.
r = s.post(f"{BASE}/-/api/files/write",
           data='{"root":"notes","path":"csrf.md","content":"x"}',
           headers={"Content-Type": "text/plain"}, timeout=15)
check("a text/plain write is refused (no preflight = no protection)",
      r.status_code == 415, f"got {r.status_code}")
r = s.post(f"{BASE}/-/api/files/write",
           json={"root": "notes", "path": "csrf.md", "content": "x"},
           headers={"Sec-Fetch-Site": "cross-site"}, timeout=15)
check("a cross-site write is refused", r.status_code == 403, f"got {r.status_code}")
check("and neither left a file behind",
      not os.path.exists(f"{NOTES}/csrf.md"))

print("\n── anonymous ───────────────────────────────────────────────────────")
a = requests.Session()
for label, url, params in [
    ("raw", f"{SANDBOX}/-/api/files/raw", {"root": "stacks", "path": "README.md"}),
    ("archive", f"{SANDBOX}/-/api/files/archive", {"root": "notes"}),
]:
    rr = a.get(url, params=params, timeout=20)
    check(f"anonymous {label} is refused", rr.status_code == 401, f"got {rr.status_code}")

print(f"\n{fails} FAILED" if fails else "\nall pass")
sys.exit(1 if fails else 0)
