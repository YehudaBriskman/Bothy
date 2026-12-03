"""Resolve a client-supplied path to a real file, or refuse.

This module is the entire security boundary of the file explorer AND of the
config patcher, so it is pure and separately testable: no HTTP, no filesystem
writes outside the snapshot trash. Everything it returns has already been proven
to sit inside an allowlisted root.

ONE COPY (2026-09). bothy-config used to carry a trimmed copy of this file,
whose header said "the drift risk is real and is handled by a test". The two
tiers are one service now (bothy-files), so the copy is gone and the config
tier's narrower rules are resolve_config() below: resolve() first, exactly as a
file read does, then the [config] section of policy.toml on top. A hole fixed in
resolve() is fixed for both, because there is only one resolve().

It lives in apps/bothy-common/ with the other shared modules, but only
bothy-files imports it - it loads policy.toml at import and fails closed, which
is exactly right there and meaningless in bothy-ops.

The threat is not exotic. This service holds bind mounts covering the stack repo,
the notes and every project on the box, and it takes a path from a browser. Every
classic escape applies:

    ../../../../etc/passwd          climbing out with dot-dot
    /etc/passwd                     an absolute path that ignores the root
    docs/link -> /etc               a symlink planted inside the root
    docs/../../.ssh/id_ed25519      dot-dot after a legitimate prefix
    .git/config                     inside the root, but not content

The defence is to resolve FIRST and compare AFTER. Checking the string for ".."
before resolving is the classic mistake: it cannot see a symlink, and it rejects
legitimate names that merely contain the characters. os.path.realpath() collapses
dot-dot AND follows every symlink, so the comparison happens on the real
destination - which is the only thing that matters.
"""

from __future__ import annotations

import fnmatch
import hashlib
import os
import re
import stat
import time
import tomllib
import urllib.parse
from collections.abc import Callable
from dataclasses import dataclass

# ── the policy is DECLARED, not coded ───────────────────────────────────────
#
# Everything below used to be Python constants. That meant widening access
# needed a code change and a redeploy, which is how something gets missed - and
# it also meant the rules and the reasons for them lived in a file most people
# would never open.
#
# It FAILS CLOSED. A missing file, a parse error, or a root whose directory does
# not exist raises at import and the service does not start. It never falls back
# to a built-in default, because the only safe default is "serve nothing", and a
# service that serves nothing looks broken in a way people work around by
# disabling the check.
#
# The default is policy.toml BESIDE THE PACKAGE (/app/policy.toml in the image,
# where bothy_common/ is /app/bothy_common). It used to be dirname(__file__),
# which was right while this module lived next to app.py and pointed INSIDE the
# package once it moved - a throwaway run of the first merged image refused to
# start on exactly that. The Dockerfile also sets POLICY_FILE explicitly.
POLICY_PATH = os.environ.get("POLICY_FILE",
                             os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                                          "policy.toml"))


class PolicyError(Exception):
    """The policy could not be loaded. Fatal on purpose."""


def _load_policy(path: str) -> dict:
    try:
        with open(path, "rb") as fh:
            doc = tomllib.load(fh)
    except FileNotFoundError as e:
        raise PolicyError(f"no policy at {path} - refusing to start") from e
    except tomllib.TOMLDecodeError as e:
        raise PolicyError(f"policy at {path} does not parse: {e}") from e

    roots = doc.get("roots")
    if not isinstance(roots, dict) or not roots:
        raise PolicyError("policy declares no roots")
    for name, cfg in roots.items():
        if not isinstance(cfg, dict) or not cfg.get("path"):
            raise PolicyError(f"root {name!r} has no path")
        # A declared-but-unmounted root would present as an empty directory,
        # which reads as "nothing to see" rather than "misconfigured".
        if not os.path.isdir(cfg["path"]):
            raise PolicyError(
                f"root {name!r} points at {cfg['path']}, which is not a directory "
                f"- is it mounted in compose.yml?")
        # deny_paths are ROOT-RELATIVE globs, matched component by component, so
        # a malformed one must not load as "matches nothing": an absolute path or
        # a `..` could never match a resolved relpath, and a rule that silently
        # never fires is a hole that reads like a wall.
        dp = cfg.get("deny_paths", [])
        if (not isinstance(dp, list)
                or not all(isinstance(p, str) and p.strip("/") and not p.startswith("/")
                           and not ({"..", ".", ""} & set(p.strip("/").split("/")))
                           for p in dp)):
            raise PolicyError(f"root {name!r} has a malformed deny_paths list")

    for section, key in (("deny", "components"),
                         ("sensitive", "file_patterns")):
        if not isinstance(doc.get(section, {}).get(key), list):
            raise PolicyError(f"policy is missing [{section}].{key}")

    # The snapshot directory is checked exactly like a root: declared but not
    # mounted is a startup error. A missing undo net that nobody notices until
    # they need it is worse than no undo net at all, because the whole point of
    # it is that it is there without being thought about.
    snaps = doc.get("snapshots")
    if not isinstance(snaps, dict) or not snaps.get("path"):
        raise PolicyError("policy declares no [snapshots].path")
    _check_snapshot_dir(snaps["path"])

    # [config] - the form patcher's narrower rules. Checked as strictly as the
    # rest, because the config tier's own policy failed closed on every one of
    # these before it was merged in, and a merge is not a reason to relax.
    cfg = doc.get("config")
    if not isinstance(cfg, dict):
        raise PolicyError("policy is missing [config]")
    for key in ("roots", "suffixes", "deny_prefixes", "deny_relpaths"):
        if not isinstance(cfg.get(key), list):
            raise PolicyError(f"policy is missing [config].{key}")
    for r in cfg["roots"]:
        if r not in roots:
            raise PolicyError(f"[config].roots names {r!r}, which is not a declared root")
    # The field allowlist is the whole point of the patcher, so an empty one is
    # a configuration error rather than a quiet no-op: a service that answers
    # every patch with "not a patchable field" is indistinguishable from a
    # broken one at 3am.
    fields = cfg.get("fields")
    if not isinstance(fields, dict) or not fields:
        raise PolicyError("policy declares no [config.fields] - nothing would be patchable")
    for fname, fcfg in fields.items():
        if not isinstance(fcfg, dict) or not fcfg.get("kind"):
            raise PolicyError(f"config field {fname!r} declares no kind")
        # `paths` narrows a field to named files (placement.yml's fields exist in
        # exactly one). Optional, but when present it must be a non-empty list of
        # plain relative paths - an empty list would silently disable the field.
        if "paths" in fcfg:
            ps = fcfg["paths"]
            if (not isinstance(ps, list) or not ps
                    or not all(isinstance(x, str) and x and not x.startswith("/")
                               and ".." not in x.split("/") for x in ps)):
                raise PolicyError(f"config field {fname!r} has a malformed `paths` list")
    csnaps = cfg.get("snapshots")
    if not isinstance(csnaps, dict) or not csnaps.get("path"):
        raise PolicyError("policy declares no [config.snapshots].path")
    _check_snapshot_dir(csnaps["path"])
    return doc


def _check_snapshot_dir(path: str) -> None:
    if not os.path.isdir(path):
        raise PolicyError(
            f"snapshot directory {path} is not a directory "
            f"- is it mounted in compose.yml?")
    if not os.access(path, os.W_OK | os.X_OK):
        raise PolicyError(
            f"snapshot directory {path} is not writable by uid "
            f"{os.getuid()} - a bind mount docker created will be root-owned")


POLICY = _load_policy(POLICY_PATH)

ROOTS: dict[str, str] = {k: v["path"] for k, v in POLICY["roots"].items()}
WRITABLE_ROOTS = frozenset(
    k for k, v in POLICY["roots"].items() if v.get("writable") is True)
# Roots that reach the SAME files as another root under a different name. Used by
# anything that would otherwise visit one file twice - see searchable_roots() in
# app.py. It cannot be computed from the paths in this process; policy.toml's
# [roots.home] comment explains why.
ALIAS_ROOTS = frozenset(
    k for k, v in POLICY["roots"].items() if v.get("aliases") is True)
ROOT_POLICY: dict[str, dict] = {
    k: {"deny_toplevel_dots": v.get("deny_toplevel_dots", False),
        "deny_toplevel": frozenset(v.get("deny_toplevel", [])),
        "deny_paths": tuple(p.strip("/") for p in v.get("deny_paths", []))}
    for k, v in POLICY["roots"].items()
}

DENY_COMPONENTS = frozenset(POLICY["deny"]["components"])
SENSITIVE_PATTERNS = tuple(POLICY["sensitive"]["file_patterns"])
NOT_SENSITIVE = frozenset(POLICY["sensitive"].get("allow_files", []))
_WORDY_PATTERNS = frozenset(POLICY["sensitive"].get("wordy_patterns", []))
_PROSE_SUFFIXES = frozenset(POLICY["sensitive"].get("prose_suffixes", []))

@dataclass
class SnapshotNet:
    """One undo net: a trash directory and the policy that prunes it.

    There are TWO, and they stay two after the merge: the file editor's trash
    and the config patcher's config-trash. Sharing one tree would have two write
    paths pruning it under different limits, where the loser is whichever path's
    snapshots the other evicted. Two nets that each work beat one that mostly
    does - and the existing trash directories on disk keep their meaning.
    """
    dir: str
    keep: int
    max_age: int
    # A ceiling on what is worth keeping a copy of. Filling the disk to protect
    # one edit would be a poor trade.
    max_bytes: int


