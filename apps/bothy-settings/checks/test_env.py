"""Module `env` (bothy_settings/envkeys.py, render.py, and server.py's gate for it), #318 store side.

  · FIELDS is exactly what .env.example names (active lines and `#KEY=` examples,
    minus RETIRED), and its secret set agrees with bootstrap-keys.sh.
  · NEVER_HTTP keys are 403 on every write route whatever the locks say; the rest
    need their lock category explicitly unlocked (garbage reads as locked).
  · A value the renderer could not write literally is refused at write time, in the
    library (ValueError) and over HTTP (400).
  · run/rendered.env: the exact bytes, header-only when empty, 0600, .prev kept,
    atomic under a failure, re-rendered after every write, and a failed render is
    survived and reported.
  · Secrets appear decrypted in rendered.env and nowhere else: no HTTP answer, no
    audit row, no log line.
  · The unix socket still refuses env secrets and lists env non-secrets only.
"""

from __future__ import annotations

import contextlib
import io
import json
import logging
import os
import re
import stat
import sys
import unittest
from unittest import mock

from helpers import CANARY, CANARY2, StoreCase, variants

PKG = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
REPO = os.path.normpath(os.path.join(PKG, os.pardir, os.pardir))
sys.path.insert(0, os.path.join(PKG, os.pardir, "bothy-common"))
from bothy_settings import envkeys, locks, render  # noqa: E402
from bothy_settings import errors as E  # noqa: E402
from bothy_settings.auditlog import LOGGER_NAME  # noqa: E402
import server  # noqa: E402
from test_server import ServerCase  # noqa: E402

ENV_EXAMPLE = os.path.join(REPO, ".env.example")
BOOTSTRAP_KEYS_SH = os.path.join(REPO, "scripts", "lib", "bootstrap-keys.sh")

# Two secrets that the routes may write once `secret` is unlocked, and one non-secret.
SECRET_A = "HEADLAMP_OAUTH2_COOKIE_SECRET"
SECRET_B = "GF_SMTP_PASSWORD"
PLAIN = "GF_SMTP_HOST"


def example_keys() -> set[str]:
    """The rule envkeys.py documents: `KEY=` or `#KEY=` at column 0."""
    out = set()
    with open(ENV_EXAMPLE, encoding="utf-8") as f:
        for line in f:
            m = re.match(r"#?([A-Z][A-Z0-9_]*)=", line)
            if m:
                out.add(m.group(1))
    return out


def sh_list(name: str) -> set[str]:
    with open(BOOTSTRAP_KEYS_SH, encoding="utf-8") as f:
        text = f.read()
    m = re.search(rf'^{name}="(.*?)"', text, re.S | re.M)
    assert m, name
    return {w for w in m.group(1).split() if not w.startswith("$")}


class Registry(unittest.TestCase):
    def test_fields_match_env_example(self) -> None:
        theirs = example_keys()
        ours = set(envkeys.FIELDS) | envkeys.RETIRED
        self.assertEqual(ours, theirs,
                         ".env.example and envkeys.FIELDS (+ RETIRED) disagree: "
                         f"only in .env.example {sorted(theirs - ours)}, only in FIELDS {sorted(ours - theirs)}")
        self.assertFalse(set(envkeys.FIELDS) & envkeys.RETIRED)

    def test_secret_set_follows_bootstrap_keys_and_names(self) -> None:
        secret_keys = sh_list("SECRET_KEYS")
        self.assertEqual(envkeys.SECRET_KEYS, secret_keys)
        boot = secret_keys | sh_list("BOOTSTRAP_KEYS")
        self.assertEqual(envkeys.BOOTSTRAP_KEYS, boot)
        for k, secret in envkeys.FIELDS.items():
            named = k.endswith(("_PASSWORD", "_SECRET", "_TOKEN", "_KEY"))
            self.assertEqual(secret, k in secret_keys or named, k)

    def test_never_http_is_known_and_covers_bootstrap(self) -> None:
        self.assertLessEqual(envkeys.NEVER_HTTP, set(envkeys.FIELDS))
        self.assertLessEqual(envkeys.BOOTSTRAP_KEYS, envkeys.NEVER_HTTP)
        self.assertLessEqual({"POSTGRES_USER", "POSTGRES_DB", "GRAFANA_PASSWORD",
                              "HEADLAMP_OAUTH2_CLIENT_SECRET"}, envkeys.NEVER_HTTP)
        self.assertLessEqual({k for k in envkeys.FIELDS if k.endswith("_ROOT")}, envkeys.NEVER_HTTP)

    def test_keys_are_valid_store_keys(self) -> None:
        from bothy_settings import names
        for k in envkeys.FIELDS:
            names.key(k)


