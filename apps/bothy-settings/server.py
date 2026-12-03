#!/usr/bin/env python3
"""bothy-settings - the settings and secrets store, as a service (record s5).

    GET  /settings/modules           viewer    registered NON-secret fields, with values; the last env render
    GET  /settings/secrets           viewer    secret fields: set, version, who, when, fingerprint
    PUT  /settings/value             operator  write a non-secret            {module,key,value,if_version?}
    PUT  /settings/secret            operator  replace a secret              {module,key,value,if_version?}
    POST /settings/secret/generate   operator  a server-side random secret   {module,key,if_version?}
    POST /settings/secret/delete     operator  remove a value or a secret    {module,key,if_version?}
    GET  /settings/audit             operator  audit rows (?after=&limit=), never a value
    GET  /settings/locks             viewer    the lock policy, one switch per category
    PUT  /settings/lock              admin     set one switch {scope,category,locked,if_version}
    GET  /settings/inbox             viewer    the CALLER's inbox marks         {doc,version,updated_at}
    PUT  /settings/inbox             viewer    replace the caller's inbox marks {doc,if_version}
    GET  /healthz                    local only, no edge route

The tiers are decided at the edge (edge/dynamic/bothy-settings.yml, one exact
Path() && Method() per row above, SECURITY.md rule 3). This process authenticates
nobody: `settingsnet` holds traefik and this container and nothing else, so
reachability IS authorisation - the opsnet / filesnet precedent.

What this process will never do, and the reason each is a property of the code
rather than of a setting:

  * **Return a secret.** No route calls a decrypt function. The library's one
    decrypt path, Store.reveal_for_projection, is reached only by the renderer
    (bothy_settings/render.py), which writes run/rendered.env and returns a Status
    that holds no value. checks/test_server.py and checks/test_env.py put secrets,
    call every route, and search every byte of every answer for them (record s16.7).
  * **Write a key nobody registered.** The store refuses a put to a key that is not
    in its fields registry, so with nothing registered every write is a 400. That
    is why shipping this service changes nothing on a live box: the first keys are
    registered by the slice that uses them (item 3b, the lock policy).
  * **Accept a value in a URL.** Module and key travel in the body (no path
    parameters, rule 3), and a value never appears in a query string, where the
    edge's access log would keep it.

The two inbox routes are per-PERSON UI state, not settings (schema.py, version 2):
whose document it is comes ONLY from oauth2-proxy's identity header, which the
edge's settings-deidentify strips from the client before forwardAuth sets it. A
user named in the body is ignored, and no header at all is a 401 - never the
"unknown" that Handler.actor() falls back to, which would make one shared
document for everybody the edge forgot to identify. They write no audit row.

Module `env` (the stack's .env keys, envkeys.py, #318) has three more refusals on
the four write routes: a key in envkeys.NEVER_HTTP is a 403 whatever any lock says;
a non-secret is a 403 unless the env lock `env-indirection` is explicitly unlocked,
and a secret unless `secret` is. After every successful write to it, run/rendered.env
is rendered again under the same lock; GET /settings/modules carries the last
render's outcome as `render` (ok, error, rendered_at, skipped keys - never a value).

Every write MUST carry `if_version` (0 = must not exist yet, n = must still be n);
without one it is a 400, and a stale one is a 409, so two people saving the same field lose exactly one save,
and know it (record s13.1).

Store calls are serialised by one lock. The store is a single SQLite file with a
single writer by design (the state-dir lock), the traffic is a person clicking
Save, and a lock is cheaper to reason about than SQLite's own busy handling
under threads.

The same process also serves a read-only unix socket for the host (sockserve.py,
record s9.3), through the same Store and the same lock. It has no edge route.
"""

from __future__ import annotations

import dataclasses
import os
import sys
import threading
from urllib.parse import parse_qs, urlparse

try:
    import bothy_common  # noqa: F401  (in the image it sits beside this file)
except ImportError:  # a checkout: apps/bothy-common is the package's parent
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)),
                                    os.pardir, "bothy-common"))

from bothy_common.http import JsonHandler, Refused, serve  # noqa: E402

from bothy_settings import Store  # noqa: E402
from bothy_settings import envkeys  # noqa: E402
from bothy_settings import errors as E  # noqa: E402
from bothy_settings import locks  # noqa: E402
from bothy_settings import names  # noqa: E402
from bothy_settings import render as _render  # noqa: E402
from bothy_settings.auditlog import configure_audit_logging  # noqa: E402

