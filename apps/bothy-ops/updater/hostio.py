"""The only place this package starts a process or writes a file.

Every command is an argv LIST. Nothing here builds a shell string, and nothing
from a request reaches an argv except through a catalog lookup (a component id
selects a pin; the pin's file, service, image and recipe come from files on the
host). `run()` refuses anything that is not a list of str, so a later edit cannot
slip a string through by accident.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import stat
import subprocess
import tempfile
import time

_DIGEST = re.compile(r"sha256:[a-f0-9]{64}")


class HostError(Exception):
    """A command or file operation failed. The message is written for a person."""


def _layout_installed() -> bool:
    from . import layout
    return layout.installed()


def iso(ts: float | None = None) -> str:
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() if ts is None else ts))


def run(argv: list[str], *, timeout: float = 120, env: dict | None = None, cwd: str | None = None,
        stdin: str | None = None) -> tuple[int, str, str]:
    if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv):
        raise TypeError("run() takes an argv list of str - never a shell string")
    if os.path.basename(argv[0]) == "git" and _layout_installed():
        # An installed box has no checkout (updater/layout.py): every git call
        # here would be a code path that forgot that. Refused, never run.
        return 127, "", "git is never run on an installed box (BOTHY_LAYOUT=installed): there is no checkout"
    try:
        p = subprocess.run(argv, capture_output=True, text=True, timeout=timeout, env=env, cwd=cwd,
                           input=stdin if stdin is not None else "", check=False)
    except subprocess.TimeoutExpired:
        return 124, "", f"{argv[0]} timed out after {int(timeout)}s"
    except OSError as e:
        return 127, "", f"{argv[0]}: {e}"
    return p.returncode, p.stdout, p.stderr


def run_io(argv: list[str], *, stdin_path: str | None = None, stdout_path: str | None = None,
           timeout: float = 900, env: dict | None = None, stderr_path: str | None = None) -> tuple[int, str]:
    """run() for BYTES: stdin from a file and/or stdout into a NEW file (0600).

    A pg_dump -Fc or a tar stream is binary, which run()'s text pipes would
    corrupt. The output file is created O_EXCL - a snapshot never overwrites -
    and removed again if the command fails. Returns (rc, stderr tail). With
    `stderr_path`, ALL of stderr also goes to that new file (0600) - a restore
    whose every error line must be read, not just the last 400 characters.
    """
    if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv):
        raise TypeError("run_io() takes an argv list of str - never a shell string")
    fin = fout = ferr = None
    try:
        fin = open(stdin_path, "rb") if stdin_path else subprocess.DEVNULL
        if stdout_path:
            fout = os.fdopen(os.open(stdout_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600), "wb")
        if stderr_path:
            ferr = os.fdopen(os.open(stderr_path, os.O_RDWR | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600), "w+b")
        p = subprocess.run(argv, stdin=fin, stdout=fout if fout else subprocess.DEVNULL,
                           stderr=ferr if ferr else subprocess.PIPE, timeout=timeout, env=env, check=False)
        if ferr:
            ferr.seek(0, os.SEEK_END)
            ferr.seek(max(0, ferr.tell() - 4096))
            rc, err = p.returncode, ferr.read().decode(errors="replace")
        else:
            rc, err = p.returncode, p.stderr.decode(errors="replace")
    except subprocess.TimeoutExpired:
        rc, err = 124, f"{argv[0]} timed out after {int(timeout)}s"
    except OSError as e:
        rc, err = 127, f"{argv[0]}: {e}"
    finally:
        if fin not in (None, subprocess.DEVNULL):
            fin.close()
        if fout:
            fout.close()
        if ferr:
            ferr.close()
    if rc != 0 and stdout_path and fout is not None and os.path.exists(stdout_path):
        os.unlink(stdout_path)
    return rc, tail(err, 400)


def tail(text: str, n: int = 400) -> str:
    text = (text or "").strip()
    return text if len(text) <= n else "…" + text[-n:]


# ── files ──────────────────────────────────────────────────────────────────────

def ensure_dir(path: str, mode: int) -> None:
    os.makedirs(path, mode=mode, exist_ok=True)
    os.chmod(path, mode)


def atomic_write(path: str, data: str, mode: int = 0o600) -> None:
    d = os.path.dirname(path)
    fd, tmp = tempfile.mkstemp(dir=d, prefix=".updater.", suffix=".tmp")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise


def write_json(path: str, doc: object, mode: int = 0o600) -> None:
    atomic_write(path, json.dumps(doc, indent=1, sort_keys=True) + "\n", mode)


def append_line(path: str, line: str, mode: int = 0o600) -> None:
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, mode)
    try:
        os.write(fd, (line.rstrip("\n") + "\n").encode("utf-8"))
    finally:
        os.close(fd)


def read_json(path: str, limit: int = 2 * 1024 * 1024) -> object:
    with open(path, encoding="utf-8") as fh:
        text = fh.read(limit + 1)
    if len(text) > limit:
        raise HostError(f"{path} is implausibly large")
    return json.loads(text)


_STORE_LINE = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)='([^'\r\n\x00]*)'")


def _env_lines(path: str) -> list[tuple[str, str]]:
    """(KEY, value) of a .env file, one layer of quotes off. [] when unreadable."""
    try:
        lines = open(path, encoding="utf-8").read().splitlines()
    except OSError:
        return []
    out = []
    for ln in lines:
        if not ln or ln.lstrip().startswith("#") or "=" not in ln:
            continue
        k, v = ln.split("=", 1)
        k = k.strip()
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", k):
            continue
        v = v.strip()
        if len(v) >= 2 and v[0] == v[-1] and v[0] in "'\"":
            v = v[1:-1]
        out.append((k, v))
    return out


def rendered_env(repo: str, env: dict | None = None) -> dict[str, str]:
    """The values set in Settings: $STATE_ROOT/bothy/settings/run/rendered.env,
    KEY='value' lines only. STATE_ROOT as scripts/lib/env-merge.sh resolves it
    (environment, else .env, else ~/.local/state). {} when absent, and when the
    file is not a regular file owned by us and writable by nobody else - the
    shell side ignores such a file too, so a planted one cannot pick a value."""
    env = os.environ if env is None else env
    root = env.get("STATE_ROOT") or ""
    if not root:
        root = next((v for k, v in _env_lines(os.path.join(repo, ".env")) if k == "STATE_ROOT" and v), "")
        home = os.path.expanduser("~")
        for pre in ("~/", "$HOME/", "${HOME}/"):
            if root.startswith(pre):
                root = os.path.join(home, root[len(pre):])
    root = root or os.path.join(os.path.expanduser("~"), ".local", "state")
    path = os.path.join(root, "bothy", "settings", "run", "rendered.env")
    try:
        st = os.lstat(path)
    except OSError:
        return {}
    if not stat.S_ISREG(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o022:
        return {}
    try:
        lines = open(path, encoding="utf-8").read().splitlines()
    except (OSError, UnicodeDecodeError):
        return {}
    out: dict[str, str] = {}
    for ln in lines:
        m = _STORE_LINE.fullmatch(ln)
        if m:
            out.setdefault(m.group(1), m.group(2))
    return out


def dotenv(repo: str) -> dict[str, str]:
    """The environment `just` would give a recipe: ours, then the values set in
    Settings, then the repo's .env - each only where nothing before it set the
    key (the justfile's `set dotenv-command` running scripts/lib/env-merge.sh,
    and scripts/lib/env.sh: the environment wins, then the store, #318). Read,
    never sourced - a value is never executed."""
    env = dict(os.environ)
    for k, v in rendered_env(repo, env).items():
        env.setdefault(k, v)
    for k, v in _env_lines(os.path.join(repo, ".env")):
        env.setdefault(k, v)
    return env


# ── docker (the CLI, on the host - the executor is not behind a socket proxy) ──

def docker_json(argv: list[str], timeout: float = 30) -> list | dict | None:
    rc, out, _ = run(["docker", *argv], timeout=timeout)
    if rc != 0:
        return None
    try:
        return json.loads(out)
    except ValueError:
        return None


def container(name: str) -> dict | None:
    """{name, image, imageId, state, health, labels} of a container, or None."""
    j = docker_json(["inspect", "--type", "container", name])
    if not j:
        return None
    c = j[0]
    st = c.get("State") or {}
    return {
        "name": name,
        "image": (c.get("Config") or {}).get("Image"),
        "imageId": c.get("Image"),
        "state": st.get("Status"),
        "health": (st.get("Health") or {}).get("Status"),
        "labels": (c.get("Config") or {}).get("Labels") or {},
    }


def container_env(name: str) -> dict[str, str] | None:
    """A container's environment as it RUNS (`docker inspect` Config.Env), or None.

    It carries credentials. The one caller (envapply.py) keeps what it reads in
    memory and in a 0600 snapshot file; nothing here logs or returns it elsewhere.
    """
    j = docker_json(["inspect", "--type", "container", name])
    if not j:
        return None
    out: dict[str, str] = {}
    for item in ((j[0].get("Config") or {}).get("Env") or []):
        if isinstance(item, str) and "=" in item:
            k, v = item.split("=", 1)
            out.setdefault(k, v)
    return out


def image(ref: str) -> dict | None:
    """{id, repoDigests, size, labels} of a local image, or None."""
    j = docker_json(["image", "inspect", ref])
    if not j:
        return None
    i = j[0]
    return {"id": i.get("Id"), "repoDigests": i.get("RepoDigests") or [], "size": i.get("Size") or 0,
            "labels": (i.get("Config") or {}).get("Labels") or {}}


def repo_digest(img: dict | None, repository_ref: str) -> str | None:
    """The digest under which `img` was pulled from `repository_ref` (registry/name)."""
    from discover_updates import split_image  # the one parser of image references
    for rd in (img or {}).get("repoDigests", []):
        s = split_image(rd)
        if s["ref"] == repository_ref and s["digest"]:
            return s["digest"]
    return None


def compose_project(repo: str, name: str, pin_file: str, pin_service: str) -> dict:
    """What `docker compose up` over `name`'s project WOULD recreate.

    `{project, files, wd, want, have}`: `want` is `docker compose config --hash
    "*"` (service -> the hash compose would create it with, profile-gated services
    excluded) and `have` is the `com.docker.compose.config-hash` label every
    non-one-off container of the project actually carries. Compose recreates a
    service exactly when the two differ, so `want[s] != have.get(s)` IS "s would
    be recreated or created".

    Read by BOTH halves of the scope rule: executor.compose_scope (one component
    must be the only thing the recipe touches) and groups.py (the union of a
    recipe's members must be). One reader, so the two can never disagree about
    what the project is. Raises HostError.
    """
    c = container(name) or {}
    lab = c.get("labels") or {}
    project = lab.get("com.docker.compose.project")
    files = [f for f in (lab.get("com.docker.compose.project.config_files") or "").split(",") if f]
    wd = lab.get("com.docker.compose.project.working_dir")
    if not project or not files or not wd or lab.get("com.docker.compose.service") != pin_service:
        raise HostError(f"{name} carries no compose labels for service {pin_service}")
    root = repo + os.sep
    if not all(os.path.realpath(f).startswith(root) for f in files):
        raise HostError(f"{name} was created from files outside {repo}")
    if os.path.realpath(os.path.join(repo, pin_file)) not in {os.path.realpath(f) for f in files}:
        raise HostError(f"{name} was not created from {pin_file}")
    argv = ["docker", "compose", "-p", project, "--project-directory", wd]
    for f in files:
        argv += ["-f", f]
    # TWO STEPS, because `config --hash` over the files is not what `up` labels a
    # container with once a service has an `env_file` (compose v5.3.1, 2026-12-01):
    # grafana read as "would be recreated" for ever while `up` left it Running.
    # Rendering first folds the env_file into `environment:` the way `up` does, and
    # hashing THAT gives the label's answer. The rendered text carries `.env`'s
    # secrets: it goes back to compose on stdin and is never written or quoted.
    env = dotenv(repo)
    rc, rendered, err = run([*argv, "config"], env=env, cwd=repo)
    if rc != 0:
        raise HostError(f"`docker compose config` failed for project {project} ({tail(err, 200)})")
    rc, out, err = run(["docker", "compose", "-p", project, "--project-directory", wd, "-f", "-",
                        "config", "--hash", "*"], env=env, cwd=repo, stdin=rendered)
    if rc != 0:
        raise HostError(f"`docker compose config --hash` failed for project {project} ({tail(err, 200)})")
    want = dict(ln.split(None, 1) for ln in out.splitlines() if len(ln.split()) == 2)
    rc, names, _ = run(["docker", "ps", "-a", "--filter", f"label=com.docker.compose.project={project}",
                        "--format", "{{.Names}}"])
    have: dict[str, str] = {}
    for n in names.split():
        o = container(n) or {}
        ol = o.get("labels") or {}
        if ol.get("com.docker.compose.oneoff") == "True":
            continue
        have[ol.get("com.docker.compose.service", "")] = ol.get("com.docker.compose.config-hash", "")
    return {"project": project, "files": files, "wd": wd, "want": want, "have": have}


def free_bytes(path: str) -> int | None:
    p = path
    while p and not os.path.exists(p):
        p = os.path.dirname(p)
    try:
        st = os.statvfs(p or "/")
    except OSError:
        return None
    return st.f_bavail * st.f_frsize


def docker_root() -> str:
    rc, out, _ = run(["docker", "info", "--format", "{{.DockerRootDir}}"], timeout=20)
    return out.strip() if rc == 0 and out.strip().startswith("/") else "/var/lib/docker"


# ── git ───────────────────────────────────────────────────────────────────────
# Read-only for every class but one. The updater never commits. Own code
# (owncode.py) fetches, fast-forwards the checkout to a green release tag, and -
# its rollback only, on a tree pre-flight proved clean - resets it back.

def git(repo: str, *args: str, timeout: float = 20) -> tuple[int, str]:
    rc, out, err = run(["git", "-C", repo, *args], timeout=timeout)
    return rc, (out if rc == 0 else err).strip()


def which(name: str) -> str | None:
    return shutil.which(name)
