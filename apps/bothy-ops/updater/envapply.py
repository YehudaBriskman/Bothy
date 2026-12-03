"""Put a value SETTINGS holds into effect, and put the old one back if it does not hold.

    store_field(...)           -> the extra fields a config row carries for such a key
    plan(component, service, key) -> the plan, or raises plans.PlanRefused(reason)
    EnvExecution(...).go()     -> the result, like any other job

── what this is, and what it is not ─────────────────────────────────────────

A compose key whose [config_reasons] category is `secret` or `env-indirection`
(updates.POLICY_NEEDS_STORE) is never spliced: its line is ONE `${VAR}` pointer,
and replacing it with a literal is the fault env-indirection describes. Its value
lives in the settings store's module `env`, which the settings service renders to
run/rendered.env, which `just` merges over .env (scripts/lib/env-merge.sh,
#318). So changing one is two separate acts by two separate processes:

  WRITE   a person writes VAR in the store - the settings service's own routes,
          its own operator gate, its own NEVER_HTTP list and lock switches. This
          package never writes the store, and never reads a secret out of it.
  APPLY   this module: the component's recipe runs, so every service of the
          compose project that points at ${VAR} is recreated with what Settings
          now gives. Before it runs, the value the RUNNING container has is read
          from `docker inspect` and held - in memory, and in a 0600 file in the
          snapshot directory, nowhere else.

THE UNDO IS NARROWER THAN A CONFIG JOB'S, and the note says so. A config job puts
the old line back in the file, so the next `just up` keeps the old value too. This
cannot: the new value is in the STORE, which this package does not write. So a
rollback runs the recipe again with VAR=<old> in the recipe's ENVIRONMENT, which
beats Settings and .env for that one run (the justfile keeps a variable already
set). The services then run the previous value again, Settings still holds the new
one, and the NEXT `just up` would apply it - which is exactly what the note tells
the person to fix, in Settings. No data is restored, ever: the image never moves.

SECRETS. A secret's old value is read (it must be, to put it back), held in memory,
and written to <snapshot>/env.json at 0600 - the same file mode and directory as a
config job's config.json, and the same place the class's own snapshot of the data
already sits. It never reaches a note, a step's detail, the audit line, the job
record or any API: every text this job records goes through _scrub(), which
replaces both the old and the new value, and the record carries no value fields.
"""

from __future__ import annotations

import hashlib
import json
import os
import re

import updates

from . import canaries, classes, composeenv, hostio, lockpolicy, pins, plans
from .config import Config
from .executor import Execution, Refuse, StepError, compose_scope
from .hostio import HostError, iso
from .plans import PlanRefused

ENV_VERSION = 1
KIND = updates.ENV_APPLY_KIND
ID_LEN = 24


def _material_id(material: dict) -> str:
    return hashlib.sha256(json.dumps(material, sort_keys=True,
                                     separators=(",", ":")).encode()).hexdigest()[:ID_LEN]


# ── where a value comes from ─────────────────────────────────────────────────

def _dotenv_file(repo: str) -> dict[str, str]:
    out: dict[str, str] = {}
    for k, v in hostio._env_lines(os.path.join(repo, ".env")):
        out.setdefault(k, v)
    return out


def effective(var: str, op: str | None, default: str | None, repo: str) -> tuple[str, str]:
    """(the value compose would give the pointer, the layer it came from).

    The same order `just` resolves (hostio.dotenv): the environment, then Settings
    (rendered.env), then .env - and then the pointer's own default, by compose's
    rules: `:-` replaces an unset OR empty value, `-` only an unset one, and a bare
    `${VAR}` that nothing sets is the empty string.
    """
    v, src = None, "default"
    for name, layer in (("environment", os.environ), ("store", hostio.rendered_env(repo)),
                        (".env", _dotenv_file(repo))):
        if var in layer:
            v, src = layer[var], name
            break
    if op == ":-" and not v:
        return default or "", "default"
    if op == "-" and v is None:
        return default or "", "default"
    return (v or "", src) if v is not None else ("", "default")


def _refs(files: list[str], var: str) -> list[str]:
    """Every service in these compose files whose environment points at ${VAR}."""
    rx = re.compile(r"\$\{" + re.escape(var) + r"(?=[}:?+-])")
    out: set[str] = set()
    for f in files:
        try:
            with open(f, encoding="utf-8") as fh:
                env = composeenv._env_map(fh.read())
        except OSError:
            continue
        out.update(svc for (svc, _k), raw in env.items() if isinstance(raw, str) and rx.search(raw))
    return sorted(out)