NET = SnapshotNet(
    dir=POLICY["snapshots"]["path"],
    keep=int(POLICY["snapshots"].get("keep", 20)),
    max_age=int(POLICY["snapshots"].get("max_age_days", 30)) * 86400,
    # Any suffix may be written through /write, so this is the only thing between
    # the net and a 200 MB file.
    max_bytes=16 * 1024 * 1024,
)
# A compose file is a page of YAML; 4 MB is already not one.
CONFIG_NET = SnapshotNet(
    dir=POLICY["config"]["snapshots"]["path"],
    keep=int(POLICY["config"]["snapshots"].get("keep", 20)),
    max_age=int(POLICY["config"]["snapshots"].get("max_age_days", 30)) * 86400,
    max_bytes=4 * 1024 * 1024,
)
# The historical names, which the checks and app.py read.
SNAPSHOT_DIR: str = NET.dir
SNAPSHOT_KEEP = NET.keep
SNAPSHOT_MAX_AGE = NET.max_age
SNAPSHOT_MAX_BYTES = NET.max_bytes
# Returned when a save destroys nothing, and distinct from None, which means the
# copy was WANTED and did not happen. The caller logs the second and ignores the
# first; collapsing them would either lose the warning or make it fire on every
# no-op save until nobody reads it.
SNAPSHOT_UNCHANGED = ""
_SWEEP_EVERY = 3600

# ── [config]: what a FORM may patch ─────────────────────────────────────────
#
# Narrower than the editor on every axis, and each narrowing is policy.toml's to
# explain: named roots only, YAML only, edge/dynamic/ never (not even for a
# read), exact-path exclusions, a field allowlist, and a credential-shaped
# filename is a REFUSAL here where the editor only labels it. See
# resolve_config().
_CONFIG = POLICY["config"]
CONFIG_ROOTS = frozenset(_CONFIG["roots"])
CONFIG_SUFFIXES = frozenset(s.lower() for s in _CONFIG["suffixes"])
CONFIG_DENY_PREFIXES = tuple(_CONFIG["deny_prefixes"])
CONFIG_DENY_RELPATHS = frozenset(_CONFIG["deny_relpaths"])
# {name: {kind, max_length?}}. Nothing outside this table is patchable, and
# there is no wildcard.
CONFIG_FIELDS: dict[str, dict] = dict(_CONFIG["fields"])
# The ceiling on any value, whatever its own field's limit says.
CONFIG_MAX_VALUE = int(_CONFIG.get("max_length", 500))


def config_fields_for(relpath: str) -> dict[str, dict]:
    """The fields a form may patch IN THIS FILE: every field with no `paths`,
    plus those whose `paths` name it exactly. A field scoped to placement.yml is
    therefore not even located in a compose file, let alone patched there."""
    return {f: c for f, c in CONFIG_FIELDS.items()
            if "paths" not in c or relpath in c["paths"]}

# GIT_ROOTS stays in code: it is not policy, it is a fact about where the
# repositories physically are. A root may contain many (~/projects) or none, and
# git_root_for() discovers that per file.
GIT_ROOTS: dict[str, str] = {
    k: v["path"] for k, v in POLICY["roots"].items() if v.get("writable")
}


# Named roots, so a client never sends a filesystem path - only a short key that
# must match this table exactly. An unknown key is refused; there is no default
# and no fallback to "the whole disk".
#
# These are git repositories (or contain them), which is the entire versioning
# story: editing a file produces a commit, and `git log` is the page history.
# Nothing else needs to store versions.
# Roots the write tier may touch. Everything else is browse-only.
#
# `home` is deliberately absent: it overlaps stacks and notes, so the same file
# is reachable by two names, and only ONE of them should be able to change it.
# Editing goes through the root that owns the repo.
# Per-root policy, because the right rule is NOT the same for every root - and
# discovering that is what forced this table to exist.
#
# A dry run of the `home` root against the real directory served `.bash_history`.
# The dot-DIRECTORY rule missed it because it is a dot-FILE. The obvious fix -
# deny every top-level dotfile - is correct for a home directory, where they are
# all config and credentials, and WRONG for a repository, where `.gitignore`,
# `.env.example` and `.dockerignore` are things you open on purpose.
#
# So "deny top-level dotfiles" is a property of the ROOT, not of the service.
# This is the smallest honest version of per-path access control; it is meant to
# grow into a declared policy rather than stay a Python constant.
def root_policy(root_key: str) -> dict:
    return ROOT_POLICY.get(root_key, {})


# ── one file, every root that reaches it (#540) ─────────────────────────────
#
# A root's own rules (deny_toplevel*, deny_paths) used to be judged ONLY through
# that root. That was sound while no two roots overlapped except `home`, and
# `home` happens to reach the stack repo at `stacks/...`, where none of the
# stack's top-level rules can be spelled. Once the repo moves under ~/projects
# (#544), it is reachable as `stacks/.env`, `projects/bothy/.env` and
# `home/projects/bothy/.env` - three names for one file, and a rule written for
# the first said nothing about the other two.
#
# So a root's rules now follow its FILES, not its name: a path that lands inside
# ANOTHER root's directory is also judged by that root's rules, relative to that
# root. "The parent inherits the child's deny set", from the issue, mechanically.
# Only that direction: a child does not inherit its parent's rules - a notes root
# that happens to sit under a `home` dot directory was mounted on purpose, and
# `home`'s top-level rules are a survey of $HOME, not of every folder in it.
#
# WHERE THE CONTAINMENT COMES FROM. Not from comparing container paths: compose
# mounts each root separately at /repos/<name>, so /repos/projects does not
# contain /repos/stacks by any path test this process can run - policy.toml's
# [roots.home] comment records that this was tried once and failed. It comes from
# the MOUNT TABLE the container runtime wrote: /proc/self/mountinfo names, for
# every bind mount, the filesystem it is on and the path INSIDE that filesystem
# it maps (the host path). That is the configuration compose applied, read back
# from the kernel - not a guess - and it cannot drift from the mounts because it
# IS the mounts. Each FILE is placed the same way (filesystem, host path), and
# every other root whose host directory holds it lends its rules - which also
# covers a separate filesystem mounted inside a root (~/projects on its own disk
# under $HOME), where comparing the roots alone would see two unrelated trees.
# Outside a container the same table answers for plain directories too, which
# is what lets the checks build a nested fixture without mounting.
#
# FAILS CLOSED: on Linux an unreadable mount table, or a root no mount covers,
# stops the service at start (and refuses the path at request time), because the
# alternative is a service that silently cannot see an overlap.
MOUNTINFO = "/proc/self/mountinfo"
_MOUNTS_CACHE: dict[str, list[tuple[str, str, str]] | None] = {}


def _unescape_mount(s: str) -> str:
    # mountinfo escapes space, tab, newline and backslash as \ooo octal.
    return re.sub(r"\\([0-7]{3})", lambda m: chr(int(m.group(1), 8)), s)


def _mounts() -> list[tuple[str, str, str]] | None:
    """[(mount point, filesystem id, path inside that filesystem)], in table order."""
    if MOUNTINFO not in _MOUNTS_CACHE:
        try:
            with open(MOUNTINFO, encoding="utf-8", errors="surrogateescape") as fh:
                lines = fh.read().splitlines()
        except OSError:
            _MOUNTS_CACHE[MOUNTINFO] = None
        else:
            out = []
            for line in lines:
                f = line.split()
                # id parent major:minor root mountpoint ... - fstype source opts
                if len(f) >= 5:
                    out.append((_unescape_mount(f[4]), f[2], _unescape_mount(f[3])))
            _MOUNTS_CACHE[MOUNTINFO] = out
    return _MOUNTS_CACHE[MOUNTINFO]


def host_location(path: str, *, is_real: bool = False) -> tuple[str, str]:
    """(filesystem id, host path) of a path, from the mount table.

    The host path is the path within its filesystem - for a bind mount, the
    directory compose mounted. Raises PolicyError when it cannot be placed.
    `is_real` skips the realpath for a caller that has just computed it.
    """
    real = path if is_real else os.path.realpath(path)
    mounts = _mounts()
    if mounts is None:
        if os.name == "posix" and os.path.exists("/proc/self"):
            raise PolicyError(f"cannot read {MOUNTINFO} - root overlap would be invisible")
        return ("", real)   # no /proc at all (not Linux): container paths are host paths
    best: tuple[str, str, str] | None = None
    for mp, dev, root in mounts:
        inside = mp == "/" or real == mp or real.startswith(mp.rstrip("/") + "/")
        # The LAST of equally long mount points wins: a later mount hides an
        # earlier one at the same place, and the table is in mount order.
        if inside and (best is None or len(mp) >= len(best[0])):
            best = (mp, dev, root)
    if best is None:
        raise PolicyError(f"no mount covers {real} - cannot tell which roots overlap it")
    mp, dev, root = best
    rest = os.path.relpath(real, mp)
    return dev, (root if rest == "." else os.path.normpath(os.path.join(root, rest)))


_LOC_CACHE: dict[tuple, dict[str, tuple[str, str]]] = {}


def _place(path: str, *, is_real: bool = False) -> tuple[str, str]:
    try:
        return host_location(path, is_real=is_real)
    except PolicyError as e:
        # The detail (container paths) is for the startup error, not a browser.
        raise PathRefused("cannot tell which roots overlap, so nothing is served") from e


def root_locations() -> dict[str, tuple[str, str]]:
    """{root: (filesystem id, host path)} for every declared root.

    Keyed on the mount table AND the whole ROOTS table, because the checks rebind
    roots at runtime and a stale answer here would be a stale security decision.
    """
    key = (MOUNTINFO, tuple(sorted(ROOTS.items())))
    locs = _LOC_CACHE.get(key)
    if locs is None:
        locs = {k: _place(p) for k, p in ROOTS.items()}
        _LOC_CACHE.clear()
        _LOC_CACHE[key] = locs
    return locs


def _within(dev: str, path: str, outer: tuple[str, str]) -> str | None:
    """`path` relative to `outer`'s directory when it lies inside it (or IS it)
    on the same filesystem, else None. The trailing separator is the
    name-prefix trap again: /x/projects-old is not inside /x/projects."""
    odev, opath = outer
    if dev != odev:
        return None
    if path == opath:
        return "."
    base = opath.rstrip("/") + "/"
    return path[len(base):] if path.startswith(base) else None


