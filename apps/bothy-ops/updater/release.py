"""The installed layout's source: the release, not git main (#538, step 9 of #544).

On a box made by `bothy install` there is no checkout. What runs is what the
receipt (`<root>/receipt.json`) records, digest by digest, from the release
manifest of ONE release; the only thing that can move is that release, and the
binary already knows how to move it: `bothy update` verifies the next release
exactly as install does (manifest, checksums.txt, attestation), swaps the
binary keeping `bothy.prev`, applies the stack, verifies it by bytes, and on any
failure restores the previous receipt's files and digests and proves THEM by
bytes before it reports the failure (cli/internal/install/update.go).

So the updater here is a scheduler and a recorder around that one command:

  discover   `bothy --json update --check` (the read-only release signal of
             update-paths.md section 5) plus the receipt -> available.json's
             `release` block. No git, no registry, no compose file.
  plan       the own-code component (`bothy`) gets a plan of kind `release`:
             receipt version -> the newest stable release. Every OTHER component
             is refused with the reason: on an installed box its image is the
             release manifest's digest, so it moves with the release, never on
             its own (no per-component pin edits).
  request    the SAME request bothy-ops writes for the own-code row today: a
             component id and a plan id the host wrote. Which flow runs is the
             HOST's decision (its layout), never the request's.
  execute    validate (plan recomputed, same id) -> preflight (receipt complete
             and unchanged, the binary is there, a systemd user manager) -> arm
             (a rollback-watch timer) -> apply (`bothy update --to <tag>` in its
             own transient user unit, so it survives this process) -> verify (the
             receipt and the binary say what they should) -> record.

The rollback is bothy update's own. The timer armed around it does not roll back
by itself: it covers a DEAD EXECUTOR. When it fires and the update unit is still
running it re-arms for another own_rollback_after (the 10 minutes); when the unit
has ended it reads the receipt and finishes the job's record. A receipt left
`in-progress` (the update itself was killed) is recorded as failed with the
command that resumes it - `bothy install` re-applies what the receipt names.

There is no `git` anywhere in this module, and hostio.run() refuses one on an
installed box, so a forgotten code path elsewhere fails closed.
"""

from __future__ import annotations

import errno
import json
import os
import re
import shutil
import sys
import time

import updates

from . import OPS, hostio, record
from .config import Config
from .hostio import HostError, iso, run, tail
from .plans import PLAN_VERSION, PlanRefused, _home, _material_id

KIND = "release"
BLOCKED = "release-blocked.json"
_VER = re.compile(r"v?(\d{1,5})\.(\d{1,5})\.(\d{1,5})")
_JOB = re.compile(r"[0-9a-f]{32}")
MAX_RECEIPT = 256 * 1024
MAX_LOG_TAIL = 400


class Refuse(Exception):
    """Pre-flight said no."""


class StepError(Exception):
    """A step failed after pre-flight."""


# ══ versions and the receipt ══════════════════════════════════════════════════

def norm(v: object) -> str | None:
    """"v0.4.1" / "0.4.1" -> "0.4.1"; anything else -> None."""
    m = _VER.fullmatch(v) if isinstance(v, str) else None
    return ".".join(m.groups()) if m else None


def _key(v: str) -> tuple[int, int, int]:
    a, b, c = (int(x) for x in v.split("."))
    return a, b, c


def level(frm: str, to: str) -> str | None:
    """patch | minor | major for a release step, None when `to` is not newer.
    BothyBox's own rule (updates.classify_release), so a crossing from dated
    versions to semver is a major, exactly as on a checkout box."""
    f, t = updates.parse_version("v" + frm), updates.parse_version("v" + to)
    return updates.classify_release(f, t) if f and t else None


