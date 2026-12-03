#!/usr/bin/env python3
"""The collector, run with its own checkout under the projects root (#540).

Run: python3 apps/bothy-collector/checks/test_collect.py

Needs nothing running, and touches nothing outside a temporary directory. It
COPIES collect.py into a fixture checkout at <tmp>/<home>/projects/bothy - the
layout #544 is headed for - and runs that copy as a subprocess, so REPO (derived
from the script's own location) really is a checkout under PROJECTS_ROOT.
`docker` and `kubectl` are stubs that fail, so the run is the no-docker,
no-cluster case and talks to nothing on the host.

What it asserts:

  PROJECTS_ROOT       the scan follows the variable, not ~/projects
  ONCE                a project reached twice (a symlink alias) is listed once,
                      and so is the checkout's own declaration
  NOTHING WRITTEN     with BOTHY_WEB_DATA set, no file in any checkout changes -
                      every file under the projects root is fingerprinted before
                      and after
  OUTPUT              projects.json lands in BOTHY_WEB_DATA
  ABSOLUTE ONLY       a relative PROJECTS_ROOT or BOTHY_WEB_DATA is refused, and
                      writes nothing (it does NOT fall back to the checkout)
"""
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(HERE)

bad = 0


def say(ok: bool, label: str, detail: str = "") -> None:
    global bad
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<60} {detail}")


def fingerprint(top: str) -> dict[str, str]:
    """Every file under `top` (symlinks not followed) -> sha256 of its bytes."""
    out = {}
    for d, dirs, files in os.walk(top, followlinks=False):
        for f in files:
            p = os.path.join(d, f)
            if os.path.islink(p):
                out[p] = "link:" + os.readlink(p)
                continue
            with open(p, "rb") as fh:
                out[p] = hashlib.sha256(fh.read()).hexdigest()
        for x in dirs:
            p = os.path.join(d, x)
            if os.path.islink(p):
                out[p] = "link:" + os.readlink(p)
    return out


TMP = tempfile.mkdtemp(prefix="bothy-collector-")
try:
    home = os.path.join(TMP, "home")
    projects = os.path.join(home, "projects")
    checkout = os.path.join(projects, "bothy")
    app_copy = os.path.join(checkout, "apps", "bothy-collector")
    os.makedirs(app_copy)
    for f in ("collect.py", "placement.yml", "reads.toml"):
        shutil.copy2(os.path.join(APP, f), os.path.join(app_copy, f))
    # The checkout's own default output directory exists, as it does in a real
    # checkout - so "nothing written" is tested against a place it COULD write.
    os.makedirs(os.path.join(checkout, "apps", "bothy-web", "data"))

    # Declarations: the checkout itself, one grouped project, and an alias of it.
    with open(os.path.join(checkout, "project.dev.yml"), "w") as fh:
        fh.write("key: bothy\nname: Bothy (dev checkout)\nservices: []\n")
    grouped = os.path.join(projects, "group", "app")
    os.makedirs(grouped)
    with open(os.path.join(grouped, "project.dev.yml"), "w") as fh:
        fh.write("key: app\nname: App\nservices: []\n")
    os.symlink(grouped, os.path.join(projects, "app-alias"))
    os.symlink(checkout, os.path.join(projects, "bothy-alias"))
    # Outside PROJECTS_ROOT, where ~/projects would be if the default were used.
    decoy = os.path.join(TMP, "decoy-home", "projects", "decoy")
    os.makedirs(decoy)
    with open(os.path.join(decoy, "project.dev.yml"), "w") as fh:
        fh.write("key: decoy\nname: Decoy\nservices: []\n")

    stubs = os.path.join(TMP, "bin")
    os.makedirs(stubs)
    for tool in ("docker", "kubectl"):
        p = os.path.join(stubs, tool)
        with open(p, "w") as fh:
            fh.write("#!/bin/sh\nexit 1\n")
        os.chmod(p, 0o755)

    state = os.path.join(TMP, "state", "web-data")
    env = {
        "PATH": stubs + os.pathsep + os.environ.get("PATH", ""),
        # HOME is the DECOY's home: a run that ignored PROJECTS_ROOT and fell
        # back to ~/projects would find the decoy and nothing else.
        "HOME": os.path.join(TMP, "decoy-home"),
        "PROJECTS_ROOT": projects,
        "BOTHY_WEB_DATA": state,
        "BOTHY_COLLECTOR_KUBECONFIG": os.path.join(TMP, "no-kubeconfig"),
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    if "PYTHONPATH" in os.environ:
        env["PYTHONPATH"] = os.environ["PYTHONPATH"]

    before = fingerprint(projects)
    r = subprocess.run([sys.executable, os.path.join(app_copy, "collect.py")],
                       env=env, cwd=TMP, capture_output=True, text=True, timeout=120)
    say(r.returncode == 0, "the collector runs with the checkout under PROJECTS_ROOT",
        (r.stderr.strip().splitlines() or [""])[-1][:60])
    after = fingerprint(projects)

    out = os.path.join(state, "projects.json")
    say(os.path.isfile(out), "projects.json is written into BOTHY_WEB_DATA", out[len(TMP):])
    doc = json.load(open(out)) if os.path.isfile(out) else {"projects": []}
    keys = [p.get("key") for p in doc.get("projects", [])]
    say(keys.count("bothy") == 1, "the checkout's own project is listed ONCE",
        str(keys))
    say(keys.count("app") == 1, "a project reached through an alias is listed ONCE",
        str(keys))
    say("decoy" not in keys, "the scan follows PROJECTS_ROOT, not ~/projects", str(keys))
    say(before == after, "nothing under the projects root changed (no checkout written)",
        f"{len(set(after) ^ set(before))} added/removed, "
        f"{sum(1 for k in before if k in after and before[k] != after[k])} changed")

    # Absolute only: a relative override is an error, and it writes NOTHING -
    # it does not quietly fall back to the checkout's default.
    for var, val in (("PROJECTS_ROOT", "projects"), ("BOTHY_WEB_DATA", "web-data"),
                     ("BOTHY_COLLECTOR_OUT", "out/projects.json")):
        before = fingerprint(projects)
        r = subprocess.run([sys.executable, os.path.join(app_copy, "collect.py")],
                           env={**env, var: val}, cwd=TMP, capture_output=True,
                           text=True, timeout=120)
        say(r.returncode != 0 and "absolute" in r.stderr,
            f"a relative {var} is refused", (r.stderr.strip().splitlines() or [""])[-1][:60])
        say(fingerprint(projects) == before and not os.path.exists(os.path.join(TMP, val)),
            f"...and nothing is written for it", "")
finally:
    shutil.rmtree(TMP, ignore_errors=True)

print()
if bad:
    print(f"{bad} FAILED")
    sys.exit(1)
print("all pass")
