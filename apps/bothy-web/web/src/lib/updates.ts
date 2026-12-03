// Settings > Updates - bothy-ops updates.py.
//
//   GET  /-/api/updates/status    viewer    the catalog merged with what the host's
//                                           discovery timer found, the current job
//                                           and the history
//   GET  /-/api/updates/plan      viewer    the plan the HOST pre-computed for one
//                                           component (?component=), or for a whole
//                                           `apply` recipe (?group=, updater/groups.py)
//   POST /-/api/updates/request   operator  {component, plan_id, confirm[, note]} - writes
//                                           ONE spool file and answers 202 with a job id,
//                                           or {group, plan_id, confirm} for a whole recipe
//   GET  /-/api/updates/job       viewer    one job's steps (?id=)
//   POST /-/api/updates/unpause   operator  {component} - asks the HOST to clear an
//                                           automatic-update pause (step 7); 202
//   POST /-/api/updates/discover  operator  {} - asks the HOST to run discovery now
//                                           (read-only, rate-limited there); 202
//   POST /-/api/updates/autorun   operator  {dry_run} - asks the HOST's night job to
//                                           decide now, under all its gates; 202
//
// apps/bothy-web/checks/run.sh and apps/bothy-ops/checks/wiring_updates.py assert
// this file names exactly those
// seven paths. Build step 4 of docs/plans/updates.md: the browser approves a PLAN
// ID the host wrote, never a version. The updater deploys only what the checked-
// out `main` already pins - there is no version picker to send, on purpose.
//
// The shapes below are the service's ALLOW-LIST, restated: updates.py copies the
// host's file field by field, and drops anything that is not one of these.
//
// In `vite dev` every call goes to lib/updates.dev.ts, for the reason every other
// *.dev.ts exists: the dev server proxies /-/api/* at the live box and holds no
// session cookie for it.

import { apiFetch, statusOf } from './http';
import { writeEnv, type EnvWrite, type FieldMeta } from './settings-env';

export type Level = 'patch' | 'minor' | 'major';
export type Channel = 'auto' | 'notify' | 'manual';
export const LEVELS: readonly Level[] = ['patch', 'minor', 'major'];

export interface VersionRef {
  tag: string;
  version: string | null;
  digest: string | null;
  level?: Level;
  publishedAt?: string;
  /** The pin's own floating tag (`v3.7`, `17`), moved upstream to a newer image. */
  floating?: boolean;
}

export interface RunningRef {
  name: string;
  image: string | null;
  digest: string | null;
  state: string | null;
}

export interface Discovered {
  checkedAt: string | null;
  error: string | null;
  image: string | null;
  current: {
    tag: string | null;
    version: string | null;
    digest: string | null;
    float: boolean;
    /** For a floating pin: the release the tag names upstream now (`v3.7.13`). */
    floatTarget: string | null;
    /** For a digest-only pin: the release tag that digest turned out to be. */
    identifiedAs: string | null;
  };
  running: RunningRef[];
  runningVersion: string | null;
  drift: string | null;
  /** The other half of `drift`: the IMAGE matches and the merged compose
   *  configuration does not, so the recipe would recreate the container anyway.
   *  A sentence with compose's two config hashes in it - there is no diff to
   *  render, by design (the rendered config resolves `.env`). Optional: an older
   *  service does not send it. */
  configDrift?: string | null;
  /** Facts, not faults: "the cluster did not answer - running version unknown". */
  notes: string[];
  floatMoved: boolean | null;
  latest: VersionRef | null;
  candidates: Partial<Record<Level, VersionRef>>;
}

/** One service a row's recipe would also recreate, and that the updater cannot
 *  move - so the row's own Apply would be refused on account of it. */
export interface BlockedBy {
  component: string;
  title: string;
  class: string;
  /** The recipe that WOULD move it, which is a person's command, not a button. */
  apply: string;
  /** Why the host has no plan for it - its own `plan.reason`. */
  reason: string;
}

export interface UpdateRow {
  id: string;
  title: string;
  class: string;
  source: 'image' | 'manifest' | 'helm' | 'github';
  pins: string[];
  apply: string;
  dependants: string[];
  channel: Channel;
  oneWay: boolean;
  oneWayWhy: string | null;
  verify: string[];
  changelog: string;
  /** The largest step on offer, or null when nothing newer was found. */
  level: Level | null;
  /** What that step would get under the policy: auto is patch-only, any major is manual. */
  effectiveChannel: Channel | null;
  /** A minor or more behind - what the Settings nav counts. */
  behind: boolean;
  discovered: Discovered | null;
  /** What the host pre-computed for this component (step 4). Absent from an older service. */
  plan?: PlanSummary | null;
  /** Step 7: automatic updates are paused for it (the host's auto.json). Absent from an older service. */
  paused?: Pause | null;
  /** An operator's unpause is waiting in the spool for the host. */
  unpauseQueued?: boolean;
  /** The `apply` recipe group this component belongs to, when its recipe has one. */
  group?: string | null;
  /** Applying this ALONE would be refused - the recipe recreates its group-mates
   *  too, and the host's scope check will not let one of them ride along without a
   *  snapshot. Apply the group instead. */
  applyWithGroup?: boolean;
  /** The complement of `applyWithGroup`: the recipe has more than one pin waiting
   *  and NOTHING here can carry them, because a service it would recreate is one
   *  the updater cannot move (a `boundary` class, or a component whose own plan is
   *  refused). A solo Apply is certain to be refused, so the row must not offer
   *  one - the host says so before the click instead of after it. Empty for every
   *  row that can act; absent from an older service. */
  blockedBy?: BlockedBy[];
  /** How many of this component's compose values are ALLOWLISTED for editing
   *  (`[config_keys]` in updates.toml). From the service's own catalog, so it
   *  costs no extra request - which is what lets the Configuration block decide
   *  which components to draw at all before it fetches a single row. Absent from
   *  an older service, and 0 for most components. */
  configKeys?: number;
}