def nested_roots(root_key: str) -> tuple[tuple[str, str], ...]:
    """((inner root, its path relative to `root_key`), ...) for every OTHER root
    whose directory sits strictly inside this one's on the host. Descriptive -
    the enforcement places each FILE (see refuse_by_root_rules), which also sees
    a root reached through a separate filesystem mounted inside this one."""
    locs = root_locations()
    me = locs[root_key]
    out = []
    for k, (dev, path) in locs.items():
        rel = None if k == root_key else _within(dev, path, me)
        if rel not in (None, "."):
            out.append((k, rel))
    return tuple(sorted(out))


def _deny_paths_match(patterns: tuple[str, ...], parts: list[str]) -> bool:
    """Does any root-relative glob cover this path?

    Matched COMPONENT BY COMPONENT, so `*` never crosses a `/`, and a pattern
    covers everything below what it names: `apps/*/secrets` refuses the directory
    and every file in it, at any depth. A name in [sensitive].allow_files (a
    committed `.env.example`) is exempt when it is the matched file itself - the
    template is safe by construction, exactly as it is for the label.
    """
    for pat in patterns:
        pp = pat.split("/")
        if len(parts) < len(pp):
            continue
        if all(fnmatch.fnmatchcase(a, b) for a, b in zip(parts, pp)):
            if len(parts) == len(pp) and parts[-1] in NOT_SENSITIVE:
                continue
            return True
    return False


def _refuse_by_root_rules(rule_root: str, parts: list[str], *, via: str | None = None) -> None:
    """Apply one root's own rules to a path relative to THAT root."""
    if not parts or parts[0] == ".":
        return
    pol = root_policy(rule_root)
    where = f" (it is inside the {rule_root!r} root, whose rules apply through every root)" if via else ""
    head = parts[0]
    if head in pol.get("deny_toplevel", ()):
        raise PathRefused(
            "that directory is excluded - it holds credentials or backups" + where)
    if pol.get("deny_toplevel_dots") and head.startswith("."):
        raise PathRefused(
            "top-level dot entries are excluded in this root - they are "
            "config and credentials" + where)
    if _deny_paths_match(pol.get("deny_paths", ()), parts):
        raise PathRefused(
            "this path is excluded - it is live state (credentials, audit "
            "logs) of the stack" + where)


def refuse_by_root_rules(root_key: str, relpath: str, abspath: str) -> None:
    """Every root's own rules that reach this file: its own root's, and those of
    every OTHER root whose directory the file lies in on the host - except a root
    that contains this one (a child does not inherit its parent's rules; see the
    header above). Raises PathRefused.

    The FILE is placed, not just the roots, so a root reached through a separate
    filesystem mounted inside another (~/projects on its own disk, under $HOME)
    is still found: the mount table places the file on that filesystem too.
    """
    _refuse_by_root_rules(root_key, relpath.split(os.sep))
    locs = root_locations()
    if len(locs) < 2:
        return
    mine = locs.get(root_key) or _place(ROOTS[root_key])
    dev, host = _place(abspath, is_real=True)
    for k, loc in locs.items():
        if k == root_key or _within(*mine, loc) is not None:
            continue
        rel = _within(dev, host, loc)
        if rel is not None:
            _refuse_by_root_rules(k, rel.split("/"), via=root_key)


def prune_dirs(root_key: str, rel_dir: str, dirnames: list[str]) -> list[str]:
    """Which subdirectories a walk should DESCEND into, given the root's policy.

    Exists because policy and traversal drifted apart, and it cost a measured
    1.4 seconds per listing.

    `listing()` pruned DENY_COMPONENTS during the walk, but ROOT_POLICY denies
    `.npm`, `.cache`, `.local` and `backups` at RESOLVE time - so the walk
    happily descended into all of them and then paid a path resolution plus a
    raised exception for every single file, only to throw it away:

        visited 33,567 files -> refused 30,093 -> served 3,474

    90% of the work, discarded. Adding per-root policy without teaching the walk
    about it is what did that, so the fix is to make one function answer both
    questions and call it from every walk. `resolve()` still has the final say -
    this only stops us LOOKING somewhere it would refuse.
    """
    pol = root_policy(root_key)
    toplevel = rel_dir in ("", ".")
    deny_dots = toplevel and pol.get("deny_toplevel_dots")
    named = pol.get("deny_toplevel", ()) if toplevel else ()
    return [d for d in dirnames
            if d not in DENY_COMPONENTS
            and not (deny_dots and d.startswith("."))
            and d not in named]

# Directories denied when they are a DIRECT CHILD of a root.
#
# Everything dangerous in a home directory sits at its top level, and a survey of
# this one before mounting it found exactly that:
#
#   .claude/.credentials.json   live OAuth credentials
#   .config/gh/hosts.yml        a GitHub token
#   .ssh/ .gnupg/               private keys
#   .kube/config .docker/       cluster and registry credentials
#   .minikube/*.key             CA private keys
#   .bash_history               every command ever typed, secrets included
#
# ...and every one of those is a DOT directory, while every directory worth
# browsing (projects, stacks, claude-notes) is not. So the rule is: dot
# directories are denied at the top level of a root and allowed below it. That
# single line removes every credential store AND ~165,000 cache files
# (.npm 69k, .cache 76k, .local 18k) that would have made the explorer useless -
# while `.github/` inside a repo still opens, which a blanket dot-deny would
# have broken.
#
# The non-dot exceptions the survey turned up live in ROOT_POLICY below.

# The git repository each root lives inside, which is NOT always the root itself.
#
# A root is not always a repository, and a repository is not always a root. git
# needs the toplevel (that is where .git is); the browsable surface is whatever
# ROOTS says. Two different questions, so two different tables:
#
#   ROOTS      - what a human may open and change
#   GIT_ROOTS  - where the commit is recorded
#
# Collapsing them into one is the easy mistake, and it widens the blast radius
# without changing anything visible.
# Write is restricted to text formats a human edits. This is not about parsing -
# it is a blast-radius limit. Without it, "edit a doc" also means "rewrite
# compose.yml", "rewrite a shell script that cron runs", or "drop a .py that
# something imports". The read side is deliberately wider than the write side.
# .svg and .html were added 2026-08-13 with their viewers. Worth stating plainly:
# a writable .html or .svg in a repo that some OTHER app serves is a stored-XSS
# vector in that app. That is a property of the repo rather than of this service,
# and it is a real widening of what the editor can change - not a formatting
# detail.
# Directories never served or listed, at any depth.
#
# `.git` is the big one: it holds the repo's own object store and config, and
# .git/config on a repo with a remote can carry a credential. node_modules and
# the build/venv dirs are excluded for volume rather than secrecy - they are tens
# of thousands of files nobody browses, and including them would make the tree
# useless and the listing slow.
# Files never served, matched on the FILENAME rather than on a path component.
#
# This is the control that widening the roots made necessary, and it is the
# reason read is now authenticated as well. Before this, the roots were two
# markdown trees; now they are the whole box, and a survey found what that
# actually contains:
#
#   ~/stacks/.env                       19 real secret values (postgres, the
#                                       shared dev login, grafana admin)
#   ~/projects/.../cert/key.pem         a real TLS private key
#
# Matching only path COMPONENTS - as the first version did - would never have
# caught either of those, because `.env` is a file and `key.pem` is a file. A
# deny-list that cannot see filenames is not a deny-list for secrets.
#
# fnmatch patterns, tested against the lowercased basename.
# Content patterns that mean "this file carries a live credential", checked on
# the bytes rather than on the name.
#
# The name-based list above is necessary and insufficient: it catches the files
# somebody thought of. This catches the one nobody did, and it is the control
# that would have caught realm-devbox.json without anyone knowing it existed.
#
# Tuned to require an actual VALUE, because this repo's documentation talks about
# secrets constantly - README.md names POSTGRES_PASSWORD a dozen times, and
# refusing to serve the README would be a worse outcome than the risk. So a
# placeholder (`changeme`, `${VAR}`, `<your-password>`, `xxx`) does not trip it;
# a long opaque literal assigned to a secret-shaped key does.
# A BARE `token` is in here, and it was not: the key pattern matched
# `access_token` and `api_key` but not `API_TOKEN`, `GITHUB_TOKEN` or
# `AUTH_TOKEN`, which are the commonest shapes of all. Found by planting
# `STAGING_API_TOKEN=<24 opaque chars>` in a served file and watching
# checks/served_secrets.py report "nothing new" - the check was passing because
# the detector could not see it, which is the failure mode a scanner has that a
# broken one does not announce.
_SECRET_KEY = (r"(?:client[_-]?secret|api[_-]?key|access[_-]?token|private[_-]?key"
               r"|password|passwd|secret|token|bearer)")
# Prefix matches, not exact: measured against the real tree, the two commonest
# false positives were `changeme-generate-one` (a placeholder with a suffix) and
# `${POSTGRES_PASSWORD:?set` (a shell variable reference, truncated by the value
# pattern at the first space). Both were flagged as live credentials by an exact
# match. Anchored at the start only, so anything BEGINNING like a placeholder or
# an interpolation is treated as one.
_PLACEHOLDER = re.compile(
    r"^(?:change[-_]?me|replace[-_]?me|placeholder|example|sample|test|dummy|none|null|true|false"
    r"|your[-_]|my[-_]|xxx|\.\.\.|<|\$\{|\$[A-Z_]|__[A-Z_]|\*|redacted|todo"
    # READS OF a secret, which are the opposite of a leak - the whole point of
    # `password: process.env.DB_PASSWORD` is that the value is NOT in the file.
    # Measured: these accounted for most of the false positives in the first
    # sweep of the served tree, across four languages.
    r"|process\.env|os\.environ|import\.meta\.env|Deno\.env|settings\.|config\."
    r"|secrets\.|env\.|getenv|decodeURIComponent|hash_password|Mapped\[|z\.string)",
    re.I,
)