def read_receipt(cfg: Config) -> dict:
    """The receipt as JSON. Raises PlanRefused with a sentence for the page."""
    if not cfg.install_root or not os.path.isabs(cfg.install_root):
        raise PlanRefused("BOTHY_INSTALL_ROOT is not set - this updater runs from `bothy host install "
                          "--with updater`, which writes it into host.env")
    try:
        doc = hostio.read_json(cfg.receipt_file, MAX_RECEIPT)
    except FileNotFoundError:
        raise PlanRefused(f"there is no receipt at {_home(cfg.receipt_file)} - nothing is installed here") from None
    except (OSError, ValueError, HostError) as e:
        raise PlanRefused(f"the receipt could not be read ({type(e).__name__})") from None
    if not isinstance(doc, dict) or not norm(doc.get("version")):
        raise PlanRefused("the receipt names no release version")
    return doc


def receipt_facts(rec: dict) -> dict:
    """What a plan and the page may say about a receipt - never its secrets
    (a receipt holds none, but its inputs are box-specific: not copied)."""
    prev = rec.get("previous") if isinstance(rec.get("previous"), dict) else {}
    pend = rec.get("pending")
    return {"version": norm(rec.get("version")), "status": rec.get("status") if isinstance(rec.get("status"), str)
            else None, "mode": rec.get("mode") if isinstance(rec.get("mode"), str) else None,
            "manifestSha256": rec.get("manifest_sha256") if isinstance(rec.get("manifest_sha256"), str) else None,
            "updatedAt": rec.get("updated_at") if isinstance(rec.get("updated_at"), str) else None,
            "lastUpdateError": (rec.get("last_update_error") or None) if isinstance(rec.get("last_update_error"),
                                                                                    str) else None,
            "previous": norm(prev.get("version")),
            "pending": pend.get("op") if isinstance(pend, dict) and isinstance(pend.get("op"), str) else None}


def binary(cfg: Config) -> str | None:
    """The `bothy` binary: BOTHY_BIN (host.env), else `bothy` on the unit's PATH."""
    b = cfg.bothy_bin or shutil.which("bothy") or ""
    return b if b and os.path.isabs(b) and os.access(b, os.X_OK) else None


def binary_version(path: str) -> str | None:
    rc, out, _ = run([path, "version"], timeout=20)
    m = re.match(r"bothy (\S+)", out or "")
    return norm(m.group(1)) if rc == 0 and m else None


# ══ discovery: the release signal, for available.json ═════════════════════════

def check(cfg: Config) -> dict:
    """`bothy --json update --check`: the newest stable release (one GitHub call).

    Read-only: it downloads nothing and writes nothing (update-paths.md s5)."""
    if callable(cfg.release_check):
        return cfg.release_check(cfg)
    b = binary(cfg)
    if not b:
        return {"error": "the bothy binary was not found (BOTHY_BIN, or `bothy` on PATH)", "errorKind": "other"}
    rc, out, err = run([b, "--json", "update", "--check", f"--root={cfg.install_root}"], timeout=90)
    try:
        doc = json.loads(out)
    except ValueError:
        return {"error": f"`bothy update --check` exited {rc}: {tail(err or out, 200)}", "errorKind": "other"}
    return doc if isinstance(doc, dict) else {"error": "`bothy update --check` printed no object",
                                               "errorKind": "other"}


def discover(cfg: Config) -> dict:
    """available.json's `release` block: the receipt's release, the newest one, and why not."""
    out: dict = {"checkedAt": iso(), "current": None, "binary": None, "latest": None, "tag": None,
                 "updateAvailable": False, "error": None, "errorKind": None, "receipt": None}
    try:
        rec = read_receipt(cfg)
        out["receipt"] = receipt_facts(rec)
        out["current"] = out["receipt"]["version"]
    except PlanRefused as e:
        out["error"], out["errorKind"] = str(e), "receipt"
        return out
    doc = check(cfg)
    out["binary"] = norm(doc.get("current"))
    latest, tag = norm(doc.get("latest")), doc.get("tag")
    if latest and isinstance(tag, str) and norm(tag) == latest:
        out["latest"], out["tag"] = latest, f"v{latest}"
        out["updateAvailable"] = level(out["current"], latest) is not None
    if isinstance(doc.get("error"), str) and doc["error"]:
        out["error"] = doc["error"][:300]
        out["errorKind"] = doc.get("errorKind") if doc.get("errorKind") in ("rate-limited", "offline",
                                                                             "other") else "other"
    return out


