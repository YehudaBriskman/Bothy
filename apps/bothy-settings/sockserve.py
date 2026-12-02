"""The internal read path (record s9.3): HTTP over a unix socket, for the HOST only.

    GET /value?module=&key=     one NON-secret field: {module, key, set, version, value}
    GET /values?module=         every NON-secret field of a module: {module, values: {key: ...}}

Served by the same process as server.py, sharing its Store and its lock, at

    /state/run/settings.sock    in the container
    ${STATE_ROOT:-~/.local/state}/bothy/settings/run/settings.sock    on the host

It exists so a HOST process (the updater guard reading `bothy.locks.*`, then the
host CLI) can read settings without going through Traefik or anything a browser
can reach: "the browser asks, the host decides" (SECURITY.md rule 8). The host
client is hostclient.py, standard library only.

Who may connect, and why each layer is there:

  * **The directory.** `run/` is 0700, owned by the service's uid. Nobody else
    can even reach the socket file (root aside).
  * **The socket.** 0660. The record's group allowlist (s9.3) is not used yet;
    the mode leaves room for it without loosening anything today, because the
    directory above already shuts every other uid out.
  * **SO_PEERCRED.** Every connection's peer uid is read from the kernel, and
    only the service's OWN uid is served. compose runs the service as ${PUID},
    the host owner, so that is the host owner's uid and nobody else's: not root,
    not another container's user. A refusal is answered 403 and logged.

What it will never do:

  * **Return a secret.** A secret's field is refused by name (403), and the
    module listing skips secret fields entirely. This module does not import the
    library's decrypt path, and checks/test_socket.py greps every answer for six
    spellings of each secret.
  * **Write.** Read-only for now: every method but GET is a 405. Writes over the
    socket (the host CLI's `config set`, `admin reset`) come with #322.

No route reaches this socket: no Traefik router names it and no container but
bothy-settings mounts the settings state directory (apps/bothy-ops/checks/wiring.py).
"""

from __future__ import annotations

import errno
import json
import os
import socket
import socketserver
import stat
import struct
import sys
import threading
from http.server import BaseHTTPRequestHandler
from typing import Callable
from urllib.parse import parse_qs, urlparse

from bothy_settings import errors as E

RUN_DIR = "run"
SOCK_NAME = "settings.sock"
SURFACE = "socket"
# A request is one short line and a few headers; a host client that has not sent
# it in this long is not going to.
REQUEST_TIMEOUT = 5.0

_CRED = struct.Struct("3i")  # struct ucred { pid_t pid; uid_t uid; gid_t gid; }


def log(msg: str) -> None:
    sys.stderr.write(f"bothy-settings: socket: {msg}\n")
    sys.stderr.flush()


def peer_cred(conn: socket.socket) -> tuple[int, int, int]:
    """(pid, uid, gid) of the process at the other end, from the kernel."""
    return _CRED.unpack(conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, _CRED.size))


def socket_path(state_dir: str) -> str:
    return os.path.join(state_dir, RUN_DIR, SOCK_NAME)


class SocketBusy(Exception):
    """Something is already at the socket path and it is not a stale socket of ours."""


# ── the handler ────────────────────────────────────────────────────────────────
class Handler(BaseHTTPRequestHandler):
    server_version = "bothy-settings-socket"
    protocol_version = "HTTP/1.0"  # one request per connection: no keep-alive to reason about
    timeout = REQUEST_TIMEOUT
    server: "SocketServer"

    def address_string(self) -> str:  # AF_UNIX has no address; say who it is instead
        return f"uid={getattr(self, '_peer_uid', '?')}"

    def log_message(self, fmt, *args):  # noqa: A003
        # Record s13.3: every socket call is logged. The line carries the path,
        # which holds a module and a key and never a value.
        log("%s %s" % (self.address_string(), fmt % args))

    def _send(self, code: int, payload: dict) -> None:
        body = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)

    def setup(self) -> None:
        super().setup()
        self._peer_uid = self.server.peer_uid_of(self.request)

    def do_GET(self) -> None:  # noqa: N802
        u = urlparse(self.path)
        q = {k: v[0] for k, v in parse_qs(u.query).items() if v}
        store = self.server.get_store()
        if store is None:
            return self._send(503, {"error": "the settings store is not open"})
        try:
            with self.server.lock:
                if u.path == "/value":
                    return self._send(200, self._value(store, q))
                if u.path == "/values":
                    return self._send(200, self._values(store, q))
        except _Refused as e:
            return self._send(e.status, {"error": str(e)})
        except E.SettingsError as e:
            if isinstance(e, E.NotFound):
                return self._send(404, {"error": str(e), "not_registered": True})
            if isinstance(e, E.ValidationError):
                return self._send(400, {"error": str(e)})
            log(f"{type(e).__name__} on {u.path}")
            return self._send(500, {"error": "the store refused this; see the service log"})
        return self._send(404, {"error": "no such endpoint"})

    @staticmethod
    def _doc(m) -> dict:
        # The one line that decides what leaves over the socket. Meta.value is
        # only ever filled for a non-secret; this refuses to rely on that.
        if m.is_secret:
            raise _Refused(f"{m.module}.{m.key} is a secret; the socket has no read verb for it", 403)
        return {"module": m.module, "key": m.key, "set": m.set, "version": m.version,
                "updated_at": m.updated_at, "updated_by": m.updated_by,
                "value": m.value if m.set else None}

    def _value(self, store, q: dict) -> dict:
        module, key = q.get("module"), q.get("key")
        if not module or not key:
            raise _Refused("module and key are required", 400)
        return self._doc(store.get_meta(module, key))

    def _values(self, store, q: dict) -> dict:
        module = q.get("module")
        if not module:
            raise _Refused("module is required", 400)
        metas = store.list_meta(module)
        if not metas:
            raise E.NotFound(f"module {module} has no registered fields")
        return {"module": module, "values": {m.key: self._doc(m) for m in metas if not m.is_secret}}

    def _read_only(self) -> None:
        self._send(405, {"error": "the socket is read-only; writes over it come with #322"})

    do_POST = do_PUT = do_PATCH = do_DELETE = _read_only


