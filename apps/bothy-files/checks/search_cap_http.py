#!/usr/bin/env python3
"""Search past the file cap answers PARTIALLY, and the search prune is search-only (#559).

Run: python3 checks/search_cap_http.py

Needs nothing running. Like nested_roots_http.py it starts the REAL bothy-files
handler from app.py on a loopback port, with the SHIPPED policy.toml (only the
container paths rewritten), and drives it over HTTP.

What it holds:
  - `root=*` over a root with more files than SEARCH_MAX_FILES answers 200 with
    `truncated: {reason: "too many files", limit, roots}` - not 413 - and the
    roots AFTER the cut one are still searched;
  - a directory named in [search].prune is not searched, by content or by name,
    but every file in it is still listed and read exactly as before: the prune
    narrows search and nothing else;
  - the prune never WIDENS: a denied file stays out of the results whether or
    not the walk was cut;
  - collect()'s `partial` is set only by the entry cap. The byte cap still has
    nothing to hand back, so the archive keeps refusing with 413.

The cap is lowered on the imported module rather than planting 20,000 files: the
code path is the same, and the check stays fast enough to run on every commit.
"""
import http.client
import json
import os
import shutil
import sys
import tempfile
import threading
import urllib.parse

HERE = os.path.dirname(os.path.abspath(__file__))
SVC = os.path.dirname(HERE)
sys.path.insert(0, SVC)

TMP = tempfile.mkdtemp(prefix="bothy-search-cap-")
HOME = os.path.join(TMP, "home")
PROJECTS = os.path.join(HOME, "projects")
STACKS = os.path.join(HOME, "stacks")
NOTES = os.path.join(HOME, "notes")
MARK = "xxxxSEARCHxxxxCAPxxxx"
CAP = 40


def plant(path: str, body: str) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as fh:
        fh.write(body)


# More files than the cap in `projects`, every one of them a hit.
for i in range(CAP * 2):
    plant(os.path.join(PROJECTS, "big", f"f{i:03}.md"), f"{MARK}\n")
# Generated trees the search prune names - and a file in each that would match.
PRUNED = ("app/web-node_modules/pkg/README.md",
          "app/.vitest-cache/x/result.md",
          "app/test-results/run/trace.md",
          "app/.playwright-artifacts-0/page.md")
for rel in PRUNED:
    plant(os.path.join(STACKS, rel), f"{MARK}\n")
# The stack root comes AFTER projects in sorted order, so a cut in projects that
# stopped the whole request would lose this.
plant(os.path.join(STACKS, "README.md"), f"# stacks\n{MARK}\n")
# Refused by policy, in a root that is NOT cut and one that is.
plant(os.path.join(STACKS, ".env"), f"OAUTH2_COOKIE_SECRET={MARK}\n")
plant(os.path.join(PROJECTS, "big", "node_modules", "x.md"), f"{MARK}\n")
os.makedirs(NOTES)

POLICY_SRC = open(os.path.join(SVC, "policy.toml"), encoding="utf-8").read()
for want, got in (('path = "/repos/stacks"', STACKS),
                  ('path = "/repos/notes"', NOTES),
                  ('path = "/repos/projects"', PROJECTS),
                  ('path = "/repos/home"', HOME),
                  ('path = "/var/lib/bothy/trash"', os.path.join(TMP, "trash")),
                  ('path = "/var/lib/bothy/config-trash"', os.path.join(TMP, "config-trash"))):
    if want not in POLICY_SRC:
        sys.exit(f"checks/search_cap_http.py cannot find {want!r} in policy.toml - "
                 f"the check rewrites the container paths and has gone out of step with it")
    os.makedirs(got, exist_ok=True)
    POLICY_SRC = POLICY_SRC.replace(want, f'path = "{got}"')
POLICY = os.path.join(TMP, "policy.toml")
open(POLICY, "w", encoding="utf-8").write(POLICY_SRC)

os.environ["POLICY_FILE"] = POLICY
os.environ["AUDIT_LOG"] = os.path.join(TMP, "audit", "writes.log")
os.environ["CONFIG_AUDIT_LOG"] = os.path.join(TMP, "audit", "patches.log")
os.environ["PORT"] = "0"

import app  # noqa: E402
from bothy_common import safepath  # noqa: E402
from http.server import ThreadingHTTPServer  # noqa: E402

app.SEARCH_MAX_FILES = CAP
srv = ThreadingHTTPServer(("127.0.0.1", 0), app.Handler)
threading.Thread(target=srv.serve_forever, daemon=True).start()
ADDR = srv.server_address
bad = 0


def say(ok: bool, label: str, detail: str = "") -> None:
    global bad
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<62} {detail}")


