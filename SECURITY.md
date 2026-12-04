# Security Policy

This repository is the configuration for a **personal, self-hosted development
box**: a set of Docker Compose stacks behind one Traefik reverse proxy, driven by
a `justfile`. It is published so the design can be read and reused, not because
it is a hardened product.

Most of what follows is not generic advice. Several choices in this repo look
like style and are actually the security boundary - a well-meaning
"simplification" of any of them turns a read-only status page into a credential
leak or a remote root shell. Those are listed under
[Load-bearing design rules](#load-bearing-design-rules). Read that section before
touching `edge/dynamic/bothy-api.yml`, `edge/dynamic/bothy-prom.yml`,
`apps/bothy/compose.socket-proxy.yml`, `apps/bothy-ops/compose.yml`,
`edge/dynamic/bothy-gates.yml`,
`edge/dynamic/auth.yml` or `auth/`.

---

## Threat model

**What this is.** One developer's workstation on a **private Tailscale
tailnet**. Services are reached at `tailnet-IP:port` (published host ports);
Traefik on `:80` serves the portal and its read-only data plane.

**The name layer and the SSO in front of it are gone, not dormant** (updated
2026-08-12). The name layer went dormant on 2026-08-08 when the split-DNS route
was removed, and its configuration was **deleted on 2026-08-12**: Traefik holds
zero `Host()` rules, and the Traefik dashboard router was deleted with them.
Identity was rebuilt on Keycloak + oauth2-proxy and **now enforces on the tiers
that can change things**: sixty-one routers across six files carry a role
requirement - `viewer` to read a file, a config field or anything in the
cluster, `editor` to write one, `operator` to restart, stop or start a service,
change a cluster workload, run an update or read the admin tier.
Everything else is still reached
without passing an edge auth boundary, so "SSO is running" must not be read as
"everything is behind SSO".

**Who can reach it.** Only devices on that tailnet. The tailnet is WireGuard, so
the transport is encrypted even though every URL is plain `http://`. A device not
joined to the tailnet cannot route to the box at all; the Windows-host port
mirrors bind `127.0.0.1` + the host's tailnet IP only, so nothing is exposed to
the LAN or to the internet.

**The current control, stated plainly.** Four things stand between a tailnet
device and the box, and edge auth covers only the last of them:

| Control | Covers |
|---|---|
| The tailnet itself | Everything. It is the outer perimeter and, today, very nearly the only one |
| Each service's own login, using the shared `DEV_LOGIN_*` credential | Grafana, Prometheus |
| Keycloak roles at the edge (`forwardAuth`) | The tiers that change things: `viewer`/`editor` on the file and config routes (`edge/dynamic/bothy-files.yml`, `bothy-config.yml`), `operator`/`viewer` on container and cluster actions (`bothy-ops.yml`); the gates are defined in `bothy-gates.yml`. The only places a role is enforced today. `admin` (above `operator`, for the coming config lock policy) and `shell` are defined and gate nothing yet |
| A dedicated `oauth2-proxy-headlamp` (Keycloak client `headlamp`, `--allowed-group=viewer`), in front of a ServiceAccount bound to the built-in `view` ClusterRole | Headlamp, the read-only cluster console on `:8110` (`apps/headlamp/compose.yml`). The proxy is the only published port; Headlamp itself has none. Every viewer is the same cluster identity, `bothy/bothy-browse`, which cannot read Secrets, exec, attach, port-forward or write anything (`k8s/rbac/bothy-browse.yaml`; `just headlamp-token` prints the can-i table). Verified live 2026-09-17: through a real login, Secrets, a dry-run ConfigMap create, `pods/exec` and `pods/portforward` all answered 403 from the apiserver |
| The exact `Path()` rules in `edge/dynamic/bothy-api.yml` and `bothy-prom.yml` | The portal's data plane - the only reachable slice of the Docker socket, Loki, Prometheus and the Traefik API |

The portal itself has **no** login for browsing its own pages. That is accepted,
not overlooked - but note the asymmetry that is *not* accepted and has been
closed: the file API underneath it requires `viewer` for every read and `editor`
for every write, because its roots cover the whole home directory.

**What is therefore in scope.**

- Anything reachable from the tailnet without authenticating (a dashboard that
  lost its login, or a router rule that matches more than it should).
- Anything that discloses a secret to a party who *has* authenticated - the
  container-`Env` leak described below is the canonical example.
- Anything that converts read access into write access on the Docker socket,
  which is root-equivalent on this box.
- Secrets committed to the repository.

**What is out of scope.**

- An attacker who already has a shell on the box, or an authorised tailnet
  device. Both are inside the trust boundary by construction.
- Plaintext HTTP. This is deliberate - see [Accepted risks](#accepted-risks).
- Denial of service against a single-user development box.
- The disclosure surface the portal *intentionally* publishes to any tailnet
  device: container names, images, ports, health, compose labels, volume names
  and disk sizes, plus every Prometheus metric and label value. That is
  home-directory-layout disclosure, judged acceptable on a personal tailnet -
  and **not** acceptable the moment the box reaches beyond one.
- The absence of edge authentication on the **dashboards** (Grafana, Prometheus).
  Each carries its own login; putting them behind the edge is
  planned, recorded under [Accepted risks](#accepted-risks) - not a finding. A
  *regression* on the editor tier, which is enforced, very much is one.

**If you fork this and expose it beyond a private tailnet, the model above stops
holding.** Plaintext HTTP, an unauthenticated portal and data plane, and
loopback-only databases were all chosen against the assumption that the network
itself is the outer perimeter.

---

## Reporting a vulnerability

Please report privately, **not** as a public issue.

Use **GitHub private security advisories** on this repository:
**Security → Advisories → Report a vulnerability**
(<https://github.com/BothyBox/bothy/security/advisories/new>).

Include:

- the file and line that is wrong (e.g. a router rule, a compose env var);
- what an attacker on the tailnet - or, if you believe the boundary can be
  crossed, off it - could obtain;
- ideally, the one-line `curl` that demonstrates it.

Expect an acknowledgement within about a week. This is a personal project run by
one maintainer, so there is no formal SLA and no bounty. Fixes land as ordinary
commits; a credited advisory is published for anything that would have leaked a
credential or granted socket access.

**Please do not report:** the absence of TLS, the sample credentials in
`.env.example`, or the fact that the dashboards sit behind their own logins rather
than the edge - all three are documented decisions, below. Traefik's unauthenticated dashboard was a
real finding and **was fixed on 2026-08-12** by deleting the router; a report
that it is still exposed is out of date, and a report that it has *returned* is
very much wanted.

---

## Load-bearing design rules

Every rule here has a reason written next to it in the source. Changing one is a
security change, and should be reviewed as one.

### 1. SSO enforces on the tiers that change things, and nowhere else yet

> **Status: ENFORCED, narrowly.** Sixty-one role-gated routers, in six files.
> **`scripts/checks/router-gates.sh` holds these two tables against
> `edge/dynamic/*.yml`** - the count went stale twice before it existed, always
> in the direction that makes this section understate the boundary.
>
> | file | gated routers | what they gate |
> |---|---|---|
> | `edge/dynamic/bothy-files.yml` | 4 | `viewer` for reads and downloads, `editor` for writes and deletes |
> | `edge/dynamic/bothy-config.yml` | 2 | the same pair, over config fields |
> | `edge/dynamic/bothy-admin.yml` | 4 | `operator` on the audit log, backups, credentials and users |
> | `edge/dynamic/bothy-ops.yml` | 33 | `operator` on the three container verbs and every cluster change, `viewer` on every cluster read |
> | `edge/dynamic/bothy-updates.yml` | 7 | `operator` to request or pause an update, to check for updates or to run the night job; `viewer` to read its state |
> | `edge/dynamic/bothy-settings.yml` | 11 | `viewer` to see which settings are set (never a secret's value), which configuration categories are locked, and to read and save your own inbox marks, `operator` to write, replace, generate or delete one and to read the store's audit trail, and `admin` to turn a lock category on or off |
>
> | role | routers | |
> |---|---|---|
> | `viewer` | 29 | read a file, a config field, anything in the cluster, which settings are set, or your own inbox marks |
> | `editor` | 3 | write a file, delete one, patch a config field |
> | `operator` | 28 | change a container, a workload, an update or a setting, or read the admin tier |
> | `admin` | 1 | turn a configuration lock category on or off (Settings > Locks) |
>
> The gates themselves - `sso-viewer`, `sso-editor`, `sso-operator`, `sso-admin` -
> are defined once, in `edge/dynamic/bothy-gates.yml`, and in no router file.
>
> **`admin` sits above `operator`, and exists for one job.** It will gate the
> lock policy for config editing: the switches over the `[config_reasons]` locks
> in `apps/bothy-ops/updates.toml`, which decide what a Settings form may never
> patch. **Turning off the `socket-acl` or `boundary` lock is equivalent to root
> on the host**: `socket-acl` holds the Docker socket proxies' allowlist (rule 2 -
> one edit turns a restart button into container-create), and `boundary` holds
> the edge, the sign-in chain and BothyBox's own services, i.e. the gates this
> section describes. That is why it is a role of its own rather than one more
> `operator` action. Today `sso-admin` is
> defined and referenced by no router, which is safe only because oauth2-proxy
> fails closed. Like the others, `admin` is flat: it implies nothing, so the
> seed grants it *alongside* `viewer`, `editor` and `operator` (see
> [`docs/guide/roles.md`](docs/guide/roles.md)).
>
> The role `shell` is defined in the realm and referenced by no router at all - see
> [A shell in the browser](#a-shell-in-the-browser-90-before-it-exists).
> Every *other* service is still reachable from the tailnet without passing an
> auth boundary; their control is each dashboard's native login with the shared
> `DEV_LOGIN_*` credential, plus the tailnet itself. Do not widen that gap without
> widening this section.

**What happened.** The original design was oauth2-proxy against GitHub, with the
OAuth callback pinned to `http://<service>.<base-domain>/oauth2/callback`. When the name
layer went dormant on 2026-08-08 the callback stopped resolving and the whole
flow broke - an authentication layer with a single-point dependency on a DNS
setting. On 2026-08-12 identity moved to a **local Keycloak** (`auth/compose.yml`,
host port `8090`) so the callback is an IP:port URL and depends on no name.

`edge/dynamic/auth.yml` defines two Traefik middlewares:

- `sso` - a `forwardAuth` to `/oauth2/auth`; 202 passes, 401 means no session;
- `sso-errors` - an `errors` middleware that catches that 401 and serves the
  sign-in page in its place, at the URL the user actually asked for.

**Defining a middleware does not enforce it** - that takes a router referencing
it, which is the distinction this section existed to make while nothing did.
Sixty-one routers do now, across the six files tabled above, using
`sso-viewer`, `sso-editor` and `sso-operator`: the same `forwardAuth`, differing
only in `?allowed_groups=`.

This number has now been wrong twice. It said "nine routers across three files"
and went stale the day the cluster tier added five more in a fourth file; it
then said "fourteen across three" while the truth grew to forty-eight across
five. Both times the drift was invisible, because adding a gated router is the
correct thing to do and is done in a different file from the one that counts
them - so `scripts/checks/router-gates.sh` now counts them in CI instead of a
reader taking this paragraph's word for it. Since 2026-09 every gate (four since
2026-12, with `sso-admin`) lives in
`edge/dynamic/bothy-gates.yml`: before that each was defined inside the first
tier file that needed it and borrowed by the others, so deleting one tier file
would have errored another tier's routers. The auth stack also owns `oauth2-endpoints`
(`PathPrefix(/oauth2/)`, priority 100, host-less), so the login flow and its
callback are reachable at all - oauth2-proxy publishes no host port.

Verified with a role the user does **not** hold: `allowed_groups=editor` → 202,
`allowed_groups=<a realm role the session lacks>` → 403 (`shell`, when that was
written - but an owner may grant it, so the probe now reads which one, #529),
`allowed_groups=<junk>` → 403. It fails closed, and
`just files-check` re-runs that probe.

**Why it is being rolled out one router at a time, not all at once.** Attaching
auth is the step that can lock you out of the box, and the tools you would use to
unlock it - the portal, Grafana - are exactly what you would have just
put behind the broken login. Worse, `sso` **fails closed**: if oauth2-proxy is
down, every router carrying it returns 500 to everyone. That is correct for an
auth boundary and it is precisely why you do not attach it to the thing you need
in order to fix it. Verify the flow end to end against one low-stakes router
first.

**When attaching them, order matters - `sso-errors@file,sso@file`.** The request
passes through `sso-errors` on the way in and the 401 travels back out through
it. Get the order wrong and a signed-out user receives a blank 401 with no way
forward.

**What still needs it, in rough priority order:** Prometheus first (it accepts
`POST /-/quit`), then the portal and its data-plane routers, and the catch-all fallback router -
that last one because it answers every request matching no other rule, so leaving
it open is a hole in exactly that shape.

The editor tier is the proof that the mechanism works: `sso-viewer` and
`sso-editor` are one word apart in the middleware, and extending the pattern to
anything above is YAML, not new infrastructure.

**A trap that already cost a session (2026-08-12).** Traefik renders every file
in `edge/dynamic/` as a **Go template before parsing the YAML, and does not skip
comments**. A doubled brace anywhere in one of those files - including inside a
comment, such as a `docker inspect -f` format string - is evaluated as a template
action, fails, and silently takes out the **whole file**: no routers, no
middlewares, while the file on disk looks perfect. Keep doubled braces out of
`edge/dynamic/` entirely.

### 2. docker-socket-proxy: network reachability *is* authorisation

`apps/bothy/compose.socket-proxy.yml` runs `tecnativa/docker-socket-proxy` twice so that
nothing else - not nginx, not bothy-ops - ever touches `/var/run/docker.sock`,
which is root-equivalent on this box. **Only the proxies hold the socket, and
read and write are split:** `bothy-socket-read` (`CONTAINERS=1 SYSTEM=1
POST=0`) and `bothy-socket-write` (`CONTAINERS=0 POST=1`, only restart/start/stop
via `ALLOW_*`). No proxy may hold `POST=1` with `CONTAINERS=1` - that pair grants
`/containers/create`. Five properties keep this safe, and all are load-bearing:

- **They have no authentication of any kind.** There is no token, no password.
  Anything that can open a TCP connection to one gets whatever it permits.
  Therefore:
- **Neither lives on `devnet`.** `socketnet` holds exactly two containers -
  Traefik and `bothy-socket-read`. `controlsocknet` holds `bothy-ops` and both
  proxies, and Traefik is not on it, so the edge cannot reach the write proxy.
  `devnet` holds around twenty,
  including third-party images (Keycloak, Grafana, project images) that could
  simply `curl` it. The network *is* the access-control list. (`just network`
  creates them, with that reasoning inline.)
- **`POST: 0` on the read proxy.** Without it, `CONTAINERS=1` also grants
  `/containers/{id}/kill|stop|restart`, and `SYSTEM=1` would grant every
  mutating `/system` call. Every other endpoint family is explicitly `0` - the
  image denies by default, but a socket proxy is the last place to trust a
  default surviving an image bump, so each one is written out. `EXEC: 0` in
  particular: container exec is root on this box.
- **`CONTAINERS: 0` on the write proxy.** With `POST=1`, that is the only thing
  refusing `/containers/create`; the three verbs pass on their own `ALLOW_*`
  rules. `kill` rides in on `ALLOW_RESTARTS` and is refused by
  `apps/bothy-ops/guard.py`'s `VERBS`. `apps/bothy-ops/checks/grants.py` asserts
  all of this statically and sweeps every compose file in the repo for the
  dangerous pair.
- **The image is pinned to an exact tag, never `:latest`,** and it publishes
  **no `ports:`** - ever. It must not be reachable from the host network.

The socket is mounted `:ro`. That is the second lock, not the first: the proxy
is the real boundary, but a writable socket would leave `POST: 0` as the *only*
thing standing between the tailnet and root.

Because the proxy is not on `devnet`, Traefik's Docker provider cannot see it -
which is exactly why its service is declared in the file provider
(`edge/dynamic/bothy-api.yml`, `http://bothy-socket-read:2375`) rather than by
container labels.

**The same rule for every BothyBox backend, and the table it produces.** None of
the services authenticates anybody - authorisation is the role gate at the edge
- so each one's inbound network holds Traefik and that service only.
Consolidated from eight containers to five on 2026-09; the boundaries above were
kept, not merged away:

| Container | Inbound (who can reach it) | Outbound | Power |
|---|---|---|---|
| `bothy-web` | `devnet` (Traefik's catch-all) | - | none: static nginx |
| `bothy-files` | `filesnet` (Traefik only) | - | read-write on the stack repo and the notes, read-only on `$HOME` and `~/projects`; the config forms (`/-/api/config/*`) since 2026-09 |
| `bothy-ops` | `opsnet` (Traefik only) | `controlsocknet`; `thales-scc` only via `apps/bothy-ops/compose.cluster.yml` | container restart/stop/start through the proxies; **29 cluster actions** with a namespaced token, declared in `apps/bothy-ops/catalog.toml` and counted by `scripts/checks/doc-facts.sh` - this cell said *five* from 2026-08 until 2026-09-23, which is the direction that understates the blast radius |
| `bothy-socket-read` | `socketnet` (Traefik), `controlsocknet` (bothy-ops) | the docker socket, `:ro` | `CONTAINERS=1 SYSTEM=1 POST=0` |
| `bothy-socket-write` | `controlsocknet` (bothy-ops only) | the docker socket, `:ro` | `CONTAINERS=0 POST=1`, three verbs (plus `kill`, refused in code) |

**The dependency doctrine, relaxed once and on purpose.** Every backend was
standard-library-only, on the argument that a process holding write mounts, a
socket path or a token should not import code that can ship a vulnerability into
that position. `bothy-ops` and `apps/bothy-common` still are. **`bothy-files` is
not, since 2026-09:** merging the config forms in brought `ruamel.yaml` with them
(`apps/bothy-files/requirements.txt`) - pinned exactly, pure Python with no C
accelerator, installed `--only-binary`, and imported only by `yamlpatch.py` on the
config-form path, which `safepath.resolve_config()` narrows to YAML files in one
root. The trade was one container, one network and one copy of `safepath.py`
instead of a drifting derivative; it is a deliberate relaxation, and the next
dependency proposed for `bothy-files` has to make its own case rather than cite
this one.

### 3. The `/-/api/*` routers use exact `Path()`. Never `PathPrefix()`. This is THE control.

**`CONTAINERS=1` does not mean "only `/containers/json`".** docker-socket-proxy
gates by endpoint *family*, so it will happily serve `/containers/{id}/json` -
and **that response body contains `Env`**. On this box that is the Postgres
password and the Grafana admin password, verified by reading them out of it.

The socket-proxy environment variables **do not** prevent this. The only thing
that prevents it is that every rule in `edge/dynamic/bothy-api.yml` is an
**exact `Path()`**. There are exactly two Docker paths routed:

```
Path(`/-/api/docker/containers/json`) || Path(`/-/api/docker/system/df`)
```

A single `PathPrefix` there would publish every container's environment -
i.e. every password on the box - to anyone who can sign in.

Rules that follow from this:

- **Never widen an API router to `PathPrefix`.** This is the credential leak.
- **Add a Docker endpoint only as a new exact `Path()`**, and only after
  confirming its response body carries no `Env`. That check *is* the whole
  review. (`/system/df` passed it: it returns the same categories already
  exposed by `/containers/json` - names, images, labels, command, mounts - plus
  size numbers, and no `Env`. Only `/system/df` is routed, so `/system/info`,
  `/system/events` and the rest stay unreachable through the edge even with the
  family enabled.)
- **Regression test after any change to that file - assert the content type,
  never the status code.** Rewritten 2026-08-12. The old form asserted `404`,
  and that assertion can no longer fail: the portal's catch-all
  `PathPrefix(`/`)` router at priority 1 answers every unrouted path with the
  SPA, so a blocked endpoint returns **200 `text/html`**. A leak and a block are
  indistinguishable by status. Both lines below were verified on 2026-08-12:

  ```sh
  BOX=127.0.0.1                       # or the tailnet IP - there is no name
  CID=$(docker ps -q | head -1)

  # BLOCKED - must print text/html (the portal SPA, not a container body)
  curl -s -o /dev/null -w '%{content_type}\n' \
    http://$BOX/-/api/docker/containers/$CID/json

  # ALLOWED - must print application/json
  curl -s -o /dev/null -w '%{content_type}\n' \
    http://$BOX/-/api/docker/containers/json
  ```

  If the blocked line ever prints `application/json`, a rule has been widened
  and every container's `Env` is on the tailnet.

- The API routers carry **no `Host()` rule**. That was originally so they would
  work from the bare IP as well as from every name; since 2026-08-12 it is the
  only shape available, because no name layer exists. They answer on every
  address the box has at once. `/-/` is therefore a reserved prefix on every
  address this box serves; do not mount anything else under it.
- **Nothing else guards these routes.** This section used to add that the `sso`
  middleware also closed a DNS-rebinding hole, because a rebound request carries
  the attacker's `Host` and so never receives the `.<base-domain>`-scoped session
  cookie. That reasoning is void as of 2026-08-12: there is no name, no
  name-scoped cookie, and no name left to rebind - only an IP. Nor is the portal's
  data plane role-gated the way the editor tier is: the exact `Path()` rules are
  its entire control, alone, and should be reviewed as if they were the only line
  of defence, because they are.
- **The Traefik API is reachable only through four exact paths, and that now
  matters more than it did.** The dashboard router that served the whole of
  `api@internal` was deleted on 2026-08-12 - see
  [Accepted risks](#accepted-risks) for what it leaked. Never route
  `/api/rawdata`.

Host bind paths and container `Command` (argv) are deliberately **not** rendered
by the portal even though they are present in the payload - home-directory and
argv disclosure with no UI payoff. Named volumes *are* surfaced, on purpose, for
the disk panel.

### 4. Databases publish on loopback only

`data/postgres` binds its host port to
`127.0.0.1` explicitly:

```yaml
ports:
  - "127.0.0.1:5432:5432"
```

Dropping the `127.0.0.1:` prefix binds `0.0.0.0` and hands the whole tailnet a
database. This matters most for Redis, which runs with **no `requirepass` at
all**, and for Kafka, whose `EXTERNAL` listener advertises `localhost:9092` and
was only ever usable from the box or through an SSH tunnel.

Containers reach these services **by name over `devnet`** and never touch the
published port, so the loopback binding costs nothing. Human access is by SSH
tunnel:

```sh
ssh -L 5432:localhost:5432 -L 6379:localhost:6379 -L 9092:localhost:9092 \
    <user>@<this-node>.<your-tailnet>.ts.net
```

No database is routed through Traefik and none should be. Traefik owns HTTP on
`:80`; a database behind an HTTP router is a category error.

### 5. Secrets live in a gitignored `.env`

- `.env` is in `.gitignore`, first entry, under the comment *"Secrets - never
  commit real credentials"*. So are `backups/`, `*.rdb`, `*.sql`, `*.sql.gz`.
- `.env.example` carries **placeholders only** and is the file that gets
  committed. The OAuth entries are blank; `WIKI_DB_PASSWORD` is a literal
  `changeme` that `just up` refuses to start without.
- Compose files reference secrets as `${VAR}` and use `${VAR:?message}` for the
  ones that must never fall back to a default - the three oauth2-proxy values do
  exactly that, so a missing client secret aborts the stack instead of silently
  starting an auth layer with no credentials.
- **Always use `just`, not `docker compose` directly.** `just` loads the root
  `.env` via `set dotenv-load`; `docker compose` looks for a `.env` beside the
  compose file it was handed, finds none, and silently falls back to the
  insecure defaults.
- Do not add a secret to a `command:` array - argv is visible in
  `/containers/json`-adjacent surfaces and in `ps`. Use `environment:` with a
  `${VAR}` reference.
- **A secret that has to live in an edge config file is generated, never
  committed.** `edge/dynamic/bothy-prom.yml` carries a basic-auth header for
  Prometheus, so it is written from the environment by
  `scripts/gen-bothy-prom-route.sh` (`just bothy-prom-route`), gitignored, and
  a **comments-only** example is committed beside it. Two things were learned
  the hard way, both recorded 2026-08-12:
  - The first version of that example was *live YAML* declaring the same router
    and middleware names as the real file. Traefik's file provider merges every
    file in the directory, so the example overwrote the real credential with its
    placeholder - every query returned 401 while the router still reported
    `enabled`. An example in a watched directory must be comments only.
  - A `customRequestHeaders` middleware is rendered verbatim by Traefik's
    `/api/rawdata`. The dashboard router that served it was deleted for exactly
    this reason. Never route a Traefik API path that echoes middleware config.

If a credential is ever committed, treat it as compromised: rotate it first,
then rewrite history. Removing it in a follow-up commit is not a fix.

### 6. The cluster tier (in `bothy-ops`) is three locks, and the innermost is the cluster's

`apps/bothy-ops` (the `kube.py` half; `bothy-kube` was its own container until
2026-09) gives the web UI an OpenShift-console subset on the local Kubernetes
cluster, only in the namespaces `thales-dev` and `thales-pre-prod`, and backs the
Cluster page (`/control/cluster`). Since 2026-09-17 that is 29 actions:

| Group | Reads (`viewer`) | Changes (`operator`, confirm) |
|---|---|---|
| Deployments | `deployments`, `rollout-status`, `rollout-history`, `events`, `logs` (tail <= 500, `previous`, `container`, SSE follow <= 300 s) | `rollout-restart` (click), `pause`/`resume` (click), `scale` 0..3 (click; the name typed to scale to 0), `set-image` (click), `rollback-to-revision` (click) |
| Pods | `pods` (namespace or one deployment) | `delete-pod` (click), `delete-completed-pods` (type-name) |
| Jobs | `jobs`, `job-logs` | `delete-job` (type-name), `run-template` (type-name) |
| ConfigMap `thales` | `configmap` | `patch-key`, `patch-key-and-restart` (type the KEY) |
| Views | `services`, `routes`, `ingresses`, `persistentvolumeclaims`, `networkpolicies`, `resourcequotas`, `limitranges`, `namespace-events` (polled) | - |

That scope is the dev box's. On an installed box (the `cluster` module) the
namespaces are `--cluster-namespaces` and the one ConfigMap is
`--cluster-configmap` (#582). Neither has a default: without the first, bothy-ops
acts in no namespace; without the second, no ConfigMap is editable and the Role
that `scripts/cluster-auth.sh` renders has no `configmaps` rule at all (never an
empty `resourceNames`, which RBAC reads as every name).

It is built so that any one lock failing still leaves the other two:

| Lock | What it enforces | Where |
|---|---|---|
| **Edge** | One exact `Path()` per action plus one for `GET /-/api/kube/catalog` - no `PathPrefix`, no `Host()`. Reads behind `sso-viewer`, changes behind `sso-operator` (both defined in `bothy-gates.yml`). Client `X-Auth-Request-*` stripped. | `edge/dynamic/bothy-ops.yml` (`bothy-ops-kube-*`, generated) |
| **Service** | Catalog ids must map 1:1 to hard-coded handlers, and every catalog job template must be in the image, or the service **refuses to start**. Namespace enum; RFC 1123 names (`fullmatch`, no dots, no slashes); declared params with bounds; `image` params must be an OCI reference with a tag or digest **and** start with `thales/` or `localhost:5000/thales/` (a rollback may not restore what set-image would refuse); ConfigMap actions name only `thales` and change only the **22 allowlisted keys**, each value fullmatching its own pattern and each pattern a bounded range rather than "a number" (so an order-of-magnitude typo is refused, not only a non-number) - and `kube.py` refuses a key the ConfigMap does not already have, so an action that edits keys cannot add one; `run-template` names one of `migrate`, `seed-identity`, `seed-reference` and the Job body is a file baked into the image - a request that carries a body or an image is refused; `delete-pod` only deletes a pod whose controller chain (walked on the apiserver, by uid) ends at a Deployment or a Job; `type-name` checked server-side; JSON-only POST; cross-site `Sec-Fetch-Site` refused; one TSV audit line per request, including refusals. | `apps/bothy-ops/{guard.py,catalog.toml,kube.py}`, `k8s/job-templates/`, `apps/bothy-common/bothy_common/{http,names,audit}.py` |
| **Cluster** | ServiceAccount `bothy/bothy-kube` with a Role in **each target namespace only**, **generated** from the `rbac` each action declares: deployments get/list/patch, deployments/scale get/patch, replicasets get/list, pods get/list/delete, pods/log get, jobs get/list/create/delete, configmaps get/patch **by resourceNames `thales` only**, and list on events, services, routes, ingresses, persistentvolumeclaims, networkpolicies, resourcequotas, limitranges. **No** pods/exec, pods/attach, pods/portforward, secrets, watch, update, deletecollection, escalate, bind, impersonate, wildcard, namespace, or ClusterRole. And **above** the Role, a Kyverno admission policy no account here can get around - see below. | `k8s/rbac/bothy-kube.yaml` |

**The lock policy widens the key list, by category (2026-12).** Settings >
Locks holds one switch per `[configmap_reasons]` category. **They start OPEN**
(owner, 2026-12-03): a ConfigMap is the user's project configuration, not
BothyBox's, so `locks.register` writes `{"locked": false}` once for every
never-written `configmap` switch; an admin may lock any of them, and a restart
never reopens one. Readers still treat anything but an explicit false as locked.
An open category makes the keys `guard.Policy.reason_for` puts in it editable
under **one generic rule**, `guard.POLICY_PATTERN`: any one line of at most 256
characters, empty included, no control character but tab. It is wider than the
compose rule on purpose - a ConfigMap value reaches the apiserver as a JSON
string and nothing interpolates it, so `$`, quotes and spaces are inert here.
Never a pattern from a row or a request; an allowlisted key keeps its own rule. **bothy-ops decides here**, because it is
what patches: `cmlocks.py` reads the switches through the settings store's
read-only unix socket (its directory bind-mounted read-only by
`compose.cluster.yml`; the store answers its own uid only, which bothy-ops
shares) on every `configmap` read and every key change, and any failure to read
them is "nothing unlocked", so a relock holds from the next request. A key whose
live value is multi-line is refused even when open, after the read and before
any write, so it cannot be flattened from a table cell. It adds no route, no gate, no RBAC and no ConfigMap: the Role, the
`thales`-only scope and the type-the-KEY confirmation are unchanged.

**One hand-written file.** `apps/bothy-ops/catalog.toml` is the only place the
actions, their roles, their params, the allowlists and the grants are written.
`scripts/gen-ops-wiring.py` (`just ops-wiring`) generates the edge routers, the
Role, the `just kube-token` can-i rows and the UI's dev catalog from it, and
`guard.load_catalog` refuses - before anything is generated - an `rbac`
declaration of secrets, exec, attach, portforward, watch, escalate, bind,
impersonate, a wildcard, a namespace, `create` on anything but jobs, `delete` on
anything but pods and jobs, or `patch` on anything but deployments(/scale) and
configmaps. `checks/wiring.py` re-runs the generator and fails on drift, and
asserts the same refusals on the generated Role itself; CI runs `--check`. The UI
no longer carries a copy: it reads `GET /-/api/kube/catalog`.
`checks/api_kube.py` drives the real handlers against a stand-in apiserver over
real TLS that counts requests, so every refusal is shown to reach nothing.

**What lock 3 alone leaves, stated plainly.** Before 2026-09-17 a total
compromise of this process yielded restart, scale and logs. It now yields: patch
any deployment's pod template (image included) and create Jobs, in two dev
namespaces. **That is the power to run code there**, with whatever those
namespaces' pods can reach - including the `thales` Secret, which the Thales pods
and the templated Jobs mount as files. The registry, key and template allowlists
are lock 2 only; the Role cannot express "only this image". What lock 3 still
guarantees: no shell from a browser (no exec, attach, portforward), no Secret
value through the API (no secrets verb at all, and the Job pods get no
service-account token), no ConfigMap but `thales`, no RBAC change, nothing
outside the two namespaces and nothing cluster-scoped. `deployments: patch` was
already granted before (rollout-restart), so the widening is `jobs: create`,
`configmaps: patch` and what the service now chooses to send.

**A fourth lock nobody here can unlock: Kyverno denies a Secret as an
environment variable.** This is arguably the strongest single constraint on this
tier, and until 2026-10-07 it was written down only in a comment in
`k8s/rbac/bothy-kube.yaml`. The ClusterPolicy `thales-secret-handling`, rule
`no-secret-env-vars`, with `Enforce` as its failure action, matches Pods in
`thales`, `thales-dev`, `thales-pre-prod` and `thales-prod`, and denies both
`env[].valueFrom.secretKeyRef` and `envFrom[].secretRef`. It is an **admission**
policy, so it is not a grant that could be widened: **not even cluster-admin can
inject a Secret as env in these namespaces**, and neither can a total compromise
of this process holding `deployments: patch`. A Secret's value reaches a Thales
process only as a **file** under `SECRETS_DIR`. (Its stated reason is not
primarily this boundary: an env var is frozen at process start, so a rotated
Secret never reaches the running pod, and it shows up in `oc describe pod`. The
boundary is the side effect, and it is the side effect that matters here.) The
same policy's `no-subpath-mounts` rule exists for the other half of that
argument - a `subPath` mount is never refreshed by the kubelet.

That is why "make the cluster env editable" has a floor. Of the 79 environment
names that reach a Thales process, 70 come from ConfigMap `thales` (22 of them
editable here), **9 are literal in a pod template** - no handler, no param type,
and patching a pod template is the worst case above, so widening toward it is its
own decision - and every Secret value is a file by policy, permanently.

**The confirm levels in the table above are checked, not retyped.**
`scripts/checks/doc-facts.sh` reads `catalog.toml` and holds every row of it:
each operator action must appear with the level the catalog declares, each
`escalate` must be stated, and **every** action in the catalog must appear in the
column its `role` puts it in. It is held rather than generated for this
document's usual reason - the cell has to read as English inside an argument -
and it earned the check on 2026-10-07, when five of the twelve were wrong:
`scale`, `set-image` and `rollback-to-revision` were written `type-name` and are
`click`, and `delete-completed-pods` and `delete-job` were written `click` and
are `type-name`. Every one of those sentences was correct while design decision 7
was being argued; the catalog moved to "the level follows REVERSIBILITY, not
loudness" and the table did not move with it. This drift runs in both directions,
and both hurt: stated harder than it is, a reviewer believes a guard rail exists
that does not; stated softer, an operator writes a runbook step that stops
mid-incident to ask for a name to be typed.

**The cluster is optional, and its absence is a 503, not an outage.** minikube's
`thales-scc` network and the token mount live in
`apps/bothy-ops/compose.cluster.yml`, which `just up-apps` adds only when that
network exists (`just up-kube` is gone). Declared in `compose.yml` itself, a
missing external network would fail the whole `bothy` project - the file editor
and container actions with it. Without the overlay, or with the apiserver down or
the token absent, every kube verb answers **503 "cluster unavailable"**; no
request is sent anywhere, `/healthz` never calls the apiserver, and the container
half is unaffected. (`GET /-/api/kube/catalog` still answers: it is static data
from the image.) A TLS verification failure is deliberately NOT folded into
that 503: something answered that is not the apiserver the token was issued for,
and that is a 502.

**The credential.** A long-lived ServiceAccount token Secret
(`bothy/bothy-kube-token`), written by `just kube-token` to
`apps/bothy-ops/secrets/` (mode 600 inside a 700 directory, gitignored, and
outside the image build context by `apps/.dockerignore`'s allowlist) and mounted
read-only by the overlay. The in-cluster identity keeps the name
`bothy/bothy-kube`: renaming it with the container would have revoked a live
token to re-issue identical grants under a new name. It is long-lived rather than a bound `kubectl create token
--duration` token because this box runs unattended: an expiry nobody is watching
fails silently, and a Secret token can be revoked exactly and at once
(`just kube-token --revoke`, or `--rotate`). The trade is that a leaked copy
stays valid until someone rotates it. What it can do is bounded by the Role, not
by its lifetime.

**The networks.** `opsnet` holds traefik and bothy-ops and nothing else (the
way in; it replaced `kubenet` and `controlnet` in 2026-09). `thales-scc` is
minikube's own network (the way out, to `https://192.168.49.2:8443`, TLS verified
against the cluster CA). Traefik is **not** on `thales-scc`, nor on
`controlsocknet`. There is no published port.

**The deletes.** `pods: delete` can delete a running pod. `delete-completed-pods`
only deletes pods the apiserver lists with `status.phase=Succeeded`, re-checks
the phase per pod, and sends a UID precondition. `delete-pod` deletes one pod
only after walking pod -> ReplicaSet -> Deployment (or pod -> Job) on the
apiserver and matching uids at each step, with a UID precondition - a bare pod,
a StatefulSet's pod, or a pod whose owner reference lies is refused. A controller
recreates what either deletes, so the worst case is a restart. `delete-job` uses
`propagationPolicy: Background` and a UID precondition.

**Verified against the live cluster, 2026-09-17** (the generated Role applied,
a throwaway bothy-ops built from the branch on `thales-scc` with the live token,
driven from a second throwaway container): rollout-history, rollback of
`thales-dev/frontend` to the previous revision and back (pods Ready each time),
pause/resume, set-image to the same image, delete-pod on the frontend pod (a new
Ready pod in 8 s), run-template `migrate` (Complete, its logs, then delete-job),
patch-key `LOG_LEVEL` to its current value, and every view. Refused before
reaching the cluster: `kube-system`, an action named `secrets`, ConfigMaps other
than `thales`, the key `DEMO_LOGINS`, `LOG_LEVEL=trace`, an image from
`docker.io`, a template named `../migrate` or `seed-scenario`, and `exec`. The
can-i table (101 rows) matched: every granted verb yes; exec, attach and
portforward (as real `--subresource` probes), secrets, watch, `create namespaces`,
escalate, bind and impersonate no.

**A trap in the verification itself.** `kubectl auth can-i get pods/exec` does
NOT ask about the exec subresource: it reads `TYPE/NAME` and asks about a pod
*named* `exec`, so it answers `yes` for any account that may get pods. The old
hand-written rows (`create pods/exec`, `get pods/log`, `patch
deployments.apps/scale`) passed without asking what they printed. The generated
rows pass `--subresource`; `scripts/gen-headlamp-token.sh` had the same bug and
was fixed with it.

To repeat it: `just kube-token` applies the Role and prints the can-i table (it
exits non-zero if any row is unexpected), `just ops-wiring check` proves the
generated files match the catalog, and `apps/bothy-ops/checks/run.sh --offline`
(`just ops-check offline`) runs the offline suite.

**The third cluster identity: `bothy/bothy-collector` (2026-09-23).** The
cluster tier is not the only thing on this box that talks to the apiserver. The
portal's discovery timer (`apps/bothy-collector/collect.py`, every 30 s, host
systemd) reads the cluster to draw the cluster panel, and until 2026-09-23 it did
so as **devssh with `~/.kube/config`** - which on minikube is the admin client
certificate, user `minikube-user` in group **`system:masters`**. That group is
checked *before* RBAC and short-circuits it, so the widest credential on the box
belonged to the one component with the narrowest job. Nothing in `collect.py`
ever used it: five `kubectl get <plural> --all-namespaces` calls, no name, no
write.

It now runs as a ServiceAccount whose whole grant is **`list` on namespaces,
services, deployments, ingresses and routes** - no `get` (so not even one named
object), no `watch`, no pods, no pod logs, no ConfigMaps, no Secrets, no verb
that changes anything, anywhere. Declared in
`apps/bothy-collector/reads.toml`, which `scripts/gen-ops-wiring.py` renders into
`k8s/rbac/bothy-collector.yaml` **and** the can-i rows `just collector-token`
prints, so the Role cannot drift from the calls and CI fails on either
(`gen-ops-wiring.py --check`). `collect.py` builds each kubectl argv from the
same rows, so a call that is not declared cannot be made.

It is a **ClusterRole**, unlike `bothy-kube`'s per-namespace Roles, and that is
forced rather than convenient: `--all-namespaces` is one cluster-scoped LIST that
no namespaced Role can authorise, and the namespaces themselves are *discovered*
(any namespace that is not a Kubernetes system namespace), so there is no
allow-list to bind Roles in. The cost, stated rather than hidden: the account can
enumerate those four namespaced kinds in `kube-system` too, which `collect.py`
throws away client-side. It still cannot read a Secret, a ConfigMap, a Pod or a
log there, and cannot change one byte in any namespace.

The credential is a kubeconfig at `apps/bothy-collector/secrets/kubeconfig` (mode
600 in a 700 gitignored directory), issued by `just collector-token`
(`--rotate`/`--revoke`), for the same long-lived-token reasons as `bothy-kube`
above. `collect.py` falls back to the ambient kubeconfig when that file is absent
- a fresh clone must still render a cluster panel - but **prints a line saying it
is doing so**, naming the admin certificate. A silent fall-back is how the
original privilege survived unnoticed.

### 7. The Settings admin reads (in `bothy-ops`) disclose metadata, never a secret

Added 2026-09-17 with Settings v2 (`docs/plans/settings-v2.md`). Four exact
`Path() && Method(GET)` routers in the hand-written `edge/dynamic/bothy-admin.yml`,
all behind `sso-operator` - not `viewer`, because each says more than reading the
box needs: `/-/api/admin/users`, `/credentials`, `/backups` and `/audit`. Every
request, refusals included, is a line in `apps/bothy-ops/audit/admin.log`.

- **Users** come from Keycloak's admin REST API through the confidential client
  `bothy-admin` (`scripts/keycloak-admin-client.sh`, `just admin-client`), whose
  service account holds realm-management **`view-users` only** - the script removes
  any other realm-management role it finds. Not `view-clients`: that can read every
  client secret in the realm. Not `manage-users`: there are no user writes. Its
  secret is a file in `apps/bothy-ops/secrets/` (denied to Files), mounted only by
  `apps/bothy-ops/compose.admin.yml`. Keycloak is reached at `http://BOX_IP:8090`,
  the address oauth2-proxy already uses, because Keycloak lives on `devnet` and
  bothy-ops must not (rule 2). Every field is copied into an allow-listed shape;
  credential entries keep `type` and `createdDate` only. Verified live: the token
  gets 200 on `/users` and 403 on `/clients`, `/roles` and `POST /users`.
- **Credentials and backups are computed on the host**, not in the container.
  `apps/bothy-ops/inventory.py` (a systemd timer, `host/systemd/bothy-inventory.*`)
  reads `.env` to learn only key names, "is it set" and "is it a public
  placeholder", stats the credential files and `~/backups`, and writes
  metadata-only JSON, mode 600, to `~/.local/state/bothy/inventory/`. bothy-ops
  mounts that directory read-only and re-filters every row to an allow-list. `.env`
  and `~/backups` are never mounted into a container, so bothy-ops - which can
  already stop the databases - does not also hold every password.
  `checks/test_inventory.py` feeds a `.env` of sentinel values and asserts no
  8-byte piece of one reaches the file or the response, including after a
  generator adds a `value` field. Verified live against the real `.env`: zero hits
  for every credential value in all six responses.
- **Audit** reads bothy-files' `writes.log` and `patches.log` from a read-only
  mount; bothy-files stays their only writer.

Rotation from the interface is not built: the page shows the command. User writes
(role grants, password resets) are not built either; they need their own
operator routes, a type-the-name confirmation and a `manage-users` client first.

### 8. Updates: the browser asks, the host decides, and only for what `main` pins

Added 2026-09-19 (build steps 3, 4, 5 and 7 of `docs/plans/updates.md`; step 6,
BothyBox updating itself to a green release tag, the same day; step 8, the cluster
add-ons and the Postgres major, 2026-09-22; the two asks below, 2026-10-06; one
allowlisted compose value, 2026-10-11, which added **no router** - it is a plan
kind on the routes already here, as the group was). **Still seven** exact
`Path() && Method()` routers in the hand-written `edge/dynamic/bothy-updates.yml`
(kept out of the generated `bothy-ops.yml`): `GET /-/api/updates/status`, `/plan`
and `/job` behind `sso-viewer`, and `POST /-/api/updates/request`,
`POST /-/api/updates/unpause`, `POST /-/api/updates/discover` and
`POST /-/api/updates/autorun` behind **`sso-operator`**. Every request, refusals included, is a line in
`apps/bothy-ops/audit/admin.log`.

- **Discovery and plans run on the host**, not in a container:
  `apps/bothy-ops/discover_updates.py` (a systemd timer,
  `host/systemd/bothy-updates-discover.*`, every 6 h - and once more at the end of
  any executor run that did work, because a job that applied, refused or rolled
  back has made what the last run wrote a statement about a box that no longer
  exists; `updater/asks.rediscover`, decided by the host, never asked for).
  It reads the pins from the
  repo, runs `docker inspect`, `kubectl get` and `helm list` (all read-only), and
  asks the public registries with **anonymous** pull tokens, GitHub's releases
  API unauthenticated and the helm index. It holds no credential and pulls
  nothing. It writes `~/.local/state/bothy/updates/available.json` and one
  `plans/<component>.json` per component (600 in 700), which bothy-ops mounts
  **read-only** and re-filters to an allow-list, and a node-exporter textfile
  (`~/.local/state/bothy/textfile`, 755/644 because node-exporter runs as
  `nobody`, mounted read-only on a dedicated directory).
- **Applying is SECURITY.md "shape 3", reached through "shape 1".** The request
  route makes bothy-ops write ONE file into `~/.local/state/bothy/updates/spool`
  - its only read-write mount besides its audit dir (`checks/wiring_updates.py`
  asserts both) - and answer 202. It runs nothing. The host's
  `bothy-updater.path` starts `bothy-updater.service` (devssh, oneshot,
  `NoNewPrivileges`), which takes a global `flock` and treats the spool as
  hostile: only a regular `<32 hex>.json` of at most 4 KiB, opened
  `O_NOFOLLOW`, with an exact key set; anything else is removed; a request is
  unlinked before it runs (at most once). It then **re-validates against
  `updates.toml` and a plan it recomputes itself**, and refuses unless the plan id
  matches. Every command is a fixed argv list; nothing from the request reaches
  one except as a catalog lookup key.
- **What a total compromise of bothy-ops can make the host do** - the honest
  statement, since devssh is in the `docker` group and so root-equivalent over
  Docker whatever runs as it. **Two things, not one** (the second added
  2026-10-11; it is stated here in the same commit that built it).

  **One: deploy what `main` pins.** For a component of class `stateless`,
  `timeseries` or `app-db` in `updates.toml`, **deploy the image the checked-out `main`
  already pins** - reviewed, merged and on `origin/main` - which `just up` would
  deploy anyway, at a moment of its choosing, and only through the same
  pre-flight (fresh backup, disk, health and canaries green, the recipe touching
  nothing else). It cannot choose a version, an image, a file, a recipe or a
  command: the plan id is a hash the host computed from files the host reads.

  **Two: set one allowlisted compose value.** For a key named in
  `updates.toml`'s `[config_keys]` - **one** key today,
  `GF_USERS_DEFAULT_HOME_DASHBOARD_PATH` on Grafana - **choose a value, from a
  bounded set, on a key somebody allowlisted**, and have the host splice it into
  that one `environment:` line and run the component's own recipe. That is a
  widening of the clause above and it is written here as one: it **can** now
  choose a *value*. It still cannot choose the version, the image, the **file**,
  the service, the line, the recipe or the command - every one of those comes
  from the catalog and from the host's own read of the compose file, and the plan
  id is still a hash of exactly those. The value is the one field of any request
  in the spool that is not a lookup key, and it is bounded three times: by its
  shape (one trimmed line, no quote, `#` or space), by the catalog's regex in
  bothy-ops, and by **the same regex again on the host**, read from the host's
  catalog rather than from the request, when the executor claims the file
  (`spool.validate_against_config` -> `configvalue.value_ok`). It then reaches a
  single-line file splice - never an argv, never a shell, never a template.
  The splice re-parses and refuses unless exactly the one line changed, so a
  value cannot reach a second key or a comment (`updater/composeenv.py`).

  **What bounds the allowlist is recoverability, which is the owner's own
  criterion**: a value may be on the list only if its being wrong still leaves
  you able to reach the box and fix it. That is what makes the automatic revert
  below sufficient rather than hopeful - a revert in the host executor can save
  you from a Grafana that will not start, and could not save you from a Traefik
  that will not route, so the list refuses exactly the values the revert could
  not cover. `[config_reasons]` states, per key, which of those it is.

  **The lock policy widens the list, by category, at an admin's word
  (2026-12).** Settings > Locks holds one switch per `[config_reasons]`
  category, kept in the settings store and written only behind `sso-admin`. An
  unlocked category makes each of its keys editable under **one generic
  pattern** (`updates.POLICY_PATTERN`: one line, 1-64 of `A-Za-z0-9._:/@,+=%-`,
  never twelve digits - so no space, quote, `#` or `$`), never a pattern taken
  from a row or a request. That trades the recoverability criterion above for an
  admin's explicit decision, and the automatic revert still runs. **The host
  decides**: it reads the switches over the store's unix socket
  (`updater/lockpolicy.py`) when discovery writes the rows **and again when the
  executor claims the request**, so a relock holds from the next claim whatever a
  page still shows; any failure to read them is "nothing unlocked". bothy-ops
  never reads the policy - it only accepts a host row whose category its own
  catalog derives too. Four categories never unlock as a splice whatever the
  switch says: `socket-acl` and `boundary` (the store also refuses to unlock them
  over HTTP), and `secret` and `env-indirection`, whose line is a `${...}`
  pointer into `.env`. The denied files (`CONFIG_DENY_FILES`/`_PREFIXES`) stay
  denied.

  **The lever a config change adds, and the three it does not.** It adds one
  write to the working tree beside the rollback's: the spliced line, left
  uncommitted on purpose, which until it is committed makes `plans._git_gate`
  refuse an *image* plan for every component pinned in that file - a denial of
  the updater by a compromised bothy-ops, bounded to that file, visible in `git
  diff` and named in the refusal. It adds no new route, no new gate, no new
  mount and no new class: the request rides `POST /-/api/updates/request` behind
  `sso-operator`, the rows ride `GET /-/api/updates/plan?config=`, and the job
  is `Execution`'s pre-flight, snapshot, scope rule and canaries unchanged. It
  can never restore data - a config job's revert is the value going back, and
  there is no code path from one to `classes.restore` at all - so it cannot be
  used to roll a volume back to an older state. And it is **never the `auto`
  actor**: bothy-ops refuses to write that name (403), the executor refuses it
  again when it claims the file, `auto.decide()` has no path to a config plan,
  and `auto._write_request` asserts the single-component key set, which carries
  no `kind` - four independent refusals.

  **Values Settings holds are applied, never spliced (#318, 2026-12).** A
  `secret` or `env-indirection` key whose compose line is exactly one
  `${VAR}` / `${VAR:-d}` / `${VAR-d}` pointer, where VAR is a key of the store's
  module `env` and not in `envkeys.NEVER_HTTP`, becomes appliable when BOTH its
  row's category and the store's own switch for VAR (`secret` for a secret,
  `env-indirection` otherwise) are unlocked. **Who writes:** only the settings
  service, through its own `sso-operator` routes, its own NEVER_HTTP refusal and
  lock check, with `if_version`; nothing in the updater or bothy-ops writes the
  store. **Who applies:** the host, on a `kind: "env-apply"` spool request that
  names component, service and key and **no value**, written by bothy-ops on the
  same route and gate (never the `auto` actor) only for a host row whose `store`
  field it re-derived against its own catalog and its own copy of envkeys.py
  (loaded by path; one file, so the list cannot drift). The executor re-reads the
  lock policy at the claim and again in pre-flight, recomputes the plan id, runs
  the image job's pre-flight and scope rule (every service pointing at VAR may
  change, any other drift refuses), and refuses "nothing to apply". **What the
  rollback can do:** run the recipe again with VAR=<the value the container ran>
  in its *environment*, which beats Settings for that run - so the service runs
  the old value again. **What it cannot:** change the store; Settings still holds
  the new value and the next `just up` applies it, which the note says. No data
  restore exists on this path either. **Secrets:** a row carries a secret's
  variable name and never its value, length or hash (bothy-ops drops one if a
  host row carried it); the old value read from `docker inspect` is kept in
  memory and in `<snapshot>/env.json` (0600, in the 0700 snapshot directory) and
  nowhere else - every step detail, error and note is scrubbed of both values
  before it is recorded. A secret leaves the store only into `rendered.env` (0600)
  and that snapshot file.

  Its remaining levers are timing (a Loki snapshot stops Loki for seconds), disk (a
  pre-update snapshot, kept 3 per component, behind a free-space check) and
  noise (a refused request is a history line). It can edit none of the records:
  `status.json`, `history.jsonl` and the executor's `audit.log` sit in the
  directory it mounts read-only.
- **BothyBox itself (class `own-code`, build step 6)** widens that by exactly one
  thing: for component `bothy`, **fast-forward the checkout to the newest
  release tag** that is on `origin/main`, ahead of HEAD, names its own
  `VERSION`, and whose commit's GitHub check runs all passed - then rebuild and
  restart bothy-web, bothy-files and bothy-ops from it. It still chooses no
  version and no commit: the target is derived on the host after a `git fetch`.
  The plan refuses a dirty or untracked tree, a diverged checkout, a tag that is
  not green or not on `main`, and any release that changes
  `apps/bothy/compose.socket-proxy.yml` - the socket proxies stay a manual
  update, because `just up-apps` would otherwise recreate the auth boundary as a
  side effect of a UI click. Its worst case is therefore "move to a release CI
  passed on `main`, at a moment of its choosing", and a failed verify (or a dead
  executor) puts the previous commit and images back through a `systemd-run
  --user` timer armed before the checkout moves. That `git reset --hard` is the
  one destructive write, and it is safe only because pre-flight proved the tree
  clean; an edit made inside the window is saved first.
- **The updater never runs the code it is deploying.** Its units run
  `~/.local/lib/bothy-updater/current` - a copy of the updater's files exported
  from git by `just install-updater` - never the checkout. A release that
  changes the updater only stages its copy beside `current`; switching is a
  person running `just install-updater` on the host. So a release cannot change
  the program that validates the next request without someone choosing to.
- **There are two writes to the tree, and both are one line.** The first is a
  rollback's: the old image goes back on the pin line (every pin line of the
  component - Keycloak has two), a single-line edit that aborts unless the line
  still reads exactly what the plan recorded, left uncommitted so the next
  `just up` keeps the working version. The second (2026-10-11) is a **config
  value's**, below, which is the same kind of edit to a different kind of line
  and aborts under the same rule.
- **One allowlisted compose value (plan kind `config`, 2026-10-11).** The whole
  of this is `updates.toml`'s `[config_keys]`, `updater/composeenv.py` and
  `updater/configvalue.py`, and it rides the routes that already exist.
  - **The host locates, splices and verifies - not bothy-files.**
    `updater/composeenv.py` is `apps/bothy-files/yamlpatch.py`'s idea without its
    parser, for the reason `pins.py` already gives for the pin line: the host
    `python3` has no `ruamel`, and the updater is the last process on this box
    that should hold a third-party parser. It scans with the same indentation
    rules `discover_updates.compose_service` and `pins.locate` have used since
    the updater existed, splices one character span, and then refuses unless the
    key re-reads as exactly the new value, the line count is unchanged, **every
    other line is byte-identical** and no other environment key in the file
    moved. A comment cannot be lost by a write that provably did not touch its
    line. It refuses outright to touch a quoted scalar, a folded or block scalar,
    an empty value, a list-shaped `environment:`, or a `${...}` pointer into
    `.env` - which is one of four independent refusals a secret meets, the others
    being the key-name rule in `load_catalog`, the `[config_reasons.secret]`
    category and the standing refusal to render `.env` values anywhere. The two
    readers are proved to agree rather than merely both existing:
    `apps/bothy-files/checks/composeenv_agrees.py` runs this locator against
    ruamel's `lc.value()` over every compose file in the repository and fails on
    one character of disagreement.
  - **The host owns the undo, and runs it whether or not a browser is watching.**
    Apply, then the component's own health and canary checks inside
    `verify_timeout`; if they do not come green the executor writes the old value
    back, runs the recipe again and verifies again. The old value is the host's -
    it is in the plan the host computed, in the job record and on disk in the
    snapshot's `config.json`. This is what makes the whole design safe when **the
    UI is the thing that broke**, and it is why the allowlist's criterion is
    recoverability: the one fault class a revert here cannot cover is the one the
    allowlist refuses.
  - **A config job is strictly smaller than an image job.** Same pre-flight
    (fresh backup, disk, health, the canaries green *before*), same class
    snapshot, same `compose_scope` rule - `just <recipe>` must recreate that one
    service and nothing else, by the same compose config hashes. And three
    narrowings: the image never changes, so the first-start migration that makes
    Grafana and Keycloak one-way never runs (which is why class `app-db` is on
    `updates.CONFIG_CLASSES`); **no data is ever restored**, because a restore is
    the only step that loses data and a value going back cannot need one; and the
    plan is `confirm: click`, because the level follows reversibility and the host
    puts the value back by itself.
  - **The locked set is the irreducible one**, each key carrying its own sentence
    in `[config_reasons]` so no row is refused without saying why: the
    socket-proxy ACL (`CONTAINERS=0` is what makes `POST=1` safe - the single
    worst edit in the repository, locked twice, by file and by name), everything
    in the edge, the sign-in chain and BothyBox's own services, every `.env` secret
    and every `.env` pointer, `edge/dynamic/` (generate-never-free-edit),
    one-way data migrations, and `editing-model.md` class C - `volumes`,
    `privileged`, `cap_add`, `command`, `entrypoint`, `network_mode`, socket
    mounts - which stay "diffs, reviewed by a human". Measured on 2026-10-11:
    124 environment names in this repository's compose files, 102 of them
    belonging to a catalog component, **one** of those allowlisted.
- **One-way components (app-db: Grafana, Keycloak; step 5)** add two levers,
  both bounded: a pre-update snapshot (Grafana stopped for the volume tar; a
  `pg_dump -Fc` of the keycloak database) and, on a failed verify, a RESTORE of
  that snapshot, which discards whatever was written since it - seconds to
  minutes. Their plans require the component's id typed (`confirm:
  type-name`), checked by bothy-ops and again by the executor. The postgres
  credentials for the dump come from the host's `.env` and reach `docker exec`
  as environment, never argv; the canaries' secrets (the Grafana admin login,
  the `bothy-admin` client secret, the seeded sign-in) go to the probe on
  stdin, and nothing they return - a token included - is recorded beyond
  "there was one".
- **The policy is code, not catalog.** `updates.load_catalog()` refuses `auto` on
  a one-way component, on the auth boundary, and on any class outside
  `AUTO_CLASSES` (stateless, time-series); `effective_channel()` makes a minor of
  an auto component `notify` and any major `manual`. The updater's own classes
  (`updater/classes.py`) are a separate, code-reviewed list: the boundary and the
  edge are refused at plan time; the database class is the Postgres MAJOR only
  (`updater/pgmajor.py`, below) and the cluster class has its own plan
  (`updater/cluster.py`, below); the one-way app-db class is
  handled for grafana and keycloak only, whose snapshot and restore are written
  for them; own code has its own plan (`updater/owncode.py`, above) and is never
  `auto` (its channel is `notify`, and `AUTO_CLASSES` excludes it).
- **The automatic channel (step 7) is a host timer, not a new power.**
  `bothy-updater-auto.timer` (03:30, `Persistent=false`) runs
  `updater/auto.py` as devssh on the host. Inside the `[policy]` window, after
  tonight's `stacks-backup.service` succeeded (unit result AND a fresh dump), it
  writes at most ONE request a night into the spool - the exact schema bothy-ops
  writes, with the actor `auto`, for an `auto`-channel component's **patch** plan
  - and the unchanged executor re-validates it like any other. bothy-ops refuses
  to write the actor `auto` itself (403), so the name in every record is the
  system's only when the system wrote it. A `rolled_back` or `failed` job pauses
  auto for that component in `~/.local/state/bothy/updates/auto.json` (600, in
  the directory bothy-ops mounts read-only): bothy-ops can SHOW a pause and
  cannot clear one. `POST /-/api/updates/unpause` (operator, audited) only drops
  `unpause-<id>.json` into the spool - an exact key set, the actor never `auto`,
  read `O_NOFOLLOW` - and the executor's loop clears the pause itself. The worst a
  compromised bothy-ops gains from this route is lifting a pause, after which the
  night job is still held to the window, the backup, doctor, one a night and the
  executor's whole pre-flight; `just update-unpause` is the shell path.
- **Cluster add-ons (class `cluster`, build step 8)** widen the host's reach to the
  cluster, and only as far as `just k8s-monitoring` already goes: for
  kube-state-metrics (a helm chart) and alloy-cluster (a DaemonSet image), move
  to the version `main` pins, through the NARROW part of
  `scripts/k8s-monitoring.sh` (`ksm` or `alloy`) - one add-on in namespace
  `monitoring`, never the other's pending pin. Rule 6 holds in both directions:
  the updater acts with the **operator's** kubeconfig and names the context on
  every kubectl/helm argv (never the current one), and it asks `kubectl auth
  whoami` and refuses any ServiceAccount - bothy-ops' namespaced token cannot be
  borrowed, and bothy-ops itself still gains no cluster grant: it can only name
  the component and the host's plan id. A rollback is `helm rollback` to the
  recorded revision or a `kubectl replace` of the objects saved before, and
  writes the old pin back on its line (uncommitted). Channel `notify`; never
  automatic (`AUTO_CLASSES` excludes it).
- **The Postgres major (plan kind `postgres-major`, class `database`, step 8)**
  is the one plan a click can never run. It requires the component's id typed
  AND a one-line maintenance note (10-500 characters), checked by bothy-ops and
  again by the executor, which also refuses the actor `auto`; the class is
  outside `AUTO_CLASSES` and the channel `manual`. It deploys only what `main`
  pins - the new major AND the new volume name `postgres<N>_data`, both pins -
  and performs the data move: the writers stopped, `pg_dumpall` into
  `pre-update/` (600 in 700; the superuser's credentials from `.env` reach
  `docker exec` / `docker run` as environment, never argv), a new volume and a
  temporary container with **no network**, a restore whose every error line is
  read, every database and row count compared with the dump, then compose's
  switch. The OLD volume is never touched after the dump and never deleted by
  the updater - nor is the new one; deleting either is a person's later command.
  The worst a compromised bothy-ops gains here is starting a merged, reviewed
  major at a moment of its choosing - and it cannot even do that without a note
  in `admin.log`. Until the move has run, `just up-data` refuses to start
  Postgres on the empty new volume (`scripts/pg-volume-guard.sh`).
- **The own-code rollback timer is not a channel.** It only ever restores the
  previous version of a job someone (or the night job, which never picks own
  code) asked for, and it disarms when verify passes.
- **The two asks that make the host RUN something read-only (2026-10-06)** are the
  same shape and widen nothing. `POST /-/api/updates/discover` writes one
  `discover-<32 hex>.json`; the executor's drain (`updater/asks.py`) claims it the
  way it claims an unpause - `O_NOFOLLOW`, a regular file of at most 4 KiB, an exact
  key set, never the actor `auto`, unlinked before it acts - and runs
  `discover_updates.py` as a **fixed argv built from `Config` alone**: nothing from
  the request reaches it, not even the id. Discovery pulls nothing and restarts
  nothing, so what a compromised bothy-ops gains is timing plus ONE bounded resource,
  the anonymous registry quota (per public IP, shared with every pull this box
  makes) - which is why the host refuses an ask inside `DISCOVER_MIN_SECONDS`, read
  off `available.json`'s own mtime in the directory bothy-ops mounts read-only.
  `POST /-/api/updates/autorun` carries one boolean and runs `auto.decide()`
  unchanged: the window, tonight's backup, one a night, the pauses and the narrow
  doctor, and only an `auto`-channel component's **patch** plan with
  `confirm: click` - a strict SUBSET of what the request route already queues; a dry
  run writes nothing at all. A real run's update request still carries the actor
  `auto`, because `auto` names who CHOSE the component, the level and the plan, and
  that is still the night job under its own gates; who asked it to run early is
  recorded beside it in `asks.json` (600, host-written, read-only to bothy-ops) and in
  `admin.log`. So the rule above holds unchanged: bothy-ops never writes the actor
  `auto` itself, and a record naming it is one the host wrote. **Neither route is
  `viewer`**, although neither deploys by itself: discovery rewrites `available.json`
  and every plan file - the facts the whole page is drawn from - and the night job's
  chain ends in a deploy.
- **Still not reachable from the browser, deliberately.** A component's **channel**
  is not editable from the page: moving one to `auto` arms unattended deployment, and
  `updates.toml` is `COPY`'d into bothy-ops' image, so writing it would need a
  read-write mount of the checkout - precisely what this section says bothy-ops does
  not have. Routing it through the `editor` config tier would be worse: a *lower*
  tier granting a privilege `operator` holds. A deliberate **rollback of a finished
  job** is not reachable either, because the host has no such plan kind - only the
  automatic rollback a failed verify runs. And `just install-updater` stays a person
  on the host, which is the whole reason a release only *stages* a new updater.
  **The config allowlist itself is not editable from the page** for exactly the
  same reason the channel is not: it lives in the same `COPY`'d `updates.toml`,
  and a tier that could add its own keys would have no allowlist. Adding one is a
  commit - a bounded pattern, a sentence, and the checks in
  `checks/test_config_values.py`.

### 9. The settings store (`bothy-settings`) has no route that returns a secret

Added 2026-12-02, the service half of #317 (`docs/plans/settings-store.md` s4, s5).
Nine exact `Path() && Method()` routers in the hand-written
`edge/dynamic/bothy-settings.yml`: `GET /-/api/settings/modules` and `/secrets`,
and `GET` and `PUT /-/api/settings/inbox`, behind `sso-viewer`;
`PUT /-/api/settings/value` and `/secret`,
`POST /-/api/settings/secret/generate` and `/secret/delete`, and
`GET /-/api/settings/audit` behind **`sso-operator`**.

- **No route returns a secret's value, and none can.** No route calls a decrypt
  function: the library's one decrypt path, `Store.reveal_for_projection`, is
  reached only by the renderer (`bothy_settings/render.py`, below), which writes a
  file and returns a status holding no value.
  `apps/bothy-settings/checks/test_server.py` and `test_env.py` write secrets over
  HTTP, call every route, and search every answer for six spellings of each value.
  The `/secrets` route returns metadata only: set, version, who, when and a keyed
  fingerprint.
- **A key nobody registered cannot be written.** The store refuses a put to a
  key outside its fields registry. Registered today: the lock switches and module
  `env` (below); on an empty store the only file it writes outside its database is
  a header-only `run/rendered.env`, which merges as nothing.
- **Its own network, holding exactly two.** `settingsnet` is traefik and
  `bothy-settings`, created `--internal`, so the service has no route out. It authenticates nobody, so
  reachability is authorisation (the `opsnet` precedent).
- **The master key is outside the state root and outside every backup**
  (`~/.config/bothy/key/master.key`, 0600). Only the one-shot
  `bothy-settings-init` mounts its directory read-write; the service mounts it
  read-only. A database without its key is refused, never re-keyed: a new key
  would orphan every secret in it. **Back the key up separately.**
- **Every write must carry `if_version`**: without one it is a 400, and a stale
  one is a 409, so a save is never a silent overwrite. Every write is one HMAC-chained audit row naming oauth2-proxy's
  user (`settings-deidentify` deletes any client-supplied identity header first).
- **The host reads through a unix socket, never through the edge** (record s9.3,
  `apps/bothy-settings/sockserve.py`). The same process serves
  `${STATE_ROOT:-~/.local/state}/bothy/settings/run/settings.sock`: `run/` 0700,
  the socket 0660, and every connection's `SO_PEERCRED` uid must be the service's
  own (`${PUID}`, the host owner); anything else, root included, is a 403 and a
  log line. It is **read-only** (one non-secret value, or a module's non-secret
  values) and refuses a secret field by name; writes over it come with #322. The
  host side is `apps/bothy-settings/hostclient.py`, stdlib only, failing closed
  with a typed error. `apps/bothy-ops/checks/wiring.py` holds that no edge file
  names it and no container but bothy-settings mounts its directory, with one
  pinned exception, **bothy-files**. It runs as the same uid and mounts all of
  `$HOME` read-only (`${HOME_ROOT:-$HOME}`), and a read-only mount does not stop
  `connect()` on a socket (verified with a container). Its web path cannot serve
  `~/.config` or `~/.local`: `deny_toplevel_dots` applies to the home root. But
  code running INSIDE bothy-files can already read `~/.config/bothy/key/master.key`
  and the store's database through that mount, which is the same exposure it has
  for `~/stacks/.env` through its repo mount. The read-only socket adds nothing to
  that: it serves only non-secret values, which the key and the database already
  give away. **Masking those paths in bothy-files' mounts must happen before #322
  adds writes over the socket.**
- **Module `env` holds the stack's `.env` keys, and is rendered to a plaintext
  file** (#318, store side; `apps/bothy-settings/bothy_settings/envkeys.py`,
  `render.py`). Its fields are exactly the keys `.env.example` names
  (`test_env.py` fails when the two drift). The four write routes refuse more
  for it than for any other module: a key in `envkeys.NEVER_HTTP` is a **403
  whatever any lock says** - the bootstrap-written keys (the five generated
  credentials, `BOX_IP`, `PUID`, `PGID`), every host path (`*_ROOT`,
  `BOTHY_BACKUP_MIRROR`) and the sign-in identities (`DEV_LOGIN_USER`,
  `KEYCLOAK_ADMIN_USER`), the env lock's `boundary` idea; any other non-secret
  is a 403 unless the `env-indirection` lock is explicitly unlocked, and any other
  secret unless `secret` is (anything but `{"locked": false}` is locked). A value
  is a string with no single quote, newline, CR or NUL (non-secrets at most 256
  characters), refused at write time by the library itself, so it cannot break or
  extend the file. After every write to the module, and at start, the service
  writes `${STATE_ROOT:-~/.local/state}/bothy/settings/run/rendered.env` - one
  `KEY='value'` per set field, **secrets decrypted** - 0600 in the 0700 `run/`,
  by temp file, fsync and rename, keeping the file it replaces as
  `rendered.env.prev` (0600). That is the same exposure as `~/stacks/.env`, which
  it is merged over: plaintext on disk, readable by the host owner, and by
  bothy-files' read-only home mount exactly as `.env` is through its repo mount.
  It is **not in any backup**: `scripts/backup.sh` archives only the named
  `bothy/trash`, `bothy/config-trash` and `bothy/tokens` from the state root
  (`scripts/checks/backup-restore.sh` asserts no `settings/` member), and the
  store's own backup is the SQLite file. A failed render never stops the service:
  it is logged, leaves the previous file in place, and shows as `render.ok: false`
  on `GET /-/api/settings/modules`. Each rendered secret writes a `projection`
  audit row (key only).
- **Per-person UI state is kept here, and is NOT audited per change** (added
  2026-12-02). `GET`/`PUT /-/api/settings/inbox` hold one JSON document per
  person - the inbox's read and dismissed marks - in the `user_state` table
  (schema version 2), outside the `fields` registry and outside the audit
  chain. The chain exists to answer "who changed the box's configuration, and
  when"; a row per click on a notification would bury those few rows under
  thousands that change nothing, and the marks are a person's own view, not the
  box's state. What holds instead: **whose document it is comes only from
  oauth2-proxy's identity header** (`X-Auth-Request-Email`, else `-User`), never
  from the body, and a request with neither is a 401 - not `actor()`'s
  `"unknown"`, which would make one shared document for everybody the edge
  failed to identify. A person reads and writes only their own row. It is
  bounded - 32 KiB per document, 8 documents per person, 100 people - and
  anything over is a 413, never truncated. It must never hold a secret, the
  service never logs its content, and it writes with `if_version` like every
  other write (409 when stale). It is in the backup (the whole SQLite file) and
  **not in the export bundle**: export is the portable configuration format,
  strict on import, and read marks are neither configuration nor meaningful on
  another box.

---

## Accepted risks

These are decisions, not oversights. They are listed here so that a reader can
judge them, and so nobody "fixes" one without understanding what it buys.

- **No authentication at the edge for anything that only reads.** SSO is
  attached to the file, config and control tiers and to nothing else. The
  tailnet plus each service's own `DEV_LOGIN_*` login are the remaining
  controls; the portal's own pages, the docs site and the read-only `/-/api/*`
  data plane have neither. This is a *time-boxed* state, not a permanent design
  - it is listed here so it is judged rather than discovered, and the rollout
  order is in [rule 1](#1-sso-enforces-on-the-tiers-that-change-things-and-nowhere-else-yet).
- **Plain HTTP everywhere.** TLS would mean a private CA installed on every
  device. The tailnet is already WireGuard, so the wire is encrypted regardless.
  Safe *only* because the tailnet is the transport - revisit the moment anything
  here is reachable from outside it. Under the name layer this also forced
  `--cookie-secure=false` and GitHub-over-Google as the SSO provider (Google
  rejects `http://` redirect URIs); with an IP:port callback, the plain-HTTP
  constraint still applies to whatever identity provider replaces it.
- **The Traefik API is exposed at four read-only paths under `/-/api/traefik/`**
  (routers, services, overview, version), unauthenticated. The old justification
  - "the dashboard already serves it" - no longer holds, because the dashboard
  is gone; these four paths are now the only reachable slice, which is the
  point. They return route and service names, no credential.
- **`.test`, never `.dev`** - kept as a rule for any future name layer. `.dev`
  is HSTS-preloaded; browsers force HTTPS and a plain-HTTP page never loads at
  all. Nothing on the box relies on a name today.
- **The portal publishes an inventory of the box** to any tailnet device: names,
  images, ports, health, labels, volumes, disk sizes, and every Prometheus
  metric and label value. Not `Env`, and not the metrics credential.
- **Sample credentials in `.env.example` are weak on purpose** - they are
  placeholders for a local dev box, and the file says so.

### Fixed, not accepted

Recorded 2026-08-12 so nobody re-files it and nobody reintroduces it.

| Was | Why it was a real finding | Fix |
|---|---|---|
| The Traefik dashboard router served `api@internal` unauthenticated | `/api/rawdata` renders middleware configuration verbatim, including the live `Authorization: Basic` header that `bothy-prom.yml`'s `customRequestHeaders` middleware injects. A read-only dashboard was handing out a credential | Router deleted; `--api.dashboard=true` became `--api=true`. `api@internal` survives only as the backend for four exact `Path()` rules |
| The portal's discovery timer read the cluster as `minikube-user` / `system:masters` (2026-09-23) | `bothy-collector` had no cluster identity, so it inherited devssh's `~/.kube/config`: the minikube admin certificate. `system:masters` is checked before RBAC and skips it, so a 30-second timer that lists five kinds of object held every Secret in the cluster, `pods/exec` on every pod, delete on everything, and the cluster itself - permanently, and while `bothy-ops` and Headlamp next to it were carefully scoped. **Nothing used any of it**: no `get` by name, no pod, no log, no ConfigMap, no Secret, no write - see `apps/bothy-collector/reads.toml` for the whole of what was used | ServiceAccount `bothy/bothy-collector`, a ClusterRole holding `list` on five kinds and nothing else, generated from `reads.toml` with the can-i proof beside it (`just collector-token`). Output before and after is byte-identical |

---

## A shell in the browser (#90), before it exists

Issue #90 asks for a terminal in the portal. **None of it is built.** This
section is written first, on its own, so that a change to the boundary can be
read and argued with before any capability exists to point at as already done -
the ordering the open-issues plan asked for.

### What the boundary is today

Two socket proxies run here (three until 2026-09, when the portal's read-only
proxy and bothy-control's read proxy merged into `bothy-socket-read`), both in
`apps/bothy/compose.socket-proxy.yml`, and neither can exec:

| Proxy | Grants | Refuses |
|---|---|---|
| `bothy-socket-read` (`:104`) | `CONTAINERS: 1` (`:107`), `SYSTEM: 1` (`:108`) | `POST: 0` (`:113`), `EXEC: 0` (`:114`), and every other family written out as `0` |
| `bothy-socket-write` (`:162`) | `POST: 1` (`:165`), `ALLOW_RESTARTS`/`ALLOW_START`/`ALLOW_STOP` `1` | `CONTAINERS: 0` (`:172`), `EXEC: 0` (`:173`) |

The read/write split is the one the merge deliberately kept: no proxy holds
`POST: 1` with `CONTAINERS: 1`. `EXEC: 0` appears on both, stated rather than left
to a default, each with the comment *"container exec == root on this box"*.
`apps/bothy-ops/checks/grants.py` asserts that the variable is written down at
all and that its value is `0`, and sweeps every compose file in the repo for a
proxy holding the dangerous pair. `apps/bothy-ops/control.py`'s header lists exec
first among what it *"deliberately cannot do"*, and names the replacement:
*"`docker exec` over Tailscale SSH"*. `just urls` prints the same sentence.

Above the proxies, the verb set is a three-element tuple:
`apps/bothy-ops/guard.py:61` - `VERBS = ("restart", "stop", "start")`.
`kill` is absent, and `checks/grants.py:218` asserts it stays absent, because
the write proxy's `ALLOW_RESTARTS` regex grants `kill` alongside `stop` and
`restart` and no configuration can separate them. `guard.SEVERING`
(`guard.py:119`) refuses those verbs by container *name* for the four containers
on the request path - Traefik, `bothy-ops`, `bothy-socket-read` and
`bothy-socket-write` - and `checks/grants.py:207` asserts
`len(guard.SEVERING) == 4`, so that list cannot quietly grow or shrink.

Container names are checked with `fullmatch` (`apps/bothy-common/bothy_common/names.py`).
Until 2026-09 `bothy-control`'s guard used `^...$` with `.match()`, and Python's
`$` matches before a trailing newline, so `"grafana\n"` passed the name rule. The
audit writer flattened it and the daemon would 404 on it, so nothing was
reachable through it - but a name rule that accepts a newline is not the rule it
claims to be. Both guards now share one `fullmatch` helper, and
`checks/test_guard_control.py` carries `"grafana\n"` as a case.

And the `shell` role, which is the thing #90 would spend:

- it exists in the realm, non-composite, described as *"HIGH PRIVILEGE:
  arbitrary terminal. Keep composite=false and never nest it in another role"* -
  `auth/realm-devbox.json:37-39`;
- the interface says it is *"Never granted by the installer, and gates nothing
  yet. Who holds it is decided in Keycloak."* (`apps/bothy-web/web/src/lib/me.ts`),
  and renders an unheld `shell` as **Not held · off by default** - it used to say
  "Granted to nobody", which a page reading one token cannot know (#529);
- the installer never grants it. The seeding step grants `viewer editor operator` and
  says why it stops there - *"`shell` is DELIBERATELY NOT GRANTED"*,
  `auth/compose.yml:428-434`;
- **no router references it.** There are three `allowed_groups=` values in
  `edge/dynamic/`, all in `bothy-gates.yml`, and none is `shell`: `viewer`
  (`:60`), `editor` (`:70`) and `operator` (`:81`). The only occurrences of the
  word in that directory are two comments using it as the negative control of an
  authorisation probe - `allowed_groups=shell -> 403` (`bothy-files.yml`,
  `bothy-gates.yml`). `apps/bothy-files/checks/authz_probe.py` re-runs that probe
  against the live edge, now with whichever realm role the session lacks (#529).

So the role is a **name with no route and, by default, no holder**, and that is
exactly what makes it a safe thing to gate a new route on: oauth2-proxy fails
closed on a group nobody holds, so on a fresh install a route carrying
`allowed_groups=shell` refuses everybody until somebody grants it on purpose. An
owner who has already granted it to themselves (`just up-auth` keeps it - it only
adds roles) should know that such a route opens for them the day it ships. It fails in the safe direction while the
feature is half-built.

One consequence to know before the code PR: **the realm import is first-boot
only** (`auth/compose.yml:213-215` - *"If the realm already exists the import is
silently skipped, so editing that file and restarting does nothing"*). Anything
the shell needs from Keycloak - a role grant, an authentication flow, a client
attribute - must land in the `keycloak-init` one-shot, which re-runs on every
`just up-auth` (`auth/compose.yml:386-392`), or it will be correct on new
installs and silently absent on every existing one.

### What a browser shell would actually require

As a concrete diff, not as a capability in the abstract. Which rows apply
depends on which of #90's three shapes lands:

| Shape (#90's own ordering) | Proxy change | Route | Role | What it widens |
|---|---|---|---|---|
| 1 · allowlisted command generator | none | one new exact `` Path() `` under `/-/api/` | `operator` would do | the verb set, and whatever composes the commands. No socket grant moves |
| 2 · PTY as an unprivileged user in a throwaway container | `EXEC: 1`, **or** `POST: 1` together with `CONTAINERS: 1` | new exact `` Path() ``, plus a websocket upgrade | `shell` | everything - see below |
| 3 · PTY on the host as the operator's own account | none. It does not go through Docker at all | new exact `` Path() ``, plus a websocket, into a host-side process | `shell` | the edge becomes a way to run host commands. The socket boundary is untouched; the boundary that moves is "the portal cannot run code" |

The row that must not be misread is **shape 2**, which sounds like the contained
option and costs the most:

- **`EXEC: 1` on any proxy is root.** The proxy gates by endpoint family; an
  exec into a container that already holds a host mount - and all three proxies
  hold `/var/run/docker.sock` - is a host root shell. Two compose files say so
  on three lines, in the same six words.
- **Creating the throwaway container instead is worse, not better.**
  `apps/bothy/compose.socket-proxy.yml`'s header reads the haproxy rule text out of
  `tecnativa/docker-socket-proxy:0.3.0`: the granular `ALLOW_*` lines are
  `allow` rules, the broad `^/containers` line sits below them, and there is
  **no deny in between** - so `POST=1` with `CONTAINERS=1` permits every POST
  under `/containers`, `/containers/create` included, and *"`/containers/create`
  with a bind mount of `/` is root on this box"*. `CONTAINERS: 0` on the write
  proxy (`:172`) is the only thing refusing that today, and its own comment says
  setting it to `1` *"would silently grant `/containers/create` … and nothing
  would look different"*.

Shape 2 therefore does not need one new grant; it needs precisely the pair that
the proxies were split into two containers to avoid, and that the 2026-09
consolidation kept split on purpose. Putting it on a **third, dedicated proxy**
does not fix that, it relocates it: the dedicated proxy would itself be a
create-a-privileged-container endpoint defended only by the Python in front of
it, which is the design the split rejected - *"a total compromise of bothy-ops
still cannot create a privileged container"* (`apps/bothy/compose.socket-proxy.yml`).

Shape 3 is the honest one about what it gives away: everything the operator's
own account can already do on the host, and no socket grant at all. Shape 1
gives away the least and is the only one needing no new role.

### The blast radius

Docker socket access is root-equivalent on this box, and the path from a route
to root is four steps. Take shape 2 with the grants it needs:

1. A request reaches the shell route. Three things could produce one: a
   signed-in holder of the role; **a mistake in the route rule** - a
   `PathPrefix` where a `` Path() `` was meant, the failure
   [rule 3](#3-the--api-routers-use-exact-path-never-pathprefix-this-is-the-control)
   exists for and which has to be re-argued for every new route; or anything
   that can reach the service directly, since these services have no auth of
   their own and the network is the authorisation (`README.md:115-121`).
2. The service asks its proxy to create a container.
3. The create body carries `Binds: ["/:/host"]` and `Privileged: true`. **The
   proxy gates by path, never by body.**
4. The result is a root shell over the host filesystem: every `.env` on the box,
   the Postgres and Grafana credentials, the Keycloak database that decides who
   holds which role, the operator's SSH directory, and the tailnet key that
   makes this node a member of the tailnet at all.

Step 3 is the one to keep in view, because it generalises. Every control in this
repository is a control over **which path** is reachable - exact `` Path() ``
rules, endpoint families, container names. Not one of them reads a request body.
A proxy that permits `/containers/create` permits the whole of it.

The two-member networks are what keep that unreachable today, and a shell adds
members. `socketnet` holds exactly Traefik and the socket proxy because *"the
proxy has no authentication, so keeping the blast radius at two members is the
control"* (`README.md:272-274`, `justfile:41-45`,
`apps/bothy/compose.socket-proxy.yml`). `controlsocknet` holds `bothy-ops` and the two
proxies, and Traefik is deliberately **not** on it: *"'It is not configured to'
is weaker than 'it cannot', and the network is what makes it the second"*
(`apps/bothy/compose.socket-proxy.yml`). Since 2026-09 `bothy-socket-read` sits on both
`socketnet` and `controlsocknet`; that adjacency is safe only because it is
`POST: 0`. A shell service needs its own pair on
that precedent, never a seat on an existing one, and never `devnet`.

One more thing the evidence forces, and #90 should hear it plainly.
`guard.SEVERING` guarantees that the control tier cannot stop the container
serving the page you are typing into. **A real PTY cannot inherit that
guarantee.** A shell can `docker stop` from inside itself, or `kill -9` its own
parent, and no name-keyed refusal list can see it - `SEVERING` is a property of
*buttons*, not of a terminal. #90's requirement that "you must not be able to
stop the container serving the page you are typing into" is therefore
satisfiable by shape 1 and by nothing else. That is not an argument against the
feature; it is a statement that the requirement has to be rewritten honestly as
*"the shell can break its own session, and the recovery is Tailscale SSH"*.

### The conditions under which it is acceptable

The maintainer's position is explicit and it is right about the box it
describes: this is real developer tooling for one person's workstation, it ships
instructions and warnings, and somebody who edits a compose file and runs it
owns the result.

The stronger form of that argument, and the one this section is prepared to
make, is narrower and better evidenced: **on this box the shell grants no new
capability to the person it is for.** The operator already reaches the box over
Tailscale SSH, and `docker exec -it <name> sh` is what the box itself tells them
to use (`justfile:405-407`). Every credential in the blast radius above is
already readable from that session. A browser shell is therefore not a new
privilege; it is **a second front door onto a privilege that already exists**.
The security question is not "should this power exist here" - it already does -
but "is the new door as strong as the old one".

It is not, and that is the whole of the risk. The old door is Tailscale SSH: one
account, key material held by the tailnet rather than by anything a person types
or a browser stores. The new door is a session cookie in a browser, on a
plain-HTTP origin whose pages need no login to browse. Same capability, weaker
credential.

The argument holds exactly while all of the following are true, and each is a
line at which it stops holding:

| Condition | What breaks when it stops being true |
|---|---|
| **One operator** | A second person with a portal login has host root without ever having been handed SSH. The role gate becomes the only thing between them and it, and a role grant is one `kcadm add-roles` away, with no review and no record in this repository |
| **A tailnet ACL admitting only that operator's devices** | Widening it for a colleague, a CI runner, or a device somebody else also uses silently widens the shell. Nothing in this repository can see that change |
| **No published host port; reachable only through Traefik** | The moment a shell service publishes a port, the network stops being the authorisation and there is no second control behind it. That is the failure `socketnet` exists to prevent, at a higher stake |
| **Nothing reachable off the tailnet** | Plain HTTP is accepted here *only* because the tailnet is WireGuard. A shell session cookie in cleartext off the tailnet is a root credential on the wire |
| **The operator's browser is not shared, and not carrying hostile extensions** | An XSS or a malicious extension on the portal origin inherits the session |

The last row is genuinely new and deserves its own sentence. The portal has no
login for browsing its own pages - accepted, above - so anything executing on
that origin is already inside the portal. Today the most it can reach is a
role-gated API, where it gets a file write that leaves a diff or a restart that
leaves an audit line. A shell route changes what an ambient session is worth
from "an inconvenience with a paper trail" to "the box", and it does so at
precisely the point where this repository has knowingly accepted its weakest
control.

### The mitigations that must ship with it

A checklist a future PR can be held to. The ones marked **non-negotiable** are
those without which the argument in the previous section does not hold.

1. **Non-negotiable - no new socket grant.** `EXEC` stays `0` on every proxy,
   and no proxy holds `POST: 1` and `CONTAINERS: 1` at once.
   `apps/bothy-ops/checks/grants.py` asserts both, for every proxy declared
   anywhere in the repository, so a third one cannot be added without meeting
   the rule.
2. **Non-negotiable - the route is an exact `` Path() ``, never `PathPrefix`,**
   under [rule 3](#3-the--api-routers-use-exact-path-never-pathprefix-this-is-the-control).
   A websocket upgrade is still a path.
3. **Non-negotiable - gate it on `allowed_groups=shell`, and leave the role
   ungranted.** `keycloak-init` keeps granting `viewer editor operator` and not
   `shell` (`auth/compose.yml:432-434`), so installing BothyBox never installs a
   working terminal. Granting it stays a deliberate act by the box's owner, and
   the fork checklist below says so.
4. **Non-negotiable - its own network, holding exactly two.** Traefik and the
   shell service; a second network for any privileged leg. Never `devnet`, where
   about twenty containers including third-party images would inherit the reach.
5. **Non-negotiable - an audit line per session, and per command where the shape
   permits one.** `apps/bothy-common/bothy_common/audit.py` (every tier's writer
   since 2026-09) is the model, and its
   properties are the requirement: append-only, one tab-separated line, recording
   what was *asked* rather than only what succeeded so refusals are logged too,
   bind-mounted so it survives `up --build`, and swallowing its own errors so a
   full disk cannot block a legitimate action. A log recording only that a
   session opened is not an audit trail.
6. **Non-negotiable - strip client-supplied `X-Auth-Request-*`.** Copy
   `ops-deidentify` (`edge/dynamic/bothy-ops.yml:132`). Its own
   reasoning applies with more force here: a forged name on a file write leaves a
   diff somebody can read; a forged name on a shell session leaves a log that is
   worse than none.
7. **Step-up re-authentication - and this is the recommendation the issue does
   not make.** It is already half-written. The realm carries
   `acr.loa.map = {"standard":1,"stepup":2}` (`auth/realm-devbox.json:16`),
   `realm-devbox.json:38` tells the reader to expect it, and
   `auth/compose.yml:257-274` writes out the five remaining steps: copy the
   built-in `browser` flow to `browser-stepup`; add a subflow conditioned on
   `loa-condition-level=2` containing an OTP form; bind it as the realm's browser
   flow; set the same map as a client attribute; and send `acr_values=stepup` on
   the authorize request - *"which in practice means a SECOND oauth2-proxy
   instance dedicated to that route, since `--acr-values` is per instance and
   this one is shared by everything"*. Keycloak then stamps `acr=stepup` into the
   id_token, so the guard verifies that a step-up happened instead of trusting
   the role claim alone. **This is the mitigation that answers the actual risk**
   named above - that the new door is a browser cookie while the old one is a
   tailnet key. Without it, an ambient session is a root shell. It is real work
   because of that second oauth2-proxy instance, and it belongs in the shell PR
   rather than behind it.
8. **A statement in the UI of what the session can do,** naming Tailscale SSH as
   the equal-privilege alternative. The box already tells the truth about this in
   `just urls` (`justfile:405-407`); if a shell ships, that text changes, and so
   does this section.
9. **An idle timeout and an explicit end-session.** A PTY held open under a
   closed laptop lid is a credential with no expiry.
10. **Recommended - build shape 1 first, and if that is not enough, jump to
    shape 3.** #90's own ordering already puts the allowlisted generator first;
    it is the only shape that keeps `guard.SEVERING`'s guarantee intact, needs no
    new role, and moves no grant. If what is really wanted is a real terminal,
    ship **shape 3** - a host PTY as the operator's own unprivileged account -
    and not shape 2, because a container-creating proxy is the one thing on this
    box that nothing is allowed to have.

**What this section does not license.** It is an argument for a shell on a
single-operator tailnet box, with the mitigations above. It is not an argument
that `EXEC: 1` is ever acceptable here, that any proxy may hold `POST: 1` and
`CONTAINERS: 1` together, or that rules 2, 3 or 4 may be relaxed to make a shell
easier to build. If the shell needs one of those, it is the shell that is the
wrong shape.

---

## If you fork this

Nothing in this repo is safe to run with the values it ships with. Before your
first `just up`:

1. **Create your own `.env` from `.env.example`.** Never commit it; confirm
   `git check-ignore -v .env` prints the rule.
2. **Rotate the sample Postgres credentials.** `POSTGRES_PASSWORD=devpass` is a
   placeholder. Change `POSTGRES_USER`/`POSTGRES_DB` too if you like - they flow
   into the exporter's DSN automatically.
3. **Change the Grafana admin password** from the `admin`/`admin` sample, set
   your own `DEV_LOGIN_*` values, and set a real `WIKI_DB_PASSWORD` in place of
   `changeme`.
4. **Assume nothing is authenticated until you attach it yourself.** As shipped,
   the role gates cover the file, config and control tiers and nothing else -
   every dashboard and the read-only data plane are reached without passing an
   auth boundary. Read
   [rule 1](#1-sso-enforces-on-the-tiers-that-change-things-and-nowhere-else-yet)
   before you assume any dashboard here is behind a login, and attach
   `sso-errors@file,sso@file` one router at a time - starting with a router you
   do not need in order to fix a mistake.
5. **Generate `edge/dynamic/bothy-prom.yml`, never commit it.** Run
   `just bothy-prom-route`. It carries a credential; `git check-ignore -v
   edge/dynamic/bothy-prom.yml` must print the rule.
6. **Keep it on a private tailnet.** If you put this behind a public address, at
   minimum you need TLS, real authentication in front of every route, the
   portal's Docker API removed or re-reviewed, and the databases moved off any
   published port at all. The port model in particular assumes an outer
   perimeter that a public address does not have.
7. **Re-run the boundary test** after any change under `edge/dynamic/` -
   the `curl` pair in
   [rule 3](#3-the--api-routers-use-exact-path-never-pathprefix-this-is-the-control)
   must print `text/html` for the blocked path and `application/json` for the
   allowed one. Check the content type; the status code cannot fail.
8. **Do not commit real hostnames, tailnet IPs or account identifiers.** The
   `just urls` recipe reads them from `tailscale` at run time precisely so they
   never land in the repo. Keep it that way.
9. **Leave the `shell` role ungranted, and do not grant it to a box that more
   than one person reaches.** As shipped there is no terminal: `shell` is gated
   on zero routes and `keycloak-init` grants `viewer editor operator` and stops.
   If a browser shell ever exists here, granting that role hands its holder
   everything an SSH session on the box would give them - which is the argument
   *for* the feature on a one-operator box and the argument against it on any
   other. Read
   [A shell in the browser](#a-shell-in-the-browser-90-before-it-exists)
   before granting it, and in particular the table of conditions under which the
   argument stops holding.
