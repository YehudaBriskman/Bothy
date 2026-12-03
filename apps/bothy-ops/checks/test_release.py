#!/usr/bin/env python3
"""The updater on an INSTALLED box (#538): the release, not git main.

Run: python3 checks/test_release.py

No docker, no network, no systemd, no git: a throwaway install root with a
receipt, and a fake `bothy` binary (a shell script) that answers `version`,
`--json update --check` and `update --to vX`, the last one rewriting the receipt
exactly as cli/internal/install/update.go does on success, on a rolled-back
failure, on a refusal before anything changed, and when it is killed mid-way.

  LAYOUT    BOTHY_LAYOUT=installed is the only switch; absent is the checkout
  NO GIT    with BOTHY_LAYOUT=installed nothing runs git: discovery, plans, the
            executor and the night job, with subprocess.run counted; and
            hostio.run refuses a git argv outright
  DISCOVER  available.json gets the release block; plans/bothy.json is a release
            plan; every other component is refused as "follows the Bothy release";
            no group or config row is left behind
  PLAN      receipt -> newest release; level and confirm; an id that is stable and
            moves with the receipt; every refusal (in-progress, pending module,
            nothing newer, a receipt changed since discovery, a wrong --target, a
            release rolled back before)
  EXECUTE   the same spool request as the own-code row: succeeded (receipt and
            binary say the new release), rolled_back (bothy update's own rollback,
            last_update_error recorded, the tag blocked), aborted (nothing changed),
            failed (receipt left in-progress); a stale plan id is refused
  WATCH     the timer program records the job for a dead executor, and does
            nothing once the executor disarmed it
  NIGHT     the night job on an installed box reads bothy-backup.service and a
            fresh state archive, and with a good backup finds nothing eligible
  SERVE     bothy-ops copies the release plan and the release block through its
            allow-list, and reports the layout
"""
import datetime as dt
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
SVC = os.path.dirname(HERE)
sys.path.insert(0, SVC)
os.environ.setdefault("ADMIN_AUDIT_LOG", os.devnull)
os.environ.pop("BOTHY_LAYOUT", None)

import updater  # noqa: E402,F401
from updater import __main__ as cli  # noqa: E402
from updater import auto, executor, hostio, layout, plans, record, release  # noqa: E402
from updater.config import Config  # noqa: E402

import updates  # noqa: E402

fails: list[str] = []


def ok(cond: bool, label: str) -> None:
    print(("  PASS  " if cond else "  FAIL  ") + label)
    if not cond:
        fails.append(label)


TMP = tempfile.mkdtemp(prefix="bothy-release-unit-")
ROOT = os.path.join(TMP, "share", "bothy")
BIN = os.path.join(TMP, "bin", "bothy")
os.makedirs(ROOT)
os.makedirs(os.path.dirname(BIN))
# The fake binary. Its own version lives beside it; FAKE_MODE beside that says
# what the next `update` does. It writes the receipt the way update.go does.
FAKE = r'''#!/usr/bin/env python3
import json, os, sys, time
here = os.path.dirname(os.path.abspath(sys.argv[0]))
ver = open(os.path.join(here, "VERSION")).read().strip()
args = sys.argv[1:]
if args == ["version"]:
    print(f"bothy {ver} (fake)"); sys.exit(0)
if args[:3] == ["--json", "update", "--check"]:
    latest = open(os.path.join(here, "LATEST")).read().strip()
    print(json.dumps({"schema": 1, "kind": "installed", "current": ver, "latest": latest, "tag": "v" + latest,
                      "updateAvailable": True}))
    sys.exit(0)
if args and args[0] == "update":
    to = [a for a in args if a.startswith("--to=")][0][len("--to=v"):]
    root = [a for a in args if a.startswith("--root=")][0][len("--root="):]
    mode = open(os.path.join(here, "MODE")).read().strip()
    rp = os.path.join(root, "receipt.json")
    rec = json.load(open(rp))
    print(f"bothy update: {rec['version']} -> {to}")
    if mode == "ok":
        rec.update(previous={"version": rec["version"]}, version=to, status="complete", last_update_error="",
                   updated_at=time.strftime("%Y-%m-%dT%H:%M:%S.%fZ"), manifest_sha256="b" * 64)
        open(os.path.join(here, "VERSION"), "w").write(to)
    elif mode == "fail":
        print("update FAILED at verify: bytes differ"); print("rolled back: verified by bytes")
        rec.update(last_update_error="verify: bothy-web serves other bytes", updated_at="later")
        json.dump(rec, open(rp, "w")); sys.exit(1)
    elif mode == "abort":
        print("preflight: FAIL disk"); sys.exit(1)
    elif mode == "kill":
        rec.update(status="in-progress", version=to); json.dump(rec, open(rp, "w")); sys.exit(137)
    json.dump(rec, open(rp, "w"))
    sys.exit(0)
print("unexpected: " + " ".join(args), file=sys.stderr); sys.exit(64)
'''
open(BIN, "w").write(FAKE)
os.chmod(BIN, 0o755)