def _line_of(text: str, service: str, key: str, raw: str) -> tuple[int, str]:
    """(1-based line, the line) of `key: raw` under `service` - for the record only."""
    in_svc = False
    for n, ln in enumerate(text.split("\n"), 1):
        if re.fullmatch(rf"  {re.escape(service)}:\s*(#.*)?", ln):
            in_svc = True
            continue
        if in_svc and re.match(r"  [^ #]", ln):
            in_svc = False
        if in_svc and ln.strip().startswith(f"{key}:") and raw in ln:
            return n, ln
    return 0, ""


# ── the plan ──────────────────────────────────────────────────────────────────

def _site(cfg: Config, catalog: updates.Catalog, component: str, service: str, key: str):
    comp = catalog.components.get(component)
    if comp is None or comp.source != "image":
        raise PlanRefused(f"{component} is not an image component")
    for i in range(len(comp.pins)):
        rel, svc = comp.pin_parts(i)
        if svc != service:
            continue
        try:
            with open(os.path.join(cfg.repo, rel), encoding="utf-8") as fh:
                text = fh.read()
        except OSError:
            continue
        raw = composeenv._env_map(text).get((service, key))
        if raw is not None:
            return comp, rel, text, raw
    raise PlanRefused(f"{component}.{service} does not set {key}")


def eligible(catalog: updates.Catalog, component: str, key: str, rel: str, raw: object,
             unlocked: frozenset) -> tuple[str, str, str | None, str | None, bool]:
    """(category, VAR, op, default, secret) for a key this may apply - or PlanRefused.

    Every reason is a sentence, because it lands on the row. The lock check is
    BOTH switches: the key's own category (the row) and the one the store checks
    before it writes the var (a secret needs `secret`, any other `env-indirection`),
    so a value can only be applied from here while the store could take it from
    here too.
    """
    if f"{component}.{key}" in catalog.config_keys:
        raise PlanRefused(f"{key} is on [config_keys]: it is a literal, edited in place")
    cat = updates.store_category(catalog, key, rel)
    if cat is None:
        raise PlanRefused(f"{key} is not a value Settings holds")
    ptr = updates.store_pointer(raw)
    if ptr is None:
        raise PlanRefused(f"{key} is not exactly one ${{VAR}} pointer, so Settings cannot stand behind it")
    var, op, default = ptr
    secret = updates.store_var(var)
    if secret is None:
        raise PlanRefused(f"{var} is not a key Settings takes from a browser")
    for need in dict.fromkeys((cat, updates.store_var_category(secret))):
        if need not in unlocked:
            raise PlanRefused(f"the '{need}' category is locked in Settings > Locks")
    return cat, var, op, default, secret


def plan(component: str, service: str, key: str, *, cfg: Config | None = None,
         catalog: updates.Catalog | None = None, unlocked: frozenset | None = None) -> dict:
    """The plan for applying what Settings holds for one key, or why there is none.

    The id is a hash of what the HOST read - the pointer and its line, the var,
    the container and the image it runs, the project, HEAD, the services that
    point at the var - and NEVER of a value. A value is read when the job runs.
    """
    cfg = cfg or Config()
    try:
        catalog = catalog or updates.load(cfg.catalog)
    except (updates.CatalogError, OSError, ValueError) as e:
        raise PlanRefused(f"updates.toml is invalid: {e}") from None
    unlocked = lockpolicy.unlocked(cfg) if unlocked is None else unlocked
    comp, rel, text, raw = _site(cfg, catalog, component, service, key)
    if comp.cls not in updates.CONFIG_CLASSES:
        raise PlanRefused(f"{component} is class {comp.cls}, which has no value this page may apply")
    cat, var, op, default, secret = eligible(catalog, component, key, rel, raw, unlocked)
    klass = classes.get(comp.cls, comp.id)
    if klass is None:
        raise PlanRefused(f"class {comp.cls} is not handled by the updater")
    head = plans._git_gate(cfg, [rel], catalog)
    try:
        pin = pins.locate(cfg.repo, rel, service)
    except HostError as e:
        raise PlanRefused(str(e)) from None
    if not pin.container:
        raise PlanRefused(f"{rel}:{service} has no container_name - the updater addresses containers by name")
    run = hostio.container(pin.container)
    if run is None or run.get("state") != "running":
        raise PlanRefused(f"{pin.container} is not running - start it with `{comp.apply}` first")
    if not run.get("image") or not run.get("imageId"):
        raise PlanRefused(f"docker inspect {pin.container} did not say what it runs")
    try:
        pj = hostio.compose_project(cfg.repo, pin.container, rel, service)
    except HostError as e:
        raise PlanRefused(f"the compose project of {pin.container} could not be read: {e}") from None
    refs = _refs(pj["files"], var)
    if service not in refs:
        refs = sorted({*refs, service})
    line, ltext = _line_of(text, service, key, raw.strip())
    material = {
        "v": ENV_VERSION, "kind": KIND, "component": comp.id, "class": comp.cls,
        "container": pin.container, "project": pj["project"],
        "file": rel, "service": service, "key": key, "var": var, "secret": secret, "category": cat,
        "pointer": raw.strip(), "line": line, "image": run["image"], "imageId": run["imageId"],
        "commit": head, "recipe": comp.apply, "refs": refs,
    }
    return {
        **material,
        "id": _material_id(material),
        "title": f"{key} on {comp.title}, from Settings ({var})",
        "lineText": ltext,
        "createdAt": iso(),
        "restarts": list(dict.fromkeys([pin.container, *comp.dependants])),
        "downtime": klass.downtime(cfg, comp.id),
        "snapshot": {"kind": klass.snapshot_kind(comp.id), "what": klass.snapshot_words(comp.id)},
        "verify": [f"{pin.container} is running and healthy on the same image, and runs the value Settings "
                   "gives", *(c.describe for c in canaries.for_component(cfg, comp.id))],
        "revert": (
            f"AUTOMATIC, and the host's. If {pin.container} is not healthy with every canary green within "
            f"{cfg.verify_timeout}s, `{comp.apply}` runs again with the value it runs NOW put back for "
            f"{var}, so {', '.join(refs)} run the previous value again. Settings still holds the new one, so "
            "the next `just up` would apply it - set it back in Settings. No data is restored."),
    }


