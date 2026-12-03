"""The lock policy: which categories of configuration a browser may never edit.

One switch per category. The categories are the ones that already explain why a
row has no Edit button: `[config_reasons]` in apps/bothy-ops/updates.toml (compose
environment values) and `[configmap_reasons]` in apps/bothy-ops/catalog.toml
(Kubernetes ConfigMap keys). Those tables stay the DESCRIPTIONS and decide which
category a key falls in; this module decides whether a category is ENFORCED.
checks/test_locks.py holds the two lists to each other.

Stored in the settings store as ordinary non-secret values: module `bothy`, key
`lock_<scope>_<category>` (dashes become underscores; key names allow no dash),
value {"locked": bool}. A switch that was never written READS as LOCKED, so a
store that lost the row fails closed. The shipped default is per scope: `env`
switches are never written and so start locked; `configmap` switches are written
open once, at first registration (OPEN_BY_DEFAULT, below).

Writes go only through PUT /settings/lock (the admin gate). The generic value
routes refuse these keys (server.py), so an operator cannot unlock a category by
writing the value directly.

Two categories never unlock from a browser at all (HOST_ONLY): the Docker socket
allowlist and the way you reach the box. Unlocking either is one edit away from
root on the host, or from locking every person out, and the admin role is only as
strong as the sign-in cookie. Their switches are shown, and say where to change
them; the web route refuses.
"""

from __future__ import annotations

from dataclasses import dataclass

from . import errors as E

MODULE = "bothy"
PREFIX = "lock_"
SCOPES = ("env", "configmap")


@dataclass(frozen=True)
class Category:
    scope: str  # env | configmap
    id: str  # the [config_reasons] / [configmap_reasons] key
    label: str  # the same label as the TOML table (test_locks.py checks)

    @property
    def key(self) -> str:
        return f"{PREFIX}{self.scope}_{self.id.replace('-', '_')}"

    @property
    def host_only(self) -> bool:
        return (self.scope, self.id) in HOST_ONLY


CATEGORIES: tuple[Category, ...] = (
    Category("env", "socket-acl", "The Docker socket allowlist"),
    Category("env", "boundary", "The way you reach this box"),
    Category("env", "secret", "A credential"),
    Category("env", "env-indirection", "Written in .env"),
    Category("env", "security", "A security switch"),
    Category("env", "address", "An address"),
    Category("env", "elsewhere", "Not measured"),
    Category("configmap", "mirrored", "Mirrored elsewhere"),
    Category("configmap", "paired", "Only legal with another key"),
    Category("configmap", "address", "An address"),
    Category("configmap", "identity", "An identity setting"),
    Category("configmap", "security", "A security switch"),
    Category("configmap", "manifests", "Set in the manifests"),
)

HOST_ONLY = frozenset({("env", "socket-acl"), ("env", "boundary")})

KEYS = frozenset(c.key for c in CATEGORIES)


def is_lock_key(module: str, key: str) -> bool:
    """True for a key only PUT /settings/lock may write."""
    return module == MODULE and key.startswith(PREFIX)


def find(scope: object, category: object) -> Category:
    for c in CATEGORIES:
        if c.scope == scope and c.id == category:
            return c
    # Not echoed: the request names are caller text.
    raise E.NotFound("no such lock category")


# Scopes whose switches START OPEN (owner, 2026-12-03). A ConfigMap is the user's
# own project configuration, not Bothy's: it is editable unless an admin locks a
# category. Bothy's own environment (`env`) still starts locked.
#
# Opened by WRITING {"locked": false} once, when a switch has never been written -
# not by reading "unset" as open. Every reader still treats anything but an explicit
# false as locked, so a store that cannot be read, or a row that was lost, still
# fails closed; and a switch an admin locked is never reopened by a restart.
OPEN_BY_DEFAULT = frozenset({"configmap"})


def register(store, *, actor: str = "system:bootstrap") -> None:
    """Make every switch a known, non-secret field, and open the never-written
    switches of the OPEN_BY_DEFAULT scopes. Idempotent."""
    store.register_fields(MODULE, {c.key: False for c in CATEGORIES}, actor=actor, surface="bootstrap")
    for c in CATEGORIES:
        if c.scope not in OPEN_BY_DEFAULT or c.host_only:
            continue
        if store.get_meta(MODULE, c.key).set:
            continue
        store.put_value(MODULE, c.key, {"locked": False}, actor=actor, surface="bootstrap", if_version=0)


def _locked(value: object) -> bool:
    # Anything but an explicit {"locked": false} is locked: fail closed.
    return not (isinstance(value, dict) and value.get("locked") is False)


def is_unlocked(store, scope: str, category: str) -> bool:
    """True only for an explicit {"locked": false} on a known switch. Anything else -
    never written, junk, an unknown category, a store error - is locked."""
    try:
        m = store.get_meta(MODULE, find(scope, category).key)
    except Exception:  # noqa: BLE001 - every failure to read the switch is "locked"
        return False
    return bool(m.set) and not _locked(m.value)


def read_all(store) -> list[dict]:
    metas = {m.key: m for m in store.list_meta(MODULE)}
    out = []
    for c in CATEGORIES:
        m = metas.get(c.key)
        is_set = bool(m and m.set)
        out.append({
            "scope": c.scope,
            "category": c.id,
            "label": c.label,
            "locked": _locked(m.value) if is_set else True,
            "host_only": c.host_only,
            "version": (m.version or 0) if is_set else 0,
            "updated_at": m.updated_at if is_set else None,
            "updated_by": m.updated_by if is_set else None,
        })
    return out


def set_lock(store, scope: object, category: object, locked: object, *, actor: str, surface: str,
             if_version: int, from_host: bool = False):
    c = find(scope, category)
    if not isinstance(locked, bool):
        raise E.ValidationError("locked must be true or false")
    if c.host_only and not locked and not from_host:
        raise E.ValidationError(
            f"'{c.label}' cannot be unlocked from a browser: it is one edit away from root on the host or "
            "from locking everyone out. It stays locked.")
    return store.put_value(MODULE, c.key, {"locked": locked}, actor=actor, surface=surface,
                           if_version=if_version)