// ── groups: everything one `apply` recipe pins, in one compose up ────────────
//
// A compose recipe is one `docker compose up`, so the host refuses to apply ONE
// component while another service of the same project also has a merged pin
// waiting. When two are waiting that refusal is total, and the page used to have
// nothing to offer but a shell. A group is the offer: the union of its members'
// treatments (every class's own snapshot, type-the-name as soon as one member is
// one-way) and an all-or-nothing rollback.

/** One member of a group: a component, and the step the group would take for it. */
export interface GroupMember {
  component: string;
  title: string | null;
  class: string | null;
  container: string | null;
  planId: string | null;
  level: Level | null;
  oneWay: boolean;
  from: { image: string | null; version: string | null; tag: string | null; digest: string | null };
  to: { image: string | null; version: string | null; tag: string | null; digest: string | null };
  pins: { file: string | null; service: string | null; line: number | null }[];
  snapshot: string | null;
  changelog: string | null;
}

export interface GroupPlan {
  group: string;
  kind: 'group';
  id: string;
  title: string | null;
  recipe: string | null;
  project: string | null;
  /** The compose services this one `up` recreates, and nothing else. */
  services: string[];
  createdAt: string | null;
  discoveredAt: string | null;
  /** The largest step any member takes. */
  level: Level;
  /** 'type-name' as soon as ONE member is one-way or one step is a major. */
  confirm: 'click' | 'type-name';
  /** What to type then: the GROUP's name, because the group is what is approved. */
  confirmWord: string | null;
  oneWay: boolean;
  oneWayWhy: string | null;
  members: GroupMember[];
  /** Components of this recipe the group is NOT carrying, and why. */
  skipped: { component: string; reason: string }[];
  restarts: string[];
  downtime: string | null;
  signedOut: string | null;
  snapshot: { kinds: string[]; what: string | null; dir: string | null; estimateBytes: number | null };
  preflight: string[];
  verify: string[];
  rollback: string | null;
  backupKinds: string[];
}

export interface GroupRow {
  group: string;
  deployable: boolean;
  recipe: string | null;
  plan: GroupPlan | null;
  /** ONE SENTENCE, when there is no plan: why this recipe has nothing to apply
   *  together. It is the sentence the page prints on the surface. */
  reason: string | null;
  /** The per-component half of that reason - what each member's own obstacle is.
   *  Only on a NON-deployable row; a deployable one carries the same shape at
   *  `plan.skipped`, and the two are never both filled, so nothing can disagree.
   *  Absent from a bothy-ops older than 2026-10-07. */
  skipped?: { component: string; reason: string }[];
  /** The components of this recipe the updater deploys at all. */
  candidates: string[];
  createdAt: string | null;
}

/** What each member of a group is doing, deployable or not - one shape, read from
 *  whichever half of the row has it. */
export function groupSkipped(g: GroupRow): { component: string; reason: string }[] {
  return g.plan ? g.plan.skipped : (g.skipped ?? []);
}

export interface GroupAnswer {
  ok: true;
  group: string;
  plan: GroupPlan | null;
  reason: string | null;
  ageSeconds: number | null;
}

/** Why the automatic channel stopped touching a component - until an operator clears it. */
export interface Pause {
  since: string | null;
  result: 'rolled_back' | 'failed' | null;
  reason: string;
  jobId: string | null;
  requestedBy: string | null;
}

/** The night job's last decision (bothy-updater-auto.timer, 03:30). */
export interface AutoDecision {
  at: string | null;
  outcome: 'requested' | 'skipped';
  reason: string | null;
  component: string | null;
  jobId: string | null;
}

/** requestedBy on every record the night job wrote. bothy-ops refuses it from a person. */
export const AUTO_ACTOR = 'auto';

/** What the HOST said about the last run of one of the two asks (2026-10-06).
 *
 *  Both of them can finish with nothing visibly different - a discovery that found
 *  no newer version leaves available.json saying the same thing, and a night job
 *  that skipped leaves no job at all - so the outcome has to be recorded rather
 *  than inferred. The host writes it; this is its allow-listed copy. */
