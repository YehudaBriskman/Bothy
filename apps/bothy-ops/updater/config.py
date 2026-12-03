"""Where everything is. One object, so a test can point ALL of it somewhere else.

Every default is the live box's; the end-to-end test (checks/e2e_updater.py)
builds a Config whose repo, catalog, state, backups and textfile directories
are all temporary, and whose components are a throwaway compose project. There
is no environment variable that swaps the canaries or the catalog in the
systemd unit: what the unit runs is what is written here.
"""

from __future__ import annotations

import os
from dataclasses import dataclass, field

from . import CODE, INSTALLED, REPO, layout as _layout


def _state_root() -> str:
    return os.environ.get("STATE_ROOT") or os.path.expanduser("~/.local/state")


def _updates_state() -> str:
    # An installed box's bothy-ops mounts <stack>/bothy-ops/state/updates (the
    # generated compose file), so its host.env names that directory; a checkout
    # box sets nothing and keeps $STATE_ROOT/bothy/updates.
    return os.environ.get("BOTHY_UPDATES_STATE") or os.path.join(_state_root(), "bothy", "updates")


def _backup_root() -> str:
    return os.environ.get("BACKUP_ROOT") or os.path.expanduser("~/backups")


def _lib_root() -> str:
    return os.environ.get("BOTHY_UPDATER_LIB") or os.path.expanduser("~/.local/lib/bothy-updater")


# BothyBox's own three, in the order an update brings them up (docs/plans/updates.md
# §6): bothy-web LAST, so the page showing the progress stays up the longest.
OWN_SERVICES = ("bothy-files", "bothy-ops", "bothy-web")


