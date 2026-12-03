"""Module `env`: the store's copy of the stack's .env keys (#318, store side).

The settings service renders every SET field of this module to
`<state>/run/rendered.env` (render.py), and the host's `just` merges that file over
.env, so a value in the store wins over .env, which wins over a default
(settings-store.md s14.1).

FIELDS is every key .env.example names, mapped to is_secret. "Names" means two
shapes of line, both at column 0:

    KEY=value        an active setting
    #KEY=            a commented-out example of a real, optional setting (NOTES_ROOT)

and NOT an indented or spaced comment that merely mentions a name (`#   HEADLAMP_...`).
The two legacy GitHub OAuth variables are commented examples too, but .env.example
says nothing reads them any more; they are RETIRED, kept out of the store, and
named here so the parity check (checks/test_env.py) can tell "deliberately not a
field" from "forgotten".

A key is secret when scripts/lib/bootstrap-keys.sh lists it in SECRET_KEYS, or when
its name ends in _PASSWORD, _SECRET, _TOKEN or _KEY and reading .env.example confirms
it is a credential (every such key in the file today is one).

NEVER_HTTP are keys the web routes refuse whatever any lock says (server.py, 403):

  * BOOTSTRAP_KEYS - the five generated credentials plus BOX_IP, PUID, PGID. The
    justfile unsets these and bootstrap rewrites them; a second writer is the
    silent-failure shape bootstrap-keys.sh warns about.
  * paths - where the stack reads and writes on the host (the roots, the backup
    mirror). A browser that can point a bind mount can read or overwrite the host.
  * the sign-in chain - the unified login's username and Keycloak's admin user,
    which with BOX_IP decide whether anybody gets back in. This is the env lock's
    `boundary` category, which is HOST_ONLY in locks.py for the same reason.
  * values whose truth lives elsewhere - Postgres' user and database (fixed at
    first init), Grafana's admin user and password (first start), Headlamp's
    client secret (must equal Keycloak's). Changing one here breaks, never changes.

Everything else is gated by a lock switch: a non-secret by `env-indirection`, a
secret by `secret` (server.py).

Values: the renderer writes `KEY='value'`, single-quoted and literal, so a value may
not contain a single quote, a newline, a carriage return or NUL. check_value()
refuses one at WRITE time (the store calls it for this module), so a rendered file
can never be broken or extended by a value.
"""

from __future__ import annotations

try:
    from .errors import ValidationError
except ImportError:
    # LOADED BY PATH, outside the package: the host's updater and bothy-ops read
    # FIELDS and NEVER_HTTP from this very file (updates.env_keys()), so the set of
    # keys a browser may apply is one list and not two copies that drift. They
    # never call check_value(); this stand-in keeps it working if one ever does,
    # and keeps this file importable with nothing but the standard library.
    class ValidationError(ValueError):  # type: ignore[no-redef]
        """check_value()'s refusal when this file is loaded without its package."""

MODULE = "env"

# key -> is_secret. Kept in .env.example's order, so a diff reads against that file.
FIELDS: dict[str, bool] = {
    "POSTGRES_USER": False,
    "POSTGRES_PASSWORD": True,
    "POSTGRES_DB": False,
    "GRAFANA_USER": False,
    "GRAFANA_PASSWORD": True,
    "GRAFANA_ADMIN_EMAIL": False,
    "GF_SMTP_ENABLED": False,
    "GF_SMTP_HOST": False,
    "GF_SMTP_USER": False,
    "GF_SMTP_PASSWORD": True,
    "GF_SMTP_FROM_ADDRESS": False,
    "GF_SMTP_FROM_NAME": False,
    "GF_SMTP_STARTTLS_POLICY": False,
    "ALERT_EMAIL_TO": False,
    "OAUTH2_COOKIE_SECRET": True,
    "DEV_LOGIN_USER": False,
    "DEV_LOGIN_PASSWORD": True,
    "NOTES_ROOT": False,
    "PROJECTS_ROOT": False,
    "HOME_ROOT": False,
    "STATE_ROOT": False,
    "BOTHY_BACKUP_MIRROR": False,
    "BOX_IP": False,
    "OCI_NODE": False,
    "PUID": False,
    "PGID": False,
    "KEYCLOAK_DB_PASSWORD": True,
    "KEYCLOAK_ADMIN_USER": False,
    "KEYCLOAK_OAUTH2_CLIENT_SECRET": True,
    "HEADLAMP_OAUTH2_CLIENT_SECRET": True,
    "HEADLAMP_OAUTH2_COOKIE_SECRET": True,
}

# Commented out in .env.example and read by nothing (the pre-Keycloak GitHub app).
RETIRED = frozenset({"OAUTH2_CLIENT_ID", "OAUTH2_CLIENT_SECRET"})

# scripts/lib/bootstrap-keys.sh, verbatim (checks/test_env.py holds the two together).
SECRET_KEYS = frozenset({"POSTGRES_PASSWORD", "DEV_LOGIN_PASSWORD", "OAUTH2_COOKIE_SECRET",
                         "KEYCLOAK_DB_PASSWORD", "KEYCLOAK_OAUTH2_CLIENT_SECRET"})
BOOTSTRAP_KEYS = SECRET_KEYS | {"BOX_IP", "PUID", "PGID"}
PATH_KEYS = frozenset({"NOTES_ROOT", "PROJECTS_ROOT", "HOME_ROOT", "STATE_ROOT", "BOTHY_BACKUP_MIRROR"})
SIGN_IN_KEYS = frozenset({"DEV_LOGIN_USER", "KEYCLOAK_ADMIN_USER"})
# Values whose truth lives somewhere else, so a new value here does not change the
# thing, it only stops the stack matching it: Postgres takes its user and database
# at FIRST init, Grafana its admin user and password at first start, and Headlamp's
# client secret must equal the one Keycloak holds for that client.
ELSEWHERE_KEYS = frozenset({"POSTGRES_USER", "POSTGRES_DB", "GRAFANA_USER", "GRAFANA_PASSWORD",
                            "HEADLAMP_OAUTH2_CLIENT_SECRET"})

NEVER_HTTP: frozenset[str] = BOOTSTRAP_KEYS | PATH_KEYS | SIGN_IN_KEYS | ELSEWHERE_KEYS

MAX_VALUE_CHARS = 256
FORBIDDEN_CHARS = frozenset("'\n\r\x00")


def safe_text(value: object) -> bool:
    """True when `value` can be written as KEY='value' and read back unchanged."""
    return isinstance(value, str) and not (FORBIDDEN_CHARS & set(value))


def check_value(value: object, *, secret: bool) -> None:
    """Refuse a value the renderer could not write literally. Never echoes the value."""
    if not isinstance(value, str):
        raise ValidationError("an env value is a string")
    if not secret and len(value) > MAX_VALUE_CHARS:
        raise ValidationError(f"an env value is at most {MAX_VALUE_CHARS} characters")
    if FORBIDDEN_CHARS & set(value):
        raise ValidationError("an env value may not contain a single quote, a newline, a carriage return or NUL")


def register(store, *, actor: str = "system:bootstrap") -> None:
    """Make every .env key a known field of module `env`. Idempotent."""
    store.register_fields(MODULE, FIELDS, actor=actor, surface="bootstrap")