export interface AskRecord {
  at: string | null;
  /** The person who asked, from X-Auth-Request-Email. Null when the ask itself was refused. */
  askedBy: string | null;
  /** `ok` it ran · `skipped` a gate said no, which is an answer · `refused` the ask
   *  was not acceptable · `failed` it ran and broke. */
  outcome: 'ok' | 'skipped' | 'refused' | 'failed';
  reason: string | null;
  tookMs: number | null;
}

/** A night-job run, which also says what it decided and what it passed over. */
export interface AutorunRecord extends AskRecord {
  dryRun: boolean;
  component: string | null;
  jobId: string | null;
  skipped: { component: string; why: string }[];
}

export interface Asks {
  /** An ask of that kind is in the spool, waiting for the host. */
  discoverQueued: boolean;
  autorunQueued: boolean;
  /** How soon discovery may run again - a registry quota, not a UI preference. */
  discoverMinSeconds: number;
  discover: AskRecord | null;
  autorun: AutorunRecord | null;
}

export interface UpdatesStatus {
  discovery: {
    present: boolean;
    generatedAt: string | null;
    ageSeconds: number | null;
    stale: boolean;
    hint: string | null;
  };
  summary: {
    components: number;
    /** How many have something NEWER UPSTREAM. Merging its PR is what gets it. */
    updates: number;
    behind: number;
    drift: number;
    errors: number;
    /** How many have a pin THIS BOX HAS NOT APPLIED. A different question from
     *  `updates`, and the one that matters here: Apply is what this page does. */
    toApply?: number;
    /** How many run a merged compose configuration `main` no longer declares.
     *  Never also in `toApply` - the updater moves image pins, and the image
     *  already matches - so this is the count of rows whose only answer is the
     *  recipe by hand. */
    configDrift?: number;
    /** How many whole recipes can be applied at once. */
    groups?: number;
    /** How many compose values a browser may change at ALL - the honest headline
     *  for this surface. Measured 1 of the 102 environment names a catalog
     *  component declares; updates.toml's `[config_keys]` header carries that. */
    configKeys?: number;
  };
  policy: {
    windowStart: string;
    windowEnd: string;
    requireBackup: string;
    requireDoctor: boolean;
    maxAutoPerNight: number;
    pauseOnFailure: boolean;
    discoverEveryHours: number;
  };
  /** True while a job is queued or running. */
  applying: boolean;
  /** The current or most recent job (the host's status.json). */
  job?: Job | null;
  /** Finished jobs, newest first, at most 20 (history.jsonl). */
  history?: HistoryEntry[];
  /** Step 7: the automatic channel. Absent from an older service. */
  auto?: { enabled: boolean; actor: string; paused: string[]; last: AutoDecision | null };
  /** The two asks, and the host's record of each. Absent from an older service, so
   *  every control behind it draws only when the field is there. */
  asks?: Asks;
  /** Step 6: which copy of the host updater runs, and a newer one staged by an
   *  update of BothyBox itself, waiting for `just install-updater`. Null: not installed. */
  updater?: UpdaterInfo | null;
  /** One per `apply` recipe with two or more components to apply at once. Absent
   *  from an older service, so the block that draws them draws nothing then. */
  groups?: GroupRow[];
  /** Issue 538: "installed" on a box made by `bothy install` (the release is the unit
   *  of change), "checkout" on a git checkout. Absent from an older service. */
  layout?: 'checkout' | 'installed';
  /** An installed box's release signal (discovery's `bothy update --check`). */
  release?: ReleaseInfo | null;
  components: UpdateRow[];
}

/** What discovery found about the release on an installed box (issue 538). */
export interface ReleaseInfo {
  checkedAt: string | null;
  current: string | null;
  binary: string | null;
  latest: string | null;
  tag: string | null;
  updateAvailable: boolean;
  error: string | null;
  errorKind: 'rate-limited' | 'offline' | 'other' | 'receipt' | null;
  status: string | null;
  mode: string | null;
  lastUpdateError: string | null;
  previous: string | null;
}

/** An installed box's release plan: `bothy update` from one release to the next. */
export interface ReleasePlan {
  from: string | null;
  to: string | null;
  tag: string | null;
  mode: string | null;
  root: string | null;
  lastUpdateError: string | null;
  previous: string | null;
  watchAfter: number | null;
}

export interface UpdaterInfo {
  current: string | null;
  installedAt: string | null;
  staged: string | null;
  stagedAt: string | null;
}

// ── plans, requests, jobs (step 4) ───────────────────────────────────────────

export type PlanSummary =
  | { id: string; deployable: true; from: string; to: string; level: Level; createdAt: string }
  | { id: null; deployable: false; reason: string; createdAt: string | null };