@dataclass
class Config:
    repo: str = REPO
    catalog: str = ""                   # default: <repo>/apps/bothy-ops/updates.toml
    state: str = ""                     # default: $BOTHY_UPDATES_STATE, else $STATE_ROOT/bothy/updates
    backups: str = ""                   # default: $BACKUP_ROOT
    textfile: str | None = ""           # default: $STATE_ROOT/bothy/textfile; None = no metrics
    # Borrowed with `docker run --rm` for the canaries, exactly as
    # scripts/lib/backup-lib.sh borrows it (BK_HELPER_IMAGE): it joins the target
    # container's network namespace, so a canary needs no published port and the
    # target image needs no curl.
    helper_image: str = os.environ.get("BK_HELPER_IMAGE", "python:3.13-alpine")
    backup_max_age: int = 24 * 3600
    keep_snapshots: int = 3
    apply_timeout: int = 900
    # A GROUP's one `docker compose up` recreates several services, each with its
    # own `--wait` (Loki alone costs ~15 s of ring delay before /ready), so it gets
    # its own budget: a timeout mid-recreate would abort the apply and roll the
    # whole group back for a reason that was only the clock.
    group_apply_timeout: int = 1800
    verify_timeout: int = 180
    min_free_bytes: int = 1 << 30
    max_jobs_per_run: int = 10
    # The lock policy's unlocked [config_reasons] categories (updater/lockpolicy.py).
    # None = read the settings store over its socket; a set = tests only.
    unlocked: frozenset | None = None
    # Extra canaries by component id - the tests' throwaway components only.
    canaries: dict = field(default_factory=dict)
    # Extra per-component words for a plan (downtime, signed out) - tests only.
    specifics: dict = field(default_factory=dict)

    # ── own code (class own-code, component `bothy`; build step 6) ──────────────
    # Where the updater is installed: <lib>/<sha>/ and a `current` symlink.
    lib: str = ""
    # The compose file that builds BothyBox's images, repo-relative.
    own_compose: str = "apps/bothy/compose.yml"
    # service -> container name, and service -> image repository (`<repo>:<sha>`).
    # The same names on the box; a throwaway project's in the end-to-end test.
    own_containers: dict = field(default_factory=dict)
    own_images: dict = field(default_factory=dict)
    # The rollback timer: armed before the checkout moves, fires unless verify
    # disarms it. 10 minutes on the box; seconds in the test.
    own_rollback_after: int = 600
    own_apply_timeout: int = 420          # per service: `just up-apps <svc>`, --wait included
    own_build_timeout: int = 1800         # npm ci + vite build, from a cold cache
    # The edge's catch-all, as a browser reaches it. None: skip it (no Traefik - tests).
    own_edge_url: str | None = "http://127.0.0.1/"
    # Health endpoints read in each container's network namespace: svc -> (url, regex).
    own_health: dict = field(default_factory=lambda: {
        "bothy-files": ("http://127.0.0.1:8099/healthz", r'"ok"\s*:\s*true'),
        "bothy-ops": ("http://127.0.0.1:8097/healthz", r'"ok"\s*:\s*true'),
    })
    # bothy-web's nginx listens on 8080 (it runs unprivileged: apps/bothy-web/
    # Dockerfile). This is the port verify probes INSIDE the container, not the
    # edge's :80 - own_edge_url above is that one.
    own_web_port: int = 8080
    # `git fetch` while planning. Off only where there is no origin to ask.
    own_fetch: bool = True
    # CI's verdict on a sha: a callable(repo, sha) -> {green, via, detail, runs}.
    # None: the GitHub API (through `gh` when it is logged in, else unauthenticated).
    own_checks: object = None
    github_api: str = "https://api.github.com"
    # Tests only - there is no environment variable for it: "fail" makes verify
    # fail, "hang" makes verify sleep past the rollback timer.
    own_force_verify: str | None = None

    # ── the installed layout (updater/release.py, #538) ─────────────────────────
    # "checkout" or "installed"; default: BOTHY_LAYOUT (updater/layout.py).
    layout: str = ""
    # <root> of `bothy install` (receipt.json, previous/, host/); default BOTHY_INSTALL_ROOT.
    install_root: str = ""
    # The `bothy` binary that runs `bothy update`; default BOTHY_BIN, else `bothy` on PATH.
    bothy_bin: str = ""
    # One `bothy update`, download to verify. The rollback timer is armed for this
    # plus own_rollback_after, and re-armed while the update is still running.
    release_timeout: int = 3600
    # Tests only - no environment variable. release_runner(argv, log_path, timeout,
    # unit) -> exit code replaces `systemd-run --user --wait`; release_check(cfg)
    # -> dict replaces `bothy --json update --check`; release_arm False writes the
    # armed file but starts no systemd timer.
    release_runner: object = None
    release_check: object = None
    release_arm: bool = True

    # ── cluster add-ons (class cluster; build step 8) ───────────────────────────
    # The OPERATOR's kubeconfig (None: kubectl's own default, ~/.kube/config) and
    # always an explicit context - never bothy-ops' namespaced token (SECURITY.md
    # rule 6). The plan refuses a service-account identity outright.
    kube_context: str = os.environ.get("KUBE_CONTEXT", "thales-scc")
    kubeconfig: str | None = None
    # The `cluster` label alloy.yaml stamps on every stream it ships to Loki.
    kube_cluster_label: str = "thales-scc"
    # Where the cluster canaries read the box's side: VictoriaMetrics' `up` and
    # Loki's fresh lines, from inside those containers (canaries.probe).
    vm_container: str = "victoriametrics"
    loki_container: str = "loki"
    cluster_timeout: int = 600           # the narrow `just k8s-monitoring <part>` (helm --wait, rollout)
    cluster_verify_timeout: int = 240    # a scrape interval or two, and alloy's first push

    # ── the Postgres major (class database, plan kind postgres-major; step 8) ───
    # The containers that write to Postgres and are stopped before the dump, and
    # the recipe that brings Keycloak and oauth2-proxy back after the switch.
    # postgres-exporter comes back with the switch itself (`just up-data`).
    pg_stop: tuple = ("keycloak", "oauth2-proxy", "postgres-exporter")
    pg_start: tuple = ("up-auth",)
    # Keycloak's container: its step-5 canaries verify the move (component `keycloak`).
    pg_keycloak: str = "keycloak"
    pg_ready_timeout: int = 180
    pg_restore_timeout: int = 3600
    # Tests only - no environment variable: "compare" fails the row-count
    # comparison (before the switch), "verify" fails the last step (after it).
    pg_force_fail: str | None = None

    def __post_init__(self) -> None:
        self.repo = os.path.realpath(self.repo)
        self.catalog = self.catalog or os.path.join(self.repo, "apps", "bothy-ops", "updates.toml")
        self.state = self.state or _updates_state()
        self.layout = self.layout or _layout.current()
        self.install_root = self.install_root or os.environ.get("BOTHY_INSTALL_ROOT", "")
        self.bothy_bin = self.bothy_bin or os.environ.get("BOTHY_BIN", "")
        self.backups = self.backups or _backup_root()
        self.lib = self.lib or _lib_root()
        self.own_containers = {s: self.own_containers.get(s, s) for s in OWN_SERVICES}
        self.own_images = {s: self.own_images.get(s, s) for s in OWN_SERVICES}
        if self.textfile == "":
            self.textfile = os.path.join(_state_root(), "bothy", "textfile")

    # ── the state directory: what bothy-ops sees (read-only) and writes (spool) ──
    @property
    def available(self) -> str:
        return os.path.join(self.state, "available.json")

    @property
    def spool(self) -> str:
        return os.path.join(self.state, "spool")

    @property
    def plans(self) -> str:
        return os.path.join(self.state, "plans")

    @property
    def groups(self) -> str:
        """One plan per `apply` recipe with two or more components to apply at once
        (updater/groups.py), keyed by the recipe. Beside plans/, written by the same
        discovery run, read by bothy-ops through the same read-only mount."""
        return os.path.join(self.state, "groups")

    @property
    def configs(self) -> str:
        """One file per image component: every environment key of its pinned
        services, each either editable (with its plan and its bounded pattern) or
        carrying the [config_reasons] sentence that says why it is not
        (updater/configvalue.py). Beside plans/ and groups/, written by the same
        discovery run, read by bothy-ops through the same read-only mount and
        never written by it."""
        return os.path.join(self.state, "configs")

    @property
    def status_file(self) -> str:
        return os.path.join(self.state, "status.json")

    @property
    def history_file(self) -> str:
        return os.path.join(self.state, "history.jsonl")

    @property
    def audit_file(self) -> str:
        # On the HOST, in a directory bothy-ops mounts read-only - not in
        # apps/bothy-ops/audit, which bothy-ops can write. The executor's record
        # of what it did must not be editable by the process that asked.
        return os.path.join(self.state, "audit.log")

    @property
    def lock_file(self) -> str:
        return os.path.join(self.state, ".updater.lock")

    @property
    def snapshots(self) -> str:
        return os.path.join(self.backups, "pre-update")

    @property
    def installed(self) -> bool:
        return self.layout == _layout.INSTALLED

    @property
    def receipt_file(self) -> str:
        return os.path.join(self.install_root, "receipt.json") if self.install_root else ""

    @property
    def own_dir(self) -> str:
        """Own-code jobs' files: the armed rollback, its result, the CI cache."""
        return os.path.join(self.state, "own")

    @property
    def updater_file(self) -> str:
        """Which updater copy is installed and which is staged - bothy-ops reads it."""
        return os.path.join(self.state, "updater.json")

    @staticmethod
    def script(name: str) -> str:
        # The scripts are CODE, so they come from the checkout this package was
        # loaded from - not from `repo`, which is the tree being deployed (and a
        # temporary one in the tests). An INSTALLED copy carries no scripts/
        # (updater/install.py copies the Python only), so it uses the checkout it
        # was installed from, whose scripts/lib/env.sh finds that checkout's .env.
        return os.path.join(REPO if INSTALLED else CODE, "scripts", name)
