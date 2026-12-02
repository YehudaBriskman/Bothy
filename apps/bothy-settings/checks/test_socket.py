"""The internal read path (sockserve.py, record s9.3) and its host client (hostclient.py).

Runs the real socket server over a generated store in a temp dir. No container: that
the socket works across the container boundary was verified by hand (the PR says how).

  * round trip: a value put through the library reads back through socket and client
  * no secret leaves: every answer is searched for six spellings of each secret
  * a foreign peer uid is refused (the uid check is injectable) and the refusal is logged
  * run/ is 0700 and the socket 0660
  * a stale socket is cleared on start; a live one, or a non-socket, is not touched
  * the client fails closed and fast, with a typed error per cause
  * hostclient imports on the system python3 with nothing outside the stdlib
"""

from __future__ import annotations

import ast
import contextlib
import io
import json
import os
import socket
import stat
import subprocess
import sys
import threading
import time
import unittest

from helpers import CANARY, CANARY2, StoreCase, variants

PKG = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(PKG, os.pardir, "bothy-common"))
import hostclient as hc  # noqa: E402
import sockserve  # noqa: E402


class SocketCase(StoreCase):
    allowed_uid: int | None = None

    def setUp(self) -> None:
        super().setUp()
        self.lock = threading.Lock()
        self.err = io.StringIO()
        with contextlib.redirect_stderr(self.err):
            self.running = sockserve.start(self.state, lambda: self.s, self.lock, allowed_uid=self.allowed_uid)
        self.assertIsNotNone(self.running, self.err.getvalue())
        self.addCleanup(self.running.stop)
        self.sock = sockserve.socket_path(self.state)

    def raw(self, request: bytes) -> bytes:
        """One raw HTTP exchange, so a test sees every byte that came back."""
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(5)
        try:
            s.connect(self.sock)
            s.sendall(request)
            out = b""
            while chunk := s.recv(65536):
                out += chunk
            return out
        finally:
            s.close()

    def get(self, path: str) -> bytes:
        return self.raw(f"GET {path} HTTP/1.0\r\nHost: x\r\n\r\n".encode())


class RoundTrip(SocketCase):
    def test_value_put_by_the_library_reads_back_through_the_client(self) -> None:
        self.s.put_value("m", "NAME", "bothy", actor="alice")
        self.s.put_value("m", "PORT", {"n": 8080, "on": True}, actor="alice")
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "bothy")
        self.assertEqual(hc.get_value("m", "PORT", socket_path=self.sock), {"n": 8080, "on": True})
        self.assertEqual(hc.list_values("m", socket_path=self.sock), {"NAME": "bothy", "PORT": {"n": 8080, "on": True}})

    def test_a_change_is_seen_on_the_next_read(self) -> None:
        self.s.put_value("m", "NAME", "a", actor="alice")
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "a")
        self.s.put_value("m", "NAME", "b", actor="alice", if_version=1)
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "b")

    def test_unset_and_unregistered_are_different_errors(self) -> None:
        with self.assertRaises(hc.NotSet):
            hc.get_value("m", "NAME", socket_path=self.sock)
        self.assertEqual(hc.list_values("m", socket_path=self.sock), {})
        with self.assertRaises(hc.NotRegistered):
            hc.get_value("m", "NOPE", socket_path=self.sock)
        with self.assertRaises(hc.NotRegistered):
            hc.get_value("bothy", "ANY", socket_path=self.sock)
        with self.assertRaises(hc.NotRegistered):
            hc.list_values("nomodule", socket_path=self.sock)

    def test_writes_are_refused(self) -> None:
        for method in ("POST", "PUT", "PATCH", "DELETE"):
            ans = self.raw(f"{method} /value HTTP/1.0\r\nContent-Length: 2\r\n\r\n{{}}".encode())
            self.assertTrue(ans.startswith(b"HTTP/1.0 405"), ans[:40])
            self.assertIn(b"#322", ans)
        self.assertTrue(self.get("/nope").startswith(b"HTTP/1.0 404"))

    def test_every_call_is_logged_without_a_value(self) -> None:
        self.s.put_value("m", "NAME", "logged-value-must-not-appear", actor="alice")
        with contextlib.redirect_stderr(self.err):
            hc.get_value("m", "NAME", socket_path=self.sock)
        log = self.err.getvalue()
        self.assertIn(f"uid={os.getuid()}", log)
        self.assertIn("/value?module=m&key=NAME", log)
        self.assertNotIn("logged-value-must-not-appear", log)