def get(route: str, **params) -> tuple[int, bytes]:
    c = http.client.HTTPConnection(*ADDR, timeout=30)
    c.request("GET", f"{route}?{urllib.parse.urlencode(params)}",
              headers={"X-Auth-Request-Email": "viewer@example.test"})
    r = c.getresponse()
    body = r.read()
    c.close()
    return r.status, body


try:
    print("── the policy carries the prune, and it is well-formed ─────────────")
    say(all(p in app.SEARCH_PRUNE for p in ("*-node_modules", ".vitest-cache",
                                            "test-results", ".playwright-artifacts-*")),
        "[search].prune names the trees #559 measured", f"{len(app.SEARCH_PRUNE)} patterns")
    for bad_list, why in ((["a/b"], "a slash"), (["**"], "only wildcards"),
                          ([""], "empty"), ("x", "not a list")):
        try:
            app._search_prune({"search": {"prune": bad_list}})
            say(False, f"a prune pattern with {why} is a startup error")
        except safepath.PolicyError:
            say(True, f"a prune pattern with {why} is a startup error")
    say(app._search_prune({}) == (), "no [search] section prunes nothing")

    print("\n── root=* past the file cap: 200 and partial, not 413 ──────────────")
    code, body = get("/search", root="*", q=MARK)
    say(code == 200, "search answers", str(code))
    b = json.loads(body) if code == 200 else {}
    t = b.get("truncated") or {}
    say(t.get("reason") == "too many files", "truncated says why", str(t))
    say(t.get("limit") == CAP and t.get("roots") == ["projects"],
        "and names the limit and the root that was cut", str(t))
    got = {(m["root"], m["path"]) for m in b.get("matches", [])}
    big = [p for r, p in got if r == "projects"]
    say(0 < len(big) <= CAP, "the cut root still returns what it walked", f"{len(big)} hits")
    say(("stacks", "README.md") in got, "a root AFTER the cut one is still searched")
    say(not any(MARK.encode() in json.dumps(m).encode() and m["path"].endswith(".env")
                for m in b.get("matches", [])), "a denied .env is not in the results")
    say(not any("node_modules/" in p.replace("web-node_modules/", "") for _, p in got),
        "a denied node_modules is not in the results")

    print("\n── the search prune is SEARCH-only ─────────────────────────────────")
    code, body = get("/search", root="stacks", q=MARK)
    b = json.loads(body) if code == 200 else {}
    paths = {m["path"] for m in b.get("matches", [])} | {m["path"] for m in b.get("names", [])}
    say(code == 200 and b.get("truncated") is None, "a root under the cap is not truncated",
        f"{code} {b.get('truncated')}")
    for rel in PRUNED:
        say(rel not in paths, f"not searched: {rel}"[:62])
    code, body = get("/search", root="stacks", q="trace.md")
    names = {m["path"] for m in json.loads(body).get("names", [])} if code == 200 else {"?"}
    say("app/test-results/run/trace.md" not in names, "nor found by NAME")
    for rel in PRUNED:
        code, body = get("/read", root="stacks", path=rel)
        say(code == 200 and MARK.encode() in body, f"still readable: {rel}"[:62], str(code))
    code, body = get("/tree", root="stacks", path="app")
    say(code == 200 and all(d in body.decode() for d in
                            ("web-node_modules", ".vitest-cache", "test-results")),
        "and still listed", str(code))

    print("\n── collect(): `partial` only from the entry cap ────────────────────")
    try:
        safepath.collect("projects", "", max_entries=CAP, max_total=1 << 40)
        say(False, "the entry cap raises")
    except safepath.ArchiveRefused as e:
        members, _ = e.partial or ([], [])
        say(len(members) == CAP, "the entry cap hands back exactly what it walked",
            f"{len(members)}")
        say(all(not m.res.relpath.endswith(".env") and "node_modules/" not in m.res.relpath
                for m in members), "and every member passed the policy")
    try:
        safepath.collect("projects", "", max_entries=10_000, max_total=10)
        say(False, "the byte cap raises")
    except safepath.ArchiveRefused as e:
        say(e.partial is None, "the byte cap hands back NOTHING")
    # /dirsize is the archive's pre-walk: the search prune must not reach it, so
    # the pruned trees are still counted - and so still downloaded.
    code, body = get("/dirsize", root="stacks", path="app")
    n = json.loads(body).get("files") if code == 200 else None
    say(n == len(PRUNED), "the archive walk still includes the pruned trees",
        f"{code} files={n}")
finally:
    srv.shutdown()
    shutil.rmtree(TMP, ignore_errors=True)

print()
print("OK - a capped search answers partially and says so." if not bad
      else f"{bad} check(s) FAILED")
sys.exit(1 if bad else 0)