class Library(StoreCase):
    def setUp(self) -> None:
        super().setUp()
        envkeys.register(self.s)

    def test_register_is_idempotent_and_classifies(self) -> None:
        envkeys.register(self.s)
        metas = {m.key: m.is_secret for m in self.s.list_meta("env")}
        self.assertEqual(metas, envkeys.FIELDS)

    def test_unsafe_values_are_refused_at_write_time(self) -> None:
        for bad in ("it's", "a\nb", "a\rb", "a\x00b", "x" * 257, 5, None, {"a": 1}):
            with self.assertRaises(ValueError, msg=repr(bad)):
                self.s.put_value("env", PLAIN, bad, actor="t")
        for bad in ("it's", "a\nb", "a\rb", "a\x00b"):
            with self.assertRaises(E.ValidationError, msg=repr(bad)):
                self.s.put_secret("env", SECRET_A, bad, actor="t")
        self.assertEqual([m.key for m in self.s.list_meta("env") if m.set], [])
        # the limit is on env only: another module still takes a long string
        self.s.put_value("m", "NAME", "x" * 300, actor="t")
        self.s.put_value("env", PLAIN, "x" * 256, actor="t")

    def test_import_refuses_an_unsafe_env_value(self) -> None:
        doc = {"format": 1, "exported_at": "x", "bothy_version": "x",
               "modules": [{"module": "env", "settings": {PLAIN: "a'b"}, "secrets": {}}]}
        with self.assertRaises(E.ImportRefused):
            self.s.import_document(doc, actor="t")


