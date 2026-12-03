"""The executor: drain the spool, one job at a time, under one lock.

    validate -> preflight -> snapshot -> pull -> apply -> verify [-> rollback [-> restore]] -> record

Every step writes status.json before and after it runs. What decides a job's
RESULT, and so what bothy_update_last_result says:

  refused      validation or pre-flight said no. Nothing was touched.
  aborted      the snapshot or the pull failed. Nothing RUNNING was touched
               (a pulled image and a snapshot directory may be left behind).
  succeeded    the container runs the image main pins, and every canary passed.
  rolled_back  apply or verify failed; the previous image is back on the pin
               line (uncommitted) and passed the same canaries.
  failed       the rollback did not bring the old image back to health. A
               person is needed: status.json and audit.log say where it stopped.

── the rollback rule for time-series data ─────────────────────────────────────

Roll the IMAGE back first, always. Then ask the history probe (canaries.py)
again, under the old image: is data written before the update still readable?

  yes  -> keep the data. The new version failed for its own reasons, or could
          not read what the old one can; either way the files are fine, and a
          restore would throw away everything written since the snapshot.
  no   -> the data itself is damaged. Restore the pre-update snapshot with
          scripts/restore.sh (the same restore `just restore-<kind>` runs), then
          verify again.

A restore is never the first move, because it is the only step that loses data.

── and when the drain ends, LOOK AGAIN (2026-10-09) ──────────────────────────

A run that did any work - applied, refused, rolled back - has made what discovery
last wrote a statement about a box that no longer exists. So the drain ends with
one discovery (_rediscover -> asks.rediscover), once however many jobs it ran.
Without it the host's own view stayed stale until the six-hourly timer, and
Settings > Updates drew an Update button the host then refused with "the plan no
longer holds". It runs under the same lock, it cannot fail a job, and the read
side refuses to offer a plan for a component a job touched since discovery last
looked (updates.py `_unlooked_since`), which is what closes the seconds between
the job turning terminal and the re-check landing.

── ...and for one-way data (app-db: Grafana, Keycloak) it ALWAYS is ───────────

A class with `always_restore` (classes.AppDb) migrates its data on the first
start of the new version, so the old image may not read it at all. There the
rollback restores the snapshot FIRST, with the new container stopped, and only
then puts the previous image back on every pin line. If the restore fails, the
old image is not put back: the result is `failed`, and a person decides.
"""

from __future__ import annotations

import fcntl
import importlib
import os
import re
import shutil
import sys
import time

import updates
from discover_updates import split_image

from . import canaries, classes, hostio, pins, plans, record, spool
from .config import Config
from .hostio import HostError, iso, run, tail


class Refuse(Exception):
    """Pre-flight said no."""


class StepError(Exception):
    """A step failed after pre-flight."""


