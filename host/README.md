# host/ - the configuration that is not in a container

Everything else in this repository describes containers. None of it is any use on
a fresh machine without the host-level configuration below, which lives in `/etc`,
in the Windows registry, and in Task Scheduler - none of which git sees.

**These are copies, not the live files.** Nothing reads them at runtime. They exist
so the box can be rebuilt, and so a change to host state leaves a diff behind
instead of vanishing. After editing a real file, copy it back here.

## What each file is, and why it matters

| Copy | Real location | Why it exists |
|---|---|---|
| `dnsmasq/dev.conf` | `/etc/dnsmasq.d/dev.conf` | Wildcard `*.<base-domain>` → this box's tailnet IP. **The name layer was DELETED on 2026-08-12, not parked** - zero `Host()` rules remain in Traefik's router table and access is pure IP:port, so restoring names is a rebuild, not a switch. **dnsmasq itself still runs and still matters** as the box's own resolver: `domain-needed` is what keeps bare dotless hostnames from hanging. See below. |
| `docker/daemon.json` | `/etc/docker/daemon.json` | **Log rotation (10m × 3)** - the reason to copy this file. It also carries `metrics-addr` on :9323, which is now OPTIONAL: the `docker-daemon` scrape job was removed from `monitoring/prometheus.yml` on 2026-08-19 because nothing in the repo read an `engine_daemon_*` series, so the setting exposes an endpoint that Prometheus no longer asks for. Keep it only if you intend to restore that job. |
| `wsl/wsl.conf` | `/etc/wsl.conf` (in the distro) | `systemd=true` - the reason `docker.service` can be enabled and every stack comes up with the distro. Also `generateResolvConf=false`. |
| `wsl/wslconfig` | `C:\Users\devssh\.wslconfig` | Memory, CPU and nested virtualisation for the WSL VM. |
| `wsl/resolv.conf` | `/etc/resolv.conf` | Points the box at its own dnsmasq. Held with `chattr +i` - see below. |
| `systemd/stacks-backup.*` | `/etc/systemd/system/` | The nightly backup timer at 03:00. |
| `systemd/bothy-inventory.*` | `/etc/systemd/system/` | Every five minutes, `apps/bothy-ops/inventory.py` writes the credential and backup METADATA that Settings serves (names, modes, ages, sizes - never a value). Without it those two pages say the inventory is stale. `just admin-inventory` runs it by hand. |
| `systemd/bothy-updater.{path,service}` | `/etc/systemd/system/` | The host update executor (`apps/bothy-ops/updater`, build step 4). The path unit watches `~/.local/state/bothy/updates/spool/` - the one directory bothy-ops may write - and the oneshot service drains it under a global lock: re-validate the request against `updates.toml` and a plan it recomputes itself, pre-flight, snapshot to `~/backups/pre-update/`, pull, `just up-<group>`, canaries on response bodies, automatic rollback. It deploys ONLY what the checked-out `main` pins. Enable the **path** unit, not the service: `systemctl enable --now bothy-updater.path`. `just update-status` shows what it did. |
| `systemd/bothy-updater-auto.{timer,service}` | `/etc/systemd/system/` | The automatic channel (`apps/bothy-ops/updater/auto.py`, build step 7). At 03:30, `Persistent=false` (a missed night is skipped, never caught up): inside the `[policy]` window, after tonight's `stacks-backup.service` succeeded, it picks at most ONE `auto` component with a deployable **patch** plan that is not paused and whose container and canaries are green, and writes one request into the spool with the actor `auto` - the executor above runs it unchanged. A rollback or failure pauses auto for that component until an operator clears it (Settings > Updates, or `just update-unpause <component>`). Needs `bothy-updater.path` enabled. Enable the **timer**: `systemctl enable --now bothy-updater-auto.timer`. `just update-auto --dry-run` says what tonight would do. |
| `systemd/bothy-updates-discover.*` | `/etc/systemd/system/` | Every six hours, `apps/bothy-ops/discover_updates.py` compares every pin in `apps/bothy-ops/updates.toml` with the registries, GitHub releases and the helm index, and with what is running - READ-ONLY, it pulls nothing. Writes what Settings > Updates serves (`~/.local/state/bothy/updates/available.json`) and `bothy_update_available{component,level}` for node-exporter's textfile collector. `just updates-discover` runs it by hand. |
| `systemd/wsl-fix-mtu.service`<br>`wsl/sbin/wsl-fix-mtu` | `/etc/systemd/system/`<br>`/usr/local/sbin/` | **Sets eth0's MTU to 1500 at every boot, and the tunnel depends on it.** WSL copies the *smallest* MTU among the Windows host's adapters onto eth0 - Windows' Tailscale adapter is 1280, so eth0 lands on 1280 with no room for WireGuard's ~60 B on top of tailscale0's own 1280. Every full-size packet is then dropped in silence: pages answer `200` with **zero bytes** and Keycloak never answers at all. Enabled; disable it and the box goes half-reachable again after the next WSL restart. See [docs/kb/incidents/2026-08-30](../docs/kb/incidents/2026-08-30-wsl-eth0-mtu-1280.md). |
| `systemd/minikube.service` | `/etc/systemd/system/` | Started minikube with the distro. **Stopped and disabled 2026-08-12** - the unit is installed but not enabled, and the cluster itself was deleted. See below. |
| `windows/DevBox-WSL-Keepalive.xml` | Windows Task Scheduler | **The most important file here.** See below. |