class NoSecretLeaves(SocketCase):
    def test_no_answer_carries_a_secret(self) -> None:
        self.fill()
        self.s.put_secret("m", "OTHER", CANARY2, actor="alice", if_version=1)
        with contextlib.redirect_stderr(self.err):
            answers = [self.get(p) for p in (
                "/value?module=m&key=TOKEN", "/value?module=m&key=OTHER", "/value?module=m&key=THIRD",
                "/value?module=m&key=NAME", "/values?module=m", "/values?module=nomodule", "/nope")]
        for raw in answers + [self.err.getvalue().encode()]:
            for canary in (CANARY, CANARY2):
                for how, needle in variants(canary):
                    self.assertNotIn(needle, raw, f"a {how} spelling of a secret left over the socket")

    def test_a_secret_is_refused_by_name_and_left_out_of_a_listing(self) -> None:
        self.fill()
        with self.assertRaises(hc.SecretField):
            hc.get_value("m", "TOKEN", socket_path=self.sock)
        self.assertEqual(set(hc.list_values("m", socket_path=self.sock)), {"NAME"})
        self.assertNotIn(b"TOKEN", self.get("/values?module=m"))

    def test_the_socket_cannot_reach_the_decrypt_path(self) -> None:
        with open(os.path.join(PKG, "sockserve.py"), encoding="utf-8") as f:
            tree = ast.parse(f.read())
        names = {n.attr for n in ast.walk(tree) if isinstance(n, ast.Attribute)}
        names |= {a.name for n in ast.walk(tree) if isinstance(n, ast.ImportFrom) for a in n.names}
        for bad in ("reveal_for_projection", "export_document", "_open_row"):
            self.assertNotIn(bad, names, f"sockserve.py reaches {bad}")


class ForeignUid(SocketCase):
    # The service serves its OWN uid only. Play a foreign peer by allowing another uid.
    allowed_uid = os.getuid() + 4242

    def test_a_foreign_peer_is_refused_and_logged(self) -> None:
        self.s.put_value("m", "NAME", "bothy", actor="alice")
        with contextlib.redirect_stderr(self.err):
            with self.assertRaises(hc.PermissionRefused):
                hc.get_value("m", "NAME", socket_path=self.sock)
            ans = self.get("/value?module=m&key=NAME")
        self.assertTrue(ans.startswith(b"HTTP/1.0 403"), ans[:40])
        self.assertNotIn(b"bothy", ans.split(b"\r\n\r\n", 1)[1])
        self.assertIn(f"refused peer uid={os.getuid()}", self.err.getvalue())

    def test_the_uid_comes_from_the_kernel(self) -> None:
        # Injected credentials: the server decides on what peer_cred returns, and the
        # default is SO_PEERCRED (checked against this process's own uid).
        s1, s2 = socket.socketpair(socket.AF_UNIX, socket.SOCK_STREAM)
        with s1, s2:
            self.assertEqual(sockserve.peer_cred(s1)[1:], (os.getuid(), os.getgid()))
        self.running.server.peer_cred = lambda _c: (1, self.allowed_uid, 0)
        self.s.put_value("m", "NAME", "bothy", actor="alice")
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "bothy")


class Modes(SocketCase):
    def test_dir_0700_and_socket_0660(self) -> None:
        d = os.lstat(os.path.dirname(self.sock))
        st = os.lstat(self.sock)
        self.assertTrue(stat.S_ISDIR(d.st_mode))
        self.assertEqual(stat.S_IMODE(d.st_mode), 0o700)
        self.assertTrue(stat.S_ISSOCK(st.st_mode))
        self.assertEqual(stat.S_IMODE(st.st_mode), 0o660)
        self.assertEqual((d.st_uid, st.st_uid), (os.getuid(), os.getuid()))

    def test_a_loose_run_dir_is_tightened_on_start(self) -> None:
        self.running.stop()
        os.chmod(os.path.dirname(self.sock), 0o755)
        with contextlib.redirect_stderr(self.err):
            r = sockserve.start(self.state, lambda: self.s, self.lock)
        self.assertIsNotNone(r)
        self.addCleanup(r.stop)
        self.assertEqual(stat.S_IMODE(os.lstat(os.path.dirname(self.sock)).st_mode), 0o700)

    def test_stop_removes_the_socket(self) -> None:
        self.running.stop()
        self.assertFalse(os.path.lexists(self.sock))