export interface Plan {
  id: string;
  component: string;
  title: string;
  class: 'stateless' | 'timeseries' | 'app-db' | 'own-code' | 'cluster' | 'database';
  createdAt: string;
  /** A major only for BothyBox itself (calendar versions), and then type-the-name. */
  level: Level;
  /** 'type-name' (every one-way plan, and any major) means confirm must equal the component id. */
  confirm: 'click' | 'type-name';
  from: { image: string; tag: string | null; version: string | null; digest: string | null; container: string };
  to: { image: string; tag: string | null; version: string | null; digest: string | null };
  /** `service` is null for BothyBox itself, whose "pin" is VERSION. */
  pin: { file: string; service: string | null; line: number; commit: string };
  /** Every pin line the plan moves - Keycloak's image is pinned twice. Absent from an older service. */
  pins?: { file: string; service: string; line: number | null }[];
  changelog: string | null;
  oneWay: boolean;
  oneWayWhy: string | null;
  restarts: string[];
  recipe: string;
  downtime: string;
  signedOut: string;
  snapshot: {
    kind: 'image' | 'victoriametrics' | 'loki' | 'grafana' | 'keycloak' | 'git' | 'helm' | 'daemonset' | 'pg-dumpall';
    what: string; dir: string; estimateBytes: number | null;
  };
  preflight: string[];
  verify: string[];
  rollback: string;
  /** BothyBox itself (class own-code, step 6): a green release tag instead of a pin. */
  own?: OwnPlan;
  /** Step 8: a cluster add-on, or the Postgres major (a guided, manual procedure). Null for the rest. */
  kind?: 'cluster' | 'postgres-major' | 'release' | null;
  /** The request must carry a maintenance note (the Postgres major) - as well as the typed name. */
  requiresNote?: boolean;
  /** The procedure, step by step (the Postgres major). */
  procedure?: string[];
  cluster?: ClusterPlan;
  pgMajor?: PgMajorPlan;
  /** Issue 538: an installed box's release - `bothy update`, not a pin. */
  release?: ReleasePlan;
}

/** A cluster add-on (step 8): where, as whom, and which part of k8s-monitoring.sh runs. */
export interface ClusterPlan {
  kind: 'helm' | 'daemonset' | null;
  context: string | null;
  identity: string | null;
  namespace: string | null;
  release: string | null;
  name: string | null;
  revision: number | null;
  part: 'ksm' | 'alloy' | null;
  configMaps: string[];
}

/** The Postgres major (step 8): the two majors and the two volumes. The old one is never deleted by it. */
export interface PgMajorPlan {
  fromMajor: number | null;
  toMajor: number | null;
  oldVolume: string | null;
  newVolume: string | null;
  oldMount: string | null;
  newMount: string | null;
  dataBytes: number | null;
  databases: string[];
  keycloakDb: string | null;
  stops: string[];
  deleteOld: string | null;
}

export interface OwnPlan {
  fromSha: string | null;
  toSha: string | null;
  /** The release tag, `v2026.9.1` - release.yml cuts it only on a green commit. */
  tag: string | null;
  releaseUrl: string | null;
  commits: number | null;
  diffstat: string | null;
  /** Which images' SOURCE changed. All three are recreated regardless. */
  apps: string[];
  /** BothyBox's own compose files - applied by `just up-apps`. */
  compose: string[];
  /** edge/dynamic - Traefik reloads them the moment the checkout moves. */
  edge: string[];
  /** Other stacks' files: in the checkout afterwards, NOT applied by this update. */
  elsewhere: string[];
  elsewhereCount: number | null;
  /** The release changes the updater itself: staged, never switched mid-run. */
  updater: boolean;
  updaterFiles: string[];
  ci: { via: string | null; detail: string | null; runs: number | null };
  rollbackAfter: number | null;
  order: string[];
}

export interface PlanAnswer {
  ok: true;
  component: string;
  plan: Plan | null;
  reason: string | null;
  ageSeconds: number | null;
}

export type JobState = 'queued' | 'running' | 'succeeded' | 'rolled_back' | 'aborted' | 'failed' | 'refused';
export type StepName = 'validate' | 'preflight' | 'snapshot' | 'pull' | 'apply' | 'verify' | 'rollback' | 'restore' | 'record'
  // BothyBox itself (step 6): build before anything changes, arm the rollback timer,
  // move the checkout, stage a new updater.
  | 'build' | 'arm' | 'switch' | 'stage'
  // The Postgres major (step 8): writers stopped, dump, a new volume, load, compare, start.
  | 'stop' | 'dump' | 'create' | 'load' | 'compare' | 'start';
export type StepState = 'pending' | 'running' | 'ok' | 'failed' | 'skipped';

export interface JobStep {
  name: StepName;
  state: StepState;
  startedAt: string | null;
  endedAt: string | null;
  detail: string | null;
}