def fake(name: str, value: str) -> None:
    open(os.path.join(os.path.dirname(BIN), name), "w").write(value)


def receipt(version: str = "0.4.0", status: str = "complete", **kw) -> dict:
    doc = {"schema": 2, "status": status, "mode": "full", "version": version, "commit": "c" * 40,
           "manifest_sha256": "a" * 64, "data_dir": ROOT, "updated_at": "2026-12-01T03:00:00Z", **kw}
    hostio.write_json(os.path.join(ROOT, "receipt.json"), doc)
    return doc


def runner(argv, log_path, timeout, unit):
    with open(log_path, "a") as fh:
        return subprocess.run(argv, stdout=fh, stderr=subprocess.STDOUT, timeout=timeout, check=False).returncode


REPO = os.path.dirname(os.path.dirname(SVC))
cfg = Config(repo=REPO, state=os.path.join(TMP, "state"), backups=os.path.join(TMP, "backups"), textfile=None,
             layout="installed", install_root=ROOT, bothy_bin=BIN, release_runner=runner, release_arm=False)
CAT = updates.load(cfg.catalog)

print("── LAYOUT: one variable decides ─────────────────────────────────")
ok(layout.current() == "checkout" and not Config(state=os.path.join(TMP, "x")).installed,
   "no BOTHY_LAYOUT: the checkout (the default, so the live box is unchanged)")
os.environ["BOTHY_LAYOUT"] = "Installed"
ok(layout.current() == "checkout", "anything but exactly `installed` is the checkout")
os.environ["BOTHY_LAYOUT"] = "installed"
ok(layout.current() == "installed" and Config(state=os.path.join(TMP, "x")).installed,
   "BOTHY_LAYOUT=installed: the installed layout")
os.environ["BOTHY_UPDATES_STATE"] = os.path.join(TMP, "stack-updates")
ok(Config().state == os.path.join(TMP, "stack-updates"),
   "BOTHY_UPDATES_STATE (host.env) is where the state goes: the stack's bothy-ops/state/updates")
del os.environ["BOTHY_UPDATES_STATE"]
rc, _, err = hostio.run(["git", "status"])
ok(rc == 127 and "never run on an installed box" in err, "hostio.run refuses git on an installed box")

# Count every process this test starts from here on: none may be git.
REAL_RUN = subprocess.run
STARTED: list[list[str]] = []


def counting_run(argv, *a, **kw):
    STARTED.append(list(argv) if isinstance(argv, (list, tuple)) else [str(argv)])
    return REAL_RUN(argv, *a, **kw)


subprocess.run = counting_run

print()
print("── DISCOVER: the release signal, and the plans it implies ───────")
receipt()
fake("VERSION", "0.4.0")
fake("LATEST", "0.4.1")
fake("MODE", "ok")
# Leftovers of an earlier layout: discovery on an installed box removes them.
for d in (cfg.groups, cfg.configs):
    os.makedirs(d, exist_ok=True)
    hostio.write_json(os.path.join(d, "stale.json"), {"x": 1})
