// Discovery engine - a FAITHFUL TypeScript port of the pure section of the
// original portal.js (lines ~15-323). No DOM, no fetch, no globals: this is the
// join, and the join is the part with real bugs in it. Behaviour is identical to
// the original; only types were added.
//
//   Traefik  -> every route, including host processes (@file). The SKELETON.
//   Docker   -> ports, health, images, compose labels.        ENRICHMENT.
//
// Either can die and the page still renders.

// ── The name layer is GONE, and so is the code that served it ───────────────
//
// Until 2026-08-17 this file opened with `BASE = '<base-domain>'` and a HOST_PORTS
// table mapping thirteen `<service>.<base-domain>` names to ports, plus a
// `hostUrl()` that looked a hostname up in it.
//
// Every one of those entries was unreachable. A node only carries a `host` when
// a router's rule contains `Host(...)`, and the router table has held ZERO
// Host rules since the name layer was deleted on 2026-08-12 - measured again
// before this deletion, still zero. So the table could never be consulted, the
// nesting convention it encoded (`a nested hostname` under `cvops`) could never
// fire, and eight of its thirteen entries named services that have themselves
// been retired since.
//
// It is deleted rather than kept "in case the names come back", which is the
// rule this repo already paid to learn: dead configuration looks live, teaches
// every new service the wrong pattern, and needs a caveat in every document.
// If routing by name ever returns it will be designed against what exists then,
// not resurrected from a table of ports that have moved.
//
// `host` survives as a FIELD, because it is derived honestly from a router's
// rule and would be true again the moment anyone wrote one. What is gone is the
// assumption that a host belongs to one specific namespace.

// BothyBox's own tiers are infra, not stack: filed under "Stack" they sit next to
// the services they exist to describe, and the thing you are looking at reads as
// one more workload on the box.
//
// THIS USED TO BE A LIST OF FIVE PROJECT NAMES and the list had already gone
// wrong. `bothy-control` and `bothy-config` (bothy-ops and bothy-files since 2026-09) are BothyBox - the action tier and the
// config tier, split out of the single `bothy` project after the set was written
// - and because nobody remembered to add two strings they rendered as two
// separate "Stack" systems beside monitoring and postgres.
//
// A hand-maintained set of names is also the WRONG SHAPE for the question.
// Compose project names are global to this docker daemon and belong to whoever
// claimed them first; this box runs `cvops`, `thales`, `mpeg` and
// `monorepo-inherited` from ~/projects. A project checked out at
// ~/projects/portal would have been declared part of BothyBox on the strength of
// its directory name.
//
// So ask disk instead, exactly as the stack/project split already does: BothyBox's
// tiers are the compose files under `<stackRoot>apps/`. That is derived, it
// cannot go stale, and a foreign project named `portal` fails it.
const INFRA_SUBDIR = 'apps/';

// The name test survives for the two cases the path test cannot answer:
//
//   * `edge` is BothyBox's edge but lives at `<stackRoot>edge/`, not under apps/;
//   * with NO stack root known (before the first `just up`, or with the file
//     tier down) there is no path to test against, and the portal must still
//     avoid misfiling ITSELF - see the null branch of classify().
//
// The dead deployment names stay listed for that second case only. A container
// from a previous deployment keeps its compose labels until it is recreated, and
// misfiling it for one poll is worse than three dead strings.
// portal-next / portal-files are the pre-2026-09 names of bothy-web / bothy-files.
const INFRA_PROJECTS = new Set(['edge', 'bothy', 'portal', 'portal-next', 'portal-files', 'bothy-web', 'bothy-files']);

// ── Wire types (the raw API shapes) ─────────────────────────────────────────

export interface Router {
  name: string;
  rule?: string;
  service?: string;
  provider?: string;
  priority?: number;
  entryPoints?: string[];
  status?: string;
}

export interface LoadBalancerServer {
  url?: string;
}

export interface Service {
  name: string;
  loadBalancer?: { servers?: LoadBalancerServer[] };
}

export interface DockerPort {
  IP?: string;
  PrivatePort?: number;
  PublicPort?: number;
  Type?: string;
}

export interface DockerHealth {
  Status?: string;
  FailingStreak?: number;
}

// State is a plain string on /containers/json, but the original keeps a shape
// guard for the inspect-style {Health} object, so the type allows both.
export type ContainerState = string | { Health?: DockerHealth };

export interface DockerNetwork {
  IPAddress?: string;
}

// /containers/json includes a Mounts array (the socket-proxy exposes it). Named
// volumes carry a Name; bind mounts carry a host Source. We surface volumes as
// a service's persistent "data", and pair them with /system/df for sizes.
export interface DockerMount {
  Type?: string; // 'volume' | 'bind' | 'tmpfs'
  Name?: string; // volume name (volumes only)
  Source?: string; // host path
  Destination?: string;
  RW?: boolean;
}

export interface Container {
  Id: string;
  Names?: string[];
  Image?: string;
  State?: ContainerState;
  Status?: string;
  Health?: DockerHealth;
  Ports?: DockerPort[];
  Labels?: Record<string, string>;
  Mounts?: DockerMount[];
  NetworkSettings?: { Networks?: Record<string, DockerNetwork> };
}

// ── Derived types (what the join produces) ──────────────────────────────────

// `stopped` is deliberately NOT a flavour of `down`. Every non-running container
// used to collapse into `down`, so five projects switched off on purpose rendered
// as five alerts and "needs a look" could never reach zero on a box where
// anything was idle. `down` now means "this is meant to be up and isn't" -
// non-zero exit, restart loop, failing healthcheck. `stopped` means somebody
// turned it off: a state, not a problem, and never an alert.
//
// `done` and `dormant` (2026-09-23) split two more things back out of that pair,
// for the same reason and from the same evidence. `stopped` had become a bag
// holding three unrelated facts, and the box showed all three at once:
//
//   · `keycloak-db-init` exits 0 on every deploy BECAUSE THAT IS ITS JOB. It is
//     a success. Counting it as "off" made the health strip report a fault that
//     did not exist, every single day.  ->  `done`
//   · `prometheus` and `promtail` are the monitoring rollback profiles: switched
//     off on purpose, kept on purpose. This, and only this, is what "off" means.
//   · ten containers from three projects nobody has run in four to six weeks.
//     They are history, not services, and `monorepo-inherited-channellink-1`
//     (exit 255, six weeks ago) had been an alarm every day since.  -> `dormant`
//
// The rule `dormant` must never weaken: it is about AGE AND ABANDONMENT, never
// about the exit code. A service that died five minutes ago is an alarm whatever
// project owns it - see DORMANT_AFTER_SECONDS.
export type Status = 'up' | 'down' | 'starting' | 'stopped' | 'done' | 'dormant' | 'unknown';
export type Kind = 'routed' | 'orphan-route' | 'unrouted' | 'host';

// What a service *is*, so the domain page can split services into meaningful
// sections ("Web UIs", "Databases", …) and filter by them. Derived from the
// image first, then name/host for @file host processes. Order-sensitive, exactly
// like the icon table: a specific product must precede a generic substring.
export type ServiceType =
  | 'web'
  | 'database'
  | 'cache'
  | 'queue'
  | 'storage'
  | 'observability'
  | 'edge'
  | 'runtime'
  | 'other';

const TYPE_RULES: [string, ServiceType][] = [
  ['traefik', 'edge'],
  ['loki', 'observability'], ['promtail', 'observability'], ['dozzle', 'observability'],
  ['grafana', 'observability'], ['prometheus', 'observability'],
  ['cadvisor', 'observability'], ['node-exporter', 'observability'], ['exporter', 'observability'],
  ['postgres', 'database'], ['mysql', 'database'], ['mariadb', 'database'], ['mongo', 'database'],
  ['redis', 'cache'], ['memcached', 'cache'],
  // a broker's WEB UI is a web UI - must precede the broker rule it contains
  ['kafka-ui', 'web'], ['kafdrop', 'web'],
  ['kafka', 'queue'], ['rabbitmq', 'queue'], ['nats', 'queue'], ['zookeeper', 'queue'],
  ['garage', 'storage'], ['minio', 'storage'], ['s3', 'storage'],
  ['portainer', 'runtime'], ['socket-proxy', 'runtime'], ['tilt', 'runtime'],
  ['minikube', 'runtime'], ['kube', 'runtime'], ['k8s', 'runtime'],
  ['nginx', 'web'], ['wiki', 'web'], ['node', 'web'], ['vite', 'web'], ['caddy', 'web'],
];

// Display order + label for each type - the domain page renders sections in this
// order, and the chip filter reads its labels from here. Kept next to the rules
// so a new type can't be added in one place and forgotten in the other.
export const TYPE_META: Record<ServiceType, { label: string; order: number }> = {
  web: { label: 'Web UIs', order: 1 },
  database: { label: 'Databases', order: 2 },
  cache: { label: 'Caches', order: 3 },
  queue: { label: 'Messaging', order: 4 },
  storage: { label: 'Storage', order: 5 },
  observability: { label: 'Observability', order: 6 },
  runtime: { label: 'Runtimes & tooling', order: 7 },
  edge: { label: 'Edge', order: 8 },
  other: { label: 'Other', order: 9 },
};

export function serviceTypeOf(node: {
  name?: string;
  host?: string | null;
  browsable?: boolean;
  container?: { image?: string } | null;
}): ServiceType {
  const img = String(node.container?.image || '').toLowerCase();
  if (img) for (const [k, v] of TYPE_RULES) if (img.includes(k)) return v;
  const hay = `${node.name || ''} ${node.host || ''}`.toLowerCase();
  for (const [k, v] of TYPE_RULES) if (hay.includes(k)) return v;
  return node.browsable ? 'web' : 'other';
}

// A named volume a container persists data to (bind mounts are host config, not
// the service's own data, so they're not counted here).
export interface VolumeRef {
  name: string;
  destination?: string;
}

/** One edge of the wiring diagram, as the compose author declared it. */
export interface Dependency {
  /** The compose SERVICE name depended on - scoped to the same project. */
  service: string;
  /** `service_started` | `service_healthy` | `service_completed_successfully`. */
  condition: string;
}

/**
 * Parse `com.docker.compose.depends_on`.
 *
 * Format is comma-separated `name:condition:restart`, e.g.
 *   `loki:service_started:false,prometheus:service_started:false`
 *
 * The third field is compose's `restart:` flag, not a state - deliberately
 * dropped. Anything that does not have at least name:condition is skipped
 * rather than half-parsed into a dependency on a service called `""`.
 */
