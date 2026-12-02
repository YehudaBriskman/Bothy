"""Read settings from the HOST through the store's unix socket (record s9.3).

STANDARD LIBRARY ONLY. It is imported by host processes - the updater guard
first - on the system python3, which does not have (and should not get) the
store's `cryptography` dependency. checks/test_socket.py imports it under
`python3 -I` and fails if it pulls in anything outside the stdlib.

    get_value(module, key)      one non-secret's value
    list_values(module)         {key: value} for every non-secret that is SET

It never sees a secret: the socket refuses a secret field by name (SecretField)
and leaves secret fields out of a listing.

FAIL CLOSED, FAST. Every failure is a SettingsClientError subclass, raised within
`timeout` seconds (default 2). A caller that guards something must treat any of
them as "the policy is unknown" and refuse, never as "no policy".

    ServiceNotRunning   no socket file, or nobody listening on it
    PermissionRefused   the socket or its directory is not ours, or the service
                        refused our uid (SO_PEERCRED)
    NotRegistered       the module or key is not in the store's registry
    NotSet              registered, but no value has been saved
    SecretField         the key is a secret; there is no read verb for it here
    Timeout             the service did not answer in time
    ProtocolError       anything else: a malformed or unexpected answer
"""

from __future__ import annotations

import errno
import json
import os
import socket
import stat
import time
from urllib.parse import urlencode

__all__ = ["get_value", "list_values", "default_socket_path", "SettingsClientError",
           "ServiceNotRunning", "PermissionRefused", "NotRegistered", "NotSet",
           "SecretField", "Timeout", "ProtocolError"]

DEFAULT_TIMEOUT = 2.0
MAX_ANSWER = 256 * 1024


class SettingsClientError(Exception):
    """Base class: the setting could not be read. Treat as unknown, and refuse."""


class ServiceNotRunning(SettingsClientError):
    pass


class PermissionRefused(SettingsClientError):
    pass


class NotRegistered(SettingsClientError):
    pass


class NotSet(SettingsClientError):
    pass


class SecretField(SettingsClientError):
    pass


class Timeout(SettingsClientError):
    pass


class ProtocolError(SettingsClientError):
    pass


def default_socket_path() -> str:
    """${STATE_ROOT:-~/.local/state}/bothy/settings/run/settings.sock - the
    compose bind mount's source (apps/bothy-settings/compose.yml) plus run/."""
    root = os.environ.get("STATE_ROOT") or os.path.join(os.path.expanduser("~"), ".local", "state")
    return os.path.join(root, "bothy", "settings", "run", "settings.sock")



def _check_path(path: str) -> None:
    """Refuse a socket we do not own before talking to it: the answer is trusted
    to decide a lock, so a socket planted by another uid must not be believed."""
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        raise ServiceNotRunning(f"no settings socket at {path}: is bothy-settings running?") from None
    except PermissionError:
        raise PermissionRefused(f"cannot reach {path}: its directory is not readable by this uid") from None
    except OSError as e:
        raise ServiceNotRunning(f"cannot stat {path}: {e.strerror}") from None
    if not stat.S_ISSOCK(st.st_mode):
        raise PermissionRefused(f"{path} is not a socket")
    if st.st_uid != os.getuid():
        raise PermissionRefused(f"{path} is owned by uid {st.st_uid}, not this uid ({os.getuid()})")



def _exchange(sp: str, request: bytes, timeout: float) -> bytes:
    """Connect, send, read to EOF. `timeout` is a DEADLINE for the whole call, not
    per read: a server that drips one byte a second cannot keep a guard waiting."""
    deadline = time.monotonic() + timeout

    def remaining() -> float:
        left = deadline - time.monotonic()
        if left <= 0:
            raise Timeout(f"bothy-settings did not answer within {timeout}s")
        return left

    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        try:
            s.settimeout(remaining())
            s.connect(sp)
            s.settimeout(remaining())
            s.sendall(request)
            buf = b""
            while True:
                s.settimeout(remaining())
                chunk = s.recv(65536)
                if not chunk:
                    return buf
                buf += chunk
                if len(buf) > MAX_ANSWER:
                    raise ProtocolError("answer too large")
        except (socket.timeout, TimeoutError):
            raise Timeout(f"bothy-settings did not answer within {timeout}s") from None
        except FileNotFoundError:
            raise ServiceNotRunning(f"no settings socket at {sp}") from None
        except PermissionError:
            raise PermissionRefused(f"permission denied connecting to {sp}") from None
        except ConnectionRefusedError:
            raise ServiceNotRunning(f"nothing is listening on {sp}: is bothy-settings running?") from None
        except ConnectionError as e:
            raise ProtocolError(f"no usable answer from {sp}: {type(e).__name__}") from None
        except OSError as e:
            if e.errno == errno.EACCES:
                raise PermissionRefused(f"permission denied connecting to {sp}") from None
            raise ServiceNotRunning(f"cannot connect to {sp}: {e.strerror}") from None
    finally:
        s.close()