class Restart(SocketCase):
    def test_a_stale_socket_is_cleared(self) -> None:
        self.running.stop()
        dead = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        dead.bind(self.sock)   # bound, never listening, then closed: what a killed process leaves
        dead.close()
        self.assertTrue(stat.S_ISSOCK(os.lstat(self.sock).st_mode))
        with contextlib.redirect_stderr(self.err):
            r = sockserve.start(self.state, lambda: self.s, self.lock)
        self.assertIsNotNone(r, self.err.getvalue())
        self.addCleanup(r.stop)
        self.assertIn("removed a stale socket", self.err.getvalue())
        self.s.put_value("m", "NAME", "after-restart", actor="alice")
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "after-restart")

    def test_a_live_socket_is_not_taken_over(self) -> None:
        with contextlib.redirect_stderr(self.err):
            second = sockserve.start(self.state, lambda: self.s, self.lock)
        self.assertIsNone(second)
        self.assertIn("is live", self.err.getvalue())
        self.s.put_value("m", "NAME", "still-first", actor="alice")
        self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "still-first")

    def test_a_non_socket_at_the_path_is_left_alone_and_start_does_not_raise(self) -> None:
        self.running.stop()
        with open(self.sock, "w") as f:
            f.write("not ours")
        with contextlib.redirect_stderr(self.err):
            self.assertIsNone(sockserve.start(self.state, lambda: self.s, self.lock))
        self.assertIn("not a socket", self.err.getvalue())
        with open(self.sock) as f:
            self.assertEqual(f.read(), "not ours")


class ClientFailsClosed(StoreCase):
    def test_absent_socket_is_service_not_running_and_fast(self) -> None:
        t = time.monotonic()
        with self.assertRaises(hc.ServiceNotRunning):
            hc.get_value("m", "NAME", socket_path=os.path.join(self.root, "nope.sock"))
        self.assertLess(time.monotonic() - t, 1)

    def test_a_dead_socket_is_service_not_running(self) -> None:
        p = os.path.join(self.root, "dead.sock")
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.bind(p)
        s.close()
        with self.assertRaises(hc.ServiceNotRunning):
            hc.list_values("m", socket_path=p)

    def test_a_silent_server_is_a_timeout(self) -> None:
        p = os.path.join(self.root, "silent.sock")
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(s.close)
        s.bind(p)
        s.listen(1)  # accepts at the kernel, never answers
        t = time.monotonic()
        with self.assertRaises(hc.Timeout):
            hc.get_value("m", "NAME", socket_path=p, timeout=0.3)
        self.assertLess(time.monotonic() - t, 2)

    def test_a_non_socket_is_refused(self) -> None:
        p = os.path.join(self.root, "file.sock")
        open(p, "w").close()
        with self.assertRaises(hc.PermissionRefused):
            hc.get_value("m", "NAME", socket_path=p)

    def test_every_error_is_one_base_class(self) -> None:
        for cls in (hc.ServiceNotRunning, hc.PermissionRefused, hc.NotRegistered, hc.NotSet,
                    hc.SecretField, hc.Timeout, hc.ProtocolError):
            self.assertTrue(issubclass(cls, hc.SettingsClientError))

    def test_default_path_follows_state_root(self) -> None:
        old = os.environ.get("STATE_ROOT")
        os.environ["STATE_ROOT"] = "/srv/st"
        try:
            self.assertEqual(hc.default_socket_path(), "/srv/st/bothy/settings/run/settings.sock")
        finally:
            if old is None:
                os.environ.pop("STATE_ROOT")
            else:
                os.environ["STATE_ROOT"] = old


class SlowPeers(SocketCase):
    """No peer, refused or allowed, can hold up anybody else."""

    DRIP = b"\0bothy-settings-test-drip-%d" % os.getpid()

    def test_a_dripping_refused_peer_does_not_delay_an_allowed_one(self) -> None:
        drip_name = self.DRIP

        def cred(conn):  # the dripping client binds an abstract name; it plays a foreign uid
            uid = os.getuid() + 4242 if conn.getpeername() == drip_name else os.getuid()
            return (0, uid, 0)
        self.running.server.peer_cred = cred
        self.s.put_value("m", "NAME", "bothy", actor="alice")
        drip = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(drip.close)
        drip.bind(drip_name)
        with contextlib.redirect_stderr(self.err):
            drip.connect(self.sock)
            drip.sendall(b"G")  # and then nothing: the refusal waits on its own thread
            t = time.monotonic()
            self.assertEqual(hc.get_value("m", "NAME", socket_path=self.sock), "bothy")
            self.assertLess(time.monotonic() - t, 0.5, "a refused peer held up an allowed one")
            drip.settimeout(3)
            ans = drip.recv(4096)
        self.assertTrue(ans.startswith(b"HTTP/1.0 403"), ans[:40])
        self.assertIn("refused peer uid=", self.err.getvalue())

    def test_the_answer_is_written_after_the_store_lock_is_released(self) -> None:
        self.s.put_value("m", "NAME", "bothy", actor="alice")
        held = []
        orig = sockserve.Handler._send

        def spy(handler, code, payload):
            held.append(handler.server.lock.locked())
            return orig(handler, code, payload)
        sockserve.Handler._send = spy
        self.addCleanup(setattr, sockserve.Handler, "_send", orig)
        with contextlib.redirect_stderr(self.err):
            hc.get_value("m", "NAME", socket_path=self.sock)
            hc.list_values("m", socket_path=self.sock)
            with self.assertRaises(hc.NotRegistered):
                hc.get_value("m", "NOPE", socket_path=self.sock)
        self.assertEqual(held, [False, False, False])