export function dependsOnOf(container?: Container | null): Dependency[] {
  const raw = container?.Labels?.['com.docker.compose.depends_on'];
  if (!raw) return [];
  const out: Dependency[] = [];
  for (const part of raw.split(',')) {
    const [service, condition] = part.split(':');
    if (service && condition) out.push({ service, condition });
  }
  return out;
}

/**
 * Which services are DECLARED to run to completion, keyed `project/service`.
 *
 * Read from the far end of every dependency edge: a container that another
 * container waits on with `service_completed_successfully` has finishing as its
 * job. Scoped by project because service names are only unique within one -
 * two projects may each have an `init`, and they are not the same thing.
 */
export function declaredOneShots(containers: Container[]): Set<string> {
  const out = new Set<string>();
  for (const c of containers) {
    const project = c.Labels?.['com.docker.compose.project'];
    if (!project) continue;
    for (const d of dependsOnOf(c)) {
      if (d.condition === 'service_completed_successfully') out.add(`${project}/${d.service}`);
    }
  }
  return out;
}

/**
 * The compose project a container belongs to, for the purpose of asking "is
 * anything of this still running".
 *
 * A container started by a bare `docker run` carries no project label, and it is
 * NOT a member of some crowd of unlabelled containers. `thales-scc` (up 40
 * hours), `mpeg-redis` (dead six weeks) and a throwaway `alpine` share nothing
 * but the absence of a label, so keying them together would let the running one
 * vouch for the dead one as a live sibling - the exact opposite of the truth,
 * and it would have kept both mpeg containers out of `dormant` forever. Each
 * unlabelled container is therefore its own project of one.
 */
export function projectKeyOf(container: Container): string {
  return container.Labels?.['com.docker.compose.project'] || `container:${container.Id}`;
}

/**
 * Projects with at least one container the daemon is still holding up.
 *
 * `restarting` counts as alive on purpose: a project with a member in a crash
 * loop is being run right now, badly. Reading it as abandoned would silence its
 * siblings, which is precisely the failure `dormant` must not cause.
 */
export function livingProjects(containers: Container[]): Set<string> {
  const out = new Set<string>();
  for (const c of containers) {
    const s = c.State;
    if (s === 'running' || s === 'restarting') out.add(projectKeyOf(c));
  }
  return out;
}

export function volumesOf(container?: Container | null): VolumeRef[] {
  if (!container?.Mounts) return [];
  const out: VolumeRef[] = [];
  const seen = new Set<string>();
  for (const m of container.Mounts) {
    if (m.Type !== 'volume' || !m.Name || seen.has(m.Name)) continue;
    seen.add(m.Name);
    out.push({ name: m.Name, destination: m.Destination });
  }
  return out;
}

// Parse docker's Status string ("Up 48 minutes", "Up 2 hours", "Up 3 days",
// "Up About an hour", "Up 5 seconds") into seconds of uptime. Anything that
// isn't an "Up …" line (Exited, Created, Restarting) returns null - the node is
// not currently running, so it has no uptime to show.
const UNIT_SECS: Record<string, number> = {
  second: 1, minute: 60, hour: 3600, day: 86400, week: 604800, month: 2592000, year: 31536000,
};

// One human duration ("3 days", "About an hour", "6 weeks", "Less than a
// second") in seconds. Factored out of parseUptime when the exit clock below
// needed the identical grammar: docker formats BOTH halves of its Status string
// with the same go-units helper, so two copies of this would have been two
// chances for one of them to stop understanding "About a minute".
function humanDurationSecs(text: string): number | null {
  const rest = text.toLowerCase();
  if (/less than a second|about a second/.test(rest)) return 1;
  const num = /about (an?|one)\s/.test(rest) ? 1 : parseInt(rest, 10);
  const n = Number.isFinite(num) ? num : 1;
  const unit = Object.keys(UNIT_SECS).find((u) => rest.includes(u));
  // No recognised unit means we did not understand the string - null, not 0.
  // Returning 0 put the node at the top of "recently started" as "0s ago".
  return unit ? n * UNIT_SECS[unit] : null;
}

export function parseUptime(status?: string): number | null {
  if (!status) return null;
  const m = /^Up\s+(.*)$/.exec(status.trim());
  if (!m) return null;
  // "Up 21 minutes (Paused)" is not running, whatever the elapsed time says.
  if (/\(paused\)/i.test(m[1])) return null;
  return humanDurationSecs(m[1]);
}

/**
 * How long ago this container exited, in seconds, or null.
 *
 * `/containers/json` HAS NO FINISH TIME. `Created` is when the container was
 * created, which for anything compose has restarted is nowhere near when it last
 * ran: `cvops-postgres-1` was created 69 days ago and exited four weeks ago, and
 * `keycloak-init` was created four days ago and exited five hours ago. Using
 * `Created` as an age would have called a container that stopped this morning
 * two months old. So the human Status string is the only evidence of WHEN, in
 * the same way it is already the only evidence of the exit CODE.
 *
 * Its resolution is coarse on purpose and that is fine here: the one consumer is
 * a fortnight-scale threshold, and docker's own rounding ("4 weeks", "6 weeks")
 * is never wrong by anything close to that.
 */
export function exitedAgoSecs(statusText?: string): number | null {
  const m = /^Exited\s*\(\d+\)\s+(.+?)\s+ago$/i.exec(statusText?.trim() ?? '');
  return m ? humanDurationSecs(m[1]) : null;
}

export interface Nesting {
  depth: number | null;
  parent: string | null;
  leaf: string | null;
}

export interface Classification {
  /**
   * WHAT THIS IS, derived and never chosen. The compose project, or the
   * hostname's own system for a container-less @file process. No label can move
   * it.
   *
   * It exists because `group` was doing three jobs at once - the URL people
   * bookmark (`/control/systems/:name`), the seed the accent colour is hashed
   * from, and the panel a service is displayed in - so the moment anybody
   * regrouped anything for DISPLAY, every bookmark into the systems they touched
   * 404'd and every accent on the Overview reshuffled. A display preference must
   * not be able to do that. Identity is the half that stays put.
   */
  system: string;
  /**
   * WHERE IT IS SHOWN. `system` unless `dev.portal.group` says otherwise. This
   * is the only field a person is allowed to move, and moving it now costs
   * nothing but the move.
   */
  group: string;
  groupKind: string;
  /**
   * WHICH TOP-LEVEL SECTION of the Overview this is shown in - `bothy`,
   * `projects`, or any string somebody writes. A display preference like
   * `group`, never identity. See resolvePlacement() for who decides it.
   */
  section: string;
  /** The subgroup inside the section (`core`, `helpers`), or null for none. */
  subgroup: string | null;
  /** Which source decided section/subgroup - shown in the UI, not guessed at. */
  placedBy: PlacementSource;
  /** A display name the placement file chose for the group, or null. */
  placedTitle: string | null;
}

export interface Port {
  hostIp: string;
  hostPort: number;
  containerPort?: number;
  proto?: string;
  scope: 'loopback' | 'public';
}

export interface PortRow extends Port {
  container: string;
  image?: string;
  /** Stable identity - see Classification.system. Carried on the row so the
   *  system page can find its ports by what they ARE rather than by where they
   *  are currently displayed. */
  system: string;
  group: string;
  /** The group's display name, same contract as PortalNode.groupTitle - the
   *  Ports table is a third surface that was printing the raw slug. */
  groupTitle: string;
  groupKind: string;
}

export interface NodeRoute {
  router: string;
  provider?: string;
  rule?: string;
  priority?: number;
  entryPoints?: string[];
  status?: string;
  serverUrls: string[];
}

/**
 * A dependency edge with both ends resolved against the discovered nodes.
 *
 * `to` is null when the declared target is not among them. That is not an error
 * to swallow - it is the single most useful thing this data can tell you. A
 * broken edge means something the author said was required is not there, which
 * is exactly the shape of "grafana is up but its datasource never started".
 */
export interface ResolvedEdge {
  from: PortalNode;
  to: PortalNode | null;
  /** The declared compose service name, kept so a broken edge can still name it. */
  toService: string;
  condition: string;
}

/**
 * Resolve `depends_on` declarations into edges between discovered nodes.
 *
 * Matching is `project` + `service`, never name similarity: compose service
 * names are unique only WITHIN a project, and this box has proved twice over
 * that matching across that boundary invents relationships. Pass the whole node
 * list, not one system's - an edge that leaves the system is worth seeing, and
 * scoping the input would silently hide it.
 */
export function resolveEdges(nodes: PortalNode[]): ResolvedEdge[] {
  const byKey = new Map<string, PortalNode>();
  for (const n of nodes) {
    const L = n.container?.labels;
    const project = L?.['com.docker.compose.project'];
    const service = L?.['com.docker.compose.service'];
    if (project && service) byKey.set(`${project}/${service}`, n);
  }
  const out: ResolvedEdge[] = [];
  for (const from of nodes) {
    const project = from.container?.labels?.['com.docker.compose.project'];
    if (!project) continue;
    for (const d of from.dependsOn) {
      out.push({
        from,
        to: byKey.get(`${project}/${d.service}`) ?? null,
        toService: d.service,
        condition: d.condition,
      });
    }
  }
  return out;
}

/**
 * OpenTelemetry resource attributes for a node - the vocabulary the rest of the
 * box already speaks.
 *
 * semconv defines `service.namespace` as "an entire system of components", which
 * is precisely what a compose project is, and `service.name` as the logical
 * component. This is not tidiness for its own sake: cAdvisor already exports
 * `container_label_com_docker_compose_project` and `_service` on EVERY series,
 * and promtail already ships the project as Loki's `stack` label. The join key
 * has existed on both backends the whole time, unused, while the portal joined
 * by container name instead.
 *
 * Returns null when the node has no compose identity (a `docker run` orphan, or
 * a declared host process). Callers must fall back rather than query for an
 * empty namespace, which would match everything.
 */
export function resourceAttrs(node: PortalNode): {
  'service.namespace': string;
  'service.name': string;
  'service.instance.id'?: string;
} | null {
  const L = node.container?.labels;
  const ns = L?.['com.docker.compose.project'];
  const name = L?.['com.docker.compose.service'];
  if (!ns || !name) return null;
  return {
    'service.namespace': ns,
    'service.name': name,
    ...(node.container?.id ? { 'service.instance.id': node.container.id } : {}),
  };
}

