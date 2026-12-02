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
import http.client
import json
import os
import socket
import stat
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


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float):
        super().__init__("localhost", timeout=timeout)
        self._path = path

    def connect(self) -> None:
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        try:
            s.connect(self._path)
        except BaseException:
            s.close()
            raise
        self.sock = s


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


def _get(path_and_query: str, socket_path: str | None, timeout: float) -> dict:
    sp = socket_path or default_socket_path()
    _check_path(sp)
    conn = _UnixConnection(sp, timeout)
    try:
        try:
            conn.request("GET", path_and_query, headers={"Accept": "application/json"})
            r = conn.getresponse()
            raw = r.read(MAX_ANSWER + 1)
        except (socket.timeout, TimeoutError):
            raise Timeout(f"bothy-settings did not answer within {timeout}s") from None
        except FileNotFoundError:
            raise ServiceNotRunning(f"no settings socket at {sp}") from None
        except PermissionError:
            raise PermissionRefused(f"permission denied connecting to {sp}") from None
        except ConnectionRefusedError:
            raise ServiceNotRunning(f"nothing is listening on {sp}: is bothy-settings running?") from None
        except (http.client.HTTPException, ConnectionError) as e:
            # The service closes a refused peer's connection after its 403; a
            # reset here with no answer is treated the same way: not ours to read.
            raise ProtocolError(f"no usable answer from {sp}: {type(e).__name__}") from None
        except OSError as e:
            if e.errno == errno.EACCES:
                raise PermissionRefused(f"permission denied connecting to {sp}") from None
            raise ServiceNotRunning(f"cannot connect to {sp}: {e.strerror}") from None
    finally:
        conn.close()
    if len(raw) > MAX_ANSWER:
        raise ProtocolError("answer too large")
    try:
        doc = json.loads(raw)
    except (json.JSONDecodeError, UnicodeDecodeError):
        raise ProtocolError(f"answer is not JSON (HTTP {r.status})") from None
    if not isinstance(doc, dict):
        raise ProtocolError("answer is not a JSON object")
    if r.status == 200:
        return doc
    msg = str(doc.get("error") or f"HTTP {r.status}")
    if r.status == 403 and doc.get("permission_refused"):
        raise PermissionRefused(msg)
    if r.status == 403:
        raise SecretField(msg)
    if r.status == 404 and doc.get("not_registered"):
        raise NotRegistered(msg)
    if r.status == 503:
        raise ServiceNotRunning(msg)
    raise ProtocolError(f"HTTP {r.status}: {msg}")


def get_value(module: str, key: str, *, socket_path: str | None = None,
              timeout: float = DEFAULT_TIMEOUT):
    """The value of one registered, non-secret, SET field. NotSet if it has none."""
    doc = _get("/value?" + urlencode({"module": module, "key": key}), socket_path, timeout)
    if doc.get("set") is not True:
        raise NotSet(f"{module}.{key} is registered but not set")
    if "value" not in doc:
        raise ProtocolError("answer has no value")
    return doc["value"]


def list_values(module: str, *, socket_path: str | None = None,
                timeout: float = DEFAULT_TIMEOUT) -> dict:
    """{key: value} for every non-secret field of `module` that is set. A field that
    is registered but unset is absent. NotRegistered if the module has no fields."""
    doc = _get("/values?" + urlencode({"module": module}), socket_path, timeout)
    vals = doc.get("values")
    if not isinstance(vals, dict):
        raise ProtocolError("answer has no values object")
    return {k: v["value"] for k, v in vals.items() if isinstance(v, dict) and v.get("set") is True}