ok(release.discover_main(cfg, quiet=True) == 0, "discovery runs")
av = hostio.read_json(cfg.available)
r = av.get("release") or {}
ok(av.get("layout") == "installed" and av.get("components") == {}, "available.json: layout installed, no component")
ok(r.get("current") == "0.4.0" and r.get("latest") == "0.4.1" and r.get("updateAvailable") is True
   and r.get("tag") == "v0.4.1", f"…and the release block: 0.4.0 -> 0.4.1 ({r.get('current')} -> {r.get('latest')})")
bp = plans.read_plan(cfg, "bothy")
ok(bp and bp.get("ok") and bp["plan"].get("kind") == "release", "plans/bothy.json is a release plan")
gp = plans.read_plan(cfg, "grafana")
ok(gp and not gp.get("ok") and "follows the Bothy release" in gp.get("reason", ""),
   f"every other component is refused as following the release ({str(gp.get('reason'))[:70]})")
ok(not [n for d in (cfg.groups, cfg.configs) for n in os.listdir(d)], "no group or config row is left behind")

print()
print("── PLAN: receipt -> the newest release, and every refusal ──────")
p = bp["plan"]
ok(p["from"]["version"] == "0.4.0" and p["to"]["version"] == "0.4.1" and p["to"]["tag"] == "v0.4.1",
   "from the receipt's release to the newest")
ok(p["level"] == "patch" and p["confirm"] == "click", "a patch is one click")
ok(p["changelog"] == "https://github.com/BothyBox/bothy/releases/tag/v0.4.1", "the release notes are linked")
ok(plans.plan("bothy", cfg=cfg, catalog=CAT, available=av)["id"] == p["id"], "the id is stable for the same facts")
fake("LATEST", "1.0.0")
av2 = release.available_doc(cfg, 0.0)
p2 = plans.plan("bothy", cfg=cfg, catalog=CAT, available=av2)
ok(p2["level"] == "major" and p2["confirm"] == "type-name" and p2["id"] != p["id"],
   "a major is a typed name, and the id moves with the target")
fake("LATEST", "0.4.1")


def refused(rec: dict | None, avail: dict, want: str, label: str, target: str | None = None) -> None:
    if rec is not None:
        receipt(**rec)
    try:
        plans.plan("bothy", target, cfg=cfg, catalog=CAT, available=avail)
        ok(False, f"{label}: planned anyway")
    except plans.PlanRefused as e:
        ok(want in str(e), f"{label} ({str(e)[:80]})")


refused({"status": "in-progress"}, av, "not complete", "a receipt in-progress is refused")
refused({"pending": {"op": "add", "module": "logs", "from": []}}, av, "unfinished", "a pending module change")
refused({"version": "0.4.1"}, av, "receipt changed since discovery", "a receipt that moved since discovery")
refused({"version": "0.4.1"}, release.available_doc(cfg, 0.0), "nothing to deploy", "nothing newer")
receipt()
refused(None, av, "is not the newest", "a --target that is not the newest", target="v0.4.2")
refused(None, {"version": 1, "components": {}}, "not discovered", "no release block yet")
os.makedirs(cfg.own_dir, exist_ok=True)
hostio.write_json(os.path.join(cfg.own_dir, release.BLOCKED), {"tag": "v0.4.1", "at": "x", "why": "y"})
refused(None, av, "rolled back on this box", "a release rolled back before is not offered again")
os.unlink(os.path.join(cfg.own_dir, release.BLOCKED))
try:
    plans.plan("grafana", cfg=cfg, catalog=CAT, available=av)
    ok(False, "grafana planned on an installed box")
except plans.PlanRefused as e:
    ok("follows the Bothy release" in str(e), "a third-party component never has its own plan")


def job(mode: str) -> dict:
    """One Update click: discovery, the request bothy-ops writes, one drain."""
    fake("MODE", mode)
    release.discover_main(cfg, quiet=True)
    doc = plans.read_plan(cfg, "bothy")
    assert doc and doc.get("ok"), doc
    jid = cli.write_request(cfg, "bothy", doc["plan"]["id"], True, "someone (a test)")
    executor.run_spool(cfg, log=lambda m: None, rediscover=False)
    return next(h for h in record.history(cfg, 10) if h.get("id") == jid)


