#!/usr/bin/env python3
"""The stack's live secrets are refused through EVERY root that reaches them (#540).

Run: python3 checks/nested_roots_http.py

Needs nothing running. Like config_http.py it starts the REAL bothy-files handler
from app.py on a loopback port, with the SHIPPED policy.toml (only the container
paths rewritten), and drives it over HTTP - so the assertions go through the same
request parsing, policy load and resolve() a browser reaches.

THE LAYOUT IS THE ONE #544 IS HEADED FOR: the stack checkout inside the projects
root, and both inside the home root.

    <tmp>/home                      root `home`      (plays $HOME)
    <tmp>/<home>/projects             root `projects`  (plays ~/projects)
    <tmp>/<home>/projects/bothy       root `stacks`    (plays ~/projects/bothy)

so one `.env` has three names - stacks/.env, projects/bothy/.env and
home/projects/bothy/.env - and every one of them must be refused. Outside a
container the roots nest on disk, and the mount table safepath reads places them
exactly as it places bind mounts inside one; test_safepath.py covers the
separate-mount case with a synthetic table.

Fixture values are `xxxx` placeholders. A token is planted so the SEARCH case can
prove the bytes do not come back by content either.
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

TMP = tempfile.mkdtemp(prefix="bothy-nested-roots-")
HOME = os.path.join(TMP, "home")
PROJECTS = os.path.join(HOME, "projects")
STACKS = os.path.join(PROJECTS, "bothy")
NOTES = os.path.join(HOME, "notes")
MARK = "xxxxNESTEDxxxxPROBExxxx"

SECRETS = {
    ".env": f"OAUTH2_COOKIE_SECRET={MARK}\n",
    "apps/bothy-ops/secrets/token": f"{MARK}\n",
    "apps/headlamp/secrets/kubeconfig": f"token: {MARK}\n",
    "monitoring/prom-password.txt": f"{MARK}\n",
    "monitoring/oci-auth.env": f"TOKEN={MARK}\n",
    "monitoring/kube-auth/config": f"token: {MARK}\n",
    "apps/bothy-files/audit/writes.log": f"{MARK}\n",
}
SERVED = {
    "README.md": f"# bothy\n{MARK.replace('NESTED', 'VISIBLE')}\n",
    ".env.example": "POSTGRES_PASSWORD=changeme\n",
}
for rel, body in {**SECRETS, **SERVED}.items():
    p = os.path.join(STACKS, rel)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, "w") as fh:
        fh.write(body)
# Another project's .env: NOT the stack's live state, so it keeps the ordinary
# treatment - served and marked. Refusing it would mean the rule leaked upward.
os.makedirs(os.path.join(PROJECTS, "other"))
with open(os.path.join(PROJECTS, "other", ".env"), "w") as fh:
    fh.write("A=1\n")
os.makedirs(NOTES)

POLICY_SRC = open(os.path.join(SVC, "policy.toml"), encoding="utf-8").read()
for want, got in (('path = "/repos/stacks"', STACKS),
                  ('path = "/repos/notes"', NOTES),
                  ('path = "/repos/projects"', PROJECTS),
                  ('path = "/repos/home"', HOME),
                  ('path = "/var/lib/bothy/trash"', os.path.join(TMP, "trash")),
                  ('path = "/var/lib/bothy/config-trash"', os.path.join(TMP, "config-trash"))):
    if want not in POLICY_SRC:
        sys.exit(f"checks/nested_roots_http.py cannot find {want!r} in policy.toml - "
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
from http.server import ThreadingHTTPServer  # noqa: E402

srv = ThreadingHTTPServer(("127.0.0.1", 0), app.Handler)
threading.Thread(target=srv.serve_forever, daemon=True).start()
ADDR = srv.server_address
bad = 0


def say(ok: bool, label: str, detail: str = "") -> None:
    global bad
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<58} {detail}")


def get(route: str, **params) -> tuple[int, bytes]:
    c = http.client.HTTPConnection(*ADDR, timeout=10)
    c.request("GET", f"{route}?{urllib.parse.urlencode(params)}",
              headers={"X-Auth-Request-Email": "viewer@example.test"})
    r = c.getresponse()
    body = r.read()
    c.close()
    return r.status, body


VIA = {"stacks": "", "projects": "bothy/", "home": "projects/bothy/"}

try:
    print("── /read: the stack's live secrets, through every root ─────────────")
    for rel in SECRETS:
        for root, pre in VIA.items():
            code, body = get("/read", root=root, path=pre + rel)
            say(code == 403 and MARK.encode() not in body,
                f"{root}: {pre}{rel}"[:58], str(code))

    print("\n── /raw: the same files, as bytes ──────────────────────────────────")
    for rel in (".env", "apps/bothy-ops/secrets/token"):
        for root, pre in VIA.items():
            code, body = get("/raw", root=root, path=pre + rel)
            say(code == 403 and MARK.encode() not in body,
                f"raw {root}: {pre}{rel}"[:58], str(code))

    print("\n── what must still open ────────────────────────────────────────────")
    for rel in SERVED:
        for root, pre in VIA.items():
            code, body = get("/read", root=root, path=pre + rel)
            say(code == 200, f"{root}: {pre}{rel}"[:58], str(code))
    code, body = get("/read", root="projects", path="other/.env")
    doc = json.loads(body) if code == 200 else {}
    say(code == 200 and bool(doc.get("sensitive")),
        "projects: another project's .env is served, MARKED", f"{code} {doc.get('sensitive')}")

    print("\n── the walks: a listing and a search do not hand them out ──────────")
    code, body = get("/tree", root="projects", path="bothy")
    names = [e.get("path") for e in json.loads(body).get("files", [])] if code == 200 else []
    say(code == 200 and "bothy/.env" not in names and "bothy/README.md" in names,
        "projects: /tree of bothy/ omits .env", f"{code} {names}")
    for root in ("projects", "home", "stacks"):
        # The positive control first: search does reach this checkout through
        # this root, so an empty answer below is a refusal and not a blind walk.
        code, body = get("/search", root=root, q=MARK.replace("NESTED", "VISIBLE"))
        seen = json.loads(body).get("matches", []) if code == 200 else []
        say(code == 200 and len(seen) >= 1, f"{root}: /search reaches the checkout", str(len(seen)))
        code, body = get("/search", root=root, q=MARK)
        doc = json.loads(body) if code == 200 else {}
        say(code == 200 and not doc.get("matches") and not doc.get("names"),
            f"{root}: /search finds no planted secret", f"{code} {doc.get('matches')}")
finally:
    srv.shutdown()
    shutil.rmtree(TMP, ignore_errors=True)

print()
if bad:
    print(f"{bad} FAILED")
    sys.exit(1)
print("all pass")