interface JobBase {
  id: string;
  component: string;
  planId: string;
  state: JobState;
  requestedBy: string;
  requestedAt: string;
  startedAt: string | null;
  endedAt: string | null;
  from: { image: string; version: string | null } | null;
  to: { image: string; version: string | null } | null;
  error: string | null;
  /** The pre-update snapshot directory on the host. */
  snapshot: string | null;
  note: string | null;
  /** A GROUP job (updater/groups.py): `component` is the RECIPE, and these are the
   *  components it moved. Empty for a single-component job. */
  members?: string[];
  /** Set while the group ask is still in the spool, waiting for the host. */
  group?: string | null;
}

export interface Job extends JobBase { steps: JobStep[] }
export interface HistoryEntry extends JobBase { durationMs: number | null }

export const TERMINAL: readonly JobState[] = ['succeeded', 'rolled_back', 'aborted', 'failed', 'refused'];
export const isTerminal = (s: JobState): boolean => TERMINAL.includes(s);

export interface RequestAnswer { ok: true; jobId: string; component: string; planId: string }


const WIRE = {
  refused: (status: number) => `refused with ${status}`,
  notService: 'answered by something that is not bothy-ops - the updates route may not be deployed yet',
};

export async function fetchUpdates(signal?: AbortSignal): Promise<UpdatesStatus> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).updatesMock();
  return apiFetch<UpdatesStatus>('/-/api/updates/status', { signal, ...WIRE });
}

export async function fetchPlan(component: string, signal?: AbortSignal): Promise<PlanAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).planMock(component);
  return apiFetch<PlanAnswer>(`/-/api/updates/plan?component=${encodeURIComponent(component)}`, { signal, ...WIRE });
}

/** Ask the host to run a plan. The browser sends the plan's ID - the host wrote the
 *  plan, re-derives it before it acts, and refuses one that is no longer current. */
export async function requestUpdate(body: { component: string; plan_id: string; confirm: true | string; note?: string }): Promise<RequestAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).requestMock(body);
  return apiFetch<RequestAnswer>('/-/api/updates/request', { method: 'POST', body, ...WIRE });
}

export async function fetchGroup(group: string, signal?: AbortSignal): Promise<GroupAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).groupMock(group);
  return apiFetch<GroupAnswer>(`/-/api/updates/plan?group=${encodeURIComponent(group)}`, { signal, ...WIRE });
}

export interface GroupRequestAnswer { ok: true; jobId: string; group: string; planId: string; components: string[] }

/** Ask the host to apply everything one `apply` recipe pins, in ONE compose up.
 *
 *  The same route and the same gate as a component apply: the browser sends the
 *  GROUP PLAN's id, the host recomputes the whole plan and every member's, and
 *  refuses one that is no longer current. The rollback is all-or-nothing, which
 *  the dialog says before it is pressed. */
export async function applyGroup(body: { group: string; plan_id: string; confirm: true | string }): Promise<GroupRequestAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).groupRequestMock(body);
  return apiFetch<GroupRequestAnswer>('/-/api/updates/request', { method: 'POST', body, ...WIRE });
}

// ── config values: one allowlisted compose value (2026-10-11) ───────────────
//
// A row per environment key of a component's pinned services. Either it is
// EDITABLE - the host allowlisted it, with a bounded pattern and a plan id - or
// it carries the sentence saying why it is not.
//
// A LOCKED ROW HAS NO `value`, and that is the service's rule rather than a gap
// here: 14 of this repository's environment names point into the gitignored
// `.env`, and this answer reaches a `viewer`. Key names, never values.
//
// A row's identity is `service` AND `key`. A component may pin two services that
// set the same key - Keycloak pins `keycloak` and `keycloak-init`, which share
// four of them - so anything keying a list or a map on `key` alone is wrong.

export interface ConfigReasonRef {
  /** The [config_reasons] category id - `secret`, `boundary`, `socket-acl`, … */
  name: string;
  /** Three to forty characters, for a cell: "A credential", "An address". */
  label: string;
  /** The sentence, shown verbatim. Every locked row has one. */
  meaning: string;
}

export interface ConfigRow {
  key: string;
  service: string;
  file: string;
  editable: boolean;
  /** The value that is live. Present only on an EDITABLE row. */
  value?: string | null;
  /** The regex the value must fullmatch. Editable rows only. */
  pattern?: string;
  /** One sentence about what the value does. Editable rows only. */
  meaning?: string;
  line?: number | null;
  /** The host's plan id, or null when the key is editable and the box is not
   *  ready for it right now (a dirty file, a stopped container) - in which case
   *  `reason` says which. */
  planId?: string | null;
  /** On an editable row the allowlist does not name: the [config_reasons]
   *  category an admin unlocked in Settings > Locks. Absent otherwise. */
  policy?: string | null;
  /** On a LOCKED row: the category. On an editable one: absent. */
  reason?: ConfigReasonRef | string | null;
  /** Every component pinned in that file - how far one uncommitted line reaches. */
  pinnedIn?: string[];
  /** Whose the undo is, and that no data is restored. */
  revert?: string | null;
  downtime?: string | null;
  restarts?: string[];
  /** On a LOCKED row whose compose line is one `${VAR}` pointer the settings store
   *  holds, and whose category is unlocked: the value is edited in Settings and
   *  APPLIED by the host. Never a splice. Absent on every other row. */
  store?: StoreRef | null;
  /** On a locked pointer whose var Settings never takes from a browser: why. */
  storeReason?: string | null;
}