# Self-identifying credentials: the ones that carry their own issuer prefix.
#
# These skip the placeholder rule entirely, because nothing legitimately begins a
# string with `ghp_` or `AKIA` and the right shape after it - so unlike the
# key=value heuristic, a match here is very nearly always real. This is the half
# of the detector with no false-positive budget to spend.
_HIGH_SIGNAL = (
    (re.compile(r"\bAKIA[0-9A-Z]{16}\b"), "an AWS access key id"),
    (re.compile(r"\bgh[pousr]_[A-Za-z0-9]{36,}\b"), "a GitHub token"),
    (re.compile(r"\bgithub_pat_[A-Za-z0-9_]{60,}\b"), "a GitHub fine-grained token"),
    (re.compile(r"\bglpat-[A-Za-z0-9_-]{20,}\b"), "a GitLab token"),
    (re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{10,}\b"), "a Slack token"),
    (re.compile(r"\bsk_live_[A-Za-z0-9]{16,}\b"), "a Stripe live key"),
    (re.compile(r"\bsk-[A-Za-z0-9]{32,}\b"), "an API key"),
    (re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}"),
     "a signed JWT"),
)
_SECRET_PATTERNS = (
    # "clientSecret": "aBc123..."   /   "secret": "aBc123..."
    re.compile(rf'"{_SECRET_KEY}"\s*:\s*"([^"]{{16,}})"', re.I),
    # PASSWORD=aBc123...  (unquoted or quoted)
    re.compile(rf'^\s*[A-Z_]*{_SECRET_KEY}[A-Z_]*\s*[=:]\s*["\']?([^\s"\'#]{{16,}})',
               re.I | re.M),
    # PEM private key blocks, whatever the file is called
    re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |PGP )?PRIVATE KEY-----"),
)


def scan_for_secret(text: str) -> str | None:
    """Return a short reason if the text looks like it carries a credential.

    ADVISORY ONLY. This does NOT refuse the file, and the distinction was decided
    by measurement rather than by taste.

    Run across all 3,369 readable text files on this box, the blocking version
    flagged 45. Inspecting them showed the top hits were `.env.example`,
    `auth/compose.yml` and several README files - precisely the files you most
    need to open in a file explorer. Two of the three sampled were outright false
    positives (a placeholder with a suffix; a `${VAR}` interpolation). Refusing
    those would have broken the tool for real content in order to hide dev
    passwords from someone who already holds the `viewer` role and can read the
    compose files anyway.

    So the honest arrangement is:
      - the NAME deny-list is the hard boundary for known secret files,
      - the `viewer` role is the actual access boundary,
      - and this marks a file so the UI can caution before showing it.

    A filter that pretends to be a boundary is worse than one that admits what it
    is - which is exactly why realm-*.json is denied BY NAME above rather than
    left to this.
    """
    for pat, what in _HIGH_SIGNAL:
        if pat.search(text):
            return f"contains {what}"
    for pat in _SECRET_PATTERNS:
        m = pat.search(text)
        if not m:
            continue
        if m.re.groups == 0:          # the PEM block - no value to inspect
            return "contains a private key block"
        val = m.group(1)
        if _PLACEHOLDER.match(val):
            continue
        return "contains what looks like a live credential"
    return None

# Explicit exceptions to the patterns above. A committed `.env.example` is a
# TEMPLATE full of placeholders - it is the file you read to learn what to set,
# and hiding it makes the explorer worse for no gain. It is allowed BY NAME so
# that the exception can never widen: `.env.example` is listed, `.env.production`
# is not.
MAX_BYTES = 1_000_000  # a megabyte of markdown is already an unreasonable page

# ── serving raw bytes ───────────────────────────────────────────────────────
#
# THE ORDERING RULE, and it is the security property of this whole section:
#
#   resolve() runs FIRST, always. The content-type table may only NARROW what
#   resolve() already allowed. It may never be a reason to serve something.
#
# The tempting implementation - "look up the extension, if it is an image, serve
# it" - inverts that and turns a `.pem` into a download.

MAX_RAW_INLINE_BYTES = 25_000_000    # above this, demote to a download
MAX_RAW_BYTES = 200_000_000          # above this, refuse outright

# Extension -> (mime, accepted magic prefixes). Hardcoded on purpose.
#
# NOT mimetypes.guess_type(): its table is platform-dependent (it reads
# /etc/mime.types on some images) and already contains image/svg+xml and
# text/html. A security-relevant header must not be decided by a table that
# varies with the base image.
#
# Raster formats only. Every one of these is inert - it carries pixels, not
# script - which is exactly why the list is short and why SVG is not on it.
INLINE_TYPES: dict[str, tuple[str, tuple[bytes, ...]]] = {
    ".png": ("image/png", (b"\x89PNG\r\n\x1a\n",)),
    ".jpg": ("image/jpeg", (b"\xff\xd8\xff",)),
    ".jpeg": ("image/jpeg", (b"\xff\xd8\xff",)),
    ".gif": ("image/gif", (b"GIF87a", b"GIF89a")),
    ".webp": ("image/webp", (b"RIFF",)),      # plus a WEBP check at offset 8
    ".bmp": ("image/bmp", (b"BM",)),
    ".ico": ("image/vnd.microsoft.icon", (b"\x00\x00\x01\x00",)),
    ".avif": ("image/avif", ()),              # checked at offset 4, below
}

# Never inline, at any content-type, on any origin. A tripwire rather than the
# mechanism - INLINE_TYPES is an allowlist, so these are already excluded. The
# set exists so that widening the allowlist trips a test instead of shipping.
#
# SVG is the one people want and it is the one that matters most: an SVG is a
# document, it can carry <script>, and inline on the portal's origin that script
# can read every file in three roots and commit as the signed-in user. It already
# renders safely as highlighted SOURCE through /read - that is the answer, and it
# already ships. Do not build a second, dangerous path to the same file.
# Formats that must never be served inline ON THE PORTAL'S OWN ORIGIN. They are
# all documents that can carry script, and there the script would run beside the
# session cookie.
#
# They ARE served inline on the sandbox origin (:8100), which is the entire
# reason that origin exists: a different port is a different origin, so a script
# escaping one of these lands somewhere holding no portal DOM, under
# `default-src 'none'; sandbox`. FRAMED_TYPES below is that list.
#
# The distinction is worth stating because the two lists look contradictory: this
# one is "never on :80", not "never anywhere".
NEVER_INLINE = frozenset({
    ".swf",   # no viewer, no reason, and a byword for this whole problem
})

# Document formats rendered in a sandboxed frame on :8100.
#
# `sandbox` with no allow-* tokens gives the framed document an OPAQUE origin,
# which is what makes this safe: it cannot read :8100's other responses, cannot
# reach the portal, and `default-src 'none'` denies it script and network
# entirely. That is an assumption about browser behaviour, so it is tested
# empirically (checks/sandbox_escape.py) rather than trusted.
FRAMED_TYPES: dict[str, str] = {
    ".svg": "image/svg+xml",
    ".svgz": "image/svg+xml",
    ".html": "text/html",
    ".htm": "text/html",
    ".xhtml": "application/xhtml+xml",
    ".xht": "application/xhtml+xml",
    ".xml": "text/xml",
}

# Video, so the browser can play it. Needs Range - see _raw().
MEDIA_TYPES: dict[str, str] = {
    ".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm",
    ".ogv": "video/ogg", ".mov": "video/quicktime",
    ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".wav": "audio/wav",
    ".ogg": "audio/ogg", ".flac": "audio/flac",
}

# PDF is inline-able HERE and would not be on the portal's origin.
#
# Browser PDF viewers do execute JavaScript - Firefox's pdf.js runs in the
# embedding page's origin and CVE-2024-4367 was exactly arbitrary JS from a
# crafted PDF. That is precisely why these bytes are served from :8100 and
# nowhere else: a script that escapes the viewer lands on an origin that holds no
# portal DOM, and the response also carries `default-src 'none'; sandbox`, so an
# embedded PDF document gets an opaque origin and no script permission at all.
#
# SVG stays in NEVER_INLINE above even so, because it has a good alternative that
# PDF does not: an SVG is text, so /read already shows it as highlighted source.
# There is no reason to build a second, riskier path to a file that is already
# viewable.
PDF_TYPE = ("application/pdf", (b"%PDF-",))

# ── archives ────────────────────────────────────────────────────────────────
ARCHIVE_MAX_ENTRIES = 2_000
# The byte caps are not memory bounds any more (2026-11). Both archive writers
# stream each member in 1 MiB chunks (app.py `_stream_zip` / `_stream_tar`), so
# a 4 GB file costs the 256 MB container the same as a 4 KB one. They used to be
# 25 MB / 100 MB because the zip writer read each member WHOLE, and that silently
# turned a 357 MB release disk into a 3.6 MB zip of its text files. What is left
# is a sanity bound on one request: big enough for any real folder of images,
# tars or videos (ZIP64 past 4 GB), small enough that a click on the wrong root
# is refused rather than streaming for an hour.
ARCHIVE_MAX_TOTAL = 64_000_000_000   # sum of member sizes
ARCHIVE_MAX_MEMBER = 64_000_000_000  # one file
ARCHIVE_MAX_DEPTH = 32
ARCHIVE_WALK_SECONDS = 20            # phase-1 wall clock


class PathRefused(Exception):
    """A path was not proven safe. The message is safe to show a user."""


# The overlap between roots is decided at START, like every other part of the
# policy: a root the mount table cannot place stops the service rather than
# leaving it blind to an overlap (see refuse_by_root_rules()).
try:
    root_locations()
except PathRefused as _e:
    raise PolicyError(f"{_e}: {_e.__cause__}") from None