def _lock(cfg: Config) -> int | None:
    hostio.ensure_dir(cfg.state, 0o700)
    fd = os.open(cfg.lock_file, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        os.close(fd)
        return None
    os.ftruncate(fd, 0)
    os.write(fd, f"{os.getpid()} {iso()}\n".encode())
    return fd


def run_spool(cfg: Config | None = None, *, log=print, rediscover: bool = True) -> int:
    """Drain the spool. 0 on success (including "another run holds the lock").

    `rediscover` is the re-check at the end (see _rediscover). It is on for what
    systemd runs and for `bothy upgrade`; the e2e harnesses drive this function
    directly with a throwaway catalog whose registry only their own fake client can
    read, so they turn it off and checks/test_updater.py proves the real path.
    """
    cfg = cfg or Config()
    fd = _lock(cfg)
    if fd is None:
        log("another updater run holds the lock - it drains the spool; nothing to do here")
        return 0
    try:
        hostio.ensure_dir(cfg.spool, 0o700)
        done = 0
        while done < cfg.max_jobs_per_run:
            _auto_hook(cfg, "drain_unpause")
            # The two asks (updater/asks.py). Discovery first: a "check now"
            # followed by an Update must see the plan the check wrote, and the
            # night job picks from those plans too. Each may leave ONE update
            # request behind, which this loop then finds on the same turn.
            _hook(cfg, "asks", "drain_discover")
            _hook(cfg, "asks", "drain_autorun")
            reqs, junk = spool.entries(cfg.spool)
            for n in junk:
                spool.remove(cfg.spool, n)
                _audit_junk(cfg, n)
            if not reqs:
                break
            name = reqs[0][1]
            result = run_one(cfg, name)
            log(f"{name[:-5]}: {result}")
            _auto_hook(cfg, "sync_pauses")
            done += 1
        if done and rediscover:
            # THE BOX HAS CHANGED, so look at it again before anybody reads the old
            # answer. ONCE, not per job: one discovery covers every component.
            log(_rediscover(cfg))
        return 0
    finally:
        os.close(fd)


def _rediscover(cfg: Config) -> str:
    """The re-check after a drain that did work (asks.rediscover), with the lock
    still held and every fault swallowed.

    UNDER THE LOCK, and it cannot deadlock or re-enter: discovery is a SUBPROCESS
    that takes no lock of any kind - there is no fcntl anywhere in
    discover_updates.py, and checks/test_updater.py runs a program from exactly
    here that tries this very flock and proves it finds it HELD, so a discovery
    that ever started locking would be caught rather than hanging. The drain has
    run the same program from inside the same lock since 2026-10-06
    (asks.drain_discover). Holding it is also what we want: a request queued while
    this runs waits for the fresh plans instead of racing them.

    Never raises, and never changes a job's result: the deployment already
    happened, so one audit line and one journal line is the whole report, exactly
    as for the drain's other hooks.
    """
    try:
        from . import asks
        return asks.rediscover(cfg)
    except Exception as e:  # noqa: BLE001
        try:
            hostio.append_line(cfg.audit_file, "\t".join(
                (iso(), "-", "-", "-", "rediscover", "failed", f"{type(e).__name__}: {e}"[:300])))
        except OSError:
            pass
        return f"the re-check after the run could not start: {type(e).__name__}: {e}"


def _hook(cfg: Config, module: str, what: str) -> None:
    """One call into the drain loop from a sibling module, failing softly.

    Step 7's two (updater/auto.py: claim unpause requests, and pause a component the
    moment one of its jobs rolls back or fails) and 2026-10-06's two
    (updater/asks.py: run discovery, run the night job). A fault in any of them is
    audited and never stops an update or - which is the point - a rollback.
    """
    try:
        mod = importlib.import_module(f".{module}", __package__)
        getattr(mod, what)(cfg)
    except Exception as e:  # noqa: BLE001
        try:
            hostio.append_line(cfg.audit_file, "\t".join((iso(), "-", "-", module, what, "failed",
                                                          f"{type(e).__name__}: {e}"[:300])))
        except OSError:
            pass


def _auto_hook(cfg: Config, what: str) -> None:
    return _hook(cfg, "auto", what)


def _audit_junk(cfg: Config, name: str) -> None:
    from bothy_common.audit import flat
    try:
        hostio.append_line(cfg.audit_file, "\t".join(
            (iso(), "-", "-", "-", "spool", "removed", flat(f"not a request: {name[:80]!r}"))))
    except OSError:
        pass


def run_one(cfg: Config, name: str) -> str:
    """Claim, validate and execute one spool file. Returns the result."""
    doc: dict | None = None
    invalid: Exception | None = None
    try:
        doc = spool.validate_shape(spool.read(cfg.spool, name), name)
    except spool.Invalid as e:
        invalid = e
    rec = record.Recorder(cfg, record.new_job(doc or {}, name))
    # CLAIMED: removed before anything runs, so a crash never re-runs it.
    spool.remove(cfg.spool, name)
    rec.step("validate", "running")
    if invalid is not None or doc is None:
        rec.step("validate", "failed", str(invalid))
        return rec.finish("refused", f"invalid request: {invalid}")["state"]
    try:
        if any(h.get("id") == doc["jobId"] for h in record.history(cfg, record.HISTORY_KEEP)):
            raise spool.Invalid("that job id was used before")
        try:
            catalog = updates.load(cfg.catalog)
        except (updates.CatalogError, OSError, ValueError) as e:
            raise spool.Invalid(f"updates.toml is invalid: {e}") from None
        if spool.is_group(doc):
            # A GROUP (updater/groups.py): one `docker compose up` for several
            # components, each keeping its own class's snapshot, canaries and
            # restore. Validated against the host's groups/<group>.json, then
            # recomputed here - the whole group plan, and every member's plan -
            # and refused unless the id comes out the same.
            from . import groups
            gid = doc["group"]
            gp = spool.validate_against_group(doc, catalog, groups.read_group(cfg, gid))
            try:
                fresh_g, members = groups.resolve(gid, cfg=cfg, catalog=catalog)
            except plans.PlanRefused as e:
                raise spool.Invalid(f"the group plan no longer holds: {e}") from None
            if fresh_g["id"] != gp["id"]:
                raise spool.Invalid(f"group plan {gp['id']} is stale - recomputed now it is {fresh_g['id']} "
                                    "(main, a container or discovery changed); ask again")
            what = ", ".join(f"{c.id} {q['from']['version']}->{q['to']['version']}" for c, q in members)
            rec.step("validate", "ok", f"group {fresh_g['id']}: `{fresh_g['recipe']}` applies {what}")
            return groups.GroupExecution(cfg, rec, fresh_g, members).go()
        if spool.is_config(doc):
            # ONE ALLOWLISTED COMPOSE VALUE (updater/configvalue.py). Validated
            # against the host's configs/<component>.json AND the host's own
            # [config_keys] pattern, then the plan is RECOMPUTED here and refused
            # unless the id comes out the same - so the file, the line, the value
            # that is live, the container, the image and HEAD are all re-proved
            # here. The requested value is the one field that is not in that id,
            # and value_ok() has already fullmatched it against the host's
            # pattern inside validate_against_config.
            from . import configvalue, lockpolicy
            cid, key = doc["component"], doc["key"]
            unlocked = lockpolicy.unlocked(cfg)
            cp = spool.validate_against_config(doc, catalog, configvalue.read_config(cfg, cid), unlocked)
            try:
                fresh_c = configvalue.plan(cid, key, cfg=cfg, catalog=catalog,
                                           service=cp.get("service"), unlocked=unlocked)
            except plans.PlanRefused as e:
                raise spool.Invalid(f"the config plan no longer holds: {e}") from None
            if fresh_c["id"] != cp.get("id"):
                raise spool.Invalid(f"config plan {cp.get('id')} is stale - recomputed now it is "
                                    f"{fresh_c['id']} (the file, the container, the image or main "
                                    "changed); ask again")
            comp = catalog.components[cid]
            rec.reshape(record.CONFIG_STEPS)
            rec.set(**{"from": {"image": fresh_c["image"], "version": fresh_c["from"]["value"]},
                       "to": {"image": fresh_c["image"], "version": doc["value"]}})
            rec.step("validate", "ok", f"config plan {fresh_c['id']}: {fresh_c['file']}:"
                                       f"{fresh_c['from']['line']} {key} {fresh_c['from']['value']} -> "
                                       f"{doc['value']}, on the same image")
            return configvalue.ConfigExecution(cfg, rec, comp, fresh_c, doc["value"]).go()
        if spool.is_env_apply(doc):
            # A VALUE SETTINGS HOLDS, put into effect (updater/envapply.py). The
            # request names no value. Validated against the host's own row, with
            # the lock policy read NOW, then the plan is recomputed - pointer, var
            # list, both lock switches, container, image, HEAD - and refused unless
            # the id comes out the same.
            from . import configvalue, envapply, lockpolicy
            cid = doc["component"]
            unlocked = lockpolicy.unlocked(cfg)
            spool.validate_against_env(doc, catalog, configvalue.read_config(cfg, cid), unlocked)
            try:
                fresh_e = envapply.plan(cid, doc["service"], doc["key"], cfg=cfg, catalog=catalog,
                                        unlocked=unlocked)
            except plans.PlanRefused as e:
                raise spool.Invalid(f"the plan to apply it no longer holds: {e}") from None
            if fresh_e["id"] != doc["planId"]:
                raise spool.Invalid(f"plan {doc['planId']} is stale - recomputed now it is {fresh_e['id']} "
                                    "(the file, the container, the image or main changed); ask again")
            rec.reshape(record.ENV_STEPS)
            ref = {"image": fresh_e["image"], "version": None}
            rec.set(**{"from": ref, "to": dict(ref)})
            rec.step("validate", "ok", f"plan {fresh_e['id']}: {fresh_e['file']} {doc['key']} <- Settings "
                                       f"{fresh_e['var']}, recreating {', '.join(fresh_e['refs'])} on the same image")
            return envapply.EnvExecution(cfg, rec, catalog.components[cid], fresh_e).go()
        p = spool.validate_against(doc, catalog, plans.read_plan(cfg, doc["component"]))
        try:
            fresh = plans.plan(doc["component"], cfg=cfg, catalog=catalog)
        except plans.PlanRefused as e:
            raise spool.Invalid(f"the plan no longer holds: {e}") from None
        if fresh["id"] != p["id"]:
            raise spool.Invalid(f"plan {p['id']} is stale - recomputed now it is {fresh['id']} "
                                "(main, the container or discovery changed); ask again")
        from . import pgmajor
        try:
            note = pgmajor.validate_note(doc, fresh)
        except ValueError as e:
            raise spool.Invalid(str(e)) from None
    except spool.Invalid as e:
        rec.step("validate", "failed", str(e))
        return rec.finish("refused", str(e))["state"]
    rec.set(**{"from": {"image": fresh["from"]["image"], "version": fresh["from"]["version"]},
               "to": {"image": fresh["to"]["image"], "version": fresh["to"]["version"]}})
    comp = catalog.components[doc["component"]]
    if comp.cls == "cluster":
        from . import cluster  # cluster add-ons (step 8): helm / kubectl with the operator's kubeconfig
        rec.reshape(record.CLUSTER_STEPS)
        rec.step("validate", "ok", f"plan {fresh['id']}: {fresh['from']['image']} -> {fresh['to']['image']} in "
                                   f"{fresh['cluster']['context']} as {fresh['cluster']['identity']}")
        return cluster.ClusterExecution(cfg, rec, comp, fresh).go()
    if comp.cls == "database":
        # The Postgres major (step 8): stop, dump, new volume, load, compare, switch.
        rec.reshape(record.PG_STEPS)
        rec.step("validate", "ok", f"plan {fresh['id']}: {fresh['from']['image']} on {fresh['from']['volume']} -> "
                                   f"{fresh['to']['image']} on {fresh['to']['volume']}; typed and noted: {note}")
        return pgmajor.PgMajorExecution(cfg, rec, comp, fresh, note or "").go()
    if comp.cls == "own-code" and cfg.installed:
        # An installed box (#538): the release, through `bothy update`. Chosen by
        # the HOST's layout, never by the request - the plan it recomputed above
        # is a release plan only because this host is installed.
        from . import release
        if fresh.get("kind") != release.KIND:
            rec.step("validate", "failed", "an installed box deploys only a release plan")
            return rec.finish("refused", "an installed box deploys only a release plan")["state"]
        rec.reshape(record.RELEASE_STEPS)
        rec.step("validate", "ok", f"plan {fresh['id']}: release {fresh['from']['version']} -> "
                                   f"{fresh['to']['version']}, re-derived here from the receipt and discovery")
        return release.ReleaseExecution(cfg, rec, comp, fresh).go()
    if comp.cls == "own-code":
        from . import owncode  # BothyBox itself (step 6): build, arm, switch - not the image pipeline
        rec.reshape(record.OWN_STEPS)
        rec.step("validate", "ok", f"plan {fresh['id']}: {fresh['from']['sha'][:12]} -> {fresh['to']['tag']} "
                                   f"({fresh['to']['sha'][:12]}), fetched and re-derived here")
        return owncode.OwnExecution(cfg, rec, comp, fresh).go()
    rec.step("validate", "ok", f"plan {fresh['id']}: {fresh['from']['image']} -> {fresh['to']['image']}")
    return Execution(cfg, rec, comp, fresh).go()


class Execution:
    def __init__(self, cfg: Config, rec: record.Recorder, comp: updates.Component, plan: dict) -> None:
        self.cfg = cfg
        self.rec = rec
        self.comp = comp
        self.plan = plan
        self.klass = classes.get(comp.cls, comp.id)
        self.container = plan["container"]
        self.canaries = canaries.for_component(cfg, comp.id)
        self.ctx = canaries.Ctx(cfg, self.container, phase="preflight", plan=plan)
        pp = plan["pin"]
        self.pin = pins.PinLine(pp["file"], pp["service"], pp["line"], pp["text"], plan["to"]["image"],
                                self.container)
        # Every pin line the component moves - Keycloak's image is pinned twice
        # (keycloak, keycloak-init). The plan proved they all name the same image.
        self.pins = [pins.PinLine(q["file"], q["service"], q["line"], q["text"], plan["to"]["image"],
                                  q.get("container")) for q in plan.get("pins") or []] or [self.pin]
        self.artefact: str | None = None

    # ── the job ──
    def go(self) -> str:
        try:
            self.step("preflight", self.preflight)
        except Refuse as e:
            return self.rec.finish("refused", str(e))["state"]
        try:
            self.step("snapshot", self.snapshot)
            new_id = self.step("pull", self.pull)
        except StepError as e:
            return self.rec.finish("aborted", f"{e} - nothing running was changed")["state"]
        try:
            self.step("apply", self.apply)
            self.step("verify", lambda: self.verify(new_id, "verify"))
        except StepError as e:
            return self.rollback(e)
        return self.rec.finish("succeeded", note=f"{self.container} runs {self.plan['to']['image']}, which main "
                                                 "already pins - the tree is unchanged")["state"]

    def step(self, name: str, fn):
        self.rec.step(name, "running")
        try:
            out = fn()
        except (Refuse, StepError) as e:
            self.rec.step(name, "failed", str(e))
            raise
        except Exception as e:  # noqa: BLE001 - a bug must still end in a record and a rollback
            self.rec.step(name, "failed", f"{type(e).__name__}: {e}")
            raise StepError(f"{name}: {type(e).__name__}: {e}") from None
        self.rec.step(name, "ok", out if isinstance(out, str) else None)
        return out

    # ── pre-flight: nothing is touched until every one of these holds ──
    def preflight(self) -> str:
        notes = [self._backups(), self._disk(), self._health(), self._scope(), self._baseline()]
        return "; ".join(n for n in notes if n)

    def _backups(self) -> str:
        cutoff = time.time() - self.cfg.backup_max_age
        out = []
        for kind in self.klass.backup_kinds(self.comp.id):
            d = os.path.join(self.cfg.backups, kind)
            try:
                newest = max((os.path.getmtime(os.path.join(d, f)) for f in os.listdir(d)
                              if not f.startswith(".") and os.path.isfile(os.path.join(d, f))), default=None)
            except OSError:
                newest = None
            if newest is None or newest < cutoff:
                age = "none" if newest is None else f"{int((time.time() - newest) // 3600)} h old"
                raise Refuse(f"the newest backup in {d} is {age}; the updater needs one under "
                             f"{self.cfg.backup_max_age // 3600} h - run `just backup` first")
            out.append(f"{kind} {int((time.time() - newest) // 60)} min old")
        return "backups: " + ", ".join(out)

    def _disk(self) -> str:
        img = hostio.image(self.plan["from"]["imageId"]) or {}
        need = 2 * (int(img.get("size") or 0) + int(self.klass.estimate(self.cfg, self.comp.id) or 0))
        need = max(need, self.cfg.min_free_bytes)
        for where in (self.cfg.backups, hostio.docker_root()):
            free = hostio.free_bytes(where)
            if free is not None and free < need:
                raise Refuse(f"{free >> 20} MiB free under {where}, the update needs {need >> 20} MiB")
        return f"disk: {need >> 20} MiB needed, available"

    def _health(self) -> str:
        c = hostio.container(self.container)
        if not c or c["state"] != "running":
            raise Refuse(f"{self.container} is not running")
        if c["imageId"] != self.plan["from"]["imageId"]:
            raise Refuse(f"{self.container} changed since the plan was made")
        if c["health"] not in (None, "healthy"):
            raise Refuse(f"{self.container} is {c['health']} - fix it before updating it")
        return f"{self.container} {c['health'] or 'running'}"

    def _scope(self) -> str:
        from . import groups
        mine = {q.service for q in self.pins if q.file == self.pin.file}
        return compose_scope(self.cfg, self.container, self.pin.file, self.pin.service, mine, self.comp.apply,
                             instead=groups.instead(self.comp, self.cfg))

    def _baseline(self) -> str:
        self.ctx.phase = "preflight"
        done = []
        for cn in self.canaries:
            ok, d = False, ""
            for _ in range(3):
                ok, d = cn.check(self.ctx)
                if ok:
                    break
                time.sleep(3)
            if not ok:
                raise Refuse(f"before the update, {cn.describe} does not hold ({d})")
            done.append(d)
        return f"canaries green now ({len(done)})"

    # ── snapshot ──
    def snapshot(self, into: str | None = None) -> str:
        """`into`: a directory a GROUP job hands this member (groups.py), instead of
        the component's own `<time>-<component>/`. The job's snapshot field and the
        per-component rotation are then the group's, not this member's."""
        cid = self.comp.id
        hostio.ensure_dir(self.cfg.snapshots, 0o700)
        d = into or os.path.join(self.cfg.snapshots, f"{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}-{cid}")
        os.mkdir(d, 0o700)
        if into is None:
            self.rec.set(snapshot=d)
        old = hostio.image(self.plan["from"]["imageId"]) or {}
        hostio.write_json(os.path.join(d, "plan.json"), self.plan)
        hostio.write_json(os.path.join(d, "pin.json"), {
            "file": self.pin.file, "service": self.pin.service, "line": self.pin.line,
            "lineAtHead": self.pin.text, "commit": self.plan["pin"]["commit"],
            "oldImage": self.plan["from"]["image"], "oldImageId": self.plan["from"]["imageId"],
            "oldDigest": self.plan["from"]["digest"], "oldRepoDigests": old.get("repoDigests", []),
            "newImage": self.plan["to"]["image"], "newDigest": self.plan["to"]["digest"],
            "pins": [{"file": q.file, "service": q.service, "line": q.line, "lineAtHead": q.text}
                     for q in self.pins]})
        src = os.path.join(self.cfg.repo, self.pin.file)
        dst = os.path.join(d, os.path.basename(self.pin.file))
        shutil.copyfile(src, dst)
        os.chmod(dst, 0o600)
        self.artefact, detail = self.klass.take_snapshot(self.cfg, cid, self.container, d)
        if self.klass.snapshot_kind(cid) != "image" and not self.artefact:
            raise StepError(f"the {self.klass.snapshot_kind(cid)} snapshot failed: {detail}")
        if into is None:
            self._rotate()
        return f"{d}: {detail}"

    def _rotate(self) -> None:
        rx = re.compile(rf"\d{{8}}T\d{{6}}Z-{re.escape(self.comp.id)}")
        mine = sorted(n for n in os.listdir(self.cfg.snapshots) if rx.fullmatch(n))
        for n in mine[:-self.cfg.keep_snapshots]:
            shutil.rmtree(os.path.join(self.cfg.snapshots, n), ignore_errors=True)

    # ── pull: the planned digest, or nothing ──
    def pull(self) -> str:
        ref = self.plan["to"]["image"]
        rc, out, err = run(["docker", "pull", ref], timeout=900)
        if rc != 0:
            raise StepError(f"docker pull {ref} failed: {tail(err or out, 300)}")
        img = hostio.image(ref)
        if not img:
            raise StepError(f"{ref} is not in the local store after the pull")
        want = self.plan["to"]["digest"]
        got = hostio.repo_digest(img, split_image(ref)["ref"])
        if want and got != want:
            raise StepError(f"{ref} now names {got}, the plan says {want} - the tag moved; run discovery again")
        return img["id"]

    # ── apply: the component's own recipe (dependency order, .env, --wait) ──
    def _recipe(self, timeout: int | None = None, env: dict[str, str] | None = None) -> None:
        """`timeout` is a GROUP's longer budget (groups.py): one `docker compose up`
        that recreates several services, each with its own `--wait`. `env` is put
        into the recipe's ENVIRONMENT on top of ours - which beats Settings and .env
        (env-merge.sh) - and is how envapply.py runs the previous value back."""
        just = hostio.which("just")
        if not just:
            raise StepError("`just` is not on PATH")
        recipe = self.comp.apply.split()[1]
        rc, out, err = run([just, "--justfile", os.path.join(self.cfg.repo, "justfile"),
                            "--working-directory", self.cfg.repo, recipe],
                           timeout=timeout or self.cfg.apply_timeout, cwd=self.cfg.repo,
                           env={**os.environ, **env} if env else None)
        if rc != 0:
            raise StepError(f"`{self.comp.apply}` exited {rc}: {tail(err or out, 300)}")

    def apply(self) -> str:
        self._recipe()
        return f"`{self.comp.apply}` done"

    # ── verify: the image, health, then every canary - bodies, not status codes ──
    def verify(self, image_id: str, phase: str) -> str:
        ok, detail, _ = self.check(image_id, phase)
        if not ok:
            raise StepError(detail)
        return detail

    def check(self, image_id: str, phase: str) -> tuple[bool, str, bool]:
        """(everything held, detail, the history probe held)."""
        deadline = time.monotonic() + self.cfg.verify_timeout
        c: dict | None = None
        while True:
            c = hostio.container(self.container)
            if c and c["imageId"] != image_id:
                return False, f"{self.container} runs {str(c['imageId'])[:19]}, not {image_id[:19]}", True
            if c and c["state"] == "running" and c["health"] in (None, "healthy"):
                break
            if time.monotonic() > deadline:
                st = f"{c['state']}/{c['health']}" if c else "gone"
                return False, f"{self.container} is {st} after {self.cfg.verify_timeout}s", True
            time.sleep(2)
        self.ctx.phase = phase
        history_ok = True
        for cn in self.canaries:
            while True:
                ok, d = cn.check(self.ctx)
                if ok or not cn.retry or time.monotonic() > deadline:
                    break
                time.sleep(3)
            if not ok:
                if cn.history:
                    history_ok = False
                return False, f"{cn.describe}: {d}", history_ok
        return True, f"{self.container} {c['health'] or 'running'}, {len(self.canaries)} canaries green", True

    # ── rollback ──
    def rollback(self, cause: Exception) -> str:
        old = self.plan["from"]["image"]
        self.rec.step("rollback", "running", f"because {cause}")
        restored = False
        if self.klass.always_restore:
            # ONE-WAY: the data goes back BEFORE the old image, whatever the probes
            # say - the new version may have migrated it past what the old reads.
            self.rec.step("restore", "running", f"one-way: restoring {self.artefact} before the old image")
            rok, rdetail = self.klass.restore(self.cfg, self.comp.id, self.container, self.artefact or "")
            if not rok:
                self.rec.step("restore", "failed", rdetail)
                self.rec.step("rollback", "failed", "the snapshot could not be restored - the old image was NOT "
                                                    "put back on data it may not be able to read")
                return self.rec.finish("failed", f"{cause}; and restoring the snapshot failed: {rdetail}",
                                       note=self._note(old, restored=False, pinned=False))["state"]
            self.rec.step("restore", "ok", rdetail)
            restored = True
        try:
            for q in self.pins:
                pins.replace(self.cfg.repo, q, old)
            self._recipe()
        except (HostError, StepError, OSError) as e:
            self.rec.step("rollback", "failed", str(e))
            return self.rec.finish("failed", f"{cause}; and the rollback failed: {e}",
                                   note=self._note(old, restored=restored))["state"]
        ok, detail, history_ok = self.check(self.plan["from"]["imageId"], "rollback")
        if ok:
            self.rec.step("rollback", "ok", f"{old} is back: {detail}")
            return self.rec.finish("rolled_back", str(cause), note=self._note(old, restored=restored))["state"]
        if restored or history_ok or not self.klass.history or not self.artefact:
            self.rec.step("rollback", "failed", detail)
            return self.rec.finish("failed", f"{cause}; after the rollback: {detail}",
                                   note=self._note(old, restored=restored))["state"]
        # History is unreadable under the OLD image too: the data is damaged.
        self.rec.step("rollback", "ok", f"{old} is back, but {detail}")
        self.rec.step("restore", "running", f"restoring {self.artefact}")
        rok, rdetail = self.klass.restore(self.cfg, self.comp.id, self.container, self.artefact)
        ok2, detail2, _ = self.check(self.plan["from"]["imageId"], "rollback") if rok else (False, rdetail, False)
        if not ok2:
            self.rec.step("restore", "failed", detail2)
            return self.rec.finish("failed", f"{cause}; data restore did not recover: {detail2}",
                                   note=self._note(old, restored=True))["state"]
        self.rec.step("restore", "ok", detail2)
        return self.rec.finish("rolled_back", str(cause), note=self._note(old, restored=True))["state"]

    def _note(self, old: str, *, restored: bool, pinned: bool = True) -> str:
        f = self.pin.file
        where = ", ".join(f"{q.file}:{q.line}" for q in self.pins)
        if not pinned:
            s = (f"The data snapshot {self.artefact} could NOT be restored, so the old image was not put back; "
                 f"{self.container} may be stopped. A person is needed: restore it by hand, then "
                 f"`git diff {f}`.")
            return s
        s = (f"{where} now pin{'s' if len(self.pins) == 1 else ''} {old} LOCALLY (uncommitted, on purpose) so the "
             f"next `just up` keeps the version that works; main still pins {self.plan['to']['image']}. Find out "
             f"why it failed, then `git checkout -- {f}` and deploy again.")
        if restored:
            s += f" Data was restored from {self.artefact}: anything written after the snapshot is gone."
        return s


def compose_scope(cfg: Config, container: str, pin_file: str, pin_service: str, mine: set, apply: str,
                  *, instead: str | None = None) -> str:
    """`just <recipe>` must recreate the services in `mine` and nothing else.

    The recipe runs `docker compose up` over a whole project. If any OTHER
    service in it has a pending change - Grafana's pin merged but not applied,
    in the same project as Loki - updating Loki would drag Grafana's one-way
    migration along with no snapshot. Compose recreates a container exactly
    when its config hash differs from the `com.docker.compose.config-hash`
    label it was created with, so compare the two, with the same files the
    container was created from (hostio.compose_project). Raises Refuse.

    `instead` is what to do about it - the GROUP that applies the whole recipe
    together (groups.py). A refusal that only says "by hand" is the defect this
    check had for its first three weeks: the product stated what had to happen
    and offered no way to do it, and on a box where several services of one
    project are behind at once, no single-component apply can ever succeed.
    """
    try:
        pj = hostio.compose_project(cfg.repo, container, pin_file, pin_service)
    except HostError as e:
        raise Refuse(f"cannot prove the recipe touches only {container}: {e}") from None
    want, have = pj["want"], pj["have"]
    others = [s for s in want if s not in mine and have.get(s) != want[s]]
    if others:
        raise Refuse(f"`{apply}` would also recreate or create {', '.join(sorted(others))} "
                     "(its configuration changed since it was started)"
                     + (f" - {instead}" if instead
                        else " - apply that first, by hand if the updater does not handle it"))
    return f"scope: only {', '.join(sorted(mine))} change in project {pj['project']}"


def main_status(cfg: Config) -> int:
    try:
        st = hostio.read_json(cfg.status_file)
    except (OSError, ValueError, HostError):
        st = None
    job = (st or {}).get("job") if isinstance(st, dict) else None
    if job:
        print(f"last job {job['id']} {job['component']}: {job['state']}")
        for s in job.get("steps", []):
            print(f"  {s['state']:8} {s['name']:10} {s.get('detail') or ''}")
    else:
        print("no job has run")
    for h in record.history(cfg, 10):
        print(f"{h.get('endedAt')}  {h.get('component'):18} {h.get('state'):12} {h.get('id')}")
    q = spool.queued(cfg.spool)
    if q:
        print(f"queued: {', '.join(n[:-5] for n in q)}")
    try:
        u = hostio.read_json(cfg.updater_file, 64 * 1024)
    except (OSError, ValueError, HostError):
        u = None
    if isinstance(u, dict):
        cur, stg = u.get("current") or {}, u.get("staged") or {}
        print(f"updater: current {str(cur.get('sha') or 'not installed')[:12]}"
              + (f", STAGED {str(stg.get('sha'))[:12]} - `just install-updater` switches to it" if stg else ""))
    else:
        print("updater: not installed - `just install-updater` (BothyBox's own updates need it)")
    return 0


if __name__ == "__main__":  # pragma: no cover
    sys.exit(run_spool())