print()
print("── EXECUTE: bothy update, and what the receipt says after ───────")
h = job("ok")
ok(h["state"] == "succeeded" and h["from"]["version"] == "0.4.0" and h["to"]["version"] == "0.4.1",
   f"succeeded: 0.4.0 -> 0.4.1 ({h['state']}: {h.get('error') or h.get('note')})")
st = hostio.read_json(cfg.status_file)["job"]
ok([s["name"] for s in st["steps"]] == ["validate", "preflight", "arm", "apply", "verify", "record"]
   and all(s["state"] == "ok" for s in st["steps"]), "every step of a release job is ok, in order")
ok(release.read_receipt(cfg)["version"] == "0.4.1", "…the receipt says 0.4.1")
ok(not [n for n in os.listdir(cfg.own_dir) if n.endswith(".armed.json")], "…and the watch is disarmed")

receipt("0.4.1")
fake("VERSION", "0.4.1")
fake("LATEST", "0.4.2")
h = job("fail")
ok(h["state"] == "rolled_back" and "rolled back to 0.4.1" in json.dumps(hostio.read_json(cfg.status_file)),
   f"bothy update's own rollback is recorded as rolled_back ({h['state']})")
ok(release.blocked(cfg).get("tag") == "v0.4.2", "…and v0.4.2 is not offered again")
release.discover_main(cfg, quiet=True)
ok("rolled back on this box" in (plans.read_plan(cfg, "bothy") or {}).get("reason", ""),
   "…the next discovery's plan says so")
os.unlink(os.path.join(cfg.own_dir, release.BLOCKED))

receipt("0.4.1")
h = job("abort")
ok(h["state"] == "aborted" and "before it changed anything" in (h.get("error") or ""),
   f"a refusal inside bothy update is aborted, nothing changed ({h.get('error')})")

receipt("0.4.1")
h = job("kill")
ok(h["state"] == "failed" and "bothy install" in (h.get("error") or ""),
   f"a receipt left in-progress fails, naming the command that resumes it ({str(h.get('error'))[:60]})")

receipt("0.4.1")
fake("MODE", "ok")
release.discover_main(cfg, quiet=True)
doc = plans.read_plan(cfg, "bothy")
receipt("0.4.1", updated_at="moved")  # the receipt changes after the plan was written
jid = cli.write_request(cfg, "bothy", doc["plan"]["id"], True, "someone (a test)")
executor.run_spool(cfg, log=lambda m: None, rediscover=False)
h = next(x for x in record.history(cfg, 10) if x.get("id") == jid)
ok(h["state"] == "refused" and "stale" in (h.get("error") or ""), f"a stale plan id is refused ({h.get('error')})")

print()
print("── WATCH: the timer for a dead executor ─────────────────────────")
receipt("0.4.1")
fake("VERSION", "0.4.2")
JOB = "f" * 32
rec_ = record.Recorder(cfg, record.new_job({"component": "bothy", "requestedBy": "x"}, f"{JOB}.json",
                                           record.RELEASE_STEPS))
armed = os.path.join(cfg.own_dir, f"{JOB}.armed.json")
spec = {"v": 1, "kind": "release", "job": JOB, "component": "bothy", "from": "0.4.1", "to": "0.4.2",
        "tag": "v0.4.2", "unit": release.unit_name(JOB), "before": release.receipt_facts(release.read_receipt(cfg)),
        "cfg": {"state": cfg.state, "backups": cfg.backups, "textfile": None, "layout": "installed",
                "install_root": ROOT, "bothy_bin": BIN, "own_rollback_after": 600}}
hostio.write_json(armed, spec)
receipt("0.4.2")  # `bothy update` finished on its own, after the executor died
ok(release.main_timer(os.path.realpath(armed), spec, active=lambda u: False) == 0, "the watch runs")
h = next((x for x in record.history(cfg, 10) if x.get("id") == JOB), {})
ok(h.get("state") == "succeeded", f"…and records the job the executor could not ({h.get('state')})")
ok(not os.path.exists(armed), "…its armed file is consumed")
hostio.write_json(os.path.join(cfg.own_dir, f"{'e' * 32}.disarmed.json"), spec)
ok(release.main_timer(os.path.join(os.path.realpath(cfg.own_dir), f"{'e' * 32}.armed.json"),
                      {**spec, "job": "e" * 32}, active=lambda u: False) == 0,
   "a watch the executor already disarmed does nothing")