/** A value Settings holds for a compose key (updater/envapply.py, re-derived by
 *  updates.py _store_field). A SECRET'S HAS NO `value` - not the value, not its
 *  length, not a hash; the service drops one if the host ever sent it. */
export interface StoreRef {
  /** The .env key the compose line points at: `GF_SMTP_HOST`. */
  var: string;
  secret: boolean;
  /** The [config_reasons] category the row belongs to: `secret` or `env-indirection`. */
  category: string;
  /** Where the value the next `just up` reads comes from. */
  source: 'environment' | 'store' | '.env' | 'default' | null;
  /** The host's plan to APPLY it, or null with `reason` when it cannot right now. */
  planId: string | null;
  reason: string | null;
  /** Every service of the compose project that points at the var - all are recreated. */
  services: string[];
  revert: string | null;
  /** The effective value - non-secrets only. */
  value?: string | null;
}

export interface ConfigAnswer {
  ok: true;
  component: string;
  rows: ConfigRow[];
  reason: string | null;
  ageSeconds: number | null;
}

/** A row's identity: the service AND the key, never the key alone. */
export function configRowId(r: ConfigRow): string { return `${r.service}.${r.key}`; }

/** What may become of a locked category in Settings > Locks (updates.py's
 *  POLICY_NEVER and POLICY_NEEDS_STORE, the same two sets). */
export function lockFate(category: string): 'never' | 'store' | 'switch' {
  if (category === 'socket-acl' || category === 'boundary') return 'never';
  if (category === 'secret' || category === 'env-indirection') return 'store';
  return 'switch';
}

/** The locked row's category, or null on an editable one. */
export function lockedReason(r: ConfigRow): ConfigReasonRef | null {
  return !r.editable && r.reason && typeof r.reason === 'object' ? r.reason : null;
}

/** Why an EDITABLE row cannot be changed right now, or null when it can. */
export function notRightNow(r: ConfigRow): string | null {
  if (!r.editable || r.planId) return null;
  return typeof r.reason === 'string' && r.reason ? r.reason : 'the host wrote no plan for it';
}

export async function fetchConfig(component: string, signal?: AbortSignal): Promise<ConfigAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).configMock(component);
  return apiFetch<ConfigAnswer>(`/-/api/updates/plan?config=${encodeURIComponent(component)}`, { signal, ...WIRE });
}

export interface ConfigRequestAnswer { ok: true; jobId: string; component: string; key: string; value: string; planId: string }

/** Ask the host to set one allowlisted compose value.
 *
 *  The same route and the same `operator` gate as a component apply. The browser
 *  sends the host's plan id and the value; the host checks the value against the
 *  pattern in ITS OWN catalog again, splices the one line, runs the recipe, and
 *  puts the old value back by itself if the service does not come back healthy -
 *  whether or not this page is still open, which is the half that matters when
 *  the page is what broke. A success leaves the line UNCOMMITTED on purpose; the
 *  row says so before the button, because until it is committed the updater
 *  refuses an image plan for every component pinned in that file. */
export async function setConfigValue(body: { component: string; key: string; value: string; plan_id: string; confirm: true }): Promise<ConfigRequestAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).configRequestMock(body);
  return apiFetch<ConfigRequestAnswer>('/-/api/updates/request', { method: 'POST', body, ...WIRE });
}

export interface EnvApplyAnswer {
  ok: true; jobId: string; component: string; service: string; key: string; var: string; planId: string;
}

/** Ask the host to put what Settings holds for one key into effect.
 *
 *  The same route and the same `operator` gate as every other ask. The request
 *  names NO VALUE: the value is in the store already. The host reads what the
 *  container runs now, runs the component's recipe, and - if the service does not
 *  come back healthy - runs it again with the previous value in its environment.
 *  It never changes the store, so a rolled-back job leaves Settings holding the
 *  new value, and the note says to set it back there. */
export async function applyEnv(body: { component: string; service: string; key: string }): Promise<EnvApplyAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).envApplyMock(body);
  return apiFetch<EnvApplyAnswer>('/-/api/updates/request', {
    method: 'POST', body: { kind: 'env-apply', ...body, confirm: true }, ...WIRE,
  });
}

/** Write one env key into the settings store (lib/settings-env.ts does the wire). */
export async function saveEnvSetting(key: string, w: EnvWrite): Promise<FieldMeta | null> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).envSaveMock(key, w);
  return writeEnv(key, w);
}

export interface UnpauseAnswer { ok: true; id: string; component: string }

/** Ask the host to clear an automatic-update pause. The host owns the pause; this
 *  drops one request in the spool, and the row shows it as waiting until then. */
export async function unpauseAuto(component: string): Promise<UnpauseAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).unpauseMock(component);
  return apiFetch<UnpauseAnswer>('/-/api/updates/unpause', { method: 'POST', body: { component }, ...WIRE });
}

