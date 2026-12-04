# RUNBOOK - cutover: this box from the checkout (`just`) to the installed `bothy` (`full`)

> **The owner runs this, and approves it before the window.** Nothing here is run by an
> agent against the live box. Every step has a check, the expected output, and the way back.
> Rehearsed end to end on a lab VM shaped like this box, with the real release v0.4.0, on
> 2026-12-04 (#541). The evidence and every number below are from that rehearsal:
> [`docs/plans/thin-bothy/spike-results.md`](../plans/thin-bothy/spike-results.md), section
> "Dress rehearsal of this box's cutover". Plan: #544. This runbook: #542.
>
> **Release: v0.4.1 (planned).** It carries the rehearsal's fixes (#587, #588, #590, #591,
> #592, attestation failing closed in `bothy install`, and the namespaces read from the
> live cluster), so the run below has **no manual steps** beyond the `sudo` lines bothy
> prints. Those fixes were proven on a lab guest shaped like this box with a local build
> (2026-12-04); v0.4.1 itself is not rehearsed yet. Run the dry run (step 3) against it
> and read it against this runbook.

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

**What the box loses with v0.4.1** (dry-run section "ports"; #589):
- Published ports `5432` (postgres on loopback: `just psql` and the f-postgres MCP server use it), `8428`, `3100`, `9100`, `8082` and `8100`.
- Settings > Users & roles, Credentials, Backups and Audit (not routed in `full`).
- Grafana's three `oci-*` data sources (`monitoring/oci-auth.env` is not carried).

**With a release that carries #596** the box keeps the first three:
- Postgres on `127.0.0.1:5432` (the `postgres-port` module: loopback only, whatever `--bind` says), for `psql -h 127.0.0.1` and the f-postgres MCP server. `just psql` itself runs `docker exec postgres`, a checkout container name; use `psql -h 127.0.0.1 -U <user> <db>`.
- Settings > Users & roles, Credentials, Backups and Audit (the `settings-admin` module), behind the same `operator` gate as today. The Keycloak client `bothy-admin` keeps its secret (and gets `kc-admin-api`), so `--back` finds the realm as it left it. Credentials and Backups come from the inventory timer, then in the host layer's `core` group.
- Grafana's three `oci-*` data sources: the migrate adds `oci-sources`, takes the node from `.env`'s `OCI_NODE` and imports the token and CA from `monitoring/oci-auth.env` (never printed).

Only `8428`, `3100`, `9100`, `8082` and `8100` then close; the dry run's `ports` section names each one's users.

**Downtime to expect** (rehearsal, 4 vCPU / 8 GiB guest, images already pulled):

| Step | Whole step | Portal `:80` | Grafana | Keycloak (sign-in) |
|---|---|---|---|---|
| migrate | 74-104 s | 16-17 s down, flapping for up to ~80 s | 26 s | 51-82 s |
| `--back` | 82-91 s | 26-32 s, flapping up to ~110 s | 25-35 s | 53-60 s |
| a failed migrate (auto-restore) | 102-172 s | 24-27 s, flapping up to ~160 s | 26 s | 57-71 s |

The release's own images (4) are pulled **before** anything stops, so a slow network lengthens the run but not the outage.

---

## 0. Decide before the window (owner)

1. **The release: v0.4.1** (decided on #542). v0.4.0 needed two manual steps (the kubelet token's `chown` before, and `bothy host install --with updater,cluster` after); v0.4.1 replaces both: the first is a dry-run refusal that prints the command, the second is done by `migrate --host`.
2. **The cluster namespaces.** The checkout's catalog names `thales-dev` and `thales-pre-prod`, but **`thales-dev` does not exist** in `thales-scc` today. migrate asks the cluster (`kubectl --context thales-scc get namespaces`, read only) and carries only `thales-pre-prod`, with a warning naming `thales-dev` (decision 1 on #542). No flag is needed; `--cluster-namespaces` still wins if given.
3. **What relied on the closed ports:** `5432` (f-postgres MCP, `just psql`), `8428` (anything querying VictoriaMetrics directly; Grafana and the portal still do) and `3100`. Accept the loss, or plan a replacement.
4. **The admin pages** (Settings > Users etc.) are gone in `full` with v0.4.1 (#589). Accept the loss, or take a release that carries #596: they are carried behind the same `operator` gate, and so are loopback Postgres and the OCI data sources.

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
| 1.6 | Keycloak's master admin password still equals `DEV_LOGIN_PASSWORD` (#590) | the dry run (step 3) | its Keycloak line says `the master admin "admin" signs in with DEV_LOGIN_PASSWORD ... (checked read only)`. A drift is a refusal that prints the `kcadm set-password` fix; before v0.4.1 it failed the install's `keycloak-init` after the stop (172 s, auto-restored). |
| 1.7 | The kubelet token is readable by you (#592) | the dry run (step 3) | no `cannot read ... monitoring/kube-auth/token` refusal. **Today it is `nobody 600`**, so the first dry run refuses and prints the fix: `sudo chown "$USER" ~/stacks/monitoring/kube-auth/token` (VictoriaMetrics runs as root and still reads it). |
| 1.8 | The units' tools resolve outside mise shims | `command -v minikube kubectl helm docker python3` in the shell you will run `bothy` from | absolute paths under `~/.local/share/mise/installs/...` or `/usr/...`, **not** `.../mise/shims/...`. `bothy host install` copies this shell's PATH into the units; `bothy-minikube` and `bothy-cluster-auth` run `minikube`, `kubectl` and `helm` from it. On this box all three live under mise. |
| 1.9 | Nothing else depends on the checkout path | `rg -l --hidden -g '!.git' "$HOME/stacks\|~/stacks" ~/projects ~/claude-notes ~/.config/systemd/user /etc/systemd/system` | only the checkout's own units (listed in step 3) and notes text; the `thales-*-forward` user units mention `minikube-stacks`, not this checkout. Also the Windows tasks (`DevBox-*`): none points into the WSL checkout. |
| 1.10 | Baselines to compare against | `curl -s http://127.0.0.1/ \| wc -c`; open Settings > Users | note the portal's byte count. Settings > Users answers **502 today**, migrate or not: Keycloak 26.8 accepts an admin-API token only with the `kc-admin-api` scope, which the `bothy-admin` client lacked (found in the lab: 502 on a fresh checkout before any migrate; the live box's Traefik log shows the same 502 on 2026-12-03). Fix once, on the checkout: `git pull` (the fixed `scripts/keycloak-admin-client.sh`), then `just admin-client`. Then it answers 200, and still did after `migrate` and `--back` in the lab. |

## 2. Install the binary

```sh
cd ~/stacks
git pull --ff-only          # main pins v0.4.1 in scripts/install.sh once its pin PR is merged
sh scripts/install.sh --dry-run
sh scripts/install.sh
bothy version
```

- `install.sh` installs the release main pins, checked against the pinned checksum. Without pulling, set `BOTHY_VERSION=v0.4.1` and `BOTHY_CHECKSUMS_SHA256=<the value in the v0.4.1 pin PR>`.
- **Expected:**
  - `checksums.txt matches the pin`
  - `... matches checksums.txt`
  - `build provenance verified (gh attestation verify)`. gh is logged in on this box. A logged-out gh is refused; #593 makes the message say so.
  - `bothy 0.4.1 (commit ...)`
- It writes only `~/.local/bin/bothy`, and starts nothing. **Way back:** `rm ~/.local/bin/bothy`.

## 3. Dry run, and read it

```sh
bothy migrate --from ~/stacks --dry-run --host | tee ~/migrate-dry-run.txt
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
  - `KUBE_NAMESPACES` "from the checkout's kube catalog, as the cluster (context thales-scc) has them" (`thales-pre-prod`), and under **warnings** a line naming `thales-dev` as not carried;
  - `NOTES_DIR` from the checkout's `NOTES_ROOT` (`~/claude-notes`).
- **.env keys left in the checkout:** `GF_SMTP_*`, `ALERT_EMAIL_TO`, `OAUTH2_CLIENT_ID`/`_SECRET`, `WIKI_DB_PASSWORD`, `OCI_NODE`. Not `BOTHY_BACKUP_MIRROR`: it is carried (next). With #596, `OCI_NODE` is an input of `oci-sources`, and the `not migrated / unsupported` list says `carried (settings-admin)`, `carried (oci-sources)` and the closed ports, each with what stops.
- **the host layer (--host):** `core`, then `group updater for bothy-inventory..., bothy-updater..., bothy-updates-discover...` (with #596, `bothy-inventory` is in `core`), `group cluster for minikube.service, profile thales-scc`, and `backup mirror <path> (from the checkout's .env)` (#587, #588).
- **Keycloak:** `the master admin "admin" signs in with DEV_LOGIN_PASSWORD ... (checked read only)` (1.6).
- **live state:** each `copy` row with its size, and `bind notes` points at `~/claude-notes`. A `cannot read` refusal is 1.7.
- **host units:** the user `bothy-collector.*` and the system units `stacks-backup.*`, `bothy-inventory.*`, `bothy-updater*`, `bothy-updates-discover.*` and `minikube.service`.
- **refused:** on this box the first dry run refuses for **the kubelet token** (1.7) and for **`bothy-updater.path` and `bothy-updater-auto.timer`** being enabled; it prints `before the real run (bothy does not run sudo): sudo systemctl disable --now ...`.

## 4. The window

### 4.1 What the dry run refused: the token's owner, and the checkout's system timers (the exact list it printed)

```sh
sudo chown "$USER" ~/stacks/monitoring/kube-auth/token
sudo systemctl disable --now bothy-inventory.timer bothy-updater-auto.timer bothy-updater.path bothy-updates-discover.timer stacks-backup.timer
bothy migrate --from ~/stacks --dry-run --host | tail -3
```

Expected: `dry run: nothing was changed` and no `refused` section. Leave `minikube.service` enabled until 4.3.

### 4.2 Migrate

```sh
bothy migrate --from ~/stacks --host 2>&1 | tee ~/migrate-$(date +%F).log
```

The steps, in order:
1. the release is verified, its attestation included (gh is logged in here; a release that cannot be attested is refused before anything stops, unless `--skip-attestation`), and its images are pulled;
2. `backup: a fresh one exists` (or a `just backup`);
3. `stopping the checkout` (19 containers);
4. `copying live state`: each row `ok`;
5. `bothy install --mode full ...`, with `up` taking about 1-1.5 min;
6. the verify lines;
7. the host layer: `core`, `updater` and `cluster` (profile `thales-scc`), the backup mirror in `host.env`, and `enabled and started ... bothy-cluster-auth.timer`; then the printed `sudo install ... bothy-minikube.service` lines (4.3);
8. `verifying the migration`: the realm, 5 volumes `mounted by bothy-*`, `secrets 8 imported, each equal ...`, the issuer `http://$BOX_IP:8090/realms/devbox`.

The last line reads `migrated: this box now runs the installed full release 0.4.1`. In the lab (with v0.4.1's fixes) it took 144 s.

**If it fails,** it restores the checkout by itself and says so: `the checkout-run box was restored and verified (nothing was deleted)`. Read the `FAILED at ...` line, then re-enable the timers (4.1, `enable --now`) and stop for the day. Do not retry on the spot.

### 4.3 minikube's unit

migrate installed the `cluster` and `updater` groups (#587); the one thing left is root's. From the same shell as 1.8, run the `sudo install ... bothy-minikube.service` lines migrate printed, then swap the boot unit:

```sh
sudo systemctl disable minikube.service && sudo systemctl enable --now bothy-minikube.service
grep -E '^(Environment=PATH|ExecStart)' /etc/systemd/system/bothy-minikube.service ~/.config/systemd/user/bothy-cluster-auth.service
journalctl --user -u bothy-cluster-auth.service -n 40 | rg 'Alloy|skipped|done'
```

Expected:
- `bothy-minikube` active, and `kubectl --context thales-scc get nodes` Ready (the rehearsal took 58 s for a no-op start);
- the PATH line holds the mise install directories from 1.8;
- `cluster-auth: Alloy reloaded (pod logs)` and `done`. If Docker could not be asked, the unit now fails, says so, and retries the reload on its next run (#591).

## 5. Verify (each by bytes, not by a 200: README rule 7)

| # | What | Command or action | Expected |
|---|---|---|---|
| 5.1 | the layout | `bothy --json update --check \| jq '{kind,current,latest}'` | `kind: installed`, `current: 0.4.1` |
| 5.2 | host layer | `bothy host status; echo $?` | groups core, cluster, updater; every unit `file ok`; `backup mirror: <path>`; exit 0 |
| 5.3 | containers | `docker ps --filter health=unhealthy; docker ps --format '{{.Names}}' \| rg -c '^bothy-'` | none unhealthy; the `bothy-*-1` set plus `thales-scc`, `bothy-sonarqube` and the MCP container |
| 5.4 | ports | `for p in 80 3000 8090 8110; do curl -s -o /dev/null -w "$p %{http_code} %{size_download}\n" http://$BOX_IP:$p/; done` | `80 200 <the byte count from 1.10>`, `3000 302`, `8090 302`, `8110 302`; and `8428 3100 9100 8082` answer nothing (closed, as the dry run said); with #596, `ss -Hltn 'sport = :5432'` shows `127.0.0.1:5432` only |
| 5.5 | sign-in | a browser at `http://$BOX_IP/` | Keycloak login, then the Control page |
| 5.6 | data | Grafana: folders and dashboards as before; Explore on Prometheus shows `up`; postgres through the stack (`docker exec bothy-postgres-1 psql -U <user> -l`; with #596 also from the host, `psql -h 127.0.0.1`) | same folders, the same databases |
| 5.6a | admin pages (#596) | Settings > Users & roles, Credentials, Backups, Audit as a user holding `operator`; then as one without it | the four pages fill (Credentials and Backups after the first `bothy-inventory` run); without `admin`, each request is refused (403) |
| 5.6b | OCI (#596) | Grafana > Connections > Data sources > OCI Prometheus > Save & test | `Successfully queried the Prometheus API` |
| 5.7 | notes editing | Files: open a note, Edit (as a user holding `editor`), save | the file changed in `~/claude-notes` (`git -C ~/claude-notes status`); Files lists one root, `notes` |
| 5.8 | ConfigMap | Cluster > Config in `thales-pre-prod`: change one key and change it back | `kubectl --context thales-scc -n thales-pre-prod get cm thales -o jsonpath='{.data.<KEY>}'` follows |
| 5.9 | pod logs | Grafana Explore, Loki: `{namespace="thales-pre-prod", job="kubernetes-pods"}` | lines from the last minute, labels `cluster="thales-scc"`, `k8s_container` |
| 5.10 | metrics | Explore, Prometheus: `up{job=~"kube.*"}` | `kube-state-metrics`, `kubelet` and `kubelet-cadvisor` at 1 |
| 5.11 | Headlamp | `http://$BOX_IP:8110` | login, then cluster `thales-scc` with its namespaces |
| 5.12 | updater page | Settings > Updates | layout `installed` (after the first `bothy-updates-discover` run; `systemctl --user start bothy-updates-discover.service` to not wait) |
| 5.13 | backup | `systemctl --user start bothy-backup.service; journalctl --user -u bothy-backup.service -n 40 \| rg 'notes\|mirror\|done'` | `stack/bothy-files/notes is read from ~/claude-notes`, a `mirror:` line, `done`; and `tar -tzf "$(fd -t f 'state-' ~/backups/state \| sort \| tail -1)" \| rg -c 'stack/bothy-files/notes/'` above 0 |
| 5.14 | nothing runs from the checkout | `rg -l "$HOME/stacks" ~/.config/systemd/user /etc/systemd/system` and `systemctl is-enabled` on each | only checkout units that are **disabled** (`minikube.service` too, after 4.3) |

## 6. Rollback (until step 8)

```sh
bothy migrate --back --from ~/stacks
sudo systemctl enable --now bothy-inventory.timer bothy-updater-auto.timer bothy-updater.path bothy-updates-discover.timer stacks-backup.timer
sudo systemctl disable bothy-minikube.service && sudo systemctl enable minikube.service   # only if 4.3 swapped them
```

**What `--back` does** (82-91 s in the rehearsal):
- `docker compose down` of the installed stack. No volume is removed, and the install root and secrets are kept.
- It removes the host layer's user units and puts the checkout's collector unit back.
- It puts the receipt aside.
- It starts the checkout's containers, recreating the 6 of project `bothy` with `just up-apps` (no build, the images they ran).
- It undoes the realm changes.
- It verifies that the portal answers **the same bytes as before**.

Its last lines print the `sudo systemctl enable --now` above.

**After it:** run `just doctor`, then the 1.10 baselines (in the lab, Settings > Users answered 200 after `--back`). A later `bothy migrate` resumes, and keeps the host groups recorded in `<root>/host/host.json`.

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

| Issue | Effect on this box with v0.4.0 | With v0.4.1 |
|---|---|---|
| #592 the kubelet token is `nobody 600` and unreadable | the migrate fails and restores (about 24 s outage) | a dry-run refusal with the `chown` (1.7, 4.1) |
| #590 Keycloak admin password drift is not checked by the dry run | the migrate fails after the stop and restores (about 170 s) | a dry-run refusal (1.6); an `up` failure names the service and its last log lines |
| #587 `--host` installs only `core` | no pod logs, Settings > Updates says `checkout`, the inventory stops | migrate installs `updater` and `cluster` |
| #588 `BOTHY_BACKUP_MIRROR` is not carried | no second backup copy | carried into `host.env`; `bothy host status` warns when there is none |
| #589 the dry run does not list the lost admin pages, OCI data sources and closed ports' users | surprises after the window | 0.3, 0.4; with #596 the dry run lists each, and carries the admin pages, loopback Postgres and the OCI data sources |
| #591 cluster-auth's Alloy reload; a repeated `--with` | pod logs silently off; a host group silently missing | the reload is retried; `--with` repeats are merged, other repeated flags refused |
| #593 `install.sh` with a logged-out gh | a misleading refusal | names the logged-out gh; `bothy install` now refuses too, unless `--skip-attestation` |
| #594 the dry run says Files is read-only in `full` | wrong text only | fixed |
| the units' PATH is captured from the shell | `bothy-minikube` / `cluster-auth` cannot find mise's minikube, kubectl and helm | 1.8 (unchanged) |
| `thales-dev` is missing from the cluster | cluster-auth skips bothy-ops' account | migrate carries only `thales-pre-prod`, with a warning (0.2) |
| Settings > Users 502 (Keycloak 401) | the page is down, migrate or not | not migrate: Keycloak 26.8's `kc-admin-api` scope; `just admin-client` with the fixed script (1.10) |
