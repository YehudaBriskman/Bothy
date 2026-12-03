"""The lock policy (bothy_settings/locks.py, server.py's /settings/locks and /settings/lock).

  · The switch list is exactly the [config_reasons] and [configmap_reasons] categories,
    with the same labels: a category added to either TOML without a switch would be
    locked forever with nothing in the UI to say so.
  · Every switch is locked until an admin writes {"locked": false}, and anything else
    reads as locked: absence, junk, a store that lost the row.
  · The two host-only categories never unlock over HTTP, and the generic value routes
    cannot write a switch at all.
"""

from __future__ import annotations

import os
import sys
import tomllib
import unittest

from helpers import StoreCase

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                                os.pardir, "bothy-common"))
from bothy_settings import errors as E  # noqa: E402
from bothy_settings import locks  # noqa: E402
from test_server import ServerCase  # noqa: E402

OPS = os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir, os.pardir, "bothy-ops")


class TheListIsTheTomlList(unittest.TestCase):
    def test_same_categories_and_labels(self) -> None:
        for scope, f, table in (("env", "updates.toml", "config_reasons"),
                                ("configmap", "catalog.toml", "configmap_reasons")):
            with open(os.path.join(OPS, f), "rb") as fh:
                toml = tomllib.load(fh)[table]
            ours = {c.id: c.label for c in locks.CATEGORIES if c.scope == scope}
            theirs = {k: v["label"] for k, v in toml.items()}
            self.assertEqual(ours, theirs, f"{f} [{table}] and locks.CATEGORIES ({scope}) disagree")

    def test_keys_are_valid_and_unique(self) -> None:
        keys = [c.key for c in locks.CATEGORIES]
        self.assertEqual(len(keys), len(set(keys)))
        for k in keys:
            self.assertRegex(k, r"^lock_(env|configmap)_[a-z_]+$")


class Defaults(StoreCase):
    def setUp(self) -> None:
        super().setUp()
        locks.register(self.s)

    def test_env_starts_locked_and_configmap_starts_open(self) -> None:
        rows = locks.read_all(self.s)
        self.assertEqual(len(rows), len(locks.CATEGORIES))
        env = [r for r in rows if r["scope"] == "env"]
        cm = [r for r in rows if r["scope"] == "configmap"]
        # Bothy's own environment: never written, so locked.
        self.assertTrue(env and all(r["locked"] and r["version"] == 0 for r in env))
        # The user's project configuration: written OPEN once, by the system.
        self.assertTrue(cm and all(not r["locked"] and r["version"] == 1 for r in cm))
        self.assertTrue(all(r["updated_by"] == "system:bootstrap" for r in cm))

    def test_register_never_reopens_what_an_admin_locked(self) -> None:
        locks.set_lock(self.s, "configmap", "security", True, actor="admin@example.test", surface="web",
                       if_version=1)
        locks.register(self.s)
        row = next(r for r in locks.read_all(self.s) if r["scope"] == "configmap" and r["category"] == "security")
        self.assertTrue(row["locked"])
        self.assertEqual(row["updated_by"], "admin@example.test")

    def test_a_lost_configmap_row_still_reads_locked(self) -> None:
        # The default is a WRITTEN value, not "unset means open": junk reads locked.
        c = locks.find("configmap", "address")
        self.s.put_value(locks.MODULE, c.key, {}, actor="t", surface="cli", if_version=1)
        row = next(r for r in locks.read_all(self.s) if r["scope"] == "configmap" and r["category"] == "address")
        self.assertTrue(row["locked"])

    def test_register_is_idempotent(self) -> None:
        locks.register(self.s)
        self.assertEqual(len(locks.read_all(self.s)), len(locks.CATEGORIES))

    def test_anything_but_an_explicit_false_is_locked(self) -> None:
        c = locks.find("env", "address")
        for junk in ({"locked": "false"}, {"locked": 0}, {}, None, "no", [False]):
            ver = next(r["version"] for r in locks.read_all(self.s) if r["category"] == "address" and r["scope"] == "env")
            self.s.put_value(locks.MODULE, c.key, junk, actor="t", surface="cli", if_version=ver)
            row = next(r for r in locks.read_all(self.s) if r["category"] == "address" and r["scope"] == "env")
            self.assertTrue(row["locked"], f"{junk!r} read as unlocked")

    def test_unlock_and_lock_again(self) -> None:
        locks.set_lock(self.s, "env", "address", False, actor="admin@example.test", surface="web", if_version=0)
        row = next(r for r in locks.read_all(self.s) if r["scope"] == "env" and r["category"] == "address")
        self.assertFalse(row["locked"])
        self.assertEqual(row["updated_by"], "admin@example.test")
        locks.set_lock(self.s, "env", "address", True, actor="admin@example.test", surface="web", if_version=1)
        row = next(r for r in locks.read_all(self.s) if r["scope"] == "env" and r["category"] == "address")
        self.assertTrue(row["locked"])

    def test_host_only_refuses_unlock_but_allows_lock(self) -> None:
        for cat in ("socket-acl", "boundary"):
            with self.assertRaises(E.ValidationError):
                locks.set_lock(self.s, "env", cat, False, actor="a", surface="web", if_version=0)
            locks.set_lock(self.s, "env", cat, True, actor="a", surface="web", if_version=0)

    def test_unknown_category_and_bad_value(self) -> None:
        with self.assertRaises(E.NotFound):
            locks.find("env", "nope")
        with self.assertRaises(E.ValidationError):
            locks.set_lock(self.s, "env", "address", "false", actor="a", surface="web", if_version=0)