/**
 * The compose project shared by a set of nodes, or null if they disagree.
 *
 * Used to decide whether a whole system can be queried by ONE namespace label
 * instead of an alternation of container names. Disagreement is normal and not
 * an error - the `unmanaged` group is a bag of unrelated `docker run` containers
 * by definition, and a group holding declared host processes has no compose
 * project at all. Both must fall back to naming things individually.
 */
export function sharedNamespace(nodes: PortalNode[]): string | null {
  let ns: string | null = null;
  for (const n of nodes) {
    const a = resourceAttrs(n);
    // A node with no compose identity cannot vouch for the group: if any node
    // would be MISSED by a namespace query, the query is not equivalent to the
    // list and must not be substituted for it.
    if (!a) return null;
    if (ns === null) ns = a['service.namespace'];
    else if (ns !== a['service.namespace']) return null;
  }
  return ns;
}

/** Human wording for a compose `depends_on` condition. */
export function conditionLabel(condition: string): string {
  if (condition === 'service_healthy') return 'to be healthy';
  if (condition === 'service_completed_successfully') return 'to finish';
  if (condition === 'service_started') return 'to start';
  return condition;
}

export interface NodeContainer {
  id: string;
  name: string;
  image?: string;
  state?: ContainerState;
  statusText?: string;
  health: DockerHealth | null;
  labels: Record<string, string>;
}

export interface PortalNode {
  id: string;
  kind: Kind;
  name: string;
  host: string | null;
  // Extra hostnames that resolve to this same backend. a host process and
  // a nested host process are one `tilt up` on one port, not two services.
  aliases: string[];
  path: string;
  url: string | null;
  browsable: boolean;
  /**
   * WHAT THIS SERVICE BELONGS TO, derived - see Classification.system. Equal to
   * `group` unless somebody has set `dev.portal.group`, which is the point: the
   * URL a person bookmarked and the colour they recognise a system by are keyed
   * off this, so regrouping for display costs neither.
   */
  system: string;
  group: string;
  /** The group's DISPLAY name - what a human should ever see. Resolved here, in
   *  discovery, rather than at each render point, because the alternative is
   *  what shipped: the Overview routed the group through a display-name lookup
   *  and the Services and Access tables printed the raw compose slug, so one
   *  system was called `Identity · Keycloak` on one page and `auth` on two
   *  others. brand-core's "one word per concept" cannot hold if the word is
   *  chosen per surface. Falls back to a title-cased slug, so it is never empty
   *  and never needs a label to be correct. */
  groupTitle: string;
  groupKind: string;
  /** Overview section / subgroup and who decided them - see Classification. */
  section: string;
  subgroup: string | null;
  placedBy: PlacementSource;
  parent: string | null;
  depth: number | null;
  order: number;
  hidden: boolean;
  route: NodeRoute | null;
  container: NodeContainer | null;
  ports: Port[];
  status: Status;
  serviceType: ServiceType;
  volumes: VolumeRef[];
  uptimeSecs: number | null;
  /**
   * What this service waits for, straight from `com.docker.compose.depends_on`.
   *
   * Compose has recorded this on every container it created since the stack was
   * written, and nothing has ever read it. Nine edges exist on this box -
   * `oauth2-proxy` waits for `keycloak` to be healthy, `keycloak` waits for
   * `keycloak-db-init` to COMPLETE, `grafana` waits for loki and prometheus.
   * That is the real wiring diagram, declared by the author rather than guessed
   * from network traffic or naming.
   */
  dependsOn: Dependency[];
  /**
   * Declared to run once and exit, rather than to keep running.
   *
   * There is no direct signal for this. `/containers/json` returns only
   * `HostConfig.NetworkMode`, so the restart policy is not visible, and
   * `com.docker.compose.oneoff` is `False` even for genuine init containers -
   * it means "started by `compose run`", not "runs once".
   *
   * What IS available is the author's intent, stated from the other side: if any
   * sibling declares `depends_on: <this>: service_completed_successfully`, then
   * finishing is this container's job. Coverage is therefore partial BY DESIGN -
   * if nothing depends on it completing, nobody has declared that it should, and
   * guessing from "exited 0" would be inventing intent the compose file never
   * expressed.
   */
  completesOnPurpose: boolean;
  icon: string;
  desc: string;
  // Where this service's logs live in Loki. Set for DECLARED services (the
  // collector knows whether a project tees to a host log file); left undefined
  // for discovered ones, where logSourceOf() derives it from the container name.
  logs?: { kind: 'container' | 'host'; selector: string; filter?: string | null } | null;
  // The cluster identity of a Kubernetes workload, from the collector. What
  // components/KubeActions.tsx acts on; absent on everything else.
  kube?: { namespace: string; deployment: string } | null;
}

// The one place that answers "can I read this service's logs, and how".
//
// A declared source wins: only the project itself knows that its host processes
// tee into a shared log file and which prefix belongs to which service. Anything
// with a container falls back to the container stream, which promtail ships for
// every container on the box without per-service setup - and which Loki keeps
// after the container is gone, unlike `docker logs`.
export function logSourceOf(
  node: Pick<PortalNode, 'logs' | 'container'>,
): { kind: 'container' | 'host'; selector: string; filter?: string | null } | null {
  if (node.logs) return node.logs;
  const name = node.container?.name;
  return name ? { kind: 'container', selector: `{container="${name}"}` } : null;
}

// ── Pure: hostname handling ─────────────────────────────────────────────────

// Extract the Host() value from a Traefik rule.
//
// Returns null for ANYTHING it doesn't fully understand - `PathPrefix(`/`)`
// (bothy-web-fallback has no Host at all), HostRegexp, multi-host Host(`a`,`b`).
// Guessing here silently files cards under the wrong project, which is worse
// than not showing them: a null falls through to the Routes tab, visibly.
export function extractHost(rule: unknown): string | null {
  if (typeof rule !== 'string') return null;
  if (/HostRegexp/i.test(rule)) return null;
  const m = rule.match(/Host\(`([^`]+)`\)/);
  if (!m) return null;
  // Host(`a`,`b`) - more than one host in a single call. Don't pick one.
  if (/Host\(`[^`]+`\s*,/.test(rule)) return null;
  return m[1];
}

// Nesting is GONE with the namespace that gave it meaning.
//
// It read `a nested hostname` as "leaf s3, parent cvops" and used the parent as
// the system a node belonged to - a genuinely good idea while a wildcard DNS
// zone made the hierarchy free. With no Host rules there are no hostnames to
// nest, so every call returned the same empty answer and the branches that
// consumed it were dead weight in the join.
//
// Classification now falls through to `com.docker.compose.project.config_files`
// alone, which is what has actually decided it for months.
export interface Nesting {
  depth: number | null;
  parent: string | null;
  leaf: string | null;
}
const NO_NESTING: Nesting = { depth: null, parent: null, leaf: null };

/** Retained so a hostname that IS set still yields its own leaf - a router with
 *  a Host rule should still be nameable - but it no longer assumes a base
 *  domain, and so can no longer report a parent. */
export function nest(host: string | null): Nesting {
  return host ? { depth: null, parent: null, leaf: host } : NO_NESTING;
}

// ── Where this repository actually is ───────────────────────────────────────
//
// THE PROBLEM THESE REPLACE. Two modules held this repo's absolute path as a
// string literal - this file as `STACK_ROOT`, config.ts as `ROOT_PATHS`. Both
// were correct on exactly one machine. Somebody who clones BothyBox into
// ~/src/bothy got a portal that filed every one of its OWN services under
// "Projects" (nothing starts with the literal) and a config tier that refused
// every patch (no root matched), with no error anywhere pointing at the cause.
//
// THE FIX IS NOT A NEW SETTING. Adding BOTHY_ROOT to .env trades a wrong default
// for a required one, and a value that has to be kept in step with where the
// repo actually is goes stale the first time somebody moves it - the same class
// of bug with a longer fuse.
//
// DOCKER ALREADY KNOWS. The compose fragments mount the repo RELATIVELY -
// `- ../..:/repos/stacks:rw` in apps/bothy-files/compose.yml - and compose
// resolves that against the fragment's own directory when it creates the
// container, so a running container carries the absolute host path as a fact
// computed on the machine it is running on:
//
//     "Mounts": [{ "Type": "bind",
//                  "Source": "<wherever this repo is>",   <- derived, not declared
//                  "Destination": "/repos/stacks" }]
//
// /containers/json returns Mounts and the socket-proxy exposes them (this file
// has read that array for volume sizes for a while), so the value arrives with
// the poll the portal already makes: no extra request, no variable to set, and
// nothing to update after a `mv`.
//
// `/repos/<name>` IS THE MAPPING. That is the convention every root in this
// stack is mounted under, so the destination names the root and the source names
// the host path - exactly the pair ROOT_PATHS used to spell out by hand.
//
// WHY THEY LIVE HERE AND NOT IN A repoRoots.ts. checks/run.sh compiles this file
// with a bare `tsc <file>`, which works only while it imports nothing - the
// property that whole truth-table harness is built on. A separate module would
// have been tidier and would have cost the harness. They are also at home here:
// deriving a whole-list fact from the container array is what projectNames() and
// declaredOneShots() beside them already do.

// Trailing slash, always, and never a doubled one. Load-bearing for the prefix
// tests both callers do: without it a sibling checkout whose path merely STARTS
// with this one - `<root>-old/x.yml` - is filed under this repo, or resolved to
// the relative path `-old/x.yml` and then refused for a reason that has nothing
// to do with the mistake that was made.
const asDir = (p: string): string => (p.endsWith('/') ? p : `${p}/`);

const REPOS_MOUNT = /^\/repos\/([^/]+)$/;

/**
 * Where the BothyBox repository is checked out, or null if nothing says.
 *
 * ANY container that binds `/repos/stacks`, not a named service, because this
 * asks about the REPOSITORY rather than about one tier's policy: the file tier
 * and the config tier both mount it from the same relative path, so either is an
 * equally good witness, and demanding a specific one would lose the answer
 * exactly when that tier is the thing that is down.
 *
 * NULL IS A REAL ANSWER - true before the first `just up`, and true again if the
 * file tier is removed - and classify() handles it rather than substituting a
 * guess. See the note there for what it decides to do with it.
 */