# Patterns that describe a WORD in a filename rather than a file format, and so
# must not apply to prose. Found by running collect() over the real tree: a
# documentation page called "Change Password.md" was being hidden as a secret.
#
# Only true documentation formats are exempt. `.txt` deliberately is NOT -
# `db_password.txt` is exactly the shape of a file someone leaves a credential
# in, while `.md` and `.rst` are formats you write ABOUT credentials in. The
# content scanner still inspects these files and can flag them as sensitive; it
# just no longer removes them from the explorer entirely.
def is_sensitive_name(basename: str) -> bool:
    """True if this filename is the shape of a credential store.

    A LABEL, not a refusal - see [sensitive] in policy.toml. The client is told,
    and decides how loudly to say so.

    Case-insensitive, because the filesystem here is case-sensitive but the
    person who named `Key.PEM` did not mean something different by it.
    """
    name = basename.lower()
    if name in NOT_SENSITIVE:
        return False
    prose = os.path.splitext(name)[1] in _PROSE_SUFFIXES
    for pat in SENSITIVE_PATTERNS:
        if prose and pat in _WORDY_PATTERNS:
            continue
        if fnmatch.fnmatch(name, pat):
            return True
    return False


CAUTION_RULES = tuple(
    {"match": tuple(r["match"]), "level": r["level"], "note": " ".join(r["note"].split())}
    for r in POLICY.get("write", {}).get("caution", [])
)


def caution_for(relpath: str) -> dict | None:
    """What editing this path costs, or None when the answer is "nothing".

    FIRST MATCH WINS, so policy.toml is ordered most specific first - the rule
    for `edge/dynamic/*.yml` sits above the one for `**/*.yml`, and reordering
    them silently downgrades the most dangerous file in the repo to a generic
    note. That ordering is the only thing making the table correct, which is why
    it is stated here as well as there.

    Matched against the path RELATIVE TO ITS ROOT. fnmatch has no notion of `**`
    - its `*` already crosses `/` - so a `**/` prefix is normalised to "either
    this file at the top, or anywhere below", which is what a reader means by it.
    """
    rel = relpath.lstrip("/")
    for rule in CAUTION_RULES:
        for pat in rule["match"]:
            if pat.startswith("**/"):
                tail = pat[3:]
                hit = fnmatch.fnmatch(rel, tail) or fnmatch.fnmatch(rel, "*/" + tail)
            else:
                hit = fnmatch.fnmatch(rel, pat)
            if hit:
                return {"level": rule["level"], "note": rule["note"]}
    return None


def content_policy(basename: str, head: bytes) -> tuple[str, str]:
    """Decide (content_type, disposition) for raw bytes.

    Allowlist plus magic-byte confirmation. `nosniff` alone would in fact be
    enough - a .png full of HTML, served image/png with nosniff, is not rendered
    as HTML by any current browser - but that puts the entire property on one
    header surviving every future refactor and every proxy in the chain. A
    16-byte prefix check costs one read() and removes the dependency.

    On a magic MISMATCH the file is demoted to a download rather than refused: a
    mismatched extension is far more often a misnamed file than an attack, and
    refusing would make the explorer lie about a file that plainly exists.
    """
    ext = os.path.splitext(basename)[1].lower()
    if ext in NEVER_INLINE:
        return "application/octet-stream", "attachment"
    if ext in FRAMED_TYPES:
        return FRAMED_TYPES[ext], "inline"
    if ext in MEDIA_TYPES:
        return MEDIA_TYPES[ext], "inline"
    if ext == ".pdf":
        mime, magics = PDF_TYPE
        return (mime, "inline") if head.startswith(magics[0]) \
            else ("application/octet-stream", "attachment")
    if ext not in INLINE_TYPES:
        return "application/octet-stream", "attachment"

    mime, magics = INLINE_TYPES[ext]
    ok = False
    if ext == ".avif":
        ok = head[4:12] in (b"ftypavif", b"ftypavis")
    elif ext == ".webp":
        ok = head.startswith(b"RIFF") and head[8:12] == b"WEBP"
    else:
        ok = any(head.startswith(m) for m in magics)

    if not ok:
        return "application/octet-stream", "attachment"
    return mime, "inline"


# A header value may never contain CR or LF. Checked rather than trusted, because
# BaseHTTPRequestHandler.send_header does no escaping whatsoever.
_CTL = re.compile(r"[\r\n\x00]")


def header_filename(name: str) -> tuple[str, str]:
    """Return (ascii_fallback, rfc5987) for a Content-Disposition header.

    This exists because Content-Disposition is the FIRST place user input reaches
    a response header in this service, and `send_header` is literally
    `("%s: %s\\r\\n" % (kw, value)).encode('latin-1', 'strict')`. So:

      - a filename containing CRLF (legal on Linux) injects arbitrary headers;
      - a filename with any non-latin-1 character - a CJK or emoji name - raises
        UnicodeEncodeError halfway through a response, leaving headers written
        and the request 500ing.

    The percent-encoded form is ASCII by construction, so latin-1 strict is
    satisfied and CRLF becomes %0D%0A.
    """
    base = os.path.basename(name) or "download"
    ascii_fallback = re.sub(r"[^A-Za-z0-9._-]+", "_", base).strip("._") or "download"
    return ascii_fallback[:100], urllib.parse.quote(base, safe="")