import sockserve  # noqa: E402  (record s9.3, the host-only read path; see main())

PORT = int(os.environ.get("PORT", "8100"))
# A setting is at most names.MAX_VALUE_BYTES; this is that plus the JSON around it.
MAX_BODY = 16 * 1024
SURFACE = "web"
INBOX_NAMESPACE = "inbox"
# The document cap plus the JSON around it.
MAX_INBOX_BODY = names.MAX_USER_STATE_BYTES + 1024

_store: Store | None = None
_lock = threading.Lock()
# Where run/rendered.env goes (main() sets it). None: nothing is rendered.
_state_dir: str | None = None
_render_status: _render.Status | None = None


def render_env(s: Store, surface: str) -> None:
    """Re-render module env. Called with _lock held; never raises (render.render)."""
    global _render_status
    if _state_dir is not None:
        _render_status = _render.render(s, _state_dir, surface=surface)


def _env_gate(s: Store, module: str, key: str) -> None:
    """The web's extra refusals for module env. Fails closed: a key FIELDS does not
    know, a lock that cannot be read, a lock in any state but an explicit unlock."""
    if module != envkeys.MODULE:
        return
    if key in envkeys.NEVER_HTTP:
        raise Refused("this .env key is set on the host only (bootstrap, a path, or the sign-in); "
                      "it is never written from a browser", status=403)
    secret = envkeys.FIELDS.get(key)
    if secret is None:
        raise Refused("not a known .env key", status=403)
    category = "secret" if secret else "env-indirection"
    if not locks.is_unlocked(s, "env", category):
        raise Refused(f"locked: '{locks.find('env', category).label}' is locked in Settings > Locks",
                      status=403)


def _meta_doc(m, *, with_value: bool) -> dict:
    d = dataclasses.asdict(m)
    # Belt and braces: Meta.value is only ever filled for a non-secret, but this
    # is the line that decides what leaves the process, so it decides again.
    if m.is_secret or not with_value:
        d.pop("value", None)
    return d


def _status_of(e: Exception) -> int:
    if isinstance(e, E.LimitExceeded):
        return 413
    if isinstance(e, E.VersionConflict):
        return 409
    if isinstance(e, E.NotFound):
        return 404
    if isinstance(e, E.ValidationError):  # ClassificationError is one too
        return 400
    if isinstance(e, E.StoreBusyError):
        return 503
    return 500


