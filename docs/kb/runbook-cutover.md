# RUNBOOK - cutover: this box from the checkout (`just`) to the installed `bothy` (`full`)

> **The owner runs this, and approves it before the window.** Nothing here is run by an
> agent against the live box. Every step has a check, the expected output, and the way back.
> Rehearsed end to end on a lab VM shaped like this box, with the real release v0.4.0, on
> 2026-12-04 (#541). The evidence and every number below are from that rehearsal:
> [`docs/plans/thin-bothy/spike-results.md`](../plans/thin-bothy/spike-results.md), section
> "Dress rehearsal of this box's cutover". Plan: #544. This runbook: #542.

**What changes:**
- The stack runs from `~/.local/share/bothy` (the install root), with config and secrets in `~/.config/bothy`.
- It is updated from GitHub releases (`bothy update`, Settings > Updates).
- The host units come from the release's host asset.
- `~/stacks` stops serving: its containers are stopped, those of its `bothy` project are removed (containers only), and its units are disabled.

**What does not change:**
- The data. Postgres (with Keycloak's realm and users), Grafana, VictoriaMetrics, Loki and Alloy are **adopted by volume name**: nothing is copied.
- `.env`'s secrets (imported verbatim; checked by sha256).
- The addresses: `:80`, `:3000`, `:8090` and `:8110`.
- The notes in `~/claude-notes`. They are bound in place: editors write to the same folder, and it is never copied.
- The minikube cluster `thales-scc`.

**What the box loses** (dry-run section "ports"; #589):
- Published ports `5432` (postgres on loopback: `just psql` and the f-postgres MCP server use it), `8428`, `3100`, `9100`, `8082` and `8100`.
- Settings > Users & roles, Credentials, Backups and Audit (not routed in `full`).
- Grafana's three `oci-*` data sources (`monitoring/oci-auth.env` is not carried).
- The backup mirror, unless step 4.4 is done (#588).

**Downtime to expect** (rehearsal, 4 vCPU / 8 GiB guest, images already pulled):

| Step | Whole step | Portal `:80` | Grafana | Keycloak (sign-in) |
|---|---|---|---|---|
| migrate | 74-104 s | 16-17 s down, flapping for up to ~80 s | 26 s | 51-82 s |
| `--back` | 82-91 s | 26-32 s, flapping up to ~110 s | 25-35 s | 53-60 s |
| a failed migrate (auto-restore) | 102-172 s | 24-27 s, flapping up to ~160 s | 26 s | 57-71 s |

The release's own images (4) are pulled **before** anything stops, so a slow network lengthens the run but not the outage.

---

## 0. Decide before the window (owner)

1. **The release.** v0.4.0 is rehearsed, and it needs the two manual steps 1.7 and 4.1 below. A later release that carries #592 (the unreadable-file refusal) and #587 (migrate installs the updater and cluster host groups) removes them. If you take a later release, run the dry run (step 3) and read it against this runbook.
2. **The cluster namespaces.** The checkout's catalog names `thales-dev` and `thales-pre-prod`, but **`thales-dev` does not exist** in `thales-scc` today.
   - With both names: the installed `bothy-cluster-auth` skips bothy-ops' account ("its namespaces are not in this cluster: thales-dev"). The copied token keeps working.
   - With `--cluster-namespaces thales-pre-prod`: it manages the account, and the console's namespace list is `thales-pre-prod` only.
   - The rehearsal's final state used `thales-pre-prod`, and this runbook does too. Change it if `thales-dev` comes back.
3. **What relied on the closed ports:** `5432` (f-postgres MCP, `just psql`), `8428` (anything querying VictoriaMetrics directly; Grafana and the portal still do) and `3100`. Accept the loss, or plan a replacement.
4. **The admin pages** (Settings > Users etc.) are gone in `full` (#589). Accept the loss, or wait.

## 1. Preflight (the day before, and again right before the window)

Run each check; a line that does not match stops the cutover. The commands below use
`BOX_IP=$(grep '^BOX_IP=' ~/stacks/.env | cut -d= -f2-)`.

| # | Check | Command | Expected |
|---|---|---|---|
| 1.1 | Checkout clean, on main | `git -C ~/stacks status --porcelain; git -C ~/stacks rev-parse --abbrev-ref HEAD` | nothing; `main`. **A dirty pin line is a deliberate rollback marker (README rule 13): read it before anything.** migrate refuses a dirty checkout; `--allow-dirty` only after you have read the diff. |
| 1.2 | No updater job pending | `ls ~/.local/state/bothy/updates/spool/; just update-status` | empty spool; no running job |
| 1.3 | Backup fresh and off-box | `just backup` then `ls ~/backups/postgres ~/backups/state | tail -3` and the mirror (`$BOTHY_BACKUP_MIRROR`) | today's files in both places. migrate re-uses a backup younger than 2 h and otherwise runs `just backup` itself. |
| 1.4 | Memory and disk | `free -m; df -h ~` | `available` well above 6.1 GB once the checkout stops (the `full` gate is 6080 MiB; the cluster's memory counts as used); several GB free for 4 images |
| 1.5 | minikube up | `minikube -p thales-scc status; kubectl --context thales-scc get ns` | Running; `thales-pre-prod` listed (and know whether `thales-dev` is, see 0.2) |
| 1.6 | Keycloak's master admin password still equals `DEV_LOGIN_PASSWORD` (#590) | `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8090/realms/master/protocol/openid-connect/token -d grant_type=password -d client_id=admin-cli -d username=admin --data-urlencode "password@"<(grep '^DEV_LOGIN_PASSWORD=' ~/stacks/.env \| cut -d= -f2- \| tr -d '\n')` | `200`. A `401` makes the real run fail at `keycloak-init` after the checkout has stopped (the rehearsal's forced failure: 172 s, auto-restored). Fix the drift first. (`.env` has no `KEYCLOAK_ADMIN_USER`, so the user is `admin`.) |
| 1.7 | The kubelet token is readable by you (#592) | `stat -c '%U %a' ~/stacks/monitoring/kube-auth/token` | your user. **Today it is `nobody 600`**, and the copy fails after the stop (rehearsal step 2). Fix: `sudo chown "$USER" ~/stacks/monitoring/kube-auth/token` (VictoriaMetrics runs as root and still reads it). |
| 1.8 | The units' tools resolve outside mise shims | `command -v minikube kubectl helm docker python3` in the shell you will run `bothy` from | absolute paths under `~/.local/share/mise/installs/...` or `/usr/...`, **not** `.../mise/shims/...`. `bothy host install` copies this shell's PATH into the units; `bothy-minikube` and `bothy-cluster-auth` run `minikube`, `kubectl` and `helm` from it. On this box all three live under mise. |
| 1.9 | Nothing else depends on the checkout path | `rg -l --hidden -g '!.git' "$HOME/stacks\|~/stacks" ~/projects ~/claude-notes ~/.config/systemd/user /etc/systemd/system` | only the checkout's own units (listed in step 3) and notes text; the `thales-*-forward` user units mention `minikube-stacks`, not this checkout. Also the Windows tasks (`DevBox-*`): none points into the WSL checkout. |
| 1.10 | Baselines to compare against | `curl -s http://127.0.0.1/ \| wc -c`; open Settings > Users | note the portal's byte count. Note whether Settings > Users works today: the rehearsal saw it answer 502 after `--back` and could not tell whether migrate caused it. |

## 2. Install the binary

```sh
cd ~/stacks
BOTHY_VERSION=v0.4.0 BOTHY_CHECKSUMS_SHA256=471f6a6c5c50dad98a84e878f83e0cd784b462bd34e5dff3f81dcb79f2bffb99 sh scripts/install.sh --dry-run
BOTHY_VERSION=v0.4.0 BOTHY_CHECKSUMS_SHA256=471f6a6c5c50dad98a84e878f83e0cd784b462bd34e5dff3f81dcb79f2bffb99 sh scripts/install.sh
bothy version
```

- The checkout runs `599b22e`, whose `install.sh` still pins v0.3.1. The two variables install v0.4.0 without moving the checkout, and the checksum is the one #586 pinned on main. Once `main` is pulled, a plain `sh scripts/install.sh` does the same.
- **Expected:**
  - `checksums.txt matches the pin`
  - `... matches checksums.txt`
  - `build provenance verified (gh attestation verify)`. gh is logged in on this box. A logged-out gh is refused; #593 makes the message say so.
  - `bothy 0.4.0 (commit 599b22e13128 ...)`
- It writes only `~/.local/bin/bothy`, and starts nothing. **Way back:** `rm ~/.local/bin/bothy`.

## 3. Dry run, and read it

```sh
bothy migrate --from ~/stacks --dry-run --host --cluster-namespaces thales-pre-prod | tee ~/migrate-dry-run.txt
```

It changes nothing (rehearsal: a 1181-line snapshot identical before and after). Read every section, against these expected values:

- **checkout:** `git clean`, `updater no job pending`, the backups fresh.
- **running compose projects:** edge, postgres, auth, monitoring, bothy, headlamp. Project `bothy`'s 7 containers are marked REMOVED (containers only).
- **cluster overlay:** carried, network `thales-scc`, node `192.168.49.2`.
- **volumes:** `adopt` for 5 (`monitoring_{alloy,grafana,loki,victoriametrics}_data`, `postgres_postgres_data`); `monitoring_promtail_positions` and `monitoring_prometheus_data` are kept unused.
- **secrets:** `import` for 8 names.
- **inputs:**
  - `BOX_IP` and `DEV_LOGIN_USER` from `.env`;
  - `KUBE_CONFIGMAP` from the catalog (`thales`);
  - `KUBE_NAMESPACES` from `--cluster-namespaces`;
  - `NOTES_DIR` from the checkout's `NOTES_ROOT` (`~/claude-notes`).
- **.env keys left in the checkout:** `GF_SMTP_*`, `ALERT_EMAIL_TO`, `BOTHY_BACKUP_MIRROR` (see 4.4), `OAUTH2_CLIENT_ID`/`_SECRET`, `WIKI_DB_PASSWORD`, `OCI_NODE`.
- **live state:** each `copy` row with its size. There must be no "cannot read" refusal (1.7), and `bind notes` points at `~/claude-notes`.
- **host units:** the user `bothy-collector.*` and the system units `stacks-backup.*`, `bothy-inventory.*`, `bothy-updater*`, `bothy-updates-discover.*` and `minikube.service`.
- **refused:** on this box **`bothy-updater.path` and `bothy-updater-auto.timer` are enabled**, so the dry run refuses and prints `before the real run (bothy does not run sudo): sudo systemctl disable --now ...`.

## 4. The window

### 4.1 Disable the checkout's system timers (the exact list the dry run printed)

```sh
sudo systemctl disable --now bothy-inventory.timer bothy-updater-auto.timer bothy-updater.path bothy-updates-discover.timer stacks-backup.timer
bothy migrate --from ~/stacks --dry-run --host --cluster-namespaces thales-pre-prod | tail -3
```

Expected: `dry run: nothing was changed` and no `refused` section. Leave `minikube.service` enabled until 4.3.

### 4.2 Migrate

```sh
bothy migrate --from ~/stacks --host --cluster-namespaces thales-pre-prod 2>&1 | tee ~/migrate-$(date +%F).log
```

The steps, in order:
1. the release's images are pulled;
2. `backup: a fresh one exists` (or a `just backup`);
3. `stopping the checkout` (19 containers);
4. `copying live state`: each row `ok`;
5. `bothy install --mode full ...`, with `up` taking about 1-1.5 min;
6. the verify lines;
7. the host layer (`core`, plus any groups recorded before);
8. `verifying the migration`: the realm, 5 volumes `mounted by bothy-*`, `secrets 8 imported, each equal ...`, the issuer `http://$BOX_IP:8090/realms/devbox`.

The last line reads `migrated: this box now runs the installed full release 0.4.0`.

**If it fails,** it restores the checkout by itself and says so: `the checkout-run box was restored and verified (nothing was deleted)`. Read the `FAILED at ...` line, then re-enable the timers (4.1, `enable --now`) and stop for the day. Do not retry on the spot.

### 4.3 The host groups the checkout had (#587), and minikube's unit

From the same shell as 1.8:

```sh
bothy host install --with updater,cluster --cluster-profile thales-scc
```

- **One `--with`, comma-separated.** A second `--with` silently replaces the first (#591).
- It prints the `sudo install ... bothy-minikube.service` lines. Run them, then swap the boot unit:

```sh
sudo systemctl disable minikube.service && sudo systemctl enable --now bothy-minikube.service
grep -E '^(Environment=PATH|ExecStart)' /etc/systemd/system/bothy-minikube.service ~/.config/systemd/user/bothy-cluster-auth.service
systemctl --user start bothy-cluster-auth.service bothy-updates-discover.service bothy-inventory.service
journalctl --user -u bothy-cluster-auth.service -n 40 | rg 'Alloy|skipped|done'
```

Expected:
- `bothy-minikube` active, and `kubectl --context thales-scc get nodes` Ready (the rehearsal took 58 s for a no-op start);
- the PATH line holds the mise install directories from 1.8;
- `cluster-auth: Alloy reloaded (pod logs)` and `done`. If it says `Alloy is not running` while `bothy-alloy-1` runs, send it the HUP by hand: `docker kill --signal HUP bothy-alloy-1` (#591).

### 4.4 The backup mirror (#588)

```sh
mkdir -p ~/.config/systemd/user/bothy-backup.service.d
printf '[Service]\nEnvironment=BOTHY_BACKUP_MIRROR=%s\n' "<the value in ~/stacks/.env>" > ~/.config/systemd/user/bothy-backup.service.d/mirror.conf
systemctl --user daemon-reload
```

## 5. Verify (each by bytes, not by a 200: README rule 7)

| # | What | Command or action | Expected |
|---|---|---|---|
| 5.1 | the layout | `bothy --json update --check \| jq '{kind,current,latest}'` | `kind: installed`, `current: 0.4.0` |
| 5.2 | host layer | `bothy host status; echo $?` | groups core, cluster, updater; every unit `file ok`; exit 0 |
| 5.3 | containers | `docker ps --filter health=unhealthy; docker ps --format '{{.Names}}' \| rg -c '^bothy-'` | none unhealthy; the `bothy-*-1` set plus `thales-scc`, `bothy-sonarqube` and the MCP container |
| 5.4 | ports | `for p in 80 3000 8090 8110; do curl -s -o /dev/null -w "$p %{http_code} %{size_download}\n" http://$BOX_IP:$p/; done` | `80 200 <the byte count from 1.10>`, `3000 302`, `8090 302`, `8110 302`; and `8428 3100 9100 8082` answer nothing (closed, as the dry run said) |
| 5.5 | sign-in | a browser at `http://$BOX_IP/` | Keycloak login, then the Control page |
| 5.6 | data | Grafana: folders and dashboards as before; Explore on Prometheus shows `up`; postgres reached through the stack (`docker exec bothy-postgres-1 psql -U <user> -l`) | same folders, the same databases |
| 5.7 | notes editing | Files: open a note, Edit (as a user holding `editor`), save | the file changed in `~/claude-notes` (`git -C ~/claude-notes status`); Files lists one root, `notes` |
| 5.8 | ConfigMap | Cluster > Config in `thales-pre-prod`: change one key and change it back | `kubectl --context thales-scc -n thales-pre-prod get cm thales -o jsonpath='{.data.<KEY>}'` follows |
| 5.9 | pod logs | Grafana Explore, Loki: `{namespace="thales-pre-prod", job="kubernetes-pods"}` | lines from the last minute, labels `cluster="thales-scc"`, `k8s_container` |
| 5.10 | metrics | Explore, Prometheus: `up{job=~"kube.*"}` | `kube-state-metrics`, `kubelet` and `kubelet-cadvisor` at 1 |
| 5.11 | Headlamp | `http://$BOX_IP:8110` | login, then cluster `thales-scc` with its namespaces |
| 5.12 | updater page | Settings > Updates | layout `installed`, running 0.4.0. Before 4.3's discovery run it says `checkout`. |
| 5.13 | backup | `systemctl --user start bothy-backup.service; journalctl --user -u bothy-backup.service -n 40 \| rg 'notes\|mirror\|done'` | `stack/bothy-files/notes is read from ~/claude-notes`, a `mirror:` line, `done`; and `tar -tzf "$(fd -t f 'state-' ~/backups/state \| sort \| tail -1)" \| rg -c 'stack/bothy-files/notes/'` above 0 |
| 5.14 | nothing runs from the checkout | `rg -l "$HOME/stacks" ~/.config/systemd/user /etc/systemd/system` and `systemctl is-enabled` on each | only checkout units that are **disabled** (`minikube.service` too, after 4.3) |

## 6. Rollback (until step 8)

```sh
bothy migrate --back --from ~/stacks
sudo systemctl enable --now bothy-inventory.timer bothy-updater-auto.timer bothy-updater.path bothy-updates-discover.timer stacks-backup.timer
sudo systemctl disable bothy-minikube.service && sudo systemctl enable minikube.service   # only if 4.3 swapped them
rm -r ~/.config/systemd/user/bothy-backup.service.d                                         # optional
```

**What `--back` does** (82-91 s in the rehearsal):
- `docker compose down` of the installed stack. No volume is removed, and the install root and secrets are kept.
- It removes the host layer's user units and puts the checkout's collector unit back.
- It puts the receipt aside.
- It starts the checkout's containers, recreating the 6 of project `bothy` with `just up-apps` (no build, the images they ran).
- It undoes the realm changes.
- It verifies that the portal answers **the same bytes as before**.

Its last lines print the `sudo systemctl enable --now` above.

**After it:** run `just doctor`, then the 1.10 baselines. A later `bothy migrate` resumes, and keeps the host groups recorded in `<root>/host/host.json`.

## 7. Soak

Run like this for a week. Then do one `bothy update` from a real release, from Settings > Updates or a shell, before step 8 (#542 step 4).

## 8. Retire the checkout, then make it a dev checkout at `~/projects/bothy`

Only after the soak, and in this order. **From here, rolling back means moving the checkout back to `~/stacks` first**, because the record names that path.

1. **Remove the checkout's system units** (they are disabled since 4.1 and 4.3):

   ```sh
   sudo rm /etc/systemd/system/{stacks-backup.service,stacks-backup.timer,bothy-inventory.service,bothy-inventory.timer,bothy-updater.path,bothy-updater.service,bothy-updater-auto.service,bothy-updater-auto.timer,bothy-updates-discover.service,bothy-updates-discover.timer,minikube.service}
   sudo systemctl daemon-reload
   rm -r ~/.local/lib/bothy-updater
   ```

   `~/.local/lib/bothy-updater` is the checkout updater's own copy, and nothing runs it now. The checkout's user collector unit was already moved into `<root>/migration/units` by migrate.
2. **Check that nothing holds the checkout:** `lsof +D ~/stacks`. Expected: nothing, or an editor.
3. **Move it:** `mv ~/stacks ~/projects/bothy`.
4. **What must change, and what need not:**
   - **Files roots:** nothing. The installed Files serves `notes` only, and #540 made the dev checkout's own policy follow the files, so its `.env` and secrets are refused under `projects/bothy/...` as well.
   - **The collector:** the installed collector reads `PROJECTS_ROOT` (`~/projects`), so the dev checkout now shows up as a project in the portal. That is expected; it is listed once, by its real path (#540).
   - **The notes path:** `NOTES_DIR` stays `~/claude-notes`. It is independent of the checkout, so nothing moves.
   - **The notes text:**
     - `~/claude-notes`: README rules 13, `stack/*` and `machine/claude-code.md`;
     - the memory note "live checkout stays on main" (now historical);
     - `~/.claude/CLAUDE.md` ("the shared dev stack under `~/stacks`");
     - this KB.

     Each still says `~/stacks` and the `just` workflow (#542 step 6).
   - **User units:** none of ours point at the checkout after migrate. The `thales-*-forward` units are Tals', and unrelated.
5. **Never run the dev checkout's stack on this box.** Its project name is `bothy`, the same as the installed stack's, and it publishes the same ports: `just up` in `~/projects/bothy` would collide with the live box. Develop and test in a lab VM (`lab/lab.sh`) or in CI.
6. **Checks (#542 acceptance):**
   - `bothy update --check --json` reports `kind: installed`;
   - `lsof +D ~/projects/bothy` shows only editors;
   - `rg -l "$HOME/stacks|~/stacks" /etc/systemd ~/.config/systemd` is empty (#544).

## 9. Known issues found in the rehearsal

| Issue | Effect on this box | Handled here by |
|---|---|---|
| #592 the kubelet token is `nobody 600` and unreadable | the migrate fails and restores (about 24 s outage) | 1.7 |
| #590 Keycloak admin password drift is not checked by the dry run | the migrate fails after the stop and restores (about 170 s) | 1.6 |
| #587 `--host` installs only `core` | no pod logs, Settings > Updates says `checkout`, the inventory stops | 4.3 |
| #588 `BOTHY_BACKUP_MIRROR` is not carried | no second backup copy | 4.4 |
| #589 the dry run does not list the lost admin pages, OCI data sources and closed ports' users | surprises after the window | 0.3, 0.4 |
| #591 cluster-auth's Alloy reload; a repeated `--with` | pod logs silently off; a host group silently missing | 4.3 |
| #593 `install.sh` with a logged-out gh | a misleading refusal | 2 (gh is logged in here) |
| #594 the dry run says Files is read-only in `full` | wrong text only | - |
| the units' PATH is captured from the shell | `bothy-minikube` / `cluster-auth` cannot find mise's minikube, kubectl and helm | 1.8 |
| `thales-dev` is missing from the cluster | cluster-auth skips bothy-ops' account | 0.2 |
| Settings > Users 502 after `--back` (lab) | unknown whether caused by migrate | 1.10 |
