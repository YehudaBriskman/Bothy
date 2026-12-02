"""Which [config_reasons] categories the lock policy has unlocked, read on the HOST.

The policy lives in the settings store (apps/bothy-settings/bothy_settings/
locks.py): module `bothy`, key `lock_env_<category>` with dashes as underscores,
value {"locked": false} for an unlocked switch. It is read here through the
store's unix socket with apps/bothy-settings/hostclient.py, which is standard
library only and is installed beside this package (install.UPDATER_PATHS).

FAIL CLOSED. No socket, a refused peer, a timeout, a garbled answer, a missing
client: every one of them is "nothing is unlocked", which is exactly the box as
it behaved before the policy existed. Nothing here can widen what is editable
except an explicit {"locked": false} the store returns.

Tests and throwaway runs inject the answer through Config.unlocked instead of a
socket (config.py); None there means "ask the store".
"""

from __future__ import annotations

import importlib.util
import os
import sys

from .config import Config

MODULE = "bothy"
PREFIX = "lock_env_"


def _client():
    here = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    path = os.path.join(here, "bothy-settings", "hostclient.py")
    name = "bothy_settings_hostclient"
    if name in sys.modules:
        return sys.modules[name]
    spec = importlib.util.spec_from_file_location(name, path)
    if spec is None or spec.loader is None:
        return None
    mod = importlib.util.module_from_spec(spec)
    try:
        spec.loader.exec_module(mod)
    except (OSError, ImportError, SyntaxError):
        return None
    sys.modules[name] = mod
    return mod


def from_values(values: object) -> frozenset[str]:
    """The unlocked env categories in a `list_values("bothy")` answer."""
    if not isinstance(values, dict):
        return frozenset()
    out = set()
    for k, v in values.items():
        if isinstance(k, str) and k.startswith(PREFIX) and isinstance(v, dict) and v.get("locked") is False:
            out.add(k[len(PREFIX):].replace("_", "-"))
    return frozenset(out)


def unlocked(cfg: Config | None = None) -> frozenset[str]:
    cfg = cfg or Config()
    if cfg.unlocked is not None:
        return frozenset(cfg.unlocked)
    hc = _client()
    if hc is None:
        return frozenset()
    try:
        # BOTHY_LOCKS_SOCKET exists for the test suites, which must never read this
        # box's real policy; unset, the store's default socket.
        return from_values(hc.list_values(MODULE, socket_path=os.environ.get("BOTHY_LOCKS_SOCKET") or None))
    except Exception:  # noqa: BLE001 - every failure is "the policy is unknown": locked
        return frozenset()