class Handler(JsonHandler):
    server_version = "bothy-settings"
    cache_control = "no-store"

    # ── plumbing ────────────────────────────────────────────────────────────
    def _run(self, fn, method: str, max_body: int = MAX_BODY) -> None:
        """CSRF and the request body are dealt with BEFORE the store lock is taken,
        so a client that sends its body slowly holds up nobody but itself."""
        try:
            if _store is None:
                raise Refused("the settings store is not open", status=503)
            if method == "GET":
                self.check_csrf("GET")
                req = None
            else:
                req = self._body(method, max_body)
            with _lock:
                body = fn(_store, req)
        except Refused as e:
            return self._send(e.status, {"error": str(e)})
        except E.SettingsError as e:
            code = _status_of(e)
            # A refusal the caller can act on is named; anything else is not
            # described to the browser at all. The library's messages are
            # leak-tested (checks/test_leaks.py), but a 500 has no reason to
            # say more than "look at the log".
            msg = str(e) if code in (400, 404, 409, 413) else "the store refused this; see the service log"
            if code >= 500:
                sys.stderr.write(f"bothy-settings: {type(e).__name__}\n")
            return self._send(code, {"error": msg, **({"conflict": True} if code == 409 else {})})
        return self._send(200, body)

    def _body(self, method: str, max_body: int) -> dict:
        # csrf_refusal checks Content-Type only for POST; a PUT gets the same rule
        # here, so a cross-site form can reach neither.
        ctype = (self.headers.get("Content-Type") or "").split(";")[0].strip().lower()
        if method == "PUT" and ctype != "application/json":
            raise Refused("Content-Type must be application/json", status=415)
        self.check_csrf("POST" if method == "PUT" else method)
        return self.read_json_object(max_body)

    def _person(self) -> str:
        """Whose inbox: oauth2-proxy's header, and nothing else. NOT self.actor(), whose
        "unknown" fallback would key every unidentified caller to one shared row."""
        who = (self.headers.get("X-Auth-Request-Email") or self.headers.get("X-Auth-Request-User") or "").strip()
        if not who:
            raise Refused("no signed-in identity reached this service", status=401)
        try:
            return names.actor(who)
        except E.ValidationError:
            raise Refused("the signed-in identity is not one this store can key on", status=403) from None

    @staticmethod
    def _state_doc(st) -> dict:
        return {"doc": st.doc, "version": st.version, "updated_at": st.updated_at}

    @staticmethod
    def _target(body: dict) -> tuple[str, str, int]:
        module, key, ver = body.get("module"), body.get("key"), body.get("if_version")
        if not isinstance(module, str) or not isinstance(key, str):
            raise Refused("module and key are required strings", status=400)
        # REQUIRED, not optional (record s5: "every write takes an if_version"). The
        # library reads None as "unconditional", and a client that left it out
        # would overwrite someone else's save with no 409. 0 = must not exist yet.
        if isinstance(ver, bool) or not isinstance(ver, int):
            raise Refused("if_version is required: an integer, 0 for a key that is not set yet", status=400)
        # The lock switches have their own route, behind the admin gate. Written here,
        # an operator could unlock a category the admin route exists to guard.
        if locks.is_lock_key(module, key):
            raise Refused("a lock switch is changed only in Settings > Locks (PUT /settings/lock, admin)",
                          status=403)
        return module, key, ver

    # ── GET ─────────────────────────────────────────────────────────────────
    def do_GET(self) -> None:  # noqa: N802
        route = self.route
        if route == "/healthz":
            # Reached by the container's HEALTHCHECK on 127.0.0.1 only; no router.
            return self._send(200 if _store is not None else 503, {"ok": _store is not None})
        if route == "/settings/modules":
            def modules(s: Store, _req: None) -> dict:
                out: dict[str, list] = {}
                for m in s.list_meta():
                    if not m.is_secret:
                        out.setdefault(m.module, []).append(_meta_doc(m, with_value=True))
                st = _render_status
                return {"modules": out,
                        "render": None if st is None else {"ok": st.ok, "error": st.error,
                                                           "rendered_at": st.rendered_at,
                                                           "skipped": list(st.skipped)}}
            return self._run(modules, "GET")
        if route == "/settings/secrets":
            def secrets(s: Store, _req: None) -> dict:
                return {"secrets": [_meta_doc(m, with_value=False) for m in s.list_meta() if m.is_secret]}
            return self._run(secrets, "GET")
        if route == "/settings/audit":
            def audit(s: Store, _req: None) -> dict:
                q = parse_qs(urlparse(self.path).query)
                try:
                    after = int((q.get("after") or ["0"])[0])
                    limit = min(max(int((q.get("limit") or ["100"])[0]), 1), 500)
                except ValueError:
                    raise Refused("after and limit are integers", status=400) from None
                return {"entries": s.read_audit(after_id=max(after, 0), limit=limit)}
            return self._run(audit, "GET")
        if route == "/settings/locks":
            def get_locks(s: Store, _req: None) -> dict:
                return {"locks": locks.read_all(s)}
            return self._run(get_locks, "GET")
        if route == "/settings/inbox":
            def inbox(s: Store, _req: None) -> dict:
                return self._state_doc(s.get_user_state(self._person(), INBOX_NAMESPACE))
            return self._run(inbox, "GET")
        return self._send(404, {"error": "no such endpoint"})

    # ── writes ──────────────────────────────────────────────────────────────
    def do_PUT(self) -> None:  # noqa: N802
        route = self.route
        if route == "/settings/inbox":
            def put_inbox(s: Store, body: dict) -> dict:
                who = self._person()
                doc, ver = body.get("doc"), body.get("if_version")
                if not isinstance(doc, dict):
                    raise Refused("doc is required: a JSON object", status=400)
                if isinstance(ver, bool) or not isinstance(ver, int):
                    raise Refused("if_version is required: an integer, 0 when there is none yet", status=400)
                return self._state_doc(s.put_user_state(who, INBOX_NAMESPACE, doc, if_version=ver))
            return self._run(put_inbox, "PUT", MAX_INBOX_BODY)
        if route == "/settings/lock":
            def put_lock(s: Store, body: dict) -> dict:
                scope, cat, locked, ver = (body.get("scope"), body.get("category"), body.get("locked"),
                                           body.get("if_version"))
                if isinstance(ver, bool) or not isinstance(ver, int):
                    raise Refused("if_version is required: an integer, 0 when the switch was never set",
                                  status=400)
                c = locks.find(scope, cat)
                if c.host_only and locked is False:
                    raise Refused(f"'{c.label}' cannot be unlocked from a browser; it stays locked", status=403)
                locks.set_lock(s, scope, cat, locked, actor=self.actor(), surface=SURFACE, if_version=ver)
                return {"locks": locks.read_all(s)}
            return self._run(put_lock, "PUT")
        if route not in ("/settings/value", "/settings/secret"):
            return self._send(404, {"error": "no such endpoint"})

        def put(s: Store, body: dict) -> dict:
            module, key, ver = self._target(body)
            if "value" not in body:
                raise Refused("value is required", status=400)
            _env_gate(s, module, key)
            if route == "/settings/value":
                m = s.put_value(module, key, body["value"], actor=self.actor(), surface=SURFACE,
                                if_version=ver)
            else:
                m = s.put_secret(module, key, body["value"], actor=self.actor(), surface=SURFACE,
                                 if_version=ver)
            if module == envkeys.MODULE:
                render_env(s, SURFACE)
            return {"field": _meta_doc(m, with_value=route == "/settings/value")}
        return self._run(put, "PUT")

    def do_POST(self) -> None:  # noqa: N802
        route = self.route
        if route == "/settings/secret/generate":
            def generate(s: Store, body: dict) -> dict:
                module, key, ver = self._target(body)
                _env_gate(s, module, key)
                m = s.generate_secret(module, key, actor=self.actor(), surface=SURFACE, if_version=ver)
                if module == envkeys.MODULE:
                    render_env(s, SURFACE)
                return {"field": _meta_doc(m, with_value=False)}
            return self._run(generate, "POST")
        if route == "/settings/secret/delete":
            def delete(s: Store, body: dict) -> dict:
                module, key, ver = self._target(body)
                _env_gate(s, module, key)
                s.delete(module, key, actor=self.actor(), surface=SURFACE, if_version=ver)
                if module == envkeys.MODULE:
                    render_env(s, SURFACE)
                return {"deleted": {"module": module, "key": key}}
            return self._run(delete, "POST")
        return self._send(404, {"error": "no such endpoint"})

    def _other(self) -> None:
        return self._send(405, {"error": "method not allowed"})

    do_PATCH = do_DELETE = _other