# ── the fields a config row carries for such a key ────────────────────────────

def store_field(component: str, service: str, key: str, rel: str, raw: object, *, cfg: Config,
                catalog: updates.Catalog, unlocked: frozenset) -> dict:
    """{"store": {...}} for a key this page may apply, {"storeNever": VAR} for one
    whose var the store refuses over HTTP, {} for every other key.

    A SECRET'S FIELD CARRIES NO VALUE: not the value, its length or a hash. A
    non-secret's carries the EFFECTIVE value - what the next `just up` would give
    it - because it is not a credential and the person editing it needs to see it.
    """
    cat = updates.store_category(catalog, key, rel)
    ptr = updates.store_pointer(raw) if cat else None
    if cat is None or ptr is None or f"{component}.{key}" in catalog.config_keys:
        return {}
    var, op, default = ptr
    fields, never = updates.env_keys()
    if var in never:
        return {"storeNever": var}
    if var not in fields:
        return {}
    try:
        eligible(catalog, component, key, rel, raw, unlocked)
    except PlanRefused:
        return {}   # locked: the row links to Settings > Locks, as before
    secret = fields[var]
    value, source = effective(var, op, default, cfg.repo)
    st: dict = {"var": var, "secret": secret, "category": cat, "source": source,
                "file": rel, "service": service, "key": key}
    if not secret:
        st["value"] = value
    try:
        p = plan(component, service, key, cfg=cfg, catalog=catalog, unlocked=unlocked)
        st.update(planId=p["id"], services=p["refs"], revert=p["revert"])
    except PlanRefused as e:
        st.update(planId=None, reason=str(e)[:300])
    return {"store": st}


# ── the job ───────────────────────────────────────────────────────────────────