def _parse(raw: bytes) -> tuple[int, dict]:
    """(status, JSON object) from an HTTP/1.x answer, or ProtocolError."""
    head, sep, body = raw.partition(b"\r\n\r\n")
    if not sep:
        raise ProtocolError("answer has no HTTP header block")
    lines = head.split(b"\r\n")
    parts = lines[0].split(b" ", 2)
    if len(parts) < 2 or not parts[0].startswith(b"HTTP/1.") or not parts[1].isdigit():
        raise ProtocolError("answer has no HTTP status line")
    status = int(parts[1])
    for ln in lines[1:]:
        name, _, val = ln.partition(b":")
        if name.strip().lower() == b"content-length":
            try:
                if int(val.strip()) != len(body):
                    raise ProtocolError("answer is truncated (Content-Length)")
            except ValueError:
                raise ProtocolError("answer has a bad Content-Length") from None
    try:
        doc = json.loads(body)
    except (json.JSONDecodeError, UnicodeDecodeError):
        raise ProtocolError(f"answer is not JSON (HTTP {status})") from None
    if not isinstance(doc, dict):
        raise ProtocolError("answer is not a JSON object")
    return status, doc


def _get(path_and_query: str, socket_path: str | None, timeout: float) -> dict:
    sp = socket_path or default_socket_path()
    _check_path(sp)
    raw = _exchange(sp, f"GET {path_and_query} HTTP/1.0\r\nHost: localhost\r\n"
                        f"Accept: application/json\r\n\r\n".encode("ascii"), timeout)
    status, doc = _parse(raw)
    if status == 200:
        return doc
    msg = str(doc.get("error") or f"HTTP {status}")
    if status == 403 and doc.get("permission_refused") is True:
        raise PermissionRefused(msg)
    if status == 403:
        raise SecretField(msg)
    if status == 404 and doc.get("not_registered") is True:
        raise NotRegistered(msg)
    if status == 503:
        raise ServiceNotRunning(msg)
    raise ProtocolError(f"HTTP {status}: {msg}")


def _field(doc: object, module: str, key: str) -> tuple[bool, object]:
    """(set, value) from one field document, which must be well formed and must be
    the field that was asked for. Anything else is a ProtocolError, NEVER NotSet: a
    garbled answer must not read as "no value", which a guard could take as unlocked."""
    if not isinstance(doc, dict):
        raise ProtocolError(f"{module}.{key}: field is not an object")
    if doc.get("module") != module or doc.get("key") != key:
        raise ProtocolError(f"{module}.{key}: the answer is for a different field")
    is_set = doc.get("set")
    if type(is_set) is not bool:
        raise ProtocolError(f"{module}.{key}: `set` is not a boolean")
    if is_set and "value" not in doc:
        raise ProtocolError(f"{module}.{key}: set, but the answer has no value")
    return is_set, doc.get("value")


def get_value(module: str, key: str, *, socket_path: str | None = None,
              timeout: float = DEFAULT_TIMEOUT):
    """The value of one registered, non-secret, SET field. NotSet if it has none."""
    doc = _get("/value?" + urlencode({"module": module, "key": key}), socket_path, timeout)
    is_set, value = _field(doc, module, key)
    if not is_set:
        raise NotSet(f"{module}.{key} is registered but not set")
    return value


def list_values(module: str, *, socket_path: str | None = None,
                timeout: float = DEFAULT_TIMEOUT) -> dict:
    """{key: value} for every non-secret field of `module` that is set. A field that
    is registered but unset is absent. NotRegistered if the module has no fields."""
    doc = _get("/values?" + urlencode({"module": module}), socket_path, timeout)
    if doc.get("module") != module:
        raise ProtocolError(f"{module}: the answer is for a different module")
    vals = doc.get("values")
    if not isinstance(vals, dict):
        raise ProtocolError("answer has no values object")
    out = {}
    for k, v in vals.items():
        is_set, value = _field(v, module, k)
        if is_set:
            out[k] = value
    return out