class Routes(ServerCase):
    def setUp(self) -> None:
        super().setUp()
        locks.register(self.s)

    def test_get_lists_every_switch(self) -> None:
        code, doc = self.jcall("GET", "/settings/locks")
        self.assertEqual(code, 200)
        self.assertEqual(len(doc["locks"]), len(locks.CATEGORIES))
        self.assertTrue(all(r["locked"] == (r["scope"] == "env") for r in doc["locks"]))

    def test_put_unlocks_and_is_audited(self) -> None:
        code, doc = self.jcall("PUT", "/settings/lock", {"scope": "env", "category": "address",
                                                          "locked": False, "if_version": 0})
        self.assertEqual(code, 200, doc)
        row = next(r for r in doc["locks"] if r["scope"] == "env" and r["category"] == "address")
        self.assertFalse(row["locked"])
        self.assertEqual(row["updated_by"], "alice@example.test")
        audit = self.s.read_audit(limit=1000)
        self.assertTrue(any(a["module"] == "bothy" and a["key"] == "lock_env_address" for a in audit))
        # An open ConfigMap category locks from the browser like any other.
        code, doc = self.jcall("PUT", "/settings/lock", {"scope": "configmap", "category": "address",
                                                          "locked": True, "if_version": 1})
        self.assertEqual(code, 200, doc)

    def test_stale_version_is_409(self) -> None:
        self.call("PUT", "/settings/lock", {"scope": "env", "category": "address", "locked": False, "if_version": 0})
        code, _ = self.call("PUT", "/settings/lock", {"scope": "env", "category": "address", "locked": True, "if_version": 0})
        self.assertEqual(code, 409)

    def test_host_only_is_403_over_http(self) -> None:
        for cat in ("socket-acl", "boundary"):
            code, _ = self.call("PUT", "/settings/lock", {"scope": "env", "category": cat, "locked": False, "if_version": 0})
            self.assertEqual(code, 403)
        _, doc = self.jcall("GET", "/settings/locks")
        self.assertTrue(all(r["locked"] for r in doc["locks"] if r["host_only"]))

    def test_bad_requests(self) -> None:
        self.assertEqual(self.call("PUT", "/settings/lock", {"scope": "env", "category": "nope", "locked": False, "if_version": 0})[0], 404)
        self.assertEqual(self.call("PUT", "/settings/lock", {"scope": "env", "category": "address", "locked": "no", "if_version": 0})[0], 400)
        self.assertEqual(self.call("PUT", "/settings/lock", {"scope": "env", "category": "address", "locked": False})[0], 400)

    def test_generic_routes_cannot_write_a_switch(self) -> None:
        body = {"module": "bothy", "key": "lock_env_address", "value": {"locked": False}, "if_version": 0}
        self.assertEqual(self.call("PUT", "/settings/value", body)[0], 403)
        self.assertEqual(self.call("POST", "/settings/secret/delete", {"module": "bothy", "key": "lock_env_address", "if_version": 0})[0], 403)
        _, doc = self.jcall("GET", "/settings/locks")
        self.assertTrue(all(r["locked"] for r in doc["locks"] if r["scope"] == "env"))


class InstalledLayout(StoreCase):
    """#576: on an installed box the `cluster` module mounts <state>/run into
    bothy-ops read-only, so the INSTALLER makes that directory first (0755, as
    the installing user). The store still closes its state dir, the socket still
    serves, and bothy-ops' cmlocks reads every ConfigMap category as unlocked by
    default (#545) - the env categories, Bothy's own, stay locked."""

    def test_store_closes_a_premade_state_dir(self) -> None:
        import shutil
        import stat
        import tempfile
        from helpers import bootstrap
        root = tempfile.mkdtemp(prefix="bothy-settings-inst-")
        self.addCleanup(shutil.rmtree, root, ignore_errors=True)
        state, kf = os.path.join(root, "settings"), os.path.join(root, "key", "master.key")
        os.makedirs(os.path.join(state, "run"), mode=0o755)
        os.chmod(state, 0o755)
        bootstrap(state, kf)
        self.open(state, kf)
        self.assertEqual(stat.S_IMODE(os.stat(state).st_mode), 0o700)

    def test_cmlocks_reads_the_defaults_through_a_premade_run_dir(self) -> None:
        import contextlib
        import importlib.util
        import io
        import stat
        import threading
        sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
        import sockserve
        run = os.path.join(self.state, "run")
        os.makedirs(run, mode=0o755, exist_ok=True)
        os.chmod(run, 0o755)
        locks.register(self.s)
        with contextlib.redirect_stderr(io.StringIO()):
            running = sockserve.start(self.state, lambda: self.s, threading.Lock())
        self.assertIsNotNone(running)
        self.addCleanup(running.stop)
        self.assertEqual(stat.S_IMODE(os.stat(run).st_mode), 0o700)
        spec = importlib.util.spec_from_file_location("cmlocks_576", os.path.join(OPS, "cmlocks.py"))
        cm = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cm)
        old = os.environ.get("BOTHY_LOCKS_SOCKET")
        os.environ["BOTHY_LOCKS_SOCKET"] = sockserve.socket_path(self.state)
        try:
            want = frozenset(c.id for c in locks.CATEGORIES if c.scope == "configmap")
            self.assertTrue(want)
            self.assertEqual(cm.unlocked(), want, "every ConfigMap category is open by default")
            first = sorted(want)[0]
            cur = next(r for r in locks.read_all(self.s) if r["scope"] == "configmap" and r["category"] == first)
            locks.set_lock(self.s, "configmap", first, True, actor="test", surface="web", if_version=cur["version"])
            self.assertEqual(cm.unlocked(), want - {first}, "an admin's lock is read at the next request")
        finally:
            if old is None:
                os.environ.pop("BOTHY_LOCKS_SOCKET", None)
            else:
                os.environ["BOTHY_LOCKS_SOCKET"] = old


if __name__ == "__main__":
    unittest.main()