def open_store() -> Store:
    """Open, never bootstrap. The key and the database are created by the one-shot
    `bothy-settings-init` (compose.yml), which is the only container that mounts
    the key directory read-write."""
    return Store.open(os.environ.get("SETTINGS_STATE_DIR", "/state"),
                      os.environ.get("SETTINGS_KEY_FILE", "/key/master.key"))


# ── the internal read path (record s9.3) ─────────────────────────────────────
# A unix socket at /state/run/settings.sock, in sockserve.py, sharing _store and
# _lock. Kept to this section so the HTTP routes above can change without touching it.
_internal: "sockserve.Running | None" = None


def main() -> None:
    global _store, _internal, _state_dir
    configure_audit_logging()
    _store = open_store()
    with _lock:
        locks.register(_store)
        envkeys.register(_store)
    # Each side starts without the other: start() never raises (a socket that cannot
    # start is logged, and the guard finding no socket fails closed), and an HTTP
    # side that cannot bind keeps the socket serving rather than taking it down.
    state = os.environ.get("SETTINGS_STATE_DIR", "/state")
    _internal = sockserve.start(state, lambda: _store, _lock)
    # After the socket: sockserve.prepare is what makes run/ 0700 and owned by us.
    # A failed render is logged and shown on /settings/modules; it does not stop the service.
    _state_dir = state
    with _lock:
        render_env(_store, "bootstrap")
    try:
        serve(PORT, Handler, f"bothy-settings on :{PORT} (key {_store.key_id})")
    except OSError as e:
        if _internal is None:
            raise
        sys.stderr.write(f"bothy-settings: HTTP on :{PORT} did not start ({e.strerror}); "
                         f"the socket keeps serving\n")
        _internal.wait()


if __name__ == "__main__":
    main()