def safe_open(abspath: str) -> tuple[int, os.stat_result]:
    """Open a regular file, closing three races at once. Caller must os.close().

    O_NOFOLLOW  - closes the window between realpath() and open() in which the
                  final component could be swapped for a symlink.
    O_NONBLOCK  - stops open() blocking FOREVER on a FIFO. os.walk puts FIFOs in
                  filenames; without this, one mkfifo in a root pins a handler
                  thread permanently. There are none today, and there is no
                  reason to be one away from a hang.
    fstat on fd - the size checked and the bytes sent are the same inode, so
                  there is no size TOCTOU.
    """
    try:
        fd = os.open(abspath, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as e:
        raise PathRefused(f"cannot open: {e.strerror}") from e
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise PathRefused("not a regular file")
    except Exception:
        os.close(fd)
        raise
    return fd, st


def snapshot(root: str, relpath: str, abspath: str,
             incoming: bytes | None = None, *,
             net: SnapshotNet | None = None) -> str | None:
    """Keep the bytes a write is about to destroy. Returns the copy, or None.

    THE ONE QUESTION THIS ANSWERS is "what did the file say before I saved over
    it?" It is not version control and must not grow into it: no ordering, no
    messages, no merging. git is for history; this is for the ten seconds after
    a mistake.

    BEST EFFORT, DELIBERATELY. A failure here returns None and the write still
    happens. That is the opposite of how everything else in this module fails,
    so it needs its argument: refusing to save because the safety net is missing
    would DESTROY the work it exists to protect - the user would have unsaved
    changes in a tab and no way to put them anywhere. The caller reports which
    way it went, so a silently absent net is still visible.

    COPIED, NOT HARD-LINKED. os.link would be free - os.replace only moves the
    name, so the old inode survives with its content. But an editor that
    truncates in place instead of renaming (`>`, sed -i without a suffix) would
    then rewrite the snapshot's bytes through the shared inode, and a backup
    that silently follows the file it is backing up is worse than none.
    """
    # Looked up at CALL time, not bound as a default: the checks repoint
    # SNAPSHOT_DIR at a throwaway directory after import.
    if net is None:
        net = SnapshotNet(SNAPSHOT_DIR, SNAPSHOT_KEEP, SNAPSHOT_MAX_AGE, SNAPSHOT_MAX_BYTES)
    # relpath is already resolved, but the trash is one more place a `..` would
    # be catastrophic, so it is checked here too rather than trusted from afar.
    dest_dir = os.path.realpath(os.path.join(net.dir, root, relpath))
    if not (dest_dir + os.sep).startswith(os.path.realpath(net.dir) + os.sep):
        return None

    try:
        fd, st = safe_open(abspath)
    except (PathRefused, OSError):
        return None  # nothing there yet: a create, not an overwrite
    try:
        if st.st_size > net.max_bytes:
            return None
        with os.fdopen(fd, "rb") as fh:
            data = fh.read()
    except OSError:
        os.close(fd)
        return None

    # A save that changes nothing destroys nothing, so there is nothing to keep.
    # This is the real "unchanged" test, and it is not the same as "identical to
    # the last snapshot": after v1 -> v2, saving v2 again would differ from the
    # stored v1 and bank a copy of the version still on disk. Twenty of those
    # would evict the twenty states that actually differed.
    if incoming is not None and data == incoming:
        return SNAPSHOT_UNCHANGED

    digest = hashlib.sha256(data).hexdigest()[:12]
    try:
        os.makedirs(dest_dir, mode=0o700, exist_ok=True)
        prior = sorted(os.listdir(dest_dir))
        name = f"{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}.{digest}"
        path = os.path.join(dest_dir, name)
        # O_EXCL: two saves in the same second must not clobber each other's
        # copy, which is exactly when a snapshot is most likely to be wanted.
        for n in range(20):
            try:
                sfd = os.open(f"{path}{'' if n == 0 else f'-{n}'}",
                              os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                break
            except FileExistsError:
                continue
        else:
            return None
        with os.fdopen(sfd, "wb") as out:
            out.write(data)

        _prune(dest_dir, prior, net.keep)
        _sweep(net)
        return path
    except OSError:
        return None


def _prune(dest_dir: str, prior: list[str], keep: int) -> None:
    """Hold one file's snapshots to `keep`, oldest dropped first."""
    if len(prior) < keep:
        return
    for old in prior[:len(prior) - keep + 1]:
        try:
            os.unlink(os.path.join(dest_dir, old))
        except OSError:
            pass


def _sweep(net: SnapshotNet) -> None:
    """Drop snapshots older than the policy's age, at most hourly.

    Gated on a marker's mtime rather than a timer thread: the work is
    proportional to the trash, and doing it on the save path means it cannot be
    forgotten when the process restarts. A save must not pay for a full walk, so
    the common case is one stat().
    """
    marker = os.path.join(net.dir, ".last-sweep")
    now = time.time()
    try:
        if now - os.stat(marker).st_mtime < _SWEEP_EVERY:
            return
    except FileNotFoundError:
        pass
    except OSError:
        return
    try:
        with open(marker, "w"):
            pass
    except OSError:
        return

    cutoff = now - net.max_age
    for dirpath, _dirnames, filenames in os.walk(net.dir, topdown=False):
        for fn in filenames:
            if fn == ".last-sweep":
                continue
            p = os.path.join(dirpath, fn)
            try:
                if os.stat(p).st_mtime < cutoff:
                    os.unlink(p)
            except OSError:
                pass
        if dirpath != net.dir:
            # An empty directory here is a file nobody has edited in a month.
            try:
                os.rmdir(dirpath)
            except OSError:
                pass


_UNSAFE_ARCNAME = re.compile(r"[\\:\x00-\x1f]")


def safe_arcname(prefix: str, relpath: str) -> str | None:
    """Name an archive entry, or None if it cannot be named safely.

    Zip-slip is the EXTRACTOR's bug, but a well-behaved producer makes it
    unreachable. Names come from the resolved relpath and never from anything the
    client sent.

    The backslash rejection is the non-obvious one: a filename containing `\\` is
    perfectly legal on Linux and becomes a PATH SEPARATOR on a Windows extractor,
    i.e. traversal. Rejected rather than mangled, because mangling collides.

    The single top-level prefix is the tarbomb fix: a naive `unzip` in $HOME
    creates one directory instead of scattering 600 files.
    """
    rel = relpath.replace(os.sep, "/")
    if not rel or rel == ".":
        return None
    if rel.startswith("/") or ".." in rel.split("/") or _UNSAFE_ARCNAME.search(rel):
        return None
    name = f"{prefix}/{rel}"
    # Final tripwire: anything normpath would rewrite is something an extractor
    # might interpret differently from us.
    if os.path.normpath(name).replace(os.sep, "/") != name:
        return None
    return name


def git_root_for(path: str, stop_at: str) -> str | None:
    """Walk up from `path` to the nearest directory containing .git.

    ~/projects holds several unrelated repositories rather than one, so the
    repository a file belongs to is a property of the FILE, not of the root.
    Returns None when the file is under no repository at all - which is a real
    state worth reporting rather than papering over, because it means an edit
    cannot be versioned.

    Never walks above `stop_at`, so a file in an unversioned corner of a root
    cannot accidentally resolve to a repository outside it.
    """
    stop_at = os.path.realpath(stop_at)
    real = os.path.realpath(path)
    # Start AT the path when it is a directory, not at its parent. Walking from
    # the parent is right for a file and wrong for a directory: asking about
    # `projects/army/Tals/frontend` would skip `frontend/.git` and report the
    # repo above it, or none at all. Found by a test that expected a read-only
    # refusal and got "not a git repository" instead.
    cur = real if os.path.isdir(real) else os.path.dirname(real)
    while cur.startswith(stop_at):
        if os.path.isdir(os.path.join(cur, ".git")):
            return cur
        if cur == stop_at:
            break
        cur = os.path.dirname(cur)
    return None


@dataclass(frozen=True)
class Resolved:
    root_key: str
    root_dir: str      # the editable content directory
    abspath: str       # the real, resolved location on disk
    relpath: str       # path relative to root_dir - what a human sees
    # None when the file is under no git repository - readable, but an edit
    # cannot be versioned, and the write path says so rather than pretending.
    git_root: str | None      # the repository toplevel, for `git -C`
    git_relpath: str | None   # path relative to git_root - what git is given


def resolve(root_key: str, rel: str, *, for_write: bool = False) -> Resolved:
    """Return a Resolved, or raise PathRefused.

    Deliberately refuses rather than sanitising. Silently "fixing" a hostile path
    into a nearby legal one means an attack and a typo produce the same quiet
    success, and neither shows up anywhere.
    """
    root_dir = ROOTS.get(root_key)
    if root_dir is None:
        raise PathRefused(f"unknown root {root_key!r}")

    if not isinstance(rel, str) or not rel.strip():
        raise PathRefused("empty path")

    # A NUL truncates the path in any C-level call underneath us, so the check
    # above it could inspect one string while open() acts on a shorter one.
    if "\x00" in rel:
        raise PathRefused("path contains a null byte")

    # An absolute path would make os.path.join discard the root entirely -
    # join("/roots/docs", "/etc/passwd") == "/etc/passwd". Refuse before joining.
    if os.path.isabs(rel):
        raise PathRefused("path must be relative to the root")

    real_root = os.path.realpath(root_dir)
    candidate = os.path.realpath(os.path.join(real_root, rel))

    # THE check. Compare resolved-to-resolved, with a trailing separator so that
    # a sibling directory sharing a name prefix cannot pass: without it,
    # "/roots/docs-secret" starts with "/roots/docs" and would be accepted.
    if candidate != real_root and not candidate.startswith(real_root + os.sep):
        raise PathRefused("path escapes its root")

    relpath = os.path.relpath(candidate, real_root)

    # Check components of the RESOLVED path, so a symlink that lands inside .git
    # is caught by where it points rather than by what it is called.
    parts = relpath.split(os.sep)
    if set(parts) & DENY_COMPONENTS:
        raise PathRefused("path is in a denied directory")

    # Per-root rules (top-level and deny_paths). Checked on the RESOLVED relpath,
    # so a symlink that lands in ~/.ssh is caught by where it points, not by what
    # it is named - and by EVERY root whose directory the path lands in, not only
    # the one it was asked through (#540): see refuse_by_root_rules().
    refuse_by_root_rules(root_key, relpath, candidate)

    # The FILENAME is no longer a refusal. It used to be - a name matching the
    # secret patterns was excluded outright - and [sensitive] in policy.toml
    # records why that became a LABEL instead. The check still runs, on the
    # RESOLVED basename for the reason it always did: a symlink named `notes.md`
    # pointing at `.env` must be judged by what it reaches, not what it is
    # called. The result now travels to the client as `sensitive` rather than
    # stopping here.

    if for_write:
        # NO EXTENSION CHECK. There was one - an allowlist of prose formats - and
        # [write] in policy.toml records why it is gone. In short: it did not
        # stop the risky edit, it stopped the risky edit from going through the
        # path that snapshots, attributes and conflict-checks it.
        #
        # Everything below this line still applies, and none of it is a
        # preference: containment was proved above, the symlink rule is next, the
        # root must be writable, and the edge decides whether this session holds
        # `editor` at all.
        #
        # Writing THROUGH a symlink would let someone plant a link inside the root
        # and have us overwrite its target. The realpath check above already
        # proves the destination is inside the root, so this only forbids the
        # confusing case where the name and the target differ.
        if os.path.islink(os.path.join(real_root, rel)):
            raise PathRefused("refusing to write through a symlink")

    # A declared GIT_ROOT wins; otherwise find the repo this particular file
    # lives in, because a root may contain many (~/projects) or none.
    git_root = GIT_ROOTS.get(root_key)
    git_root = os.path.realpath(git_root) if git_root else git_root_for(candidate, real_root)
    return Resolved(
        root_key=root_key, root_dir=real_root,
        abspath=candidate, relpath=relpath,
        git_root=git_root,
        git_relpath=os.path.relpath(candidate, git_root) if git_root else None,
    )


def resolve_config(root_key: str, rel: str, *, for_write: bool = False) -> Resolved:
    """resolve(), then the config patcher's narrower rules. Refuses; never sanitises.

    EVERYTHING resolve() proves still holds - containment on the resolved path,
    the denied components, the per-root top-level rules, no writing through a
    symlink - because resolve() runs first and is the same function a file read
    runs. The rules below only ever take away:

      * the root must be one [config].roots names (the stack repo);
      * a credential-shaped FILENAME is refused outright. The editor only LABELS
        it ([sensitive] explains why a file explorer must still open .env), but
        a form has no reader looking at the file, so there is nobody to warn;
      * [config].deny_relpaths and deny_prefixes apply on READ as well as write.
        They were write-only once and the truth table caught it: a symlink to
        monitoring/prometheus-web.yml (a bcrypt hash) was refused for patching
        and cheerfully readable through /config/fields. All three are checked
        on the RESOLVED path, so a link is judged by where it points;
      * a write needs a writable root AND a YAML suffix. YAML is the only thing
        yamlpatch can splice safely - without it "rename a project" would also
        mean "rewrite a shell script that cron runs".
    """
    if root_key not in CONFIG_ROOTS:
        raise PathRefused(f"unknown root {root_key!r}")
    res = resolve(root_key, rel, for_write=for_write)

    if is_sensitive_name(os.path.basename(res.abspath)):
        raise PathRefused("this file is excluded as a possible secret")

    slashed = res.relpath.replace(os.sep, "/")
    if slashed in CONFIG_DENY_RELPATHS:
        raise PathRefused("this file is excluded by policy")
    if any(slashed.startswith(p) for p in CONFIG_DENY_PREFIXES):
        raise PathRefused(
            "this directory is excluded - see policy.toml for why edge/dynamic "
            "is edited as a diff and not as a form")

    if for_write:
        if root_key not in WRITABLE_ROOTS:
            raise PathRefused(f"the {root_key!r} root is read-only")
        if os.path.splitext(res.abspath)[1].lower() not in CONFIG_SUFFIXES:
            raise PathRefused(
                "only " + ", ".join(sorted(CONFIG_SUFFIXES)) + " files may be patched")
    return res


@dataclass(frozen=True)
class Member:
    """One file that will go into an archive. Already proven safe."""
    res: Resolved
    size: int
    mtime: int
    arcname: str


class ArchiveRefused(Exception):
    """The request asked for too much. Carries counts for a useful 413 body.

    `partial` is set only by collect()'s ENTRY cap: the (members, skipped) it had
    gathered when the cap bit. Every member in it went through the same resolve()
    and safe_open() as a complete walk's, so a caller that may answer with part of
    a tree (search) can use it; one that must not (an archive) ignores it and the
    413 stands. It is never set for the byte or wall-clock caps.
    """

    def __init__(self, message: str, *, partial=None, **facts):
        super().__init__(message)
        self.facts = facts
        self.partial = partial


def collect(
    root_key: str,
    rel: str = "",
    *,
    max_entries: int = ARCHIVE_MAX_ENTRIES,
    max_total: int = ARCHIVE_MAX_TOTAL,
    max_member: int = ARCHIVE_MAX_MEMBER,
    max_depth: int = ARCHIVE_MAX_DEPTH,
    walk_seconds: float = ARCHIVE_WALK_SECONDS,
    # True only for the two archive endpoints. See the `for_archive` check in the
    # loop below: credential files are readable one at a time and excluded from
    # bulk downloads, and this flag is the whole difference between those two
    # statements. Defaulting it to True would silently make SEARCH lie.
    for_archive: bool = False,
    # Extra directory NAMES (fnmatch patterns) this walk does not descend into,
    # on top of prune_dirs(). It can only NARROW the walk: it is applied after
    # prune_dirs and resolve() still decides every file, so no pattern here can
    # make collect() return a path it would otherwise refuse. Search passes
    # [search].prune from policy.toml; the archive passes nothing.
    prune: tuple[str, ...] = (),
) -> tuple[list[Member], list[dict]]:
    """Walk a subtree and return (members, skipped) with every check applied.

    THIS FUNCTION OWNS THE WALK, and that is the point of it existing.

    `listing()` in app.py used to do its own os.walk and then call resolve() -
    correct, but a PATTERN, and a second implementation can copy a pattern
    incorrectly. Making collect() the only way the application can learn a set of
    paths means the security check is not something the caller has to remember;
    it is the thing the caller called. The archive walk is the second consumer,
    and it is exactly the place where a forgotten resolve() would put `.env` into
    a downloadable zip.

    Two failure modes, deliberately different:
      - whole-request limits (entries, total bytes, wall clock) raise
        ArchiveRefused, because they mean "narrow your selection" and a truncated
        archive would be a lie;
      - per-file problems are SKIPPED and reported, because one unreadable file
        should not lose you the other six hundred.
    """
    safepath_prune = prune_dirs
    base = resolve(root_key, rel or ".")
    members: list[Member] = []
    skipped: list[dict] = []
    total = 0
    started = time.monotonic()

    # The skip list is CAPPED, and the cap is reported.
    #
    # members is bounded (2000 entries / 100 MB) but a skipped file does not
    # count toward it, so a tree full of denied names, symlinks or oversized
    # files could accumulate hundreds of thousands of dicts inside the 20s walk
    # budget - and every one of them is then joined into SKIPPED.txt in memory,
    # in a container whose only writable space is a tmpfs.
    MAX_SKIPPED = 500

    def skip(path: str, why: str) -> None:
        if len(skipped) < MAX_SKIPPED:
            skipped.append({"path": path, "why": why})
        elif len(skipped) == MAX_SKIPPED:
            # One final entry saying the list itself was truncated, so the
            # archive never claims a complete account of what it omitted.
            skipped.append({"path": "…", "why": f"and more - only the first "
                                                f"{MAX_SKIPPED} are listed"})

    if os.path.isfile(base.abspath):
        walk_root, prefix_rel = os.path.dirname(base.abspath), os.path.dirname(base.relpath)
        singles = [(walk_root, [], [os.path.basename(base.abspath)])]
    else:
        walk_root, prefix_rel = base.abspath, base.relpath
        # relpath the filename, like every other skip() call site - the raw
        # value is an ABSOLUTE container path, and it ends up verbatim inside
        # SKIPPED.txt in a downloadable archive.
        def _walk_err(e: OSError) -> None:
            fn = getattr(e, "filename", None)
            skip(os.path.relpath(fn, base.root_dir) if fn else "?",
                 "unreadable directory")

        singles = os.walk(walk_root, followlinks=False, onerror=_walk_err)

    # `.` is what relpath returns for the root itself; it must not become part
    # of the archive's top-level directory name ("notes-." rather than "notes").
    prefix_rel = "" if prefix_rel in (".", "") else prefix_rel
    slug = os.path.basename(prefix_rel.rstrip("/")) if prefix_rel else ""
    prefix = f"{root_key}-{slug}" if slug else root_key

    for dirpath, dirnames, filenames in singles:
        if time.monotonic() - started > walk_seconds:
            raise ArchiveRefused("took too long to scan; select a smaller folder",
                                 seconds=walk_seconds, entries=len(members))
        # Prune denied dirs, and symlinked dirs. followlinks=False already
        # declines to descend, so the islink clause is redundant - kept because
        # it puts the intent at the point of the decision instead of in a doc.
        # Same prune as listing(), through the same function - two walks with
        # two ideas of what to skip is how the 1.4s bug happened in the first
        # place. The islink clause is extra here: followlinks=False already
        # declines to descend, kept so the intent sits at the decision.
        # relpath from the ROOT, not from walk_root.
        #
        # prune_dirs decides "am I at the top level of this root" from the path
        # it is given, and applies the root's deny_toplevel rules there. Passing
        # a SUBTREE-relative path made the subtree's own first level look like
        # the root's, so archiving `home/projects` pruned every dot-directory
        # directly under projects - files resolve() would happily have served.
        #
        # Worse than the omission: a pruned directory never reaches `skipped`,
        # so it does not appear in SKIPPED.txt either. The archive quietly lacked
        # content while claiming to list everything it left out, which is exactly
        # the failure that note exists to prevent.
        dirnames[:] = [d for d in safepath_prune(root_key,
                                                 os.path.relpath(dirpath, base.root_dir),
                                                 dirnames)
                       if not os.path.islink(os.path.join(dirpath, d))
                       and not any(fnmatch.fnmatchcase(d, p) for p in prune)]
        depth = os.path.relpath(dirpath, walk_root).count(os.sep)
        if depth >= max_depth:
            skip(os.path.relpath(dirpath, walk_root), "deeper than the depth limit")
            dirnames[:] = []
            continue

        for fn in sorted(filenames):
            full = os.path.join(dirpath, fn)
            shown = os.path.relpath(full, walk_root)
            # A symlink to a file INSIDE the root resolves fine, but res.relpath
            # is then the TARGET's path - so the archive would carry two entries
            # with different names for the same bytes, and a duplicate name in a
            # zip is silently overwritten by a naive extractor. Skip all links.
            if os.path.islink(full):
                skip(shown, "symlink")
                continue
            try:
                res = resolve(root_key, os.path.relpath(full, base.root_dir))
            except PathRefused as e:
                skip(shown, str(e))
                continue
            # AN ARCHIVE IS NOT A READ, and this is the one place the two come
            # apart on purpose.
            #
            # [sensitive] in policy.toml decided that a credential file is served
            # and marked rather than hidden: opening ~/stacks/.env in the
            # explorer is a deliberate act by the person who owns it. Putting the
            # same file into a zip is not - it is a side effect of downloading
            # the folder above it, and the result is a file that travels. The
            # bulk path has no moment where anyone looks at what is inside.
            #
            # So the mark that is advisory everywhere else is a REFUSAL here, and
            # it is reported in `skipped` rather than applied silently: an archive
            # that quietly omits things is worse than one that says what it left
            # out, because the omission is discovered by the person restoring it.
            #
            # OFF BY DEFAULT, and that is not timidity. This walk is shared with
            # SEARCH, which is a read: searching the box for a string and being
            # told it does not appear - when it appears in .env - is the walk
            # lying about the filesystem. Only the archive endpoints pass True.
            if for_archive and is_sensitive_name(os.path.basename(res.abspath)):
                skip(shown, "looks like a credential store - excluded from archives")
                continue
            try:
                fd, st = safe_open(res.abspath)
                os.close(fd)
            except PathRefused as e:
                skip(shown, str(e))
                continue
            if st.st_size > max_member:
                skip(shown, f"larger than the {max_member / 1e9:g} GB per-file limit")
                continue
            arc = safe_arcname(prefix, os.path.relpath(res.abspath, walk_root))
            if arc is None:
                skip(shown, "name cannot be represented safely in an archive")
                continue

            total += st.st_size
            if len(members) >= max_entries:
                raise ArchiveRefused(
                    "too many files; select a smaller folder",
                    partial=(members, skipped),
                    entries=len(members), limit=max_entries)
            if total > max_total:
                raise ArchiveRefused(
                    "too large; select a smaller folder",
                    bytes=total, limit=max_total)
            members.append(Member(res=res, size=st.st_size,
                                  mtime=int(st.st_mtime), arcname=arc))

    return members, skipped


# ── the lazy walk: one directory, and a bounded name search ─────────────────
#
# collect() walks a whole subtree, and until 2026-10 it was the only walk this
# module owned - so `/tree` recursed over an entire root to draw a sidebar. The
# measurement that ended that, taken on this box:
#
#   root        files returned   files actually there    ms     JSON
#   stacks      1,262            1,262                   84    272 KB
#   projects    4,000 (capped)   19,273                 399  1,177 KB
#   home        4,000 (capped)   20,612                 433  1,247 KB
#
#   median directory fan-out, every root: 1 entry.  p95: 10-11.
#   fattest directory on the whole box:   923 (projects/.../npm/tarballs).
#
# So ~15,000 files per big root could not be opened, found or linked AT ALL, and
# the price of that was loading 19,273 entries to draw a median of one child. The
# listing cap is gone, and the two functions below REPLACE it rather than raise
# it: a cap is a listing that stops being true at a size nobody chose, while
# these are answers that are complete for the question asked.
#
# WHY THEY LIVE HERE AND NOT IN app.py. collect()'s docstring argues it already:
# listing() doing its own os.walk was "correct, but a PATTERN, and a second
# implementation can copy a pattern incorrectly". That argument is about the
# MODULE and not about the single function - what must not happen is a walk in
# the application layer that forgets the per-entry resolve(). Both of these need
# a shape collect() cannot express (one level; stop at N matches), so they are
# written beside it, out of the same prune_dirs() and the same resolve(), and the
# application calls them instead of walking.


@dataclass(frozen=True)
class Entry:
    """One entry of a directory listing or a name search, already proven safe.

    For list_dir, `res.relpath` is a DIRECT CHILD of the directory asked about -
    see the child test there, which is what makes a lazy tree able to file it
    under the parent the client opened.
    """
    res: Resolved
    size: int
    mtime: int
    is_dir: bool


def resolve_dir(root_key: str, rel: str) -> Resolved:
    """resolve(), plus "and it is really a directory".

    resolve() answers for a PATH rather than for a file, and the containment proof
    it makes - realpath both sides, compare with a trailing separator - is exactly
    the one a directory needs. What it does not do is check the TYPE, which is why
    listing `README.md` as a folder used to reach os.walk and come back empty: a
    folder that renders as empty rather than as refused.

    `rel` may be "" for the root itself. resolve() refuses an empty path, and "."
    is what os.path.relpath calls the root, so that is what it is given.

    THE SYMLINK CLAUSE IS CHECKED ON THE UNRESOLVED NAME, because resolve() has
    already followed it. A symlinked directory inside the root resolves to a legal
    place, and listing it hands back entries whose paths sit under the TARGET -
    which a client building a tree then files under a parent it never asked for.
    Same decision collect() makes when it declines to descend one.
    """
    res = resolve(root_key, rel or ".")
    if not os.path.isdir(res.abspath):
        raise PathRefused("no such folder")
    if rel and os.path.islink(os.path.join(res.root_dir, rel)):
        raise PathRefused("that folder is a symlink; open its target instead")
    return res


def list_dir(root_key: str, rel: str = "") -> tuple[Resolved, list[Entry]]:
    """The DIRECT children of one directory - files AND subdirectories. No cap.

    This is the whole of the lazy tree: a client asks for a folder, gets what is
    immediately inside it, and asks again when somebody opens one of those. There
    is no threshold and no "give me everything" mode, because at a median fan-out
    of one entry the recursive version was loading 19,273 files to draw one row.

    SUBDIRECTORIES ARE RETURNED AS ENTRIES, which the recursive listing never had
    to do - it emitted only files and the client inferred the folders from the
    path separators. A lazy client cannot infer a folder it has not listed, so an
    empty directory would simply not exist, and a directory nobody has opened
    would have nothing to open.

    EVERY ENTRY IS A CHILD OF `rel`. That is a property and not an observation:
    resolve() returns the path a name RESOLVES to, so for a symlink it is the
    target's path elsewhere in the root - and an entry like that, handed to a tree
    builder, is filed under a parent nobody asked about. Symlinks are therefore
    skipped (as collect() skips them, for that reason plus the duplicate-name
    one), and the child test below is a second, cheap proof that nothing else can
    do it either.

    Skipped, never surfaced, exactly as the recursive listing did: a listing is a
    menu, and an entry that cannot be opened is worse than an absent one.
    """
    base = resolve_dir(root_key, rel)
    real = base.root_dir
    here = "" if base.relpath == "." else base.relpath
    try:
        with os.scandir(base.abspath) as it:
            kids = sorted(it, key=lambda e: e.name)
    except OSError as e:
        raise PathRefused("that folder cannot be read") from e

    # prune_dirs decides "am I at the top level of this root" from the path it is
    # given, so it gets the path of the directory BEING LISTED, relative to the
    # root - which is what `here` is. Passing anything else makes a subtree's own
    # first level look like the root's, and that bug already cost a whole class of
    # dot directories inside `projects` once (see the long note in collect()).
    #
    # IT IS THE COST GUARD, NOT THE CONTROL, and that is worth stating here because
    # the recursive walk's version of this line reads as if it were the control: at
    # ONE level the resolve() below refuses every directory prune_dirs would drop,
    # so removing this changes nothing a caller can see. (Proved by trying: the
    # mutant that removes it is not caught by anything, because there is nothing to
    # catch. scripts/checks/mutants.sh therefore has no row for it.) It stays
    # because prune_dirs' whole reason for existing is that one function answers
    # "where may a walk look" for every walk in this module, and because a listing
    # that resolved 923 entries to discard half of them would be paying the 1.4s bug
    # again in miniature.
    dirnames = [e.name for e in kids if e.is_dir(follow_symlinks=False)]
    keep = set(prune_dirs(root_key, here or ".", dirnames))

    out: list[Entry] = []
    for e in kids:
        is_dir = e.is_dir(follow_symlinks=False)
        if is_dir and e.name not in keep:
            continue
        if e.is_symlink():
            continue
        # THE CONTROL. prune_dirs filters DIRECTORIES, so a top-level dot FILE walks
        # straight past it and only this refuses it - which is not hypothetical:
        # .bash_history was being served the first time the `home` root was
        # surveyed, past a dot-DIRECTORY-only rule.
        try:
            res = resolve(root_key, os.path.relpath(e.path, real))
        except PathRefused:
            continue
        # The child test: whatever resolve() allowed, this listing only ever
        # describes names directly inside the folder it was asked about, which is
        # what lets a client file each row under the parent it opened.
        #
        # BELT AND BRACES, honestly: the symlink skip above is what makes it
        # unreachable today, since a symlink is the only entry whose resolved path
        # can sit somewhere else. It is here as the invariant stated at the point
        # that depends on it, and it has no mutant row for the same reason the
        # prune above does not - nothing can observe its removal.
        if os.path.dirname(res.relpath).strip("/") != here:
            continue
        try:
            st = os.stat(res.abspath)
        except OSError:
            continue
        out.append(Entry(res=res, size=st.st_size, mtime=int(st.st_mtime),
                         is_dir=is_dir))
    return base, out


# A name search is bounded by MATCHES, never by files visited, and the bound is
# reported. That is the difference between this and the listing cap it replaces:
# a capped listing stops being true at a size nobody chose, while a search that
# stops at 500 hits has still SEEN the whole tree and says so.
FIND_MAX_HITS = 500
# The document index is a second consumer with a different shape - it is the
# candidate set wikilink resolution and the reader's library are built from, so a
# cap here is a note that cannot be reached by name. Higher, and still reported.
# Measured: the largest root on this box holds 3,340 prose files.
FIND_MAX_DOCS = 8_000
FIND_SECONDS = 10.0


def find(root_key: str, rel: str = "", *,
         match: Callable[[str], bool] | None = None,
         suffixes: tuple[str, ...] = (),
         limit: int = FIND_MAX_HITS,
         walk_seconds: float = FIND_SECONDS) -> tuple[list[Entry], int, dict | None]:
    """Files under a subtree whose NAME matches. Bounded, and it says when it was.

    Returns (hits, scanned, stopped). `stopped` is None when the walk ran to the
    end, which is the ordinary case here: 19,273 files in 0.12s, measured, because
    nothing in this function opens a file.

    WHY resolve() RUNS ONLY ON CANDIDATES, and why that takes nothing away. What
    this returns is a SUBSET of what collect() returns over the same subtree: same
    prune_dirs at every level, same refusal to descend or follow a symlink, same
    resolve() on every path that comes out. The only difference is that a file
    whose name cannot match is never resolved - and a path that is never returned
    cannot be widened by not checking it.

    What it buys is the reason this exists rather than a filter over collect():
    resolve() costs a realpath plus a walk up the tree looking for .git, and
    paying that 19,273 times took 2.09s where this takes 0.12s. Measured both
    ways, on `projects`.
    """
    base = resolve_dir(root_key, rel)
    real = base.root_dir
    hits: list[Entry] = []
    scanned = 0
    stopped: dict | None = None
    started = time.monotonic()

    for dirpath, dirnames, filenames in os.walk(base.abspath, followlinks=False):
        if time.monotonic() - started > walk_seconds:
            stopped = {"reason": "took too long", "seconds": walk_seconds,
                       "scanned": scanned}
            break
        # Pruned in place, through prune_dirs, at EVERY level - so the walk never
        # looks where resolve() would refuse. followlinks=False already declines
        # to descend a link; the islink clause keeps the intent at the decision,
        # as collect() does.
        dirnames[:] = [d for d in prune_dirs(root_key,
                                             os.path.relpath(dirpath, real),
                                             dirnames)
                       if not os.path.islink(os.path.join(dirpath, d))]
        for fn in sorted(filenames):
            scanned += 1
            low = fn.lower()
            if suffixes and not low.endswith(suffixes):
                continue
            if match is not None and not match(low):
                continue
            full = os.path.join(dirpath, fn)
            # A symlink resolves to its TARGET's path, so following one returns
            # the same bytes under a second name - and the target is already in
            # this walk under its own. Skipped, like collect() does.
            if os.path.islink(full):
                continue
            try:
                res = resolve(root_key, os.path.relpath(full, real))
            except PathRefused:
                continue
            try:
                st = os.stat(res.abspath)
            except OSError:
                continue
            hits.append(Entry(res=res, size=st.st_size, mtime=int(st.st_mtime),
                              is_dir=False))
            if len(hits) >= limit:
                stopped = {"reason": "too many matches", "limit": limit,
                           "scanned": scanned}
                break
        if stopped:
            break
    return hits, scanned, stopped