class EnvExecution:
    """What Settings holds, applied by the recipe, verified, and put back if it did not hold.

    Borrows executor.Execution for what is identical - the backup, disk and health
    pre-flight, the class's snapshot, the health-and-canary check, the recipe -
    exactly as configvalue.ConfigExecution does. There is no `edit` step: nothing
    in the tree changes.
    """

    def __init__(self, cfg: Config, rec, comp: updates.Component, plan_: dict) -> None:
        self.cfg = cfg
        self.rec = rec
        self.comp = comp
        self.plan = plan_
        self.var, self.key, self.service, self.file = plan_["var"], plan_["key"], plan_["service"], plan_["file"]
        self.secret = bool(plan_["secret"])
        self.container = plan_["container"]
        from .configvalue import _tag_of
        tag = _tag_of(plan_["image"])
        side = {"image": plan_["image"], "imageId": plan_["imageId"], "digest": None,
                "version": tag, "tag": tag, "container": plan_["container"]}
        self.ex = Execution(cfg, rec, comp, {
            **plan_, "from": side, "to": dict(side),
            "pin": {"file": self.file, "service": self.service, "line": plan_.get("line") or 0,
                    "text": plan_.get("lineText") or "", "commit": plan_["commit"]},
            "pins": [],
        })
        # Held in memory only, and in <snapshot>/env.json (0600). Never recorded.
        self.old: str | None = None
        self.new: str | None = None
        self.source = ""
        self.attempted = False
        self.dir = ""

    # ── every text that reaches the record goes through here ──
    def _scrub(self, text: object) -> str:
        s = str(text)
        if self.secret:
            # A non-secret value may be read in the record like any config value;
            # a secret's never. Longest first, so one cannot leave half the other.
            for v in sorted({self.old or "", self.new or ""}, key=len, reverse=True):
                if len(v) >= 4:
                    s = s.replace(v, "[secret withheld]")
        return s

    def go(self) -> str:
        try:
            self.step("preflight", self.preflight)
        except Refuse as e:
            return self._finish("refused", str(e))
        try:
            self.step("snapshot", self.snapshot)
        except StepError as e:
            return self._finish("aborted", f"{e} - nothing running was changed")
        try:
            self.step("apply", self.apply)
            self.step("verify", self.verify)
        except StepError as e:
            return self.rollback(e)
        return self._finish("succeeded", note=self._note_ok())

    def _finish(self, state: str, error: str | None = None, note: str | None = None) -> str:
        return self.rec.finish(state, self._scrub(error) if error is not None else None,
                               note=self._scrub(note) if note is not None else None)["state"]

    def step(self, name: str, fn):
        self.rec.step(name, "running")
        try:
            out = fn()
        except Refuse as e:
            self.rec.step(name, "failed", self._scrub(e))
            raise Refuse(self._scrub(e)) from None
        except StepError as e:
            self.rec.step(name, "failed", self._scrub(e))
            raise StepError(self._scrub(e)) from None
        except Exception as e:  # noqa: BLE001 - a bug must still end in a record and a revert
            self.rec.step(name, "failed", self._scrub(f"{type(e).__name__}: {e}"))
            raise StepError(self._scrub(f"{name}: {type(e).__name__}: {e}")) from None
        self.rec.step(name, "ok", self._scrub(out) if isinstance(out, str) else None)
        return out

    # ── pre-flight ──
    def preflight(self) -> str:
        notes = [self.ex._backups(), self._disk(), self._health(), self._eligible(), self._values(),
                 self._scope(), self.ex._baseline()]
        return "; ".join(n for n in notes if n)

    def _disk(self) -> str:
        need = max(2 * int(self.ex.klass.estimate(self.cfg, self.comp.id) or 0), self.cfg.min_free_bytes)
        for where in (self.cfg.backups, hostio.docker_root()):
            free = hostio.free_bytes(where)
            if free is not None and free < need:
                raise Refuse(f"{free >> 20} MiB free under {where}, the change needs {need >> 20} MiB")
        return f"disk: {need >> 20} MiB needed, available"

    def _health(self) -> str:
        c = hostio.container(self.container)
        if not c or c["state"] != "running":
            raise Refuse(f"{self.container} is not running")
        if c["health"] not in (None, "healthy"):
            raise Refuse(f"{self.container} is {c['health']} - fix it before changing its configuration")
        return f"{self.container} {c['health'] or 'running'}"

    def _eligible(self) -> str:
        """The lock policy and the var list, read AGAIN now: a relock since the claim refuses."""
        try:
            with open(os.path.join(self.cfg.repo, self.file), encoding="utf-8") as fh:
                raw = composeenv._env_map(fh.read()).get((self.service, self.key))
        except OSError as e:
            raise Refuse(f"{self.file} could not be read ({e.strerror})") from None
        if raw is None or raw.strip() != self.plan["pointer"]:
            raise Refuse(f"{self.file} no longer points {self.key} at what the plan recorded - reload and look again")
        try:
            eligible(updates.load(self.cfg.catalog), self.comp.id, self.key, self.file, raw,
                     lockpolicy.unlocked(self.cfg))
        except (PlanRefused, updates.CatalogError, OSError, ValueError) as e:
            raise Refuse(f"no longer appliable from here: {e}") from None
        return f"{self.var} still appliable from Settings"

    def _values(self) -> str:
        """The OLD value off the running container; the NEW one off the chain `just` reads."""
        env = hostio.container_env(self.container)
        if env is None or self.key not in env:
            raise Refuse(f"docker inspect {self.container} did not show {self.key} in its environment")
        self.old = env[self.key]
        _, op, default = updates.store_pointer(self.plan["pointer"]) or (self.var, None, None)
        self.new, self.source = effective(self.var, op, default, self.cfg.repo)
        if self.new == self.old:
            raise Refuse(f"nothing to apply: {self.container} already runs the value Settings gives {self.var} "
                         f"(from {self.source})")
        return f"{self.key} will take {self.var} from {self.source}; the value it runs now is held"

    def _scope(self) -> str:
        return compose_scope(self.cfg, self.container, self.file, self.service, set(self.plan["refs"]),
                             self.comp.apply,
                             instead="apply that first - a Settings value carries only the services that "
                                     f"point at {self.var}")

    # ── snapshot: the class's own, plus the old value at 0600 ──
    def snapshot(self) -> str:
        out = self.ex.snapshot()
        self.dir = self.rec.job.get("snapshot") or ""
        if self.dir:
            # The ONLY place the old value is written, secret or not: 0600, in a
            # 0700 directory, beside the class's own snapshot of the data. The
            # revert does not read it (it holds the value); it is for the person
            # who arrives after the one outcome the revert cannot fix.
            hostio.write_json(os.path.join(self.dir, "env.json"), {
                "file": self.file, "service": self.service, "key": self.key, "var": self.var,
                "secret": self.secret, "oldValue": self.old, "services": self.plan["refs"],
                "planId": self.plan["id"], "commit": self.plan["commit"]})
        return out

    # ── apply: the component's recipe, unchanged; Settings is already in its env ──
    def apply(self) -> str:
        self.attempted = True
        self.ex._recipe()
        return f"`{self.comp.apply}` done"

    def _runs(self, want: str | None) -> bool:
        return (hostio.container_env(self.container) or {}).get(self.key) == want

    def verify(self) -> str:
        imid = (hostio.container(self.container) or {}).get("imageId") or ""
        ok, detail, _ = self.ex.check(imid, "verify")
        if not ok:
            raise StepError(detail)
        if not self._runs(self.new):
            raise StepError(f"{self.container} came back without the value Settings gives {self.var}")
        return detail

    # ── the revert: the recipe again, with VAR=<old> in its environment ──
    def rollback(self, cause: Exception) -> str:
        self.rec.step("rollback", "running", self._scrub(f"because {cause}"))
        if not self.attempted:
            self.rec.step("rollback", "ok", "the recipe never ran - nothing to put back")
            return self._finish("rolled_back", str(cause), note=self._note_back())
        try:
            self.ex._recipe(env={self.var: self.old or ""})
        except (HostError, StepError, OSError) as e:
            self.rec.step("rollback", "failed", self._scrub(e))
            return self._finish("failed", f"{cause}; and putting the previous value back failed: {e}",
                                note=self._note_stuck(e))
        imid = (hostio.container(self.container) or {}).get("imageId") or ""
        ok, detail, _ = self.ex.check(imid, "rollback")
        if ok and not self._runs(self.old):
            ok, detail = False, f"{self.container} did not come back with the previous value"
        if ok:
            self.rec.step("rollback", "ok", self._scrub(f"{', '.join(self.plan['refs'])} run the previous value "
                                                        f"of {self.var} again: {detail}"))
            return self._finish("rolled_back", str(cause), note=self._note_back())
        # NO DATA RESTORE - the image never changed, so nothing migrated the data.
        self.rec.step("rollback", "failed", self._scrub(detail))
        return self._finish("failed", f"{cause}; the previous value is back and {detail}",
                            note=self._note_unhealthy(detail))

    # ── the words a person reads afterwards - never a value ──
    def _note_ok(self) -> str:
        return (f"{', '.join(self.plan['refs'])} now run {self.key} from {self.var} as {self.source} gives it. "
                f"Nothing in the working tree changed. Snapshot: {self.dir}")[:800]

    def _note_back(self) -> str:
        return (f"{', '.join(self.plan['refs'])} run the PREVIOUS value of {self.var} again, but Settings still "
                f"holds the new one, so the next `{self.comp.apply}` (or any `just up`) would apply it. Set it "
                f"back - or fix it - in Settings first. No data was restored. The previous value is in "
                f"{self.dir or 'the snapshot'}/env.json (0600).")[:800]

    def _note_stuck(self, e: Exception) -> str:
        return (f"Putting the previous value of {self.var} back FAILED ({e}). A person is needed: set {self.var} "
                f"back in Settings, then `{self.comp.apply}`. The previous value is in "
                f"{self.dir or 'the snapshot'}/env.json (0600). No data was restored.")[:800]

    def _note_unhealthy(self, detail: str) -> str:
        return (f"The previous value of {self.var} is back, but {self.container} is still not healthy "
                f"({detail}), so the value was not the cause. Settings still holds the new one - set it back "
                f"there before the next `just up`. No data was restored; the snapshot is {self.dir}.")[:800]
