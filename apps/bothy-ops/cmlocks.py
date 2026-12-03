"""Which [configmap_reasons] categories the lock policy has unlocked (slice 3d).

The policy lives in the settings store (apps/bothy-settings/bothy_settings/
locks.py): module `bothy`, key `lock_configmap_<category>`, value
{"locked": false} for an unlocked switch. bothy-ops reads it through the store's
read-only unix socket with the store's own stdlib client (hostclient.py, copied
into the image beside this file). The socket's directory is bind-mounted
READ-ONLY by compose.cluster.yml - the only file that gives bothy-ops kube verbs
at all - and the service answers only its own uid, which bothy-ops shares
(both run as ${PUID}).

FAIL CLOSED. No socket, a refused peer, a timeout, a garbled answer, a missing
client: every one of them is "nothing is unlocked", which is the ConfigMap tab
exactly as it behaved before the policy existed. Nothing here can widen what is
editable except an explicit {"locked": false} the store returns.

Read per request, never cached: a relock takes effect at the next click.
"""

from __future__ import annotations

import importlib.util
import os
import sys

MODULE = "bothy"
PREFIX = "lock_configmap_"
SOCKET = "/settings-run/settings.sock"


def _client():
    """hostclient.py beside this file (the image), else the checkout's copy (tests)."""
    name = "bothy_settings_hostclient"
    if name in sys.modules:
        return sys.modules[name]
    here = os.path.dirname(os.path.abspath(__file__))
    for path in (os.path.join(here, "hostclient.py"),
                 os.path.join(os.path.dirname(here), "bothy-settings", "hostclient.py")):
        if not os.path.isfile(path):
            continue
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
    return None


def from_values(values: object) -> frozenset[str]:
    """The unlocked configmap categories in a `list_values("bothy")` answer."""
    if not isinstance(values, dict):
        return frozenset()
    out = set()
    for k, v in values.items():
        if isinstance(k, str) and k.startswith(PREFIX) and isinstance(v, dict) and v.get("locked") is False:
            out.add(k[len(PREFIX):].replace("_", "-"))
    return frozenset(out)


def unlocked() -> frozenset[str]:
    """BOTHY_LOCKS_SOCKET overrides the path (the checks point it at nothing)."""
    hc = _client()
    if hc is None:
        return frozenset()
    try:
        return from_values(hc.list_values(MODULE, socket_path=os.environ.get("BOTHY_LOCKS_SOCKET") or SOCKET))
    except Exception:  # noqa: BLE001 - every failure is "the policy is unknown": locked
        return frozenset()