def available_doc(cfg: Config, t0: float) -> dict:
    """The whole available.json of an installed box: no component was discovered
    on its own (each follows the release), and the release block says what is newer."""
    return {"version": 1, "generatedAt": iso(), "layout": "installed", "components": {},
            "release": discover(cfg), "calls": 1, "durationMs": int((time.monotonic() - t0) * 1000)}


def discover_main(cfg: Config, *, write_plans: bool = True, quiet: bool = False) -> int:
    """discover_updates.py on an installed box: the release signal, the plans, nothing else."""
    from . import plans
    t0 = time.monotonic()
    doc = available_doc(cfg, t0)
    hostio.ensure_dir(cfg.state, 0o700)
    hostio.write_json(cfg.available, doc)
    r = doc["release"]
    if write_plans:
        got = plans.write_all(cfg, None, doc)
        n = sum(1 for v in got.values() if not v.startswith("- "))
        print(f"plans: {n} deployable of {len(got)} -> {cfg.plans}", file=sys.stderr)
    msg = (f"release: this box runs {r['current'] or '?'}; the newest is {r['latest'] or '?'}"
           + (" - an update is available" if r["updateAvailable"] else "")
           + (f" ({r['error']})" if r["error"] else ""))
    if not quiet:
        print(msg)
    print(f"{msg} -> {cfg.available}", file=sys.stderr)
    return 0


# ══ the plan ══════════════════════════════════════════════════════════════════

def follows_release(cid: str) -> PlanRefused:
    return PlanRefused(f"on an installed box {cid} follows the Bothy release: its image is the release manifest's "
                       "digest, so it moves when Bothy is updated (the Bothy row), never on its own",
                       short="follows the Bothy release")


def blocked(cfg: Config) -> dict | None:
    try:
        b = hostio.read_json(os.path.join(cfg.own_dir, BLOCKED))
    except (OSError, ValueError, HostError):
        return None
    return b if isinstance(b, dict) else None