export function stackRootFrom(containers: readonly Container[] = []): string | null {
  for (const c of containers) {
    for (const m of c.Mounts || []) {
      if (m.Type === 'bind' && m.Source && m.Destination === '/repos/stacks') {
        return asDir(m.Source);
      }
    }
  }
  return null;
}

/**
 * The host paths behind one compose service's `/repos/<name>` binds:
 * root name -> host path. This is what config.ts needs, and it is asked of a
 * NAMED service because a root there is a WRITE TARGET - see the RootPaths
 * comment in that file for why sharing one table across services is wrong.
 *
 * Keyed on `com.docker.compose.service` rather than the container name: the
 * service key is written in the yaml and is stable, while the container name
 * carries a project prefix and a replica suffix that both change with how it was
 * brought up.
 *
 * Binds only. A named volume mounted at /repos/x has no host path, and taking
 * its docker-internal directory would offer a place on this disk that is not the
 * one anybody means.
 */
export function repoRootsOf(
  containers: readonly Container[] = [],
  service: string,
): Readonly<Record<string, string>> {
  const out: Record<string, string> = {};
  for (const c of containers) {
    if (c.Labels?.['com.docker.compose.service'] !== service) continue;
    for (const m of c.Mounts || []) {
      if (m.Type !== 'bind' || !m.Source) continue;
      const hit = REPOS_MOUNT.exec(m.Destination || '');
      if (hit) out[hit[1]] = asDir(m.Source);
    }
    // First matching container wins: a service scaled to several replicas has
    // the same mounts on each, so there is nothing to merge and reading the rest
    // could only introduce disagreement.
    if (Object.keys(out).length) break;
  }
  return out;
}

/**
 * The roots the CONFIG FORMS may patch, as host paths: bothy-files' `/repos/<name>`
 * binds narrowed to CONFIG_ROOT_NAMES.
 *
 * The forms were their own service (bothy-config) until 2026-09, mounting exactly
 * the one root they accept, so repoRootsOf(C, 'bothy-config') WAS the answer.
 * They are served by bothy-files now, which mounts four roots, and a root that
 * bothy-files can read but the forms refuse must not be offered as a patch
 * target - that would collect a 403 per click.
 */
export const CONFIG_ROOT_NAMES: readonly string[] = ['stacks']; // mirrors [config].roots in apps/bothy-files/policy.toml

export function configRootsOf(containers: readonly Container[] = []): Readonly<Record<string, string>> {
  const all = repoRootsOf(containers, 'bothy-files');
  const out: Record<string, string> = {};
  for (const name of CONFIG_ROOT_NAMES) if (all[name]) out[name] = all[name];
  return out;
}

// ── Pure: placement - which section and subgroup a group is SHOWN in ────────
//
// Two fixed levels (project | stack | infra) could not say "keycloak is part of
// BothyBox" or "SonarQube is a helper, not a Tals workload": `auth` is a stack
// service by where its compose file lives, and the SonarQube pair is started from
// the Tals repo. So a group now also carries a free-string `section` and an
// optional `subgroup`, decided by three sources in a fixed order:
//
//   1. the central placement file (apps/portal-collector/placement.yml, shipped
//      to the browser by the collector as `placement` in projects.json);
//   2. the container's own `dev.portal.section` / `dev.portal.subgroup` labels;
//   3. a default derived from groupKind - infra -> bothy/core,
//      stack -> bothy/helpers, anything else -> projects.
//
// The file beats the label because it is the one place somebody can see and
// change every placement at once, including for containers whose compose file
// lives in someone else's repo and cannot carry a label. `groupKind` is left
// exactly as it was, so everything still keyed on it keeps working.
//
// A MISSING FILE CHANGES NOTHING: no rules means tier 1 never fires.

export type PlacementSource = 'file' | 'label' | 'default';

export interface PlacementRule {
  /** `container:<name>`, `project:<compose project or declared key>`, `k8s:<namespace>`. */
  match: string[];
  section?: string | null;
  subgroup?: string | null;
  /** Display name for the group the matched services are shown in. */
  title?: string | null;
  /** Display group to move the matched services into (like `dev.portal.group`). */
  group?: string | null;
}

export interface Placement {
  rules: PlacementRule[];
  source?: string;
}

/** What a rule can be matched against. Any field may be unknown. */
export interface PlacementSubject {
  container?: string | null;
  project?: string | null;
  namespace?: string | null;
}

export interface PlacementTier {
  section?: string | null;
  subgroup?: string | null;
}

export const SECTION_BOTHY = 'bothy';
export const SECTION_PROJECTS = 'projects';
export const SECTION_CLUSTER = 'cluster';
export const SECTION_OTHER = 'other';

/**
 * The file rule for a subject, or null. Most specific match wins - a container
 * name beats its compose project, which beats a namespace - and within one kind
 * the first rule in the file wins, so the file reads top to bottom.
 */
export function findPlacementRule(
  placement: Placement | null | undefined,
  subject: PlacementSubject,
): PlacementRule | null {
  const rules = placement?.rules ?? [];
  const keys = [
    subject.container && `container:${subject.container}`,
    subject.project && `project:${subject.project}`,
    subject.namespace && `k8s:${subject.namespace}`,
  ];
  for (const k of keys) {
    if (!k) continue;
    const hit = rules.find((r) => Array.isArray(r.match) && r.match.includes(k));
    if (hit) return hit;
  }
  return null;
}

/**
 * The derived default. Residue is NOT BothyBox even though classify() calls it
 * infra, and since 2026-12-02 it is not Projects either - a card titled with a
 * project's look ("Shown under Projects") for minikube and three MCP servers was
 * the complaint. A minikube node gets the Cluster section; agent tools and plain
 * `docker run`s get Other, which sorts last. `host` stays in Projects: those are
 * project front-ends routed by path.
 */
export function defaultPlacement(groupKind: string, system?: string | null): Required<PlacementTier> {
  if (system === RESIDUE_CLUSTER || groupKind === 'cluster') return { section: SECTION_CLUSTER, subgroup: null };
  // Host processes are project front-ends routed by path, so they stay in Projects.
  if (system === 'host') return { section: SECTION_PROJECTS, subgroup: null };
  if (system && system in RESIDUE_TITLES) return { section: SECTION_OTHER, subgroup: null };
  if (groupKind === 'infra') return { section: SECTION_BOTHY, subgroup: 'core' };
  if (groupKind === 'stack') return { section: SECTION_BOTHY, subgroup: 'helpers' };
  return { section: SECTION_PROJECTS, subgroup: null };
}

/**
 * file > label > default, decided per field:
 *
 *   * `section` comes from the highest tier that sets one (default always does);
 *   * `subgroup` comes from the highest tier that sets one AND is either at or
 *     above the tier that chose the section, or names that same section. A
 *     lower tier's subgroup for a DIFFERENT section is meaningless in this one -
 *     a label saying `core` must not survive the file moving the group to
 *     `projects`;
 *   * `placedBy` is the highest tier that contributed either field.
 */
export function resolvePlacement(
  file: PlacementTier | null | undefined,
  label: PlacementTier | null | undefined,
  def: PlacementTier,
): { section: string; subgroup: string | null; placedBy: PlacementSource } {
  const tiers: [PlacementSource, PlacementTier | null | undefined][] = [
    ['file', file], ['label', label], ['default', def],
  ];
  let at = tiers.findIndex(([, t]) => !!t?.section);
  if (at < 0) at = 2;
  const section = tiers[at][1]?.section || SECTION_PROJECTS;
  let subgroup: string | null = null;
  let subAt = -1;
  for (let i = 0; i < tiers.length; i++) {
    const t = tiers[i][1];
    if (t?.subgroup && (i <= at || t.section === section)) { subgroup = t.subgroup; subAt = i; break; }
  }
  const placedBy = tiers[subAt >= 0 ? Math.min(at, subAt) : at][0];
  return { section, subgroup, placedBy };
}

/** Everything the three tiers decide, for one subject. Pure. */
export function placeOf(
  placement: Placement | null | undefined,
  subject: PlacementSubject,
  labels: Readonly<Record<string, string | undefined>>,
  groupKind: string,
  system?: string | null,
): { section: string; subgroup: string | null; placedBy: PlacementSource; title: string | null; group: string | null } {
  const rule = findPlacementRule(placement, subject);
  const label = { section: labels['dev.portal.section'], subgroup: labels['dev.portal.subgroup'] };
  const r = resolvePlacement(rule, label, defaultPlacement(groupKind, system));
  return { ...r, title: rule?.title || null, group: rule?.group || null };
}

// ── Pure: classification ────────────────────────────────────────────────────