export interface AskAnswer { ok: true; id: string }
export interface AutorunAnswer extends AskAnswer { dryRun: boolean }

/** Ask the host to run discovery now. It reads the pins, asks the public registries
 *  anonymously and rewrites available.json and the plans - on the HOST, which also
 *  rate-limits it: the quota it spends is per public IP, not per person. */
export async function askDiscover(): Promise<AskAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).discoverMock();
  return apiFetch<AskAnswer>('/-/api/updates/discover', { method: 'POST', body: {}, ...WIRE });
}

/** Ask the host's night job to decide now - the same gate chain the 03:30 timer runs.
 *  `dryRun` writes nothing at all; a real run may end in ONE update the HOST chose,
 *  recorded as the night job's because the night job chose it. */
export async function askNightJob(dryRun: boolean): Promise<AutorunAnswer> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).autorunMock(dryRun);
  return apiFetch<AutorunAnswer>('/-/api/updates/autorun', { method: 'POST', body: { dry_run: dryRun }, ...WIRE });
}

export async function fetchJob(id: string, signal?: AbortSignal): Promise<Job> {
  if (import.meta.env.DEV) return (await import('./updates.dev')).jobMock(id);
  const r = await apiFetch<{ ok: true; job: Job }>(`/-/api/updates/job?id=${encodeURIComponent(id)}`, { signal, ...WIRE });
  return r.job;
}

// The job this tab is following, remembered so a reload - or bothy-web itself
// being recreated by the update it is watching - lands back on the same panel.
const JOB_KEY = 'bothy-update-job';
export function rememberedJob(): string | null {
  try { const v = localStorage.getItem(JOB_KEY); return v && /^[0-9a-f]{32}$/.test(v) ? v : null; } catch { return null; }
}
export function rememberJob(id: string | null): void {
  try { if (id) localStorage.setItem(JOB_KEY, id); else localStorage.removeItem(JOB_KEY); } catch { /* per-tab only then */ }
}

/** The file a pin lives in, without the service: `monitoring/compose.yml`. */
export const pinFile = (pin: string): string => pin.split(':')[0];

// ── the followed job, for the WHOLE APP ─────────────────────────────
//
// The 2s loop used to live in a hook inside Settings > Updates, which meant the
// job only existed while that page was mounted: navigate away and the thing you
// had just started stopped being watched. It is a MODULE STORE for the same
// reason `publishBehind` below is one - two surfaces read it (the rail down the
// side of Settings > Updates, and the corner dock in the shell) and there must be
// exactly one loop behind them, not one per mount.
//
// The dock is mounted beside <CommandPalette/> in AppShell, which is the only
// place in the app that survives a route change: RouteFade keeps two <main>s
// alive for ~120ms per navigation, so anything live inside a page is duplicated
// and then unmounted every time you move.
//
// WHAT STARTS THE LOOP, AND WHAT MUST NOT. Every read of /-/api/updates/status
// and /-/api/updates/job writes an audit line on the host - which is why the
// sidebar's behind count is TTL'd to a quarter hour. So the loop starts when a
// job starts (`followJob`) and stops the moment the host says the job is over;
// NOTHING here polls on app load. An idle tab makes no request at all, which is
// also exactly the owner's choice for the dock: nothing on screen when nothing is
// happening.

/** What both presentations draw. One object, replaced wholesale on every change,
 *  so `useSyncExternalStore` can compare it by identity. */
export interface JobFeed {
  /** The job being followed, or null when nothing is - which is also "no dock". */
  id: string | null;
  job: Job | null;
  /** A poll is failing and the host has not said the job is over: reconnecting.
   *  Never an end state - an update to BothyBox itself interrupts this tab on purpose. */
  lost: { since: number; why: string } | null;
  /** The SERVICE answered 404: the host has no such job. That IS an answer. */
  gone: boolean;
  /** The loop is running. False the instant the job reaches a terminal state, so
   *  the outcome stays on screen without costing another request. */
  live: boolean;
}

export const JOB_POLL_MS = 2000;

const NO_JOB: JobFeed = { id: null, job: null, lost: null, gone: false, live: false };

let feed: JobFeed = NO_JOB;
const feedWatchers = new Set<() => void>();
let feedAbort: AbortController | null = null;
let feedTimer: ReturnType<typeof setTimeout> | undefined;

export function jobFeed(): JobFeed { return feed; }

export function onJobFeed(f: () => void): () => void {
  feedWatchers.add(f);
  return () => { feedWatchers.delete(f); };
}

function putFeed(next: JobFeed): void {
  feed = next;
  feedWatchers.forEach((f) => f());
}

function stopPolling(): void {
  feedAbort?.abort();
  feedAbort = null;
  if (feedTimer !== undefined) clearTimeout(feedTimer);
  feedTimer = undefined;
}