def plan(comp: updates.Component, cfg: Config, available: dict | None, target: str | None = None) -> dict:
    rec = read_receipt(cfg)
    facts = receipt_facts(rec)
    if facts["status"] != "complete":
        raise PlanRefused(f"the receipt says {facts['status'] or 'nothing'!s}, not complete - the last install or "
                          "update did not finish; `bothy install` on the host resumes it")
    if facts["pending"]:
        raise PlanRefused(f"a `bothy module {facts['pending']}` is unfinished - re-run it (or `bothy module "
                          "rollback`) on the host first")
    r = (available or {}).get("release")
    if not isinstance(r, dict):
        raise PlanRefused("the release was not discovered yet - the discovery timer, or `bothy-updates-discover`, "
                          "writes it")
    frm = facts["version"]
    to = norm(r.get("latest"))
    if not to:
        raise PlanRefused(f"the newest release is not known: {r.get('error') or 'discovery found none'}")
    if r.get("current") and norm(r.get("current")) != frm:
        raise PlanRefused("the receipt changed since discovery looked (a `bothy update` from a shell?) - "
                          "discovery runs again after every job; reload")
    lv = level(frm, to)
    if lv is None:
        raise PlanRefused(f"nothing to deploy: this box runs release {frm}, the newest stable release is {to}")
    tag = f"v{to}"
    if target is not None and norm(target) != to:
        raise PlanRefused(f"{target} is not the newest release ({tag}) - the updater deploys only that")
    b = blocked(cfg)
    if b and norm(b.get("tag")) == to:
        raise PlanRefused(f"{tag} was rolled back on this box at {b.get('at')} ({str(b.get('why'))[:120]}) - it is "
                          f"not offered again until a newer release, or until "
                          f"{_home(os.path.join(cfg.own_dir, BLOCKED))} is deleted")
    after_m = max(1, cfg.own_rollback_after // 60)
    material = {
        "v": PLAN_VERSION, "kind": KIND, "component": comp.id, "class": comp.cls,
        "from": {"image": f"bothy {frm}", "version": frm, "manifestSha256": facts["manifestSha256"],
                 "updatedAt": facts["updatedAt"]},
        "to": {"image": f"bothy {to}", "version": to, "tag": tag},
        "root": cfg.install_root, "mode": facts["mode"],
    }
    return {
        **material,
        "id": _material_id(material),
        "title": comp.title,
        "createdAt": iso(),
        "discoveredAt": (available or {}).get("generatedAt"),
        "level": lv,
        "confirm": "type-name" if lv == "major" else "click",
        "from": {**material["from"], "tag": f"v{frm}", "digest": None, "container": None},
        "to": {**material["to"], "digest": None},
        "pin": {"file": None, "service": None, "line": None, "commit": None},
        "changelog": updates.changelog_url(comp.changelog, to),
        "oneWay": False, "oneWayWhy": None,
        "restarts": ["every container of this box whose digest the release changes"],
        "recipe": None,
        "downtime": ("each container whose digest changes is recreated by `docker compose up --wait`; this page "
                     "and its API are away while bothy-ops and the edge are, and reconnect on their own"),
        "signedOut": "nobody, unless the release changes the login stack",
        "snapshot": {"kind": None, "what": (f"`bothy update` copies the receipt and the generated files to "
                                            f"{_home(os.path.join(cfg.install_root, 'previous'))}/ and keeps the "
                                            "previous binary as bothy.prev and the previous images"),
                     "dir": _home(os.path.join(cfg.install_root, "previous")) + "/", "estimateBytes": None},
        "preflight": [
            "the plan is still current: the receipt and the newest release are read again and give this id",
            f"the receipt says release {frm}, complete, with no module change pending",
            "the bothy binary is present, and a systemd user manager runs (the update and its watch live there)",
            "no other update is running (one global lock)",
            "`bothy update` then runs its own: release-manifest.json against checksums.txt, the attestation when "
            "`gh` is present, no downgrade, ports and disk",
        ],
        "verify": [
            f"`bothy update` proves every container of release {to} by bytes before it reports success",
            f"the receipt says release {to}, complete, with no update error",
            f"the bothy binary reports {to}",
        ],
        "rollback": (f"`bothy update` rolls back by itself: any failure restores the previous receipt's files and "
                     f"digests, proves release {frm} by bytes, records last_update_error and puts the previous binary "
                     f"back. A watch timer is armed around it and re-armed every {after_m} min while it runs, so a "
                     "dead updater still ends in a record. A rolled-back release is not offered again."),
        "release": {"from": frm, "to": to, "tag": tag, "mode": facts["mode"], "root": _home(cfg.install_root),
                    "lastUpdateError": facts["lastUpdateError"], "previous": facts["previous"],
                    "watchAfter": cfg.own_rollback_after},
    }


# ══ the job ═══════════════════════════════════════════════════════════════════

def _paths(cfg: Config, job: str) -> dict[str, str]:
    base = os.path.join(cfg.own_dir, job)
    return {**{k: f"{base}.{k}.json" for k in ("armed", "firing", "disarmed", "result")}, "log": f"{base}.release.log"}


def _claim(src: str, dst: str) -> bool:
    try:
        os.rename(src, dst)
        return True
    except OSError as e:
        if e.errno == errno.ENOENT:
            return False
        raise


def unit_name(job: str) -> str:
    return f"bothy-release-{job[:12]}"


def _user_env() -> dict:
    from .owncode import user_env
    return user_env()


def _log_tail(path: str) -> str:
    try:
        with open(path, "rb") as fh:
            fh.seek(0, os.SEEK_END)
            fh.seek(max(0, fh.tell() - 4096))
            text = fh.read().decode(errors="replace")
    except OSError:
        return ""
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    return " | ".join(lines[-4:])[-MAX_LOG_TAIL:]


def default_runner(argv: list[str], log_path: str, timeout: int, unit: str) -> int:
    """`bothy update` in its OWN transient user unit, waited for. Its own unit so
    that a dead or restarted executor does not take the update down with it."""
    keep = ("PATH", "HOME", "USER", "LANG", "DOCKER_HOST", "DOCKER_CONFIG", "XDG_CONFIG_HOME", "XDG_DATA_HOME")
    sd = ["systemd-run", "--user", "--quiet", "--wait", "--collect", f"--unit={unit}",
          "--description=BothyBox release update (bothy update, run by the updater)",
          f"--property=StandardOutput=append:{log_path}", f"--property=StandardError=append:{log_path}",
          *(f"--setenv={k}={os.environ[k]}" for k in keep if os.environ.get(k)),
          "--", *argv]
    rc, _, err = run(sd, timeout=timeout + 60, env=_user_env())
    if rc == 124:
        # The unit keeps running (no RuntimeMaxSec: killing `bothy update` midway
        # is the one thing that leaves a receipt in-progress); the watch records it.
        hostio.append_line(log_path, f"the updater stopped waiting after {timeout}s: {err}")
    return rc


def classify(before: dict, after: dict | None, to: str, bin_version: str | None) -> tuple[str, str]:
    """(result, detail) from the receipt before and after `bothy update`:
    succeeded | rolled_back | aborted | failed."""
    if not after:
        return "failed", "the receipt could not be read after the update"
    if after["status"] != "complete":
        return "failed", (f"the receipt says {after['status']!s}: the update was interrupted - `bothy install` on "
                          "the host resumes what the receipt names")
    if after["version"] == to and not after["lastUpdateError"]:
        if bin_version != to:
            return "failed", f"the stack runs {to} but the bothy binary reports {bin_version or 'nothing'}"
        return "succeeded", f"the receipt says release {to}, complete; the binary reports {to}"
    if after["version"] == before["version"]:
        moved = (after["updatedAt"], after["lastUpdateError"]) != (before["updatedAt"], before["lastUpdateError"])
        if moved and after["lastUpdateError"]:
            return "rolled_back", (f"`bothy update` rolled back to {before['version']} and proved it by bytes: "
                                   f"{after['lastUpdateError'][:200]}")
        return "aborted", f"the receipt is unchanged at {before['version']} - nothing was changed"
    return "failed", (f"the receipt says {after['version']}, neither {before['version']} nor {to}"
                      + (f" (last_update_error: {after['lastUpdateError'][:120]})" if after["lastUpdateError"] else ""))


def _after(cfg: Config) -> dict | None:
    try:
        return receipt_facts(read_receipt(cfg))
    except PlanRefused:
        return None


class ReleaseExecution:
    def __init__(self, cfg: Config, rec: record.Recorder, comp: updates.Component, plan_: dict) -> None:
        self.cfg = cfg
        self.rec = rec
        self.comp = comp
        self.plan = plan_
        self.job = rec.job["id"]
        self.frm = plan_["from"]["version"]
        self.to = plan_["to"]["version"]
        self.tag = plan_["to"]["tag"]
        self.paths = _paths(cfg, self.job)
        self.units: list[str] = []
        self.bin: str | None = None
        self.before: dict = {}

    def step(self, name: str, fn):
        self.rec.step(name, "running")
        try:
            out = fn()
        except (Refuse, StepError) as e:
            self.rec.step(name, "failed", str(e))
            raise
        except Exception as e:  # noqa: BLE001 - a bug must still end in a record
            self.rec.step(name, "failed", f"{type(e).__name__}: {e}")
            raise StepError(f"{name}: {type(e).__name__}: {e}") from None
        self.rec.step(name, "ok", out if isinstance(out, str) else None)
        return out

    def go(self) -> str:
        try:
            self.step("preflight", self.preflight)
        except Refuse as e:
            return self.rec.finish("refused", str(e))["state"]
        try:
            self.step("arm", lambda: self.arm(self.cfg.release_timeout + self.cfg.own_rollback_after))
        except StepError as e:
            self._disarm()
            return self.rec.finish("aborted", f"{e} - nothing was changed")["state"]
        self.rec.step("apply", "running", f"`bothy update --to {self.tag}` in {unit_name(self.job)}")
        rc = self.apply()
        if self.cfg.release_runner is None and unit_active(unit_name(self.job)):
            # Still running after release_timeout: stop waiting, leave the watch
            # armed. It re-arms while the unit runs and records the outcome once
            # this process (and its lock) is gone.
            self.rec.step("apply", "running", f"`bothy update` still runs after {self.cfg.release_timeout} s in "
                                              f"{unit_name(self.job)}; the watch timer records the outcome")
            return self.rec.job["state"]
        if not self._disarm():
            # The watch fired while the update ran, and owns the record now.
            res = _wait_result(self.paths["result"], 120)
            result, detail = (res.get("result"), str(res.get("detail"))) if res else ("failed", "the watch timer "
                                                                                                "gave no result")
            return self._finish(result if result in record.RESULTS else "failed", detail, rc)
        result, detail = classify(self.before, _after(self.cfg),
                                  self.to, binary_version(self.bin) if self.bin else None)
        return self._finish(result, detail, rc)

    def _finish(self, result: str, detail: str, rc: int) -> str:
        log = _log_tail(self.paths["log"])
        self.rec.step("apply", "ok" if rc == 0 else "failed",
                      f"`bothy update` exited {rc}" + (f": {log}" if log else ""))
        if result == "succeeded":
            self.rec.step("verify", "ok", detail)
            return self.rec.finish("succeeded", note=(f"Bothy runs release {self.to} (was {self.frm}); the previous "
                                                      "release stays in <root>/previous and its binary as bothy.prev "
                                                      "until the next update"))["state"]
        if result == "rolled_back":
            self.rec.step("verify", "failed", f"release {self.to} did not verify")
            self.rec.step("rollback", "ok", detail)
            _block(self.cfg, self.tag, self.job, detail)
            return self.rec.finish("rolled_back", f"the update to {self.to} failed and was rolled back",
                                   note=(f"Bothy runs release {self.frm} again, proved by bytes. {self.tag} is not "
                                         f"offered again until a newer release, or until "
                                         f"{_home(os.path.join(self.cfg.own_dir, BLOCKED))} is deleted."))["state"]
        if result == "aborted":
            self.rec.step("verify", "skipped", detail)
            return self.rec.finish("aborted", f"`bothy update` stopped before it changed anything"
                                   + (f": {log}" if log else ""))["state"]
        self.rec.step("verify", "failed", detail)
        return self.rec.finish("failed", detail, note=("A person is needed: `bothy update --check` and the receipt "
                                                       "on the host, and the log "
                                                       f"{_home(self.paths['log'])}"))["state"]

    # ── pre-flight ──
    def preflight(self) -> str:
        try:
            rec = read_receipt(self.cfg)
        except PlanRefused as e:
            raise Refuse(str(e)) from None
        self.before = receipt_facts(rec)
        if self.before["version"] != self.frm or self.before["status"] != "complete" or self.before["pending"]:
            raise Refuse(f"the receipt changed since the plan was made (it says {self.before['version']}, "
                         f"{self.before['status']})")
        self.bin = binary(self.cfg)
        if not self.bin:
            raise Refuse("the bothy binary was not found (BOTHY_BIN in host.env, or `bothy` on PATH)")
        notes = [f"receipt {self.frm} complete", f"binary {self.bin}"]
        if self.cfg.release_runner is None or self.cfg.release_arm:
            rc, out, err = run(["systemctl", "--user", "show-environment"], timeout=20, env=_user_env())
            if rc != 0:
                raise Refuse(f"no systemd user manager answers ({tail(err or out, 120)}) - the update runs in its own "
                             "user unit; `loginctl enable-linger` keeps one")
            notes.append("a systemd user manager answers")
        try:
            names = os.listdir(self.cfg.own_dir)
        except OSError:
            names = []
        for n in names:
            if n.endswith((".armed.json", ".firing.json")):
                raise Refuse(f"an update watch is still armed ({n[:12]}…) - let it finish, then ask again")
        return "; ".join(notes)

    # ── arm: the watch ──
    def _spec(self) -> dict:
        c = self.cfg
        return {"v": 1, "kind": KIND, "job": self.job, "component": self.comp.id, "from": self.frm, "to": self.to,
                "tag": self.tag, "unit": unit_name(self.job), "before": self.before,
                "cfg": {"state": c.state, "backups": c.backups, "textfile": c.textfile, "layout": c.layout,
                        "install_root": c.install_root, "bothy_bin": c.bothy_bin,
                        "own_rollback_after": c.own_rollback_after},
                "armedAt": iso()}

    def arm(self, delay: int) -> str:
        hostio.ensure_dir(self.cfg.own_dir, 0o700)
        if not os.path.exists(self.paths["armed"]):
            hostio.write_json(self.paths["armed"], self._spec())
        if not self.cfg.release_arm:
            return f"armed {os.path.basename(self.paths['armed'])} (no timer: tests)"
        unit = f"bothy-release-watch-{self.job[:12]}-{len(self.units) + 1}"
        rc, out, err = run(_watch_argv(unit, delay, self.paths["armed"]), timeout=30, env=_user_env())
        if rc != 0:
            raise StepError(f"systemd-run could not arm the watch: {tail(err or out, 200)}")
        self.units.append(unit)
        when = time.strftime("%H:%M:%S", time.localtime(time.time() + delay))
        return f"{unit}.timer fires at {when} ({delay} s) unless the job records first"

    def _disarm(self) -> bool:
        took = os.path.exists(self.paths["armed"]) and _claim(self.paths["armed"], self.paths["disarmed"])
        if self.units:
            from .owncode import _stop_units
            _stop_units(self.units)
        return took

    # ── apply ──
    def apply(self) -> int:
        argv = [self.bin or "bothy", "update", f"--to={self.tag}", f"--root={self.cfg.install_root}"]
        hostio.ensure_dir(self.cfg.own_dir, 0o700)
        hostio.append_line(self.paths["log"], f"{iso()} {' '.join(argv)}")
        runner = self.cfg.release_runner if callable(self.cfg.release_runner) else default_runner
        return int(runner(argv, self.paths["log"], self.cfg.release_timeout, unit_name(self.job)))


def _watch_argv(unit: str, delay: int, armed: str) -> list[str]:
    keep = ("PATH", "HOME", "USER", "LANG", "BOTHY_LAYOUT", "BOTHY_INSTALL_ROOT", "BOTHY_BIN", "BOTHY_UPDATES_STATE",
            "STATE_ROOT", "BACKUP_ROOT")
    return ["systemd-run", "--user", "--quiet", f"--unit={unit}", "--collect",
            "--description=BothyBox release update watch (records the job if the updater is gone)",
            f"--on-active={int(delay)}s", "--timer-property=AccuracySec=1s",
            f"--property=WorkingDirectory={OPS}",
            *(f"--setenv={k}={os.environ[k]}" for k in keep if os.environ.get(k)),
            "--", sys.executable, "-m", "updater", "own-rollback", armed]


def _block(cfg: Config, tag: str, job: str, why: str) -> None:
    try:
        hostio.write_json(os.path.join(cfg.own_dir, BLOCKED), {"tag": tag, "job": job, "at": iso(), "why": why[:300]})
    except OSError:
        pass


def _wait_result(path: str, timeout: float) -> dict | None:
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        try:
            r = hostio.read_json(path, 64 * 1024)
            if isinstance(r, dict):
                return r
        except (OSError, ValueError, HostError):
            pass
        time.sleep(1)
    return None


# ══ the watch: what the timer runs ════════════════════════════════════════════

def is_spec(doc: object) -> bool:
    return isinstance(doc, dict) and doc.get("kind") == KIND and doc.get("v") == 1 \
        and isinstance(doc.get("job"), str) and _JOB.fullmatch(doc["job"]) is not None


def unit_active(unit: str) -> bool:
    rc, out, _ = run(["systemctl", "--user", "is-active", f"{unit}.service"], timeout=20, env=_user_env())
    return out.strip() in ("active", "activating", "reloading", "deactivating")


def main_timer(real: str, spec: dict, *, active=unit_active) -> int:
    """`python3 -m updater own-rollback <armed file>` for a release job.

    It never rolls back by itself - `bothy update` does that. It re-arms while the
    update unit still runs, and once it has ended it records the outcome for an
    executor that is no longer there to do it."""
    c = spec.get("cfg") or {}
    cfg = Config(**{k: c[k] for k in ("state", "backups", "textfile", "layout", "install_root", "bothy_bin",
                                      "own_rollback_after") if k in c})
    if os.path.dirname(real) != os.path.realpath(cfg.own_dir):
        print("the armed file is not in its own state directory", file=sys.stderr)
        return 2
    paths = _paths(cfg, spec["job"])
    unit = unit_name(spec["job"])
    if active(unit):
        rc, out, err = run(_watch_argv(f"bothy-release-watch-{spec['job'][:12]}-r{int(time.time())}",
                                       cfg.own_rollback_after, real), timeout=30, env=_user_env())
        print(f"{unit} is still running - the watch is re-armed for {cfg.own_rollback_after} s"
              + ("" if rc == 0 else f" (systemd-run FAILED: {tail(err or out, 120)})"))
        return 0 if rc == 0 else 1
    if not _claim(real, paths["firing"]):
        print("disarmed - the executor recorded the job itself")
        return 0
    before = spec.get("before") if isinstance(spec.get("before"), dict) else {}
    b = binary(cfg)
    result, detail = classify(before, _after(cfg), spec["to"], binary_version(b) if b else None)
    if result == "rolled_back":
        _block(cfg, spec["tag"], spec["job"], detail)
    try:
        hostio.write_json(paths["result"], {"result": result, "detail": detail, "at": iso()})
        os.replace(paths["firing"], os.path.join(cfg.own_dir, f"{spec['job']}.fired.json"))
    except OSError:
        pass
    print(f"{result}: {detail}")
    from .executor import _lock
    fd = _lock(cfg)
    if fd is not None:
        # The lock is free: the executor is gone, so nobody else finishes the record.
        try:
            st = hostio.read_json(cfg.status_file)
            j = st.get("job") if isinstance(st, dict) else None
            if isinstance(j, dict) and j.get("id") == spec["job"] and j.get("state") == "running":
                rec = record.Recorder(cfg, j)
                cause = "the updater stopped while `bothy update` ran; the watch recorded the outcome"
                rec.step("verify", "ok" if result == "succeeded" else "failed", detail)
                if result == "rolled_back":
                    rec.step("rollback", "ok", detail)
                rec.finish(result, None if result == "succeeded" else f"{cause}: {detail}",
                           note=cause if result == "succeeded" else None)
        except (OSError, ValueError, HostError):
            pass
        finally:
            os.close(fd)
    return 0 if result in ("succeeded", "rolled_back", "aborted") else 1