class _Refused(Exception):
    def __init__(self, message: str, status: int):
        super().__init__(message)
        self.status = status


# ── the server ─────────────────────────────────────────────────────────────────
class SocketServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    # Peer credentials, injectable so a check can play a foreign uid.
    peer_cred: Callable[[socket.socket], tuple[int, int, int]] = staticmethod(peer_cred)

    def __init__(self, path: str, get_store: Callable[[], object], lock: threading.Lock,
                 *, allowed_uid: int | None = None):
        self.get_store = get_store
        self.lock = lock
        self.allowed_uid = os.getuid() if allowed_uid is None else allowed_uid
        self.path = path
        super().__init__(path, Handler, bind_and_activate=False)
        try:
            self.server_bind()
            os.chmod(path, 0o660)  # the 0700 directory covers the moment before this
            self.server_activate()
        except BaseException:
            self.server_close()
            raise

    def peer_uid_of(self, conn: socket.socket) -> int | None:
        try:
            return self.peer_cred(conn)[1]
        except OSError:
            return None

    def verify_request(self, request, client_address) -> bool:  # noqa: ARG002
        try:
            pid, uid, _gid = self.peer_cred(request)
        except OSError as e:
            log(f"refused a peer whose credentials could not be read ({e.strerror})")
            pid, uid = None, None
        if uid is not None and uid == self.allowed_uid:
            return True
        if uid is not None:
            log(f"refused peer uid={uid} pid={pid}: only uid {self.allowed_uid} may read")
        body = json.dumps({"error": "peer uid refused", "permission_refused": True}).encode()
        try:
            request.settimeout(1.0)
            # Read the request head first (never acted on): closing a unix socket
            # with unread data resets it, and the client would see a reset where
            # a clear 403 is meant to be.
            head = b""
            while b"\r\n\r\n" not in head and len(head) < 8192:
                chunk = request.recv(4096)
                if not chunk:
                    break
                head += chunk
            request.sendall(b"HTTP/1.0 403 Forbidden\r\nContent-Type: application/json\r\n"
                            b"Content-Length: " + str(len(body)).encode() + b"\r\n"
                            b"Connection: close\r\n\r\n" + body)
        except OSError:
            pass
        return False

    def server_close(self) -> None:
        super().server_close()
        # Remove the socket only if it is still the one this server bound.
        try:
            if getattr(self, "_bound_ino", None) == os.lstat(self.path).st_ino:
                os.unlink(self.path)
        except OSError:
            pass

    def server_bind(self) -> None:
        super().server_bind()
        self._bound_ino = os.lstat(self.path).st_ino


def prepare(state_dir: str) -> str:
    """Make run/ (0700, ours) and clear a stale socket. Returns the socket path.

    Stale means: a socket file nobody answers on, left by a process that died
    without unlinking it (a container kill does exactly that). Anything else at
    the path - a live socket, a regular file, a symlink - is NOT ours to delete,
    and is a refusal.
    """
    run = os.path.join(state_dir, RUN_DIR)
    try:
        os.mkdir(run, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(run)
    if not stat.S_ISDIR(st.st_mode):
        raise SocketBusy(f"{run} is not a directory")
    if st.st_uid != os.getuid():
        raise SocketBusy(f"{run} is owned by uid {st.st_uid}, not {os.getuid()}")
    if stat.S_IMODE(st.st_mode) != 0o700:
        os.chmod(run, 0o700)
    path = os.path.join(run, SOCK_NAME)
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        return path
    if not stat.S_ISSOCK(st.st_mode):
        raise SocketBusy(f"{path} exists and is not a socket; not removing it")
    probe = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    probe.settimeout(1.0)
    try:
        probe.connect(path)
    except OSError as e:
        if e.errno not in (errno.ECONNREFUSED, errno.ENOENT):
            raise SocketBusy(f"{path}: cannot tell whether it is live ({e.strerror})") from None
        os.unlink(path)
        log(f"removed a stale socket at {path}")
        return path
    finally:
        probe.close()
    raise SocketBusy(f"{path} is live: another process is serving it")


class Running:
    """A started socket server and its thread."""

    def __init__(self, srv: SocketServer):
        self.server = srv
        self.thread = threading.Thread(target=srv.serve_forever, args=(0.2,), name="settings-socket", daemon=True)
        self.thread.start()

    def wait(self) -> None:
        self.thread.join()

    def stop(self) -> None:
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()


def start(state_dir: str, get_store: Callable[[], object], lock: threading.Lock,
          *, allowed_uid: int | None = None) -> Running | None:
    """Serve the socket on a background thread. NEVER raises: a socket that cannot
    start is logged and the HTTP side carries on without it (and the guard, finding
    no socket, fails closed)."""
    try:
        path = prepare(state_dir)
        r = Running(SocketServer(path, get_store, lock, allowed_uid=allowed_uid))
    except (OSError, SocketBusy) as e:
        log(f"not started: {e}")
        return None
    log(f"serving {path} (read-only, uid {r.server.allowed_uid} only)")
    return r
