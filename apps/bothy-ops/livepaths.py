"""Where BothyBox's live state is: scripts/lib/paths.tsv, read from python (#531).

The shell reads the same table in scripts/lib/env.sh. Each row is a variable and
its default, relative to the repo root. A variable set in the environment just
would give a recipe (the environment, then Settings, then .env: updater.hostio.
dotenv) moves that path; unset, it is today's place in the checkout.

An override must be absolute, as in env.sh. A relative one is ignored here
rather than guessed at - env.sh refuses it outright, so the scripts that write
the file never ran with it, and the default is where the file really is.
"""

from __future__ import annotations

import os

TABLE = os.path.join("scripts", "lib", "paths.tsv")


def table(repo: str) -> list[tuple[str, str]]:
    """[(VARIABLE, default relative to the repo)], in file order."""
    rows = []
    try:
        fh = open(os.path.join(repo, TABLE), encoding="utf-8")
    except OSError:
        return rows  # no table: nothing has moved, every path is the repo's
    with fh:
        for line in fh:
            if not line.strip() or line.startswith("#"):
                continue
            parts = line.rstrip("\n").split("\t")
            if len(parts) >= 2 and parts[0] and parts[1]:
                rows.append((parts[0], parts[1]))
    return rows


def merged_env(repo: str) -> dict[str, str]:
    """The environment a `just` recipe gets. Falls back to os.environ alone when
    the updater package cannot be imported (a partial copy of the tree)."""
    try:
        from updater import hostio  # noqa: PLC0415 - optional, and heavy-ish
        return hostio.dotenv(repo)
    except Exception:  # noqa: BLE001 - any failure means "no merge", never a crash
        return dict(os.environ)


def resolve(repo: str, env: dict[str, str] | None = None) -> dict[str, str]:
    """{VARIABLE: absolute path} for every row."""
    env = merged_env(repo) if env is None else env
    out = {}
    for var, default in table(repo):
        v = env.get(var) or ""
        out[var] = v if os.path.isabs(v) else os.path.join(repo, default)
    return out


def locate(repo: str, relpath: str, env: dict[str, str] | None = None) -> str:
    """The real location of a repo-relative path a caller names the old way
    ("apps/bothy-ops/secrets/token"): under a moved row's variable when its
    default is a prefix, else under the repo."""
    env = merged_env(repo) if env is None else env
    norm = os.path.normpath(relpath)
    for var, default in table(repo):
        d = os.path.normpath(default)
        if norm == d or norm.startswith(d + os.sep):
            v = env.get(var) or ""
            if os.path.isabs(v):
                return os.path.join(v, os.path.relpath(norm, d)) if norm != d else v
    return os.path.join(repo, relpath)