class Render(StoreCase):
    def setUp(self) -> None:
        super().setUp()
        envkeys.register(self.s)
        self.run = os.path.join(self.state, "run")
        self.path = os.path.join(self.run, render.FILE)
        self.prev = os.path.join(self.run, render.PREV)

    def do(self) -> render.Status:
        with contextlib.redirect_stderr(io.StringIO()):
            return render.render(self.s, self.state)

    def read(self, p: str | None = None) -> bytes:
        with open(p or self.path, "rb") as f:
            return f.read()

    def test_empty_store_is_header_only_0600_in_0700(self) -> None:
        st = self.do()
        self.assertTrue(st.ok, st)
        self.assertEqual(self.read(), render.HEADER.encode())
        self.assertEqual(self.read(), b"# GENERATED by bothy-settings from the settings store - "
                                      b"edit in Settings, never by hand\n")
        self.assertEqual(stat.S_IMODE(os.stat(self.path).st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(os.stat(self.run).st_mode), 0o700)

    def test_fixture_byte_for_byte(self) -> None:
        self.s.put_value("env", "GF_SMTP_HOST", "smtp.example.test:587", actor="t")
        self.s.put_value("env", "ALERT_EMAIL_TO", "", actor="t")
        self.s.put_value("env", "GF_SMTP_FROM_NAME", 'Gra fana $HOME "x" \\n', actor="t")
        self.s.put_secret("env", "GRAFANA_PASSWORD", CANARY, actor="t")
        self.s.put_value("m", "NAME", "not-env", actor="t")
        self.assertTrue(self.do().ok)
        want = ("# GENERATED by bothy-settings from the settings store - edit in Settings, never by hand\n"
                "ALERT_EMAIL_TO=''\n"
                "GF_SMTP_FROM_NAME='Gra fana $HOME \"x\" \\n'\n"
                "GF_SMTP_HOST='smtp.example.test:587'\n"
                f"GRAFANA_PASSWORD='{CANARY}'\n").encode("utf-8")
        self.assertEqual(self.read(), want)

    def test_prev_is_kept_and_unchanged_content_writes_nothing(self) -> None:
        self.do()
        first = self.read()
        self.s.put_value("env", PLAIN, "a.example.test", actor="t")
        self.do()
        self.assertEqual(self.read(self.prev), first)
        self.assertEqual(stat.S_IMODE(os.stat(self.prev).st_mode), 0o600)
        second = self.read()
        ino = os.stat(self.path).st_ino
        self.do()  # nothing changed: neither file is touched, so .prev is still the real previous
        self.assertEqual(os.stat(self.path).st_ino, ino)
        self.assertEqual(self.read(self.prev), first)
        self.s.delete("env", PLAIN, actor="t")
        self.do()
        self.assertEqual(self.read(self.prev), second)
        self.assertEqual(self.read(), first)

    def test_atomic_under_a_failure(self) -> None:
        self.s.put_value("env", PLAIN, "old.example.test", actor="t")
        self.do()
        before = self.read()
        self.s.put_value("env", PLAIN, "new.example.test", actor="t", if_version=1)
        for target in ("fsync", "replace"):
            with mock.patch.object(render.os, target, side_effect=OSError(5, "simulated")):
                st = self.do()
            self.assertFalse(st.ok, target)
            self.assertIn("simulated", st.error)
            self.assertEqual(self.read(), before, target)
            self.assertEqual(sorted(os.listdir(self.run)), sorted(n for n in (render.FILE, render.PREV)
                                                                    if os.path.exists(os.path.join(self.run, n))),
                             f"a temp file was left behind ({target})")
        self.assertTrue(self.do().ok)
        self.assertIn(b"new.example.test", self.read())

    def test_render_never_raises(self) -> None:
        with open(os.path.join(self.root, "afile"), "w") as f:
            f.write("x")
        with contextlib.redirect_stderr(io.StringIO()) as err:
            st = render.render(self.s, os.path.join(self.root, "afile"))
        self.assertFalse(st.ok)
        self.assertIn("render", err.getvalue())

    def test_an_unsafe_value_that_got_in_is_skipped_and_named(self) -> None:
        # Only by going around the store's own check: write the row directly.
        self.s.put_value("env", PLAIN, "ok", actor="t")
        self.s._conn.execute("UPDATE settings SET value_json=? WHERE module='env' AND key=?",
                             (json.dumps(f"x'\n{CANARY}"), PLAIN))
        with contextlib.redirect_stderr(io.StringIO()) as err:
            st = render.render(self.s, self.state)
        self.assertTrue(st.ok)
        self.assertEqual(st.skipped, (PLAIN,))
        self.assertEqual(self.read(), render.HEADER.encode())
        self.assertIn(PLAIN, err.getvalue())
        self.assertNotIn(CANARY, err.getvalue())


class Routes(ServerCase):
    def setUp(self) -> None:
        super().setUp()
        locks.register(self.s)
        envkeys.register(self.s)
        server._state_dir = self.state
        self.addCleanup(setattr, server, "_state_dir", None)
        self.addCleanup(setattr, server, "_render_status", None)
        self.rendered = os.path.join(self.state, "run", render.FILE)
        self.err = io.StringIO()
        cm = contextlib.redirect_stderr(self.err)
        cm.__enter__()
        self.addCleanup(cm.__exit__, None, None, None)

    def unlock(self, category: str) -> None:
        ver = next(r["version"] for r in locks.read_all(self.s) if r["scope"] == "env" and r["category"] == category)
        locks.set_lock(self.s, "env", category, False, actor="admin", surface="web", if_version=ver)

    def writes(self, key: str, value: str = "v") -> list[tuple[str, str, dict]]:
        return [("PUT", "/settings/value", {"module": "env", "key": key, "value": value, "if_version": 0}),
                ("PUT", "/settings/secret", {"module": "env", "key": key, "value": value, "if_version": 0}),
                ("POST", "/settings/secret/generate", {"module": "env", "key": key, "if_version": 0}),
                ("POST", "/settings/secret/delete", {"module": "env", "key": key, "if_version": 0})]

    def test_never_http_is_403_on_every_route_even_unlocked(self) -> None:
        self.unlock("secret")
        self.unlock("env-indirection")
        for key in sorted(envkeys.NEVER_HTTP):
            for method, path, body in self.writes(key):
                self.assertEqual(self.call(method, path, body)[0], 403, f"{method} {path} {key}")
        self.assertFalse(any(m.set for m in self.s.list_meta("env")))

    def test_locked_by_default_then_unlocked(self) -> None:
        body = {"module": "env", "key": PLAIN, "value": "smtp.example.test", "if_version": 0}
        sbody = {"module": "env", "key": SECRET_A, "value": CANARY, "if_version": 0}
        self.assertEqual(self.call("PUT", "/settings/value", body)[0], 403)
        self.assertEqual(self.call("PUT", "/settings/secret", sbody)[0], 403)
        self.assertEqual(self.call("POST", "/settings/secret/generate", {**sbody, "value": None})[0], 403)
        self.unlock("env-indirection")
        self.assertEqual(self.call("PUT", "/settings/value", body)[0], 200)
        # the non-secret unlock does not open secrets
        self.assertEqual(self.call("PUT", "/settings/secret", sbody)[0], 403)
        self.unlock("secret")
        self.assertEqual(self.call("PUT", "/settings/secret", sbody)[0], 200)
        self.assertEqual(self.call("POST", "/settings/secret/generate",
                                   {"module": "env", "key": SECRET_B, "if_version": 0})[0], 200)
        self.assertEqual(self.call("POST", "/settings/secret/delete",
                                   {"module": "env", "key": PLAIN, "if_version": 1})[0], 200)

    def test_garbled_or_relocked_switch_is_locked(self) -> None:
        c = locks.find("env", "env-indirection")
        body = {"module": "env", "key": PLAIN, "value": "x", "if_version": 0}
        ver = 0
        for junk in ({"locked": "false"}, {"locked": 0}, {}, None, [False], {"locked": True}):
            self.s.put_value(locks.MODULE, c.key, junk, actor="t", if_version=ver)
            ver += 1
            self.assertEqual(self.call("PUT", "/settings/value", body)[0], 403, repr(junk))

    def test_a_key_fields_does_not_know_is_refused(self) -> None:
        self.unlock("env-indirection")
        self.s.register_fields("env", {"STALE_KEY": False}, actor="t")
        self.assertEqual(self.call("PUT", "/settings/value",
                                   {"module": "env", "key": "STALE_KEY", "value": "x", "if_version": 0})[0], 403)

    def test_value_charset_is_400(self) -> None:
        self.unlock("env-indirection")
        self.unlock("secret")
        for bad in ("it's", "a\nb", "a\rb", "a\x00b", "x" * 257, 7, ["x"]):
            code, doc = self.jcall("PUT", "/settings/value", {"module": "env", "key": PLAIN, "value": bad, "if_version": 0})
            self.assertEqual(code, 400, repr(bad))
        for bad in ("it's", "a\nb", "a\rb", "a\x00b"):
            self.assertEqual(self.call("PUT", "/settings/secret",
                                       {"module": "env", "key": SECRET_A, "value": bad, "if_version": 0})[0], 400)
        self.assertFalse(any(m.set for m in self.s.list_meta("env")))

    def test_every_env_write_re_renders_and_status_is_shown(self) -> None:
        self.unlock("env-indirection")
        self.call("PUT", "/settings/value", {"module": "env", "key": PLAIN, "value": "a.example.test", "if_version": 0})
        with open(self.rendered, "rb") as f:
            self.assertIn(b"GF_SMTP_HOST='a.example.test'\n", f.read())
        code, doc = self.jcall("GET", "/settings/modules")
        self.assertEqual(code, 200)
        self.assertTrue(doc["render"]["ok"])
        self.assertIsNone(doc["render"]["error"])
        self.call("POST", "/settings/secret/delete", {"module": "env", "key": PLAIN, "if_version": 1})
        with open(self.rendered, "rb") as f:
            self.assertEqual(f.read(), render.HEADER.encode())

    def test_a_failed_render_is_survived_and_reported(self) -> None:
        self.unlock("env-indirection")
        with mock.patch.object(render.os, "replace", side_effect=OSError(28, "No space left on device")):
            code, _ = self.jcall("PUT", "/settings/value",
                                 {"module": "env", "key": PLAIN, "value": "a.example.test", "if_version": 0})
        self.assertEqual(code, 200)  # the write stands; the file is behind, and says so
        code, doc = self.jcall("GET", "/settings/modules")
        self.assertFalse(doc["render"]["ok"])
        self.assertIn("No space left", doc["render"]["error"])
        self.assertEqual(self.call("GET", "/healthz")[0], 200)

    def test_another_module_does_not_render(self) -> None:
        self.call("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "x", "if_version": 0})
        self.assertFalse(os.path.exists(self.rendered))

    def test_secrets_only_in_rendered_env(self) -> None:
        """Record s16.7 for module env: the decrypted value reaches rendered.env and nothing else."""
        handler = logging.StreamHandler(io.StringIO())
        logging.getLogger(LOGGER_NAME).addHandler(handler)
        self.addCleanup(logging.getLogger(LOGGER_NAME).removeHandler, handler)
        self.unlock("secret")
        self.unlock("env-indirection")
        answers = [self.call("PUT", "/settings/secret", {"module": "env", "key": SECRET_A, "value": CANARY, "if_version": 0})[1],
                   self.call("PUT", "/settings/secret", {"module": "env", "key": SECRET_B, "value": CANARY2, "if_version": 0})[1],
                   self.call("PUT", "/settings/value", {"module": "env", "key": PLAIN, "value": "h", "if_version": 0})[1]]
        for p in ("/settings/modules", "/settings/secrets", "/settings/audit?limit=500", "/settings/locks", "/healthz"):
            answers.append(self.call("GET", p)[1])
        answers.append(json.dumps(self.s.read_audit(limit=1000)).encode())
        answers.append(handler.stream.getvalue().encode())
        answers.append(self.err.getvalue().encode())
        for raw in answers:
            for canary in (CANARY, CANARY2):
                for how, needle in variants(canary):
                    self.assertNotIn(needle, raw, f"a {how} spelling of an env secret left the process")
        with open(self.rendered, "rb") as f:
            data = f.read()
        self.assertIn(f"{SECRET_A}='{CANARY}'\n".encode(), data)
        self.assertIn(f"{SECRET_B}='{CANARY2}'\n".encode(), data)
        # ...and the only file under the state dir holding it is rendered.env (and its .prev)
        for dirpath, _d, files in os.walk(self.state):
            for fn in files:
                if fn in (render.FILE, render.PREV):
                    continue
                with open(os.path.join(dirpath, fn), "rb") as f:
                    blob = f.read()
                for canary in (CANARY, CANARY2):
                    for how, needle in variants(canary):
                        self.assertNotIn(needle, blob, f"{fn} holds a {how} spelling")


class Socket(StoreCase):
    def test_socket_refuses_env_secrets_and_lists_non_secrets_only(self) -> None:
        import threading

        import hostclient as hc
        import sockserve
        envkeys.register(self.s)
        self.s.put_secret("env", SECRET_A, CANARY, actor="t")
        self.s.put_value("env", PLAIN, "smtp.example.test", actor="t")
        with contextlib.redirect_stderr(io.StringIO()):
            running = sockserve.start(self.state, lambda: self.s, threading.Lock())
        self.assertIsNotNone(running)
        self.addCleanup(running.stop)
        sock = sockserve.socket_path(self.state)
        with self.assertRaises(hc.SecretField):
            hc.get_value("env", SECRET_A, socket_path=sock)
        values = hc.list_values("env", socket_path=sock)
        self.assertEqual(set(values), {PLAIN})
        self.assertNotIn(CANARY, json.dumps(values))


if __name__ == "__main__":
    unittest.main()