class FakeServer:
    """A unix socket that answers every connection with fixed bytes, optionally slowly."""

    def __init__(self, path: str, answer: bytes, *, drip: float = 0.0):
        self.path, self.answer, self.drip = path, answer, drip
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.bind(path)
        self.sock.listen(4)
        self.stop = threading.Event()
        self.t = threading.Thread(target=self._run, daemon=True)
        self.t.start()

    def _run(self) -> None:
        self.sock.settimeout(0.1)
        while not self.stop.is_set():
            try:
                c, _ = self.sock.accept()
            except OSError:
                continue
            with c:
                try:
                    c.settimeout(1)
                    c.recv(4096)
                    if not self.drip:
                        c.sendall(self.answer)
                        continue
                    for b in self.answer:
                        if self.stop.wait(self.drip):
                            break
                        c.sendall(bytes([b]))
                except OSError:
                    pass

    def close(self) -> None:
        self.stop.set()
        self.t.join(5)
        self.sock.close()


def http_answer(doc: object, status: str = "200 OK", length: int | None = None) -> bytes:
    body = json.dumps(doc).encode()
    n = len(body) if length is None else length
    return f"HTTP/1.0 {status}\r\nContent-Type: application/json\r\nContent-Length: {n}\r\n\r\n".encode() + body


class ClientDistrustsTheAnswer(StoreCase):
    """A garbled answer is a ProtocolError, never NotSet: unset can read as unlocked."""

    def fake(self, answer: bytes, **kw) -> str:
        p = os.path.join(self.root, f"fake{len(os.listdir(self.root))}.sock")
        srv = FakeServer(p, answer, **kw)
        self.addCleanup(srv.close)
        return p

    def test_malformed_single_answers(self) -> None:
        good = {"module": "m", "key": "NAME", "set": True, "value": "v"}
        for doc in ({}, {"module": "m", "key": "NAME", "set": "true", "value": "v"},
                    {"module": "m", "key": "NAME", "set": 1, "value": "v"},
                    {"module": "m", "key": "NAME", "value": "v"},
                    {"module": "m", "key": "NAME", "set": True},
                    {**good, "key": "OTHER"}, {**good, "module": "x"}, [good]):
            with self.subTest(doc=doc), self.assertRaises(hc.ProtocolError):
                hc.get_value("m", "NAME", socket_path=self.fake(http_answer(doc)))
        p = self.fake(http_answer(good))
        self.assertEqual(hc.get_value("m", "NAME", socket_path=p), "v")
        unset = {"module": "m", "key": "NAME", "set": False, "value": None}
        with self.assertRaises(hc.NotSet):
            hc.get_value("m", "NAME", socket_path=self.fake(http_answer(unset)))

    def test_malformed_listings(self) -> None:
        ok_entry = {"module": "m", "key": "lock", "set": True, "value": True}
        for doc in ({"module": "m", "values": {"lock": {"value": True}}},
                    {"module": "m", "values": {"lock": {"module": "m", "key": "lock", "set": True}}},
                    {"module": "m", "values": {"lock": {**ok_entry, "key": "other"}}},
                    {"module": "m", "values": {"lock": "yes"}},
                    {"module": "m", "values": []}, {"values": {"lock": ok_entry}},
                    {"module": "x", "values": {"lock": ok_entry}}):
            with self.subTest(doc=doc), self.assertRaises(hc.ProtocolError):
                hc.list_values("m", socket_path=self.fake(http_answer(doc)))
        p = self.fake(http_answer({"module": "m", "values": {"lock": ok_entry}}))
        self.assertEqual(hc.list_values("m", socket_path=p), {"lock": True})

    def test_broken_transport_is_a_protocol_error(self) -> None:
        good = {"module": "m", "key": "NAME", "set": True, "value": "v"}
        for raw in (http_answer(good, length=999), b"garbage", b"HTTP/1.0 200 OK\r\n\r\nnot json",
                    b"SMTP 200 hi\r\n\r\n{}", b""):
            with self.subTest(raw=raw[:30]), self.assertRaises(hc.ProtocolError):
                hc.get_value("m", "NAME", socket_path=self.fake(raw))

    def test_the_timeout_is_a_deadline_for_the_whole_call(self) -> None:
        good = {"module": "m", "key": "NAME", "set": True, "value": "v"}
        p = self.fake(http_answer(good), drip=0.05)  # every byte well inside a per-read timeout
        t = time.monotonic()
        with self.assertRaises(hc.Timeout):
            hc.get_value("m", "NAME", socket_path=p, timeout=0.5)
        self.assertLess(time.monotonic() - t, 1.0)