## An installed box: `bothy host` (#537)

The `systemd/` files above are this CHECKOUT box's units: they point into the
checkout and stay valid until the cutover (#542). An installed box (the `bothy`
binary, no checkout) gets its units from `bothy host install` instead (or
`bothy install --host`, which runs it after a complete install, #563):

- The code they run is the release asset `bothy-host_<version>.tar.gz` (exactly
  [`asset.list`](asset.list), built by `scripts/build-host.sh`, listed in the
  release's `checksums.txt` and attested), unpacked to `<root>/host/<version>/`.
  `<root>/host/current` points at it; `bothy update` switches it with the stack,
  keeps `previous`, and switches back on a rollback.
- The units are templates inside the binary (`cli/internal/install/hostunits/`),
  rendered with the install root, the state root and the user. Core
  (`bothy-backup`, `bothy-collector`) are USER units, enabled with
  `systemctl --user` - no root. Opt-in groups (`--with`): `updater` (the
  release, through `bothy update`: see below), `cluster` (`bothy-minikube.service`,
  `--cluster-profile NAME`, plus the user units `bothy-cluster-auth.{service,timer}`),
  `windows-host` (`bothy-wsl-fix-mtu.service`).
- `bothy-cluster-auth` is the host half of the stack's `cluster` module (#561):
  hourly, as you and with your kubeconfig's context `NAME`, it runs
  `scripts/cluster-auth.sh`, which applies the cluster's accounts and
  kube-state-metrics and writes each token into the stack directory that mounts
  it (`victoriametrics/kube-auth`, `headlamp/kube`, `bothy-ops/kube`,
  `alloy/kube-logs`), plus the collector's own kubeconfig. No container ever
  holds that identity. bothy-ops' account is bound only in the module's
  `--cluster-namespaces` (#576); without that input it is skipped. Pod logs:
  once the reader's token exists it copies `kubernetes.alloy` beside the stack's
  Alloy config and reloads Alloy. The module itself is
  `bothy module add cluster --cluster-network NET --cluster-address ADDR
  [--cluster-namespaces NS,...]`.
- The cluster's memory is yours, not the stack's: the `cluster` module runs
  nothing and declares none. A cluster that is already running when `bothy
  install` measures free memory is memory the gate sees as used - on an 8 GB
  machine, full does not fit beside a running minikube. Install first and start
  the cluster afterwards, or use a bigger machine.
- bothy never runs sudo. For the two system units it writes the file under
  `<root>/host/units/` and prints `sudo install ... /etc/systemd/system/` and
  `sudo systemctl enable --now`. A copy, not `systemctl link`: a linked file
  stays where the user can edit what root runs.
- `bothy host status` shows each unit (missing, stale, enabled, active) and
  exits non-zero when something needs `bothy host install`; `bothy host remove`
  takes the units away and keeps the code and every backup. `bothy uninstall
  --purge` takes the user units away too; a plain `bothy uninstall` disables and
  stops them and keeps their files (#574), and a reinstall (`bothy install`, which
  implies `--host` once `host/host.json` exists) enables them again. Both remove only a unit whose first
  line is bothy's marker naming THIS install root: a unit somebody else wrote,
  or one written for another root, is kept and named.
- `scripts/backup.sh` reads `<root>/host/host.env` (`BOTHY_LAYOUT=installed`)
  and backs up what the modules declare (`<root>/host/backup.tsv`, from
  stack.json `backup`). `bothy update`, `module add|remove` and `mode set`
  rewrite it (and the set recorded in `host.json`) for the new module set. The
  notes folder `files` serves is a declared dir (`bothy-files/notes`, in the
  state archive); the checkout's `notes` set (`$NOTES_ROOT`) is taken only when
  `NOTES_ROOT` is set (#570).
- The `updater` group (#538) reads the same `host.env`. `BOTHY_LAYOUT=installed`
  switches it to the release source (`apps/bothy-ops/updater/release.py`):
  discovery asks `bothy --json update --check` instead of git and the
  registries; the Bothy row's plan is "receipt release -> newest release"; every
  other component is refused as following the release. An Update click runs
  `bothy update --to <tag>` in its own transient user unit, with a watch timer
  around it, and records what the receipt says afterwards (succeeded,
  rolled back by `bothy update` itself, aborted, or interrupted). No code path
  runs git there: `hostio.run` refuses it. The spool and state are where the
  generated compose file mounts them into bothy-ops
  (`<root>/stack/bothy-ops/state/updates`, `BOTHY_UPDATES_STATE`), and the
  binary is `BOTHY_BIN`. The night job reads `bothy-backup.service` (a user
  unit) and a fresh state archive, and applies nothing on its own: no release
  marks a component `auto` yet, and Bothy itself is never automatic.

## dnsmasq stays, even though the names are gone

The name layer was **deleted** on 2026-08-12 - not parked, not dormant.
The tailnet split-DNS route had already been removed on 2026-08-08; four days
later the Traefik `Host()` routers it fed were deleted too, leaving zero `Host()`
rules on the box. Bringing names back therefore means re-adding the split-DNS
route **and** re-declaring a router for every service, i.e. a rebuild rather than
a switch. The `address=/test/` line in this file is harmless and stays, but it
only makes `.test` resolve **on this box and nowhere else**, and a name that
resolves still routes nothing.

**Do not disable dnsmasq.** It is the box's own resolver, and its remaining
load-bearing setting is `domain-needed`:

> Without it, a dotless name that leaks out of a container into a host process
> (`tempo`, `redis`, any bare compose service name) is forwarded upstream to a
> resolver that drops it silently instead of answering NXDOMAIN. Each lookup then
> hangs about 40 seconds - and because `getaddrinfo` runs on libuv's four-thread
> pool, a handful of them starve *every other lookup in the process*. That
> presents as unrelated database timeouts, which is an expensive way to learn
> about DNS.

The second reason to keep it is in [resolv.conf is immutable on
purpose](#resolvconf-is-immutable-on-purpose) below: dnsmasq answers AAAA for
`.test` with an immediate NODATA, while the upstream Windows resolver never
replies at all.

> The header comment inside `dnsmasq/dev.conf` still says "DORMANT NOTE
> (2026-08-08) … re-add the split-DNS route to bring names back; nothing here
> needs to change for that." **That is now wrong** - the routers it assumed
> still existed were deleted on 2026-08-12. This table row is the current
> statement; treat the file's own header as history.

## minikube is stopped, disabled and deleted (2026-08-12)

`minikube.service` is still installed, but it is **disabled** - minikube no
longer starts with the distro, and `just up` never touched it either way.

It was retired because it was measured doing nothing: `kubectl get pods -A`
showed only `kube-system`, the only Service in the cluster was the default
`kubernetes` ClusterIP, and nothing had ever been deployed to it - yet it had
been up 27 days holding **1,046 MB**, the largest single consumer of the box's
4,678 MB of container memory.

**The cluster was deleted** with `minikube delete`. `minikube profile list`
reports no profile at all. Restoring it is therefore a *recreate*, not a resume:

    minikube start                          # builds a NEW cluster, empty
    sudo systemctl enable --now minikube    # start-with-the-distro again

Nothing was lost, because nothing had ever been deployed - that was the whole
finding. If anything is ever deployed to it, revisit this: stopping is
reversible, deleting is not.

`just doctor` reports minikube's absence as a third state, `dim`, meaning
deliberately switched off rather than broken. Without that, every retirement
reads as a fault and the health report cries wolf until nobody reads it.

## What else went with it, 2026-08-12

Not host configuration, but the same day's work and the reason the box's numbers
moved. All three were **measured** idle before removal, not assumed:

| Retired | Evidence | Reclaimed |
|---|---|---|
| Kafka + Kafka-UI + Kafka-exporter | Zero topics | ~1,150 MB |
| Redis + Redis-exporter | Zero keys | ~30 MB |
| minikube | Zero non-system pods over 27 days | 1,046 MB |

Container memory went **4,678 MB → ~2,300 MB**; running containers **27 → 21**.
The compose files are kept so `just down` still cleans up an older deployment;
the volumes and images were deleted afterwards. Postgres is untouched and busier
than before - Keycloak's database now lives in it. Its superuser password was
rotated the same day, having still been the placeholder published in
`.env.example`.

Full detail, including what broke *after* the containers stopped, is in
[../README.md](../README.md#what-was-retired-2026-08-12).

## The keepalive task

WSL2 destroys the VM 60 seconds after the last Windows-side client disconnects.
An SSH session counts as such a client, which is why this box appeared to work
only while somebody was connected and died shortly after they left - taking
docker, every container, and the Tailscale node with it.

The task holds `wsl -u root -e sleep infinity` open forever. It runs as `devssh`
with a stored password so it fires at boot with nobody logged in, and its
execution time limit is disabled so Task Scheduler does not kill it after the
default three days.

    schtasks /create /TN "DevBox-WSL-Keepalive" /XML host\windows\DevBox-WSL-Keepalive.xml /RU devssh /RP *

Nothing in this repository can substitute for it: `restart: unless-stopped` is
inert if the docker daemon never starts, and the daemon lives inside the distro
this task keeps alive.

## resolv.conf is immutable on purpose

WSL rewrites `/etc/resolv.conf` whenever Windows' DNS configuration changes -
connecting the Windows Tailscale client is enough to trigger it - and
`generateResolvConf=false` only takes effect at the next boot. A running distro
therefore needs `chattr +i` to hold the file. It is also a real file rather than
the `resolvconf` symlink into tmpfs, because the immutable bit cannot be set on
tmpfs.

    sudo chattr -i /etc/resolv.conf   # to edit
    sudo chattr +i /etc/resolv.conf   # when done

Pointing at dnsmasq is not only about `.test` resolving locally. dnsmasq answers
AAAA for `.test` with an immediate NODATA, while the upstream Windows resolver
never replies at all. That difference is what makes a plain `curl http://x.test`
hang until timeout while `curl -4 http://x.test` succeeds instantly.

## Traefik's dynamic mount goes stale on `git checkout`

Not a file, but it belongs with the other traps. A bind mount pins the host inode
at container-creation time, and `git checkout` deletes and recreates directories
rather than editing them in place. After any branch switch Traefik keeps reading
an orphaned, empty copy of `edge/dynamic` and silently serves its last in-memory
config - so `--providers.file.watch=true` stops meaning anything.

    docker compose -f edge/compose.yml up -d --force-recreate