// project vs stack vs infra, from the compose file's location on disk.
// No hand-maintained list: a project is simply a compose file that doesn't
// live under the BothyBox repo.
//
// `stackRoot` is passed in rather than read from a constant: it is a fact about
// the machine, derived from what docker reports for the repo's own bind mount
// (see stackRootFrom below), and it used to be this author's home directory
// hardcoded here. Threaded as a parameter so this stays a pure function of its inputs -
// merge() and allPorts() resolve it ONCE from the container list, the same way
// they already resolve projectNames() and declaredOneShots().
//
// NULL MEANS "NOTHING SAYS", and the honest reading of that is not "everything
// is third-party" - it is that the stack/project split cannot be made. BothyBox is
// still recognised by project name (INFRA_PROJECTS below) so the portal does not
// misfile ITSELF while its file tier is down; everything else falls to 'stack',
// the answer that is right for every container on a box where this is the only
// repo, and wrong only in the direction of under-claiming.
//
// `nesting` is the THIRD input and it is optional, because the two callers know
// different amounts: merge() has resolved a router's hostname and allPorts() has
// only a container. It is passed in rather than applied afterwards because
// applying it afterwards is what shipped, and it is the whole reason
// `dev.portal.group` worked on the Overview and was ignored by the Ports table -
// makeNode() layered nesting and the label override on top of this function's
// answer, and allPorts() printed the answer raw. One rule, one place; a caller
// that knows less passes less.
export function classify(
  container?: Container | null,
  stackRoot?: string | null,
  nesting?: Nesting | null,
  placement?: Placement | null,
): Classification {
  const labels = container?.Labels || {};
  // Applied to whatever the derivation below lands on, so the override is
  // honoured identically by every surface. Read once, here, and nowhere else.
  // Placement rides the same path, so the file is applied in exactly one place
  // too - merge() and allPorts() both pass what the collector shipped.
  const decide = (system: string, kind: string): Classification => {
    const groupKind = labels['dev.portal.groupKind'] ?? kind;
    const p = placeOf(
      placement,
      {
        container: (container?.Names?.[0] || '').replace(/^\//, '') || null,
        project: labels['com.docker.compose.project'] ?? null,
      },
      labels,
      groupKind,
      system,
    );
    return {
      system,
      group: p.group ?? labels['dev.portal.group'] ?? system,
      groupKind,
      section: p.section,
      subgroup: p.subgroup,
      placedBy: p.placedBy,
      placedTitle: p.title,
    };
  };

  // Hostname nesting BEATS config_files: it's what puts cvops-tilt@file (no
  // container at all) in the CVOps panel, which makes the DNS convention
  // load-bearing. It is identity, not preference - the route says so - so it
  // lands in `system` and not merely in `group`.
  if (nesting?.parent) return decide(nesting.parent, 'project');

  // No container = an @file host process. It has no compose labels to classify,
  // so its hostname's own leaf IS its system: a depth-1 host process
  // (tals.<domain>) has no parent, and falling through to the 'host' sentinel
  // filed Tals' own front-end under a fabricated system, separate from the
  // api/auth/algo routes beside it. 'host' survives only as the last resort for
  // a route whose hostname told us nothing - it must never become a bucket of
  // real services.
  if (!container) return decide(nesting?.leaf || 'host', 'project');

  const cfg = labels['com.docker.compose.project.config_files'];
  const proj = labels['com.docker.compose.project'];
  // Started outside compose: no project, no config file. That used to be ONE
  // bucket, `unmanaged`, and on a real box it held three unrelated things under
  // one card in Projects - a minikube node, Claude's own MCP servers (random
  // docker names, so three of them read as "Grafana, Grafana, Grafana") and a
  // plain `docker run`. Their own labels say which is which, so read them.
  if (!cfg || !proj) return decide(residueOf(labels, container.Image), 'infra');
  const first = cfg.split(',')[0];

  // No root known: the stack/project split cannot be made at all, so fall back
  // to the name test for BothyBox alone and call everything else 'stack' - wrong
  // only in the direction of under-claiming. See the block comment above.
  if (!stackRoot) return decide(proj, INFRA_PROJECTS.has(proj) ? 'infra' : 'stack');
  if (!first.startsWith(stackRoot)) return decide(proj, 'project');
  // In the repo. BothyBox's own tiers live under `<stackRoot>apps/`; `edge` is the
  // one that does not, and is named.
  const own = first.startsWith(stackRoot + INFRA_SUBDIR) || INFRA_PROJECTS.has(proj);
  return decide(proj, own ? 'infra' : 'stack');
}

// ── Pure: what a display group inherits from the identities inside it ───────
//
// Both of these take the structural minimum - a key and the identities folded
// under it - rather than the full System from systems.ts. That module imports,
// so it cannot be compiled by checks/run.sh's bare tsc, and these two rules are
// precisely the ones a regression would be silent in: nobody notices a card's
// colour moved until they cannot find it, and nobody notices a bookmark 404s
// until they open it.

/** A display group, as much of one as these functions need. */
export interface GroupIdentity {
  key: string;
  identities: readonly string[];
}

/**
 * Which identity a card's accent is hashed from.
 *
 * The key, when the key is itself one of the identities - which is every card on
 * a box with no `dev.portal.group` labels, so the whole Overview keeps the exact
 * colours it has today and this change is invisible until somebody asks for it.
 *
 * Otherwise the first identity alphabetically. A merged card has to pick one of
 * its members' colours and cannot keep them all; it picks deterministically
 * rather than by node order, which would repaint the card whenever docker
 * returned its container list in a different order.
 */
export function primaryIdentity(key: string, identities: readonly string[]): string {
  return identities.includes(key) ? key : identities[0] ?? key;
}

/**
 * Resolve a `/control/systems/:name` param against the current display groups.
 *
 * Two lookups, and the second is the entire reason this is a function rather
 * than a `.find()` at each call site: a URL that named a system before somebody
 * regrouped it still names something real, and "No such system" is a bad answer
 * to "the thing you bookmarked is now displayed one level up". Identity outlives
 * display grouping, so a param that misses every key is tried against them.
 *
 * Key first, deliberately. If a display group is named `postgres` AND some other
 * group still carries `postgres` among its identities, the group somebody
 * deliberately named is the one they meant.
 */
export function findSystem<T extends GroupIdentity>(groups: readonly T[], name: string): T | null {
  return (
    groups.find((g) => g.key === name) ??
    groups.find((g) => g.identities.includes(name)) ??
    null
  );
}

/**
 * The key a display group's per-browser UI state is stored under.
 *
 * The THIRD thing keyed off a group, after the accent seed and the bookmarked
 * URL, and it fails the same silent way both of those did before the split
 * above: `key` for a project panel is `project:<group>`, and `group` is
 * `dev.portal.group ?? system`. Store a collapsed panel under that and the first
 * person to set `dev.portal.group` - or to rename a compose project - finds
 * every group they had collapsed silently expanded again, with a dead entry left
 * in localStorage under the old name. Nothing errors; the layout just forgets.
 *
 * So a group that stands for exactly one display group is stored under its
 * primary IDENTITY instead, which is the same string the accent is hashed from
 * and therefore moves only when the underlying compose project does.
 *
 * `group === null` means the panel is not a display group at all - it is a
 * structural section (`stack`, `infra`) that aggregates every system of a kind.
 * There is no identity under it to key on, and its own key is a constant in
 * panels.ts that no label can reach, so it IS the stable key.
 */
export function groupStorageKey(
  key: string,
  group: string | null,
  identities: readonly string[],
): string {
  // SORTED HERE, not merely by the caller. primaryIdentity() reads
  // `identities[0]` and deliberately does not sort - it is documented as taking
  // a sorted list, and systems.ts and panels.ts both build one. But this key is
  // written to disk: a caller that ever forgets leaves the key following the
  // order docker happened to return its containers in, and a stored layout that
  // moves when a poll comes back reordered is a bug nobody would think to look
  // for. The cost is a copy of an array with one or two strings in it.
  return group == null ? key : `project:${primaryIdentity(group, [...identities].sort())}`;
}

// Groups that are not systems and so cannot be named like one. `unmanaged` is
// what classify() returns for a container with no compose labels - a `docker run`
// nobody declared. It is not a system, it is *whatever did not match*, and
// "Unmanaged" title-cased into a peer chip beside `Edge · Traefik` claims a
// coherence it does not have. Named for what it is; systems.ts also sorts it last.
//
// Split by what the container's own labels say it is (2026-12-02):
//   * `cluster`     - a Kubernetes node minikube created (`created_by.minikube...`);
//   * `agent-tools` - an MCP server an AI client started with `docker run --rm`
//                     (`io.modelcontextprotocol.server.name`, or an `mcp/` image);
//   * `unmanaged`   - everything else: a `docker run` nobody declared. The KEY is
//                     kept so bookmarks to /control/systems/unmanaged still open.
export const RESIDUE_CLUSTER = 'cluster';
export const RESIDUE_AGENT_TOOLS = 'agent-tools';
export const RESIDUE_TITLES: Record<string, string> = {
  [RESIDUE_CLUSTER]: 'Kubernetes cluster',
  [RESIDUE_AGENT_TOOLS]: 'Agent tools (MCP)',
  unmanaged: 'Standalone containers',
  host: 'Host processes',
};

/** Which residue a container with no compose labels belongs to. Pure. */
export function residueOf(labels: Readonly<Record<string, string | undefined>>, image?: string | null): string {
  if (labels['created_by.minikube.sigs.k8s.io'] === 'true' || labels['name.minikube.sigs.k8s.io']) return RESIDUE_CLUSTER;
  if (labels['io.modelcontextprotocol.server.name'] || /^(docker\.io\/)?mcp\//.test(image || '')) return RESIDUE_AGENT_TOOLS;
  return 'unmanaged';
}

/**
 * A human name for a residue container, or null to use the generic rules.
 * A minikube node is named for its profile; an MCP server for the product it
 * talks to - `io.github.grafana/mcp-grafana` -> "Grafana MCP" - never for the
 * adjective_surname docker made up for it.
 */
export function residueName(labels: Readonly<Record<string, string | undefined>>, image?: string | null): string | null {
  const kind = residueOf(labels, image);
  if (kind === RESIDUE_CLUSTER) {
    const profile = labels['name.minikube.sigs.k8s.io'] || labels['mode.minikube.sigs.k8s.io'];
    return profile ? `Node · ${profile}` : 'Minikube node';
  }
  if (kind === RESIDUE_AGENT_TOOLS) {
    const id = labels['io.modelcontextprotocol.server.name'] || String(image || '').split(':')[0];
    const leaf = id.split('/').pop() || id;
    const product = leaf.replace(/^mcp[-_]?|[-_]?mcp$/gi, '') || leaf;
    return `${titleCase(product)} MCP`;
  }
  return null;
}

// The product's own containers keep `bothy` as an identifier; a person reads the product's name.
const titleCase = (s: string): string =>
  String(s).replace(/^bothy(?=$|-(?:web|files|ops)$)/, 'BothyBox')
    .replace(/[-_]+/g, ' ').replace(/\b\w/g, (m) => m.toUpperCase());

// ORDER MATTERS - first substring match wins. Vendor-prefixed images mean the
// specific product must precede the vendor: grafana/loki would otherwise match
// 'grafana' and show a dashboard icon.
const IMAGE_ICONS: [string, string][] = [
  ['loki', '📜'], ['promtail', '📜'], ['dozzle', '📜'],
  ['grafana', '📊'], ['prometheus', '🎯'],
  ['traefik', '🚦'], ['portainer', '🐳'], ['socket-proxy', '🔌'],
  ['nginx', '🌐'], ['postgres', '🐘'], ['redis', '🧠'], ['kafka', '🌊'],
  ['garage', '🧊'], ['wiki', '📚'], ['minikube', '☸️'],
  ['cadvisor', '📈'], ['node-exporter', '🖥️'], ['exporter', '📈'],
];

// Accepts either a normalized node (container.image) or a raw docker container
// (container.Image) - the two differ in case and mixing them silently drops
// every icon to a letter fallback.
export function iconFor(node: {
  container?: { image?: string; Image?: string } | null;
  name?: string;
}): string {
  const img = String(node.container?.image || node.container?.Image || '').toLowerCase();
  for (const [k, v] of IMAGE_ICONS) if (img.includes(k)) return v;
  return (node.name || '?').replace(/[^A-Za-z0-9]/g, '').charAt(0).toUpperCase() || '•';
}

// Display name for a compose project: `dev.portal.project` on ANY of its
// containers names the whole project. One label fixes every breadcrumb, panel
// title and unrouted card - titleCase can't know that "cvops" is "CVOps".
export function projectNames(containers: Container[] = []): Map<string, string> {
  const m = new Map<string, string>();
  for (const c of containers) {
    const L = c.Labels || {};
    const p = L['com.docker.compose.project'];
    const n = L['dev.portal.project'];
    if (p && n) m.set(p, n);
  }
  return m;
}

// Name with zero labels required. Labels only add polish - if this needs labels
// to be *correct*, the defaults are wrong.
export function defaultName(
  host: string | null,
  container?: Container | null,
  names: Map<string, string> = new Map(),
  stackRoot?: string | null,
): string {
  const n = nest(host);
  const proj = container?.Labels?.['com.docker.compose.project'];
  const nice = (g: string) => names.get(g) || titleCase(g);

  if (!proj && !n.parent && container) {
    const r = residueName(container.Labels || {}, container.Image);
    if (r) return r;
  }
  let base = container?.Labels?.['com.docker.compose.service'];
  if (!base) base = n.leaf ?? undefined;
  if (!base) {
    const raw = (container?.Names?.[0] || '').replace(/^\//, '');
    // A DOCKER-GENERATED name is not a name. With no `--name`, docker invents
    // `adjective_surname` - and title-cased into the service column,
    // `inspiring_dhawan` reads as something this box owns and somebody chose.
    // The image is the honest answer: it says what the container actually is,
    // which is the question the column is asking. Matched on the exact shape
    // docker generates (two lowercase words, one underscore) so a real name that
    // merely contains an underscore is untouched.
    base = /^[a-z]+_[a-z]+$/.test(raw) && (container?.Image || '')
      ? String(container?.Image).split('/').pop()!.split(':')[0]
      : raw;
  }
  if (!base) base = 'unknown';
  const title = titleCase(base);

  // Routed under a project: a nested hostname -> "CVOps · S3"
  if (n.parent) return `${nice(n.parent)} · ${title}`;
  // Unrouted but owned by a project: cvops-postgres-1 -> "CVOps · Postgres",
  // so it can't be confused with the stack's own Postgres in another panel.
  if (!host && proj && classify(container, stackRoot).groupKind === 'project' && titleCase(proj) !== title) {
    return `${nice(proj)} · ${title}`;
  }
  return title;
}

// Non-HTTP things are listed but not linked - clicking an S3 or postgres
// endpoint in a browser is never what you wanted.
// Images with no browsable UI. Two different reasons are mixed here, both
// meaning "do not offer a link":
//   · it does not speak HTTP at all (postgres, redis, kafka, the socket proxy);
//   · it speaks HTTP but has no interface for a human.
//
// `traefik` is the second kind, as of 2026-08-12. Its only UI was the dashboard,
// and that router was deleted the same day because it served the Traefik API
// unauthenticated and `/api/rawdata` exposed an injected credential. The
// container still publishes :80 - that is the edge listener every other service
// is reached THROUGH - so without this entry the portal cheerfully offered a
// "Traefik" link that just re-opened the portal.
const NON_HTTP = ['kicbase', 'garage', 'postgres', 'redis', 'kafka:', 'apache/kafka', 'socket-proxy', 'traefik'];

/**
 * The port a browser can actually reach this container on, or null.
 *
 * Published on 0.0.0.0 only: a `127.0.0.1:` binding is reachable from this box
 * and from nothing else, so offering it as a link to someone on a phone is a
 * link that cannot work. Lowest port wins when several are published, purely so
 * the choice is deterministic - the Access page lists all of them.
 */
export function browsablePort(container?: Container | null): number | null {
  const p = portsOf(container).find((x) => x.scope === 'public' && (x.proto ?? 'tcp') === 'tcp');
  return p ? p.hostPort : null;
}

/**
 * Where a browser should go for this container.
 *
 * Built from `location.hostname`, so it is correct from whichever address the
 * portal itself was opened on - tailnet IP, MagicDNS name or localhost - without
 * the page ever knowing what that address is. That is the same trick the brand
 * line uses, and it is why nothing here hardcodes an address.
 */
export function containerUrl(container?: Container | null, path = ''): string | null {
  const port = browsablePort(container);
  if (port == null) return null;
  return `http://${location.hostname}${port === 80 ? '' : `:${port}`}${path}`;
}

/**
 * Can a browser open this?
 *
 * REWRITTEN 2026-08-12, when the name layer was retired. This used
 * to be `if (!host) return false` - browsability was a property of having a
 * Traefik hostname. Deleting the routers therefore made every service on the box
 * unbrowsable at once: the portal still listed them, but every "open" link
 * vanished, because the thing it keyed on no longer existed.
 *
 * Reachability is a property of having a PUBLISHED PORT, and always was. The
 * hostname was only ever a way of spelling one.
 */
export function isBrowsable(host: string | null, container?: Container | null): boolean {
  const img = (container?.Image || '').toLowerCase();
  if (NON_HTTP.some((k) => img.includes(k))) return false;
  // A routed host still counts, so a future host-less Path() route or a
  // re-introduced name layer keeps working without touching this again.
  return host != null || browsablePort(container) != null;
}

// ── Pure: status ────────────────────────────────────────────────────────────

/**
 * How long a container must have been exited before `dormant` will look at it.
 *
 * A FORTNIGHT, and the number is a judgement, so here is the judgement.
 *
 * The risk of a threshold that is too short is the only one that matters: it
 * silences a real outage. Two weeks is longer than any gap this box's owner can
 * plausibly leave between sessions - longer than a holiday weekend, longer than
 * a week off, longer than "I'll come back to it after the sprint". Fourteen days
 * in which not one container of a whole project has run even once is not
 * downtime anybody is waiting out; it is a project that has been put away.
 *
 * THE LIVE COUNTER-EXAMPLE, AND WHY THE SIBLING TEST CARRIES IT IN THE END.
 * `prometheus` and `promtail` are the monitoring rollback profiles: stopped on
 * purpose, meant to stay stopped, and never dormant. When this was written
 * (2026-09-23) they had been stopped six days, so the age test alone kept them
 * out. Thirteen days later they had crossed this threshold, and they are STILL
 * `stopped` - because nothing has been put away: grafana, loki, alloy, cadvisor,
 * node-exporter and victoriametrics are all up in the same project.
 *
 * That is the pairing earning its keep rather than a coincidence, and it is the
 * reason neither half may be dropped for being redundant. Age goes stale by
 * definition - everything crosses a threshold if you wait - so abandonment is
 * the half that actually distinguishes a parked service from a put-away one,
 * and age is only there to stop a project switched off this morning counting as
 * history.
 */
export const DORMANT_AFTER_SECONDS = 14 * 86_400;

/**
 * Whole-list facts about the container this status is being decided for. Neither
 * can be read off the container itself, which is why they are passed in: `merge`
 * resolves both once per poll from the full list.
 */
export interface StatusContext {
  /**
   * A sibling declares `depends_on: <this>: service_completed_successfully`, so
   * finishing is this container's job (see `declaredOneShots`).
   *
   * WHY THIS AND NOT THE OTHER CANDIDATES, all of which were tried against the
   * live socket proxy on 2026-09-23 before this one was chosen:
   *
   *   · THE RESTART POLICY IS NOT ON THE WIRE. `restart: "no"` is the compose
   *     author saying "this finishes", and `/containers/json` does not carry it:
   *     the whole of `HostConfig` in that response is `{"NetworkMode": "..."}`.
   *     Only the per-container inspect has `RestartPolicy`, and that endpoint is
   *     deliberately unroutable from the browser because its body contains `Env`
   *     (SECURITY.md; portal.md "the boundary is the Traefik rule").
   *   · THERE IS NO LIFETIME TO MEASURE. `Created` is creation, not start, so a
   *     one-shot compose has restarted a dozen times looks months old.
   *   · `com.docker.compose.oneoff` IS `False` ON REAL INIT CONTAINERS - it
   *     means "started by `compose run`".
   *   · NOTHING ELSE SEPARATES THE TWO CASES. A finished one-shot and a service
   *     somebody stopped by hand inside a live project are identical on state,
   *     exit code, health, ports, mounts and project liveness - checked field by
   *     field against `keycloak-init` and `prometheus`, which differ in none of
   *     them. Every heuristic that lands `keycloak-init` on `done` also lands a
   *     hand-stopped `oauth2-proxy` there, and calling a service somebody just
   *     switched off "Done" is a worse lie than calling an init "Off".
   *
   * So `done` requires a DECLARATION, and this is the only declaration that
   * reaches the browser. Coverage is partial by design, exactly as
   * `completesOnPurpose` already says: `keycloak-db-init` has it because
   * `keycloak` waits on it; `keycloak-init` does not, because nothing waits on
   * it, and inventing intent the compose file never expressed is the one thing
   * this classifier has always refused to do.
   */
  oneShot?: boolean;
  /**
   * Whether ANY container of this one's compose project is running or
   * restarting. Undefined means the caller did not resolve it - and that is not
   * the same as `false`: `dormant` requires POSITIVE evidence of abandonment,
   * never the mere absence of evidence, so only an explicit `false` qualifies.
   */
  projectAlive?: boolean;
}

// Health IS a top-level field on /containers/json (docker 29 / API 1.55).
// Strictly better than a no-cors probe, which can't tell a 502 error page from
// success. The probe is kept ONLY for @file routes with no container.
export function statusOf(
  container?: Container | null,
  _kind?: string,
  ctx: StatusContext = {},
): Status {
  if (!container) return 'unknown'; // resolved by probe if routed
  // Health is an OBJECT here - {Status, FailingStreak} - not a string, so
  // comparing it directly to 'healthy' was always false and every container
  // fell through to the State check below. State is a plain string, so the
  // second branch is only a shape guard.
  const s = container.State;
  const stateHealth = s && typeof s === 'object' ? s.Health?.Status : undefined;
  const h = container.Health?.Status ?? stateHealth;

  // STATE IS CHECKED FIRST, and that order is load-bearing. A container that has
  // stopped keeps its last Health value, and for anything with a healthcheck
  // that value is `unhealthy` - docker reports a stale verdict, not a failing
  // check, because nothing is running to probe. Reading health first therefore
  // called every stopped postgres/redis/garage "down" while a stopped nginx (no
  // healthcheck, Health.Status "none") correctly came out "stopped": the exact
  // split observed on this box. Health is only meaningful while it is running.
  if (typeof s === 'string' && s !== 'running') return stateToStatus(s, container.Status, ctx);

  // Health is an OBJECT here - {Status, FailingStreak} - not a string, so
  // comparing it directly to 'healthy' was always false and every container
  // fell through to the State check below.
  if (h === 'healthy') return 'up';
  if (h === 'unhealthy') return 'down';
  if (h === 'starting') return 'starting';
  // State is the plain string on /containers/json. Comparing `container.State`
  // to 'running' directly was dead whenever the object shape the type permits
  // arrived - every container would have reported 'down'. Narrow first, and say
  // 'unknown' rather than 'down' when there is genuinely nothing to read.
  if (typeof s === 'string') return stateToStatus(s, container.Status, ctx);
  return 'unknown';
}

// /containers/json carries no ExitCode field - only the human `Status` string
// ("Exited (0) 34 minutes ago", "Exited (137) …"). That string is therefore the
// ONLY way to tell a clean shutdown from a crash without a per-container
// inspect, so parse it rather than treating every exit as a failure.
const EXIT_CODE = /^Exited \((\d+)\)/;

export function exitCodeOf(statusText?: string): number | null {
  const m = EXIT_CODE.exec(statusText?.trim() ?? '');
  return m ? Number(m[1]) : null;
}

export function stateToStatus(
  state: string,
  statusText?: string,
  ctx: StatusContext = {},
): Status {
  switch (state) {
    case 'running':
      return 'up';
    // Turned off on purpose. `created` never started, `paused` was suspended by
    // hand, and `exited` is judged by its code just below.
    //
    // Neither can ever be `dormant`, and that is the parser's doing rather than
    // a policy: "Created" and "Up 2 hours (Paused)" carry no elapsed-since-stop
    // time at all, so there is no age to weigh. Age is the whole of the dormancy
    // claim, and a claim with no evidence behind it is the guess this file
    // refuses everywhere else.
    case 'created':
    case 'paused':
      return 'stopped';
    case 'exited': {
      const code = exitCodeOf(statusText);
      // Unreadable status text is the only ambiguous case: don't invent a
      // failure, but don't claim it stopped cleanly either.
      if (code == null) return 'unknown';

      // A one-shot that ran to completion. Ahead of the dormancy test on
      // purpose: `done` is a statement about what this container was FOR, and
      // age cannot make it less true. Dormancy is a statement about something
      // that was supposed to keep running and no longer does - applying it to a
      // task that was never supposed to keep running is a category error, and it
      // would relabel a perfectly good `keycloak-db-init` as wreckage the moment
      // its project had been off for a fortnight.
      if (code === 0 && ctx.oneShot) return 'done';

      // Long gone, and nothing of its project is left running.
      //
      // BOTH HALVES ARE REQUIRED, and the pairing is the rule. Age alone would
      // swallow `prometheus`, parked deliberately; abandonment alone would
      // swallow a crash that happened four minutes after somebody stopped the
      // rest of the project by hand. And note what this test does NOT look at:
      // the exit code. `monorepo-inherited-channellink-1` exited 255 and is
      // dormant; a container that exits 255 today is `down` and shouts, in any
      // project, however dead the rest of it is. "It failed a while ago so it
      // probably does not matter" is not a thing this may ever come to mean.
      const ago = exitedAgoSecs(statusText);
      if (ago != null && ago >= DORMANT_AFTER_SECONDS && ctx.projectAlive === false) {
        return 'dormant';
      }

      // 143 = 128+SIGTERM, i.e. exactly what `docker stop` sends. Landing on 0
      // vs 143 is a property of the application's shutdown code, not of whether
      // anything went wrong - redis handles SIGTERM and exits 0, the Keycloak
      // JVM dies from the signal and exits 143. Reading the second as a failure
      // made every deliberately-stopped JVM/service light up the dashboard.
      //
      // 137 (128+SIGKILL) is deliberately NOT forgiven here, unlike in the
      // bothy-collector: that also means an OOM kill, and /containers/json
      // carries no OOMKilled field to tell the two apart. The collector has the
      // flag and can afford the nuance; from here, calling a possible OOM
      // "stopped" would hide the one crash you most want shouted about.
      return code === 0 || code === 143 ? 'stopped' : 'down';
    }
    // A container that keeps restarting, died, or is stuck mid-removal is the
    // real "needs a look" population.
    case 'restarting':
    case 'dead':
    case 'removing':
      return 'down';
    default:
      return 'unknown';
  }
}

// ── Pure: the join ──────────────────────────────────────────────────────────

// router -> service -> server url -> devnet IP -> container
export function merge(
  routers: Router[] = [],
  services: Service[] = [],
  containers: Container[] = [],
  placement: Placement | null = null,
): PortalNode[] {
  const svcByKey = new Map(services.map((s) => [s.name, s] as const));
  const names = projectNames(containers);
  // Whole-list facts, so they are resolved once here rather than re-derived per node.
  const oneShots = declaredOneShots(containers);
  const alive = livingProjects(containers);
  const stackRoot = stackRootFrom(containers);

  // devnet ONLY. Traefik runs --providers.docker.network=devnet so every
  // docker-provider server URL is a devnet IP. Indexing all networks would
  // collide: 172.18.0.x and 172.19.0.x both exist on this box.
  const ctrByIp = new Map<string, Container>();
  for (const c of containers) {
    const ip = c.NetworkSettings?.Networks?.devnet?.IPAddress;
    if (ip) ctrByIp.set(ip, c);
  }
  // Fallback join: containers carry their own traefik.http.routers.<n>.rule
  // labels, so router->container survives a stale Traefik server IP.
  const ctrByRouter = new Map<string, Container>();
  for (const c of containers) {
    for (const k of Object.keys(c.Labels || {})) {
      const m = k.match(/^traefik\.http\.routers\.([^.]+)\./);
      if (m) ctrByRouter.set(m[1], c);
    }
  }

  const nodes: PortalNode[] = [];
  const claimed = new Set<string>();

  // Pass 1 - everything Traefik routes.
  //
  // Resolve every routable router first, THEN collapse: two routers can name the
  // same backend service (a host process and a nested host process are one `tilt up`
  // holding one fixed port), and that is one service with two names. Emitting it
  // twice double-counts it in the header total, in Needs attention and in the UI
  // lists, and forces a guess about which project owns it - the portal must not
  // guess (see extractHost). Containers are already de-duped by Id; this is the
  // same rule for @file backends, keyed on the resolved service.
  interface Candidate {
    route: Router;
    host: string;
    svcKey: string;
    serverUrls: string[];
    container: Container | null;
  }
  const bySvc = new Map<string, Candidate[]>();

  for (const r of routers) {
    const host = extractHost(r.rule);
    if (!host) continue; // Routes tab only (bothy-web-fallback)

    // router.service has NO @provider suffix, but service.name does.
    // Except dashboard@docker, whose service is already 'api@internal'.
    const svcKey = r.service?.includes('@') ? r.service : `${r.service}@${r.provider}`;
    const svc = svcByKey.get(svcKey);
    const urls = svc?.loadBalancer?.servers?.map((s) => s.url).filter(Boolean) as string[] | undefined;
    const serverUrls = urls || [];

    let container: Container | null = null;
    for (const u of serverUrls) {
      let ip: string;
      try {
        ip = new URL(u).hostname;
      } catch {
        continue;
      }
      if (ctrByIp.has(ip)) {
        container = ctrByIp.get(ip)!;
        break;
      }
    }
    if (!container) container = ctrByRouter.get(String(r.name).split('@')[0]) || null;
    if (container) claimed.add(container.Id);

    // A router with no service name can't be compared to anything - key it by
    // its own name so it never collapses into an unrelated route.
    const key = r.service ? svcKey : `router:${r.name}`;
    const list = bySvc.get(key);
    if (list) list.push({ route: r, host, svcKey, serverUrls, container });
    else bySvc.set(key, [{ route: r, host, svcKey, serverUrls, container }]);
  }

  for (const group of bySvc.values()) {
    // Canonical = the shallowest hostname, so the flat `a host process` wins over
    // the project-scoped alias rather than the other way round. Alphabetical
    // tie-break keeps the choice stable across polls.
    const sorted = group.slice().sort((a, b) => {
      const da = nest(a.host).depth ?? Infinity;
      const db = nest(b.host).depth ?? Infinity;
      return da - db || a.host.localeCompare(b.host);
    });
    const [canonical, ...rest] = sorted;
    nodes.push(
      makeNode({
        route: canonical.route,
        host: canonical.host,
        serverUrls: canonical.serverUrls,
        container: canonical.container,
        names,
        oneShots,
        alive,
        stackRoot,
        placement,
        kind: canonical.container ? 'routed' : 'orphan-route',
        aliases: rest.map((c) => c.host),
      }),
    );
  }

  // Pass 2 - EVERY remaining container, routed or not, published or not.
  //
  // This used to require a published port. The rule was "route OR published
  // port", justified as the correct definition of "a thing a human can reach",
  // and it deliberately dropped promtail and the exporters as plumbing.
  //
  // That reasoning died with the name layer on 2026-08-12. With no routers left,
  // "route OR port" collapsed to "port", and TEN running containers went
  // invisible at once - promtail, postgres-exporter, oauth2-proxy,
  // bothy-socket-proxy (bothy-socket-read since 2026-09), and `bothy-web` ITSELF. The page could not see the
  // container serving it. It showed 16 services while 21 were running.
  //
  // The deeper mistake is conflating two different questions. "Can I open this?"
  // is a property of having an address, and `isBrowsable`/`url` answer it
  // honestly. "Is this running on my box?" is a property of EXISTING. A control
  // plane has to answer the second one for everything, including the plumbing -
  // an exporter that has died is exactly the kind of thing you need to be told
  // about, and it was precisely the class this filter hid.
  //
  // Cost, accepted: containers belonging to other projects (cvops-*, mpeg-*)
  // and one-shot init containers now appear. They are real things on this box.
  // Grouping files them under their own compose project, and `stopped` recedes
  // visually, so honesty costs less than the blind spot did.
  for (const c of containers) {
    if (claimed.has(c.Id)) continue;
    nodes.push(makeNode({ route: null, host: null, container: c, names, oneShots, alive, stackRoot, placement, kind: 'unrouted' }));
  }

  return nodes;
}

interface MakeNodeArgs {
  route: Router | null;
  host: string | null;
  serverUrls?: string[];
  container: Container | null;
  kind: Kind;
  names?: Map<string, string>;
  aliases?: string[];
  /**
   * `project/service` keys declared to run to completion. Computed once per
   * merge() and passed down, because it is a fact about the WHOLE container
   * list - a container cannot tell you it is a one-shot, only its dependents
   * can. Defaulted so the existing tests and any other caller stay valid.
   */
  oneShots?: Set<string>;
  /**
   * Compose projects with something running (`livingProjects`). The third
   * whole-list fact, and it exists for the same reason as `oneShots`: a
   * container cannot tell you whether its SIBLINGS are up, only the full list
   * can. An empty set therefore has to mean "nothing is running", not "nobody
   * asked", so callers that do not resolve it get `undefined` for
   * `projectAlive` rather than a false one - see StatusContext.
   */
  alive?: Set<string>;
  /**
   * Where this repository is checked out on the host, or null if no running
   * container reports it. The other whole-list fact, resolved once in merge()
   * for the same reason as `oneShots`: it comes from a bind mount on ONE
   * container and is then true for every node built from the poll.
   */
  stackRoot?: string | null;
  /** The placement file as the collector shipped it, or null. Whole-poll fact. */
  placement?: Placement | null;
}

function makeNode({
  route,
  host,
  serverUrls = [],
  container,
  kind,
  names = new Map(),
  aliases = [],
  oneShots = new Set(),
  alive,
  stackRoot = null,
  placement = null,
}: MakeNodeArgs): PortalNode {
  const n = nest(host);
  const cls = classify(container, stackRoot, n, placement);
  const L = container?.Labels || {};
  const pick = <T>(key: string, fallback: T): string | T => L[`dev.portal.${key}`] ?? fallback;

  const name = pick('name', defaultName(host, container, names, stackRoot));
  const path = pick('path', '');
  const browsable = isBrowsable(host, container);

  // Computed BEFORE the node literal because two fields need it: the slug the
  // app keys everything by, and the name a human reads. Deriving the title at
  // each render point instead is exactly the bug this replaces.
  //
  // Both come off classify() now. The nesting rule and the `dev.portal.group`
  // override used to be re-applied here, on top of classify()'s answer, which is
  // why allPorts() - which calls classify() and nothing else - disagreed with
  // this function about which system a labelled container was in.
  const group = cls.group;

  // The two whole-list facts the classifier needs, resolved here so the node
  // literal below reads as one thing. `completesOnPurpose` is the same lookup and
  // is kept as its own field because the service dialog prints it as prose.
  const completesOnPurpose = oneShots.has(
    `${L['com.docker.compose.project']}/${L['com.docker.compose.service']}`,
  );
  // `undefined`, not `false`, when merge() did not pass a set: not knowing
  // whether anything of a project is running must never read as knowing that
  // nothing is. See StatusContext.projectAlive.
  const projectAlive = container && alive ? alive.has(projectKeyOf(container)) : undefined;

  const node: PortalNode = {
    id: route ? route.name : `container:${container?.Id?.slice(0, 12)}`,
    kind,
    name,
    host: host || null,
    aliases,
    path,
    // The container's own published port, and nothing else. The old fallback
    // looked the hostname up in a table of name-layer names; with that table
    // gone, a browsable node with no published port has no URL, which is the
    // truth rather than a guess.
    url: browsable ? containerUrl(container, path) : null,
    browsable,
    system: cls.system,
    group,
    groupTitle: cls.placedTitle || names.get(group) || RESIDUE_TITLES[group] || titleCase(group),
    groupKind: cls.groupKind,
    section: cls.section,
    subgroup: cls.subgroup,
    placedBy: cls.placedBy,
    parent: n.parent,
    depth: n.depth,
    order: Number(pick('order', 100)) || 100,
    hidden: pick('hidden', 'false') === 'true',
    route: route
      ? {
          router: route.name,
          provider: route.provider,
          rule: route.rule,
          priority: route.priority,
          entryPoints: route.entryPoints,
          status: route.status,
          serverUrls,
        }
      : null,
    container: container
      ? {
          id: container.Id.slice(0, 12),
          name: (container.Names?.[0] || '').replace(/^\//, ''),
          image: container.Image,
          state: container.State,
          statusText: container.Status,
          health: container.Health || null,
          labels: L,
        }
      : null,
    ports: portsOf(container),
    status: statusOf(container, kind, { oneShot: completesOnPurpose, projectAlive }),
    serviceType: 'other',
    volumes: volumesOf(container),
    dependsOn: dependsOnOf(container),
    completesOnPurpose,
    uptimeSecs: parseUptime(container?.Status),
    icon: '',
    desc: '',
  };
  node.serviceType = serviceTypeOf(node);
  node.icon = pick('icon', iconFor(node));
  node.desc = pick('desc', defaultDesc(node));
  return node;
}

function defaultDesc(node: PortalNode): string {
  if (node.kind === 'orphan-route' && node.route?.provider === 'file') {
    return 'Host process reached through the edge. Expect 502 when it is not running.';
  }
  if (node.kind === 'orphan-route') {
    return 'Route registered, but no container found on devnet - it may have stopped.';
  }
  if (node.kind === 'unrouted') {
    return `${node.container?.image || 'Container'} - published port, no edge route.`;
  }
  return `${node.container?.image || ''}`.trim() || 'Routed service.';
}

// Docker lists 0.0.0.0 and :: as separate rows for the same bind - collapse
// them, prefer IPv4, or every port shows twice.
export function portsOf(container?: Container | null): Port[] {
  if (!container?.Ports) return [];
  const seen = new Map<string, Port>();
  for (const p of container.Ports) {
    if (!p.PublicPort) continue; // internal-only, not reachable
    const ip = p.IP === '::' ? '0.0.0.0' : p.IP || '0.0.0.0';
    const key = `${ip}:${p.PublicPort}/${p.Type}`;
    if (seen.has(key)) continue;
    seen.set(key, {
      hostIp: ip,
      hostPort: p.PublicPort,
      containerPort: p.PrivatePort,
      proto: p.Type,
      scope: ip === '127.0.0.1' ? 'loopback' : 'public',
    });
  }
  return [...seen.values()].sort((a, b) => a.hostPort - b.hostPort);
}

// Every published port on the box, flattened - the collision map.
//
// It calls classify() and prints what it gets, which is now the same answer
// makeNode() builds a node from. UNTIL THIS COMMIT IT WAS NOT: makeNode()
// applied `dev.portal.group` and allPorts() did not, so a container moved into a
// system by label appeared in that system's service list and its ports did not -
// and `/control/systems/:name` filters ports with `p.group === name`, so the
// Ports section of the very page the label exists to build came back empty.
//
// makeNode() was the correct one of the two. `dev.portal.group` is a documented,
// supported override (docs/ARCHITECTURE.md, "Optional polish labels"); a
// supported override that half the surfaces ignore is worse than no override,
// because the disagreement reads as a discovery bug rather than a missing
// feature. The fix is that neither function decides any more.
export function allPorts(containers: Container[] = [], placement: Placement | null = null): PortRow[] {
  const rows: PortRow[] = [];
  // Same map merge() uses, so a port row and a service row can never disagree
  // about what a system is called.
  const names = projectNames(containers);
  const stackRoot = stackRootFrom(containers);
  for (const c of containers) {
    const cls = classify(c, stackRoot, null, placement);
    for (const p of portsOf(c)) {
      rows.push({
        ...p,
        container: (c.Names?.[0] || '').replace(/^\//, ''),
        image: c.Image,
        system: cls.system,
        group: cls.group,
        groupTitle: cls.placedTitle || names.get(cls.group) || RESIDUE_TITLES[cls.group] || titleCase(cls.group),
        groupKind: cls.groupKind,
      });
    }
  }
  return rows;
}

// ── Consts carried over from the render section ─────────────────────────────

// @file routers have no container to label, so overrides live here. Two entries
// isn't a config system. If this reaches ~8, promote it to a fetched portal.json.
export const HOST_OVERRIDES: Record<string, { icon: string; desc: string }> = {
  'a nested host process': {
    icon: '🔧',
    desc: 'Build logs, resource status and manual triggers for the CVOps dev loop. Needs `tilt up --host=0.0.0.0`.',
  },
};

// Last-resort floor: shown only if BOTH APIs are unreachable. This is the page
// you open when things are broken, so it must never be blank.
// The last-resort floor: shown only when BOTH APIs are unreachable, which is to
// say on the page you open when the box is broken.
//
// IT LINKED TO NINE NAME-LAYER NAMES UNTIL 2026-08-17. That is the worst place
// on the box for a dead link - the one screen whose entire job is to work when
// nothing else does was offering nine addresses that have not resolved since
// August, two of them (Kafka UI, Wiki.js) for services that no longer exist.
//
// Ports, not names, and built against `location.hostname` so the links work from
// whichever address the reader actually typed. Only things that run: this is a
// floor, and a floor with a hole in it is worse than a bare one.
//
// `['Prometheus', 9090]` was the hole, found 2026-09-23: VictoriaMetrics took
// the metrics job on 2026-09-17 (monitoring/compose.yml) and nothing has
// answered on 9090 since. Headlamp (8110) and node-exporter (9100) are
// deliberately NOT here - Headlamp runs only while the minikube cluster does,
// so it would be the next hole, and node-exporter is a metrics endpoint with
// no page to open.
export const KNOWN_SERVICES: [string, number][] = [
  ['Grafana', 3000], ['Metrics', 8428], ['cAdvisor', 8082],
  ['Keycloak', 8090], ['Loki', 3100],
];