class StdlibOnly(unittest.TestCase):
    def test_hostclient_imports_on_the_system_python_with_only_the_stdlib(self) -> None:
        py = "/usr/bin/python3" if os.path.exists("/usr/bin/python3") else sys.executable
        # Only what importing hostclient ADDS: the interpreter's own site hooks
        # (sitecustomize, apport, distutils-precedence) are there before it.
        code = ("import sys; before = set(sys.modules); sys.path.insert(0, sys.argv[1]); import hostclient; "
                "bad = sorted({m.split('.')[0] for m in set(sys.modules) - before} "
                "- set(sys.stdlib_module_names) - {'hostclient'}); "
                "print(','.join(bad)); assert not bad and 'cryptography' not in sys.modules")
        r = subprocess.run([py, "-I", "-c", code, PKG], capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)


class ServerMain(unittest.TestCase):
    """server.main: the socket and the HTTP side each start without the other."""

    def setUp(self) -> None:
        import tempfile, shutil  # noqa: E401
        from bothy_settings import bootstrap
        self.root = tempfile.mkdtemp(prefix="bothy-settings-main-")
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        self.state, self.kf = os.path.join(self.root, "state"), os.path.join(self.root, "cfg", "master.key")
        bootstrap(self.state, self.kf)
        for k, v in (("SETTINGS_STATE_DIR", self.state), ("SETTINGS_KEY_FILE", self.kf)):
            os.environ[k] = v
            self.addCleanup(os.environ.pop, k)
        import server
        self.server = server
        self.addCleanup(self._close)

    def _close(self) -> None:
        srv = self.server
        if srv._internal is not None:
            srv._internal.stop()
            srv._internal = None
        if srv._store is not None:
            srv._store.close()
            srv._store = None

    def _main(self, serve) -> io.StringIO:
        err = io.StringIO()
        srv = self.server
        orig_serve, orig_cfg = srv.serve, srv.configure_audit_logging
        srv.serve, srv.configure_audit_logging = serve, lambda: None
        try:
            with contextlib.redirect_stderr(err):
                srv.main()
        finally:
            srv.serve, srv.configure_audit_logging = orig_serve, orig_cfg
        return err

    def test_http_failing_leaves_the_socket_serving(self) -> None:
        srv = self.server
        seen: dict = {}

        def failing_serve(*_a, **_k):
            srv._store.register_fields("m", {"NAME": False}, actor="test")
            srv._store.put_value("m", "NAME", "via-socket", actor="test")
            seen["v"] = hc.get_value("m", "NAME", socket_path=sockserve.socket_path(self.state))
            # make main()'s wait() return: stop the socket thread from here
            threading.Thread(target=srv._internal.server.shutdown, daemon=True).start()
            raise OSError(98, "Address in use")
        err = self._main(failing_serve)
        self.assertEqual(seen["v"], "via-socket")
        self.assertIn("the socket keeps serving", err.getvalue())

    def test_a_blocked_socket_does_not_stop_http(self) -> None:
        os.mkdir(os.path.join(self.state, "run"), 0o700)
        with open(sockserve.socket_path(self.state), "w") as f:
            f.write("x")
        called = []
        err = self._main(lambda *a, **k: called.append(a))
        self.assertEqual(len(called), 1, "HTTP must start although the socket did not")
        self.assertIsNone(self.server._internal)
        self.assertIn("not started", err.getvalue())


if __name__ == "__main__":
    unittest.main(verbosity=1)