print()
print("── NIGHT: the backup gate of an installed box ───────────────────")
pol = CAT.policy
ok(auto.backup_gate(cfg, pol) == ("bothy-backup.service", "state"),
   "the gate reads bothy-backup.service and the state archive")
ok(auto.backup_gate(Config(state=os.path.join(TMP, "x"), layout="checkout"), pol)[0] == pol.require_backup,
   "a checkout box keeps the catalog's require_backup")
now = dt.datetime(2026, 12, 3, 3, 31).astimezone()
cut = now.replace(hour=3, minute=0).timestamp()
asked: list[str] = []
props = {"LoadState": "loaded", "ActiveState": "inactive", "Result": "exit-code", "ExecMainStatus": "1",
         "ExecMainExitTimestamp": f"@{int(cut) + 240}"}
env = auto.Env(now=lambda: now, backup_props=lambda unit: (asked.append(unit), dict(props))[1],
               doctor=lambda c, cid, p: (True, "green"), refresh_plans=lambda c, cat: plans.write_all(c, cat))
d = auto.decide(cfg, env, CAT)
ok(d.outcome == "skipped" and "bothy-backup.service FAILED" in d.reason and asked == ["bothy-backup.service"],
   f"a failed backup tonight: the night is skipped ({d.reason[:70]})")
props.update(Result="success", ExecMainStatus="0")
d = auto.decide(cfg, env, CAT)
ok(d.outcome == "skipped" and "older than" in d.reason, "a successful unit with no fresh state archive: skipped")
os.makedirs(os.path.join(cfg.backups, "state"), exist_ok=True)
arc = os.path.join(cfg.backups, "state", "state-tonight.tar.gz")
open(arc, "w").write("x")
os.utime(arc, (cut + 180, cut + 180))
d = auto.decide(cfg, env, CAT)
ok(d.outcome == "skipped" and "nothing eligible" in d.reason,
   f"a good backup: nothing eligible - no component moves on its own, and Bothy is never automatic ({d.reason[:60]})")

print()
print("── NO GIT anywhere above ────────────────────────────────────────")
gits = [a for a in STARTED if a and os.path.basename(a[0]) == "git"]
ok(STARTED and not gits, f"{len(STARTED)} processes started, none of them git ({gits[:2]})")
subprocess.run = REAL_RUN

print()
print("── SERVE: bothy-ops' allow-list ─────────────────────────────────")
os.environ["UPDATES_AVAILABLE"] = cfg.available
updates.CATALOG = CAT
receipt("0.4.1")
fake("VERSION", "0.4.1")
fake("LATEST", "0.4.3")
release.discover_main(cfg, quiet=True)
served = updates._plan(plans.read_plan(cfg, "bothy")["plan"])
ok(served and served["kind"] == "release" and served["release"]["to"] == "0.4.3"
   and served["release"]["tag"] == "v0.4.3", "the release plan passes, with its release block")
junk = dict(plans.read_plan(cfg, "bothy")["plan"])
junk["release"] = {"from": "../../x", "to": "0.4.3; rm", "tag": "vX", "watchAfter": True}
s2 = updates._plan(junk)["release"]
ok(s2["from"] is None and s2["to"] is None and s2["tag"] is None and s2["watchAfter"] is None,
   "…and junk in it is dropped field by field")
rb = updates._release_block(hostio.read_json(cfg.available))
ok(rb and rb["current"] == "0.4.1" and rb["latest"] == "0.4.3" and rb["updateAvailable"] is True,
   "the release block is served")
ok(updates._release_block({"release": "nope"}) is None, "a malformed block is not")

os.environ.pop("BOTHY_LAYOUT", None)
shutil.rmtree(TMP, ignore_errors=True)
print()
print(f"{len(fails)} FAILED" if fails else "all passed")
sys.exit(1 if fails else 0)
