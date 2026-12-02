"""The HTTP service (server.py): no route returns a secret, and every write is refused cleanly.

Runs the real Handler on a loopback ThreadingHTTPServer over a generated store. No
container, no edge: the tiers are the edge's job and are held by
scripts/checks/router-gates.sh; this file holds what the PROCESS will and will not say.
"""

from __future__ import annotations

import json
import os
import sys
import threading
import unittest
from http.client import HTTPConnection
from http.server import ThreadingHTTPServer

from helpers import CANARY, CANARY2, StoreCase, variants

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                                os.pardir, "bothy-common"))
import server  # noqa: E402

GETS = ("/settings/modules", "/settings/secrets", "/settings/audit", "/settings/audit?limit=500",
        "/healthz", "/nope")


class ServerCase(StoreCase):
    def setUp(self) -> None:
        super().setUp()
        server._store = self.s
        self.addCleanup(setattr, server, "_store", None)
        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), server.Handler)
        self.httpd.daemon_threads = True
        t = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        t.start()
        self.addCleanup(self.httpd.server_close)
        self.addCleanup(self.httpd.shutdown)

    def call(self, method: str, path: str, body: object = None, *, ctype: str = "application/json",
             headers: dict | None = None) -> tuple[int, bytes]:
        c = HTTPConnection("127.0.0.1", self.httpd.server_address[1], timeout=5)
        try:
            data = None if body is None else json.dumps(body).encode()
            h = {"X-Auth-Request-Email": "alice@example.test", **(headers or {})}
            if data is not None:
                h["Content-Type"] = ctype
            c.request(method, path, body=data, headers=h)
            r = c.getresponse()
            return r.status, r.read()
        finally:
            c.close()

    def jcall(self, *a, **k) -> tuple[int, dict]:
        code, raw = self.call(*a, **k)
        return code, json.loads(raw)