/** Follow a job by id. THE ONE PLACE THE LOOP STARTS - called when this tab asks
 *  for an update, when Settings > Updates adopts one that is already running, and
 *  when `resumeJob` picks one up across a reload. Following the job already being
 *  followed is a no-op, so a render loop cannot restart the poll.
 *
 *  `seed` is a job the caller has ALREADY READ. It is what keeps the resume to a
 *  single request: without it this would immediately read the same job again, and
 *  every read of the job route is an audit line on the host. A seeded job that is
 *  already over is put on screen and no loop starts at all. */
export function followJob(id: string, seed?: Job): void {
  if (id === feed.id) return;
  stopPolling();
  const live = seed ? !isTerminal(seed.state) : true;
  putFeed({ id, job: seed ?? null, lost: null, gone: false, live });
  if (!live) return;
  const ac = new AbortController();
  feedAbort = ac;
  const tick = async (): Promise<void> => {
    let again = true;
    try {
      const j = await fetchJob(id, ac.signal);
      if (ac.signal.aborted) return;
      again = !isTerminal(j.state);
      putFeed({ id, job: j, lost: null, gone: false, live: again });
    } catch (e) {
      if (ac.signal.aborted) return;
      const s = statusOf(e);
      // A 404 FROM THE SERVICE is the host saying it has no such job. Anything
      // else - a network error, a 502 from Traefik while bothy-ops is recreated,
      // the portal's HTML while bothy-web is - is the update happening.
      if (s === 404 && (e as { fromService?: boolean }).fromService) {
        putFeed({ ...feed, gone: true, live: false });
        return;
      }
      putFeed({ ...feed, lost: feed.lost ?? { since: Date.now(), why: s === 0 ? 'nothing answered' : `answered ${s}` } });
    }
    if (again && !ac.signal.aborted) feedTimer = setTimeout(() => void tick(), JOB_POLL_MS);
  };
  if (seed) feedTimer = setTimeout(() => void tick(), JOB_POLL_MS);
  else void tick();
}

let resumed = false;

/** PICK UP A JOB THAT OUTLIVED THE TAB - exactly one request, and only when
 *  there is something to pick up.
 *
 *  The update being watched may recreate bothy-web underneath it, and a person
 *  who reloads mid-deploy on any page but Settings > Updates would otherwise see
 *  nothing at all until they happened to open that page. So the shell asks once,
 *  on load, for the job id this tab stored - and `rememberedJob()` returning null
 *  is the common case, in which NOTHING IS REQUESTED. That is the bound: a tab
 *  with no stored job still costs the audit log nothing, which is the property
 *  the quarter-hourly TTL on the sidebar count exists to protect.
 *
 *  A job that finished while the tab was away is not picked up. It is not news to
 *  raise in a corner, the id stays stored so Settings > Updates still lands back
 *  on its panel, and the history table has it either way. */
export async function resumeJob(): Promise<void> {
  if (resumed || feed.id) return;
  resumed = true;
  const id = rememberedJob();
  if (!id) return;
  let j: Job;
  try { j = await fetchJob(id); } catch { return; }
  // Something else started following while this read was in flight.
  if (feed.id || isTerminal(j.state)) return;
  followJob(id, j);
}

/** Follow `id` only if nothing is being followed yet. This is how the page hands
 *  over a job the HOST reports as running, and the one it remembered across a
 *  reload, without ever interrupting the job this tab actually asked for. */
export function adoptJob(id: string | null): void {
  if (!id || feed.id) return;
  followJob(id);
}

/** Stop following, and forget: the dock disappears and the rail goes back to
 *  resting. Offered only once the host has said the job is over. */
export function dismissJob(): void {
  rememberJob(null);
  stopPolling();
  putFeed(NO_JOB);
}

// ── the count on the Settings nav ────────────────────────────────────────────
//
// How many components are a minor or more behind. Fetched at most once per
// quarter hour per tab, and shared: the Settings sidebar and the person menu both
// show it, and the Updates page itself refreshes it when it loads. One request per
// open, not per render - every read of the route is an audit line.

const TTL_MS = 15 * 60_000;
let cached: { at: number; n: number | null } | null = null;
let inflight: Promise<number | null> | null = null;
const listeners = new Set<(n: number | null) => void>();

export function publishBehind(n: number | null): void {
  cached = { at: Date.now(), n };
  listeners.forEach((f) => f(n));
}

/** The cached count, or null when unknown (not signed in, not deployed, failed). */
export function behindNow(): number | null {
  return cached ? cached.n : null;
}

export function loadBehind(): Promise<number | null> {
  if (cached && Date.now() - cached.at < TTL_MS) return Promise.resolve(cached.n);
  inflight ??= fetchUpdates()
    .then((s) => s.summary.behind)
    // A refusal is not a count. The badge simply does not draw.
    .catch(() => null)
    .then((n) => { publishBehind(n); inflight = null; return n; });
  return inflight;
}

export function onBehind(f: (n: number | null) => void): () => void {
  listeners.add(f);
  return () => { listeners.delete(f); };
}