class NoRouteReturnsASecret(ServerCase):
    """Record s16.7, the HTTP half: put two secrets, read every GET route, grep every byte."""

    def test_no_get_answer_carries_a_secret(self) -> None:
        self.assertEqual(self.call("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 0})[0], 200)
        self.assertEqual(self.call("PUT", "/settings/secret", {"module": "m", "key": "OTHER", "value": CANARY2, "if_version": 0})[0], 200)
        self.assertEqual(self.call("POST", "/settings/secret/generate", {"module": "m", "key": "THIRD", "if_version": 0})[0], 200)
        answers = [self.call("GET", p)[1] for p in GETS]
        # the write answers too: a PUT must not echo what it was given
        answers.append(self.call("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 1})[1])
        for raw in answers:
            for canary in (CANARY, CANARY2):
                for how, needle in variants(canary):
                    self.assertNotIn(needle, raw, f"a {how} spelling of a secret left the process")

    def test_secrets_route_is_metadata_only(self) -> None:
        self.call("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 0})
        code, doc = self.jcall("GET", "/settings/secrets")
        self.assertEqual(code, 200)
        row = next(r for r in doc["secrets"] if r["key"] == "TOKEN")
        self.assertTrue(row["set"])
        self.assertNotIn("value", row)
        self.assertEqual(row["updated_by"], "alice@example.test")

    def test_modules_route_holds_no_secret_field(self) -> None:
        self.call("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "bothy", "if_version": 0})
        code, doc = self.jcall("GET", "/settings/modules")
        self.assertEqual(code, 200)
        keys = {r["key"]: r for r in doc["modules"]["m"]}
        self.assertEqual(keys["NAME"]["value"], "bothy")
        self.assertFalse({"TOKEN", "OTHER", "THIRD"} & set(keys))

    def test_a_secret_cannot_be_written_as_a_value_or_read_back_as_one(self) -> None:
        code, doc = self.jcall("PUT", "/settings/value", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 0})
        self.assertEqual(code, 400)
        self.assertNotIn(CANARY, json.dumps(doc))


class Writes(ServerCase):
    def test_unregistered_key_is_refused(self) -> None:
        # Why shipping the service changes nothing: nothing outside the test module is registered.
        code, _ = self.jcall("PUT", "/settings/value", {"module": "bothy", "key": "ANY", "value": "x", "if_version": 0})
        self.assertEqual(code, 400)

    def test_if_version_conflict_is_409_and_loses_exactly_one(self) -> None:
        ok, _ = self.jcall("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "a", "if_version": 0})
        self.assertEqual(ok, 200)
        first, _ = self.jcall("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "b", "if_version": 1})
        second, doc = self.jcall("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "c", "if_version": 1})
        self.assertEqual((first, second), (200, 409))
        self.assertTrue(doc["conflict"])
        self.assertEqual(self.s.get_setting("m", "NAME"), "b")

    def test_delete(self) -> None:
        self.call("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 0})
        self.assertEqual(self.call("POST", "/settings/secret/delete", {"module": "m", "key": "TOKEN", "if_version": 1})[0], 200)
        self.assertEqual(self.call("POST", "/settings/secret/delete", {"module": "m", "key": "TOKEN", "if_version": 1})[0], 404)

    def test_a_write_without_if_version_is_refused_not_unconditional(self) -> None:
        ok, _ = self.jcall("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "a", "if_version": 0})
        self.assertEqual(ok, 200)
        for method, path, body in (("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "b"}),
                                   ("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY}),
                                   ("POST", "/settings/secret/generate", {"module": "m", "key": "THIRD"}),
                                   ("POST", "/settings/secret/delete", {"module": "m", "key": "NAME"})):
            self.assertEqual(self.call(method, path, body)[0], 400, path)
        self.assertEqual(self.s.get_setting("m", "NAME"), "a")

    def test_audit_names_the_actor_and_never_the_value(self) -> None:
        self.call("PUT", "/settings/secret", {"module": "m", "key": "TOKEN", "value": CANARY, "if_version": 0})
        code, raw = self.call("GET", "/settings/audit")
        self.assertEqual(code, 200)
        self.assertIn(b"alice@example.test", raw)
        self.assertNotIn(CANARY.encode(), raw)


class Init(StoreCase):
    def test_init_is_a_no_op_while_the_service_holds_the_store(self) -> None:
        # Every `up` after the first re-runs the one-shot while the service is up.
        import init
        os.environ["SETTINGS_STATE_DIR"], os.environ["SETTINGS_KEY_FILE"] = self.state, self.kf
        self.addCleanup(os.environ.pop, "SETTINGS_STATE_DIR")
        self.addCleanup(os.environ.pop, "SETTINGS_KEY_FILE")
        self.assertEqual(init.main(), 0)            # self.s holds the lock, as the service does
        os.rename(self.kf, self.kf + ".aside")
        self.assertEqual(init.main(), 1)            # but a missing key still refuses


class Refusals(ServerCase):
    def test_put_needs_json(self) -> None:
        self.assertEqual(self.call("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "x"},
                                   ctype="text/plain")[0], 415)

    def test_post_needs_json(self) -> None:
        self.assertEqual(self.call("POST", "/settings/secret/generate", {"module": "m", "key": "THIRD"},
                                   ctype="text/plain")[0], 415)

    def test_cross_site_is_refused_on_reads_and_writes(self) -> None:
        h = {"Sec-Fetch-Site": "cross-site"}
        self.assertEqual(self.call("GET", "/settings/modules", headers=h)[0], 403)
        self.assertEqual(self.call("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "x"},
                                   headers=h)[0], 403)

    def test_missing_fields(self) -> None:
        self.assertEqual(self.call("PUT", "/settings/value", {"module": "m", "key": "NAME"})[0], 400)
        self.assertEqual(self.call("PUT", "/settings/value", {"module": "m", "value": "x"})[0], 400)
        self.assertEqual(self.call("PUT", "/settings/value", {"module": "m", "key": "NAME", "value": "x",
                                                               "if_version": True})[0], 400)

    def test_unknown_routes_and_methods(self) -> None:
        self.assertEqual(self.call("GET", "/settings/value")[0], 404)
        self.assertEqual(self.call("DELETE", "/settings/value")[0], 405)
        self.assertEqual(self.call("POST", "/settings/value", {"module": "m"})[0], 404)

    def test_closed_store_is_503(self) -> None:
        server._store = None
        self.assertEqual(self.call("GET", "/healthz")[0], 503)
        self.assertEqual(self.call("GET", "/settings/modules")[0], 503)


class Inbox(ServerCase):
    """Per-person inbox marks: whose they are comes from the identity header ONLY."""

    def raw(self, method: str, path: str, body: object, headers: dict) -> tuple[int, bytes]:
        # Only the headers given: no default identity, unlike ServerCase.call.
        c = HTTPConnection("127.0.0.1", self.httpd.server_address[1], timeout=5)
        try:
            data = None if body is None else json.dumps(body).encode()
            h = dict(headers)
            if data is not None:
                h["Content-Type"] = "application/json"
            c.request(method, path, body=data, headers=h)
            r = c.getresponse()
            return r.status, r.read()
        finally:
            c.close()

    def as_(self, who: str | None, method: str, body: object = None) -> tuple[int, dict]:
        """None means no identity header at all."""
        code, raw = self.raw(method, "/settings/inbox", body,
                             {"X-Auth-Request-Email": who} if who is not None else {})
        return code, json.loads(raw)

    def test_round_trip(self) -> None:
        code, doc = self.as_("alice@example.test", "GET")
        self.assertEqual((code, doc["doc"], doc["version"]), (200, {}, 0))
        code, doc = self.as_("alice@example.test", "PUT", {"doc": {"read": ["a"]}, "if_version": 0})
        self.assertEqual((code, doc["version"]), (200, 1))
        self.assertEqual(self.as_("alice@example.test", "GET")[1]["doc"], {"read": ["a"]})

    def test_no_identity_is_refused_not_unknown(self) -> None:
        self.assertEqual(self.as_(None, "GET")[0], 401)
        self.assertEqual(self.as_(None, "PUT", {"doc": {}, "if_version": 0})[0], 401)
        self.assertEqual(self.as_("", "GET")[0], 401)
        self.assertEqual(self.as_("   ", "GET")[0], 401)
        # and nothing was written under actor()'s "unknown" fallback
        self.assertEqual(self.s.get_user_state("unknown", "inbox").version, 0)

    def test_an_identity_the_store_cannot_key_on_is_refused(self) -> None:
        self.assertEqual(self.as_("not an email; drop table", "GET")[0], 403)

    def test_x_auth_request_user_is_used_when_there_is_no_email(self) -> None:
        code, _ = self.raw("PUT", "/settings/inbox", {"doc": {"u": 1}, "if_version": 0},
                           {"X-Auth-Request-User": "carol"})
        self.assertEqual(code, 200)
        self.assertEqual(self.s.get_user_state("carol", "inbox").doc, {"u": 1})

    def test_the_body_cannot_choose_whose_document(self) -> None:
        self.as_("bob@example.test", "PUT", {"doc": {"who": "bob"}, "if_version": 0})
        # alice has no document, so if_version 1 is stale for HER; bob's is untouched
        code, _ = self.as_("alice@example.test", "PUT",
                           {"doc": {"who": "mallory"}, "if_version": 1, "user": "bob@example.test",
                            "email": "bob@example.test"})
        self.assertEqual(code, 409)
        code, _ = self.as_("alice@example.test", "PUT", {"doc": {"who": "alice"}, "if_version": 0,
                                                          "user": "bob@example.test"})
        self.assertEqual(code, 200)
        self.assertEqual(self.s.get_user_state("bob@example.test", "inbox").doc, {"who": "bob"})
        self.assertEqual(self.s.get_user_state("alice@example.test", "inbox").doc, {"who": "alice"})

    def test_no_cross_user_read(self) -> None:
        self.as_("bob@example.test", "PUT", {"doc": {"marks": "bobs-marks"}, "if_version": 0})
        for path in ("/settings/inbox", "/settings/inbox?user=bob@example.test"):
            code, raw = self.raw("GET", path, None, {"X-Auth-Request-Email": "alice@example.test"})
            self.assertEqual(code, 200)
            self.assertNotIn(b"bobs-marks", raw)
            self.assertEqual(json.loads(raw)["version"], 0)

    def test_stale_if_version_is_409(self) -> None:
        self.as_("alice@example.test", "PUT", {"doc": {"n": 1}, "if_version": 0})
        self.as_("alice@example.test", "PUT", {"doc": {"n": 2}, "if_version": 1})
        code, doc = self.as_("alice@example.test", "PUT", {"doc": {"n": 3}, "if_version": 1})
        self.assertEqual(code, 409)
        self.assertTrue(doc["conflict"])
        self.assertEqual(self.s.get_user_state("alice@example.test", "inbox").doc, {"n": 2})

    def test_if_version_and_doc_are_required(self) -> None:
        for body in ({"doc": {}}, {"doc": {}, "if_version": True}, {"if_version": 0},
                     {"doc": ["x"], "if_version": 0}):
            self.assertEqual(self.as_("alice@example.test", "PUT", body)[0], 400, body)

    def test_size_caps(self) -> None:
        from bothy_settings import names
        over = {"doc": {"x": "y" * names.MAX_USER_STATE_BYTES}, "if_version": 0}
        self.assertEqual(self.as_("alice@example.test", "PUT", over)[0], 413)
        huge = {"doc": {"x": "y" * (server.MAX_INBOX_BODY + 10)}, "if_version": 0}
        self.assertEqual(self.as_("alice@example.test", "PUT", huge)[0], 413)
        self.assertEqual(self.s.get_user_state("alice@example.test", "inbox").version, 0)

    def test_writes_no_audit_row(self) -> None:
        before = len(self.s.read_audit(limit=1000))
        self.as_("alice@example.test", "PUT", {"doc": {"a": 1}, "if_version": 0})
        self.assertEqual(len(self.s.read_audit(limit=1000)), before)

    def test_put_needs_json_and_same_site(self) -> None:
        self.assertEqual(self.call("PUT", "/settings/inbox", {"doc": {}, "if_version": 0}, ctype="text/plain")[0], 415)
        self.assertEqual(self.call("PUT", "/settings/inbox", {"doc": {}, "if_version": 0},
                                   headers={"Sec-Fetch-Site": "cross-site"})[0], 403)


if __name__ == "__main__":
    unittest.main(verbosity=1)
