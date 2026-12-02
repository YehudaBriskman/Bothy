// Acting on what is running: restart, stop, start.
//
// THE CONTRACT. The service behind this is `bothy-ops` (bothy-control until it
// merged with the cluster tier, 2026-09); this file was written first so the
// interface and the backend could be built against the same shape rather than
// against each other's guesses.
//
// THREE VERBS, AND NO MORE. Not `exec` - that is root on this box. Not `create`,
// not `rm`, not image pulls, not volume operations. Those are `just` recipes and
// an ssh session, and the reason they stay there is that the mutation surface
// has to be code somebody wrote, not an environment variable away from being
// everything: the read-only socket proxy sets POST=0 precisely because POST=1
// with CONTAINERS=1 also grants /containers/create.
//
// EVERY CALL HERE IS GATED AT THE EDGE on the `operator` role. What this module
// exposes about roles is for the interface - showing a disabled button and a
// reason beats a 403 after a click - and it is never the boundary.

// THIS MODULE IMPORTS ONLY lib/http.ts, which imports nothing, and that is worth
// keeping. checks/run.sh compiles and exercises this file in node, and every rule
// below - which
// verbs a state deserves, how a refusal is worded - is the kind of thing that is
// cheap to get wrong and cheap to check. `verbsFor` therefore takes the status as
// a plain string rather than importing discover.ts's `Status` union.

import { apiFetch, refusalOf as httpRefusalOf, statusOf } from './http';

export type Verb = 'restart' | 'stop' | 'start';

export const VERB_MEANING: Record<Verb, string> = {
  restart: 'Stop it and start it again. The container keeps its configuration.',
  stop: 'Leave it stopped. It will not come back until something starts it.',
  start: 'Start a container that is stopped. It keeps the configuration it was created with.',
};

/** The button. Sentence case, and the verb names the outcome. */
export const VERB_LABEL: Record<Verb, string> = {
  restart: 'Restart',
  stop: 'Stop',
  start: 'Start',
};

/** While the daemon has been asked and has not answered. */
export const VERB_WORKING: Record<Verb, string> = {
  restart: 'Restarting',
  stop: 'Stopping',
  start: 'Starting',
};

/** After it has. */
export const VERB_DONE: Record<Verb, string> = {
  restart: 'Restarted',
  stop: 'Stopped',
  start: 'Started',
};

/**
 * Which verbs are worth offering for a container in this state, most likely
 * first.
 *
 * Offering all three always would be simpler and would be a worse page: `Start`
 * beside a running container is a button whose only outcome is a 409, and the
 * interface knew that before the click. The daemon is still the authority - this
 * only decides what is worth drawing.
 *
 * The DOCKER STATE is passed as well as the portal's status because the two
 * answer different questions and only one of them can tell these apart:
 * discover.ts collapses "exited non-zero", "restarting in a loop" and "running
 * but unhealthy" into the single word `down` (correctly - they are all "meant to
 * be up and is not"), and those three want different verbs. `restarting` gets
 * Stop FIRST, because a container docker is flapping is the one case where
 * restarting it again is the least useful thing you can do.
 */
export function verbsFor(status: string, dockerState?: string): Verb[] {
  switch (dockerState) {
    case 'running':   return ['restart', 'stop'];
    case 'restarting': return ['stop', 'restart'];
    // Paused is rare enough that there is no Unpause verb, and there are only
    // ever going to be three verbs. `docker stop` does end a paused container,
    // and `docker restart` does resume one, so both are real answers.
    case 'paused':    return ['restart', 'stop'];
    case 'exited': case 'created': case 'dead': return ['start'];
    default: break;
  }
  // No container state to read - fall back on what the page itself decided. An
  // `unknown` node is a route with nothing behind it, and there is nothing to
  // act on.
  switch (status) {
    case 'up': case 'starting': return ['restart', 'stop'];
    // All three are "there, and not running". `done` and `dormant` are not
    // faults, but Start is still the one useful thing to offer: re-running a
    // finished one-shot is exactly how you re-apply it, and waking a dormant
    // container is exactly how you stop it being dormant.
    case 'stopped': case 'done': case 'dormant': return ['start'];
    // `down` with no readable state: it exists and it is wrong, and either
    // restarting it or stopping the flapping is a defensible next move.
    case 'down': return ['restart', 'stop'];
    default: return [];
  }
}

/**
 * A refusal, in the interface's own words.
 *
 * The microcopy rule is: what happened, why if you know, what to do next - and
 * never a bare status code, because "409" is for the console. The four families
 * below are the four different NEXT ACTIONS, which is the only reason to
 * distinguish them at all:
 *
 *   · the role is missing        -> sign in, or ask for the role
 *   · the daemon said no         -> look at what the container is actually doing
 *   · the control service faulted -> read its logs
 *   · nothing answered           -> it is not running, or not reachable
 */
export interface Refusal {
  /** One line, first. */
  title: string;
  /** Why, and what to do about it. */
  detail: string;
  /** True when the fix is a session rather than a retry. */
  needsRole: boolean;
}

export function refusalOf(e: unknown, verb: Verb, container: string): Refusal {
  const status = statusOf(e);
  const kind = httpRefusalOf(status);
  // Only trusted when the service answered in its own format. A 200 of HTML from
  // the portal catch-all also lands in here, and its "message" would be a JSON
  // parse error - which is true about the bytes and useless to a reader.
  const said = status > 0 && e instanceof Error ? e.message : '';

  if (kind === 'sign-in' || kind === 'role') {
    return {
      title: `You may not ${verb} ${container}.`,
      detail: 'Acting on what is running needs the operator role, and this session does not hold it. '
        + 'Settings lists the five roles and what each one permits; they are granted in Keycloak, not here.',
      needsRole: true,
    };
  }
  if (kind === 'conflict') {
    return {
      title: `Docker would not ${verb} ${container}.`,
      // When the daemon gave a reason, that reason IS the explanation and
      // repeating the generic one after it reads as the page not having listened.
      detail: said
        ? `${said} Nothing was changed.`
        : 'Nothing was changed. Most often the container is already in the state you asked for, or '
          + 'another change is in flight; the status beside its name is what docker thinks now.',
      needsRole: false,
    };
  }
  if (kind === 'fault' || kind === 'unavailable') {
    return {
      title: `BothyBox Control could not ${verb} ${container}.`,
      detail: (said ? `${said} ` : '')
        + 'The service that performs actions answered with a fault of its own. Its logs will say why; '
        + 'nothing was changed unless they say otherwise.',
      needsRole: false,
    };
  }
  return {
    title: 'BothyBox Control did not answer.',
    detail: 'Nothing that understands this request replied, so nothing was changed. The service that '
      + 'performs actions is either not running or not reachable from here.',
    needsRole: false,
  };
}

/** What a verb does to something BothyBox itself is served through. */
export interface Consequence {
  /** True when acting on this can take away the page you are acting from. */
  selfAffecting: boolean;
  /** Said out loud before the act, not after. */
  warning?: string;
}

// The portal is served THROUGH traefik, BY bothy-web, and reads Docker through
// the socket proxy. Stopping any of those from a page they serve is a foot-gun
// that deserves a sentence rather than a toast afterwards - you would lose the
// interface that could put it back.
//
// THIS MAP FAILS OPEN. `consequenceOf` is an exact-match lookup on the LIVE
// Docker container name, and a miss returns `{selfAffecting: false}` - no
// warning, no error, just a missing sentence. So a key that stops matching does
// not break loudly; it deletes the guard.
//
// THE NINE MIGRATION ALIASES ARE GONE (2026-10-06), and the reason they were
// here is worth keeping, because the next rename needs it. A rename has TWO
// INDEPENDENT CLOCKS: `container_name` is immutable on a running container, so
// the daemon carries the old name until something force-recreates it, and this
// SPA is a BUILT ARTIFACT, so a browser carries the previously-built bundle
// until it reloads. Either single key therefore leaves a window in which the
// live name is not a key and the sentence silently vanishes - before the one
// action that blinds every page in the product. So both names were carried
// through #97 (portal-socket-proxy -> bothy-socket-proxy), through the 2026-09
// renames (portal-next -> bothy-web, portal-files -> bothy-files) and through
// the 2026-09 consolidation (bothy-control + bothy-kube -> bothy-ops,
// bothy-config -> bothy-files, bothy-socket-proxy + bothy-control-socket-read ->
// bothy-socket-read), each to be dropped once the new images had shipped and the
// old containers were gone.
//
// Both halves of that condition are now readable off the tree instead of
// remembered. No compose file declares any of those nine names - not one is a
// `container_name:` anywhere - and scripts/doctor.sh has reported seven of them
// as RED ("retired 2026-09; remove it") since the consolidation, which `just
// doctor strict` gates the install job on. So a box still answering to one is
// already failing its own health sweep: these keys were not holding a window
// open, they were nine of seventeen keys that could never fire. (`bothy-kube`
// lives on as the CLUSTER ServiceAccount's name - k8s/rbac/bothy-kube.yaml says
// why - but this map keys on Docker container names, and no container has that
// name.)
//
// Which is also what makes the map countable at last: nine ghosts against eight
// live keys is why docs/guide/the-console.md's "Eight containers carry a
// sentence" could not be held to the map it describes. scripts/checks/doc-facts.sh
// now holds both ends - that number, and that every key below names a container
// some compose file in this tree declares, which is the only mechanical guard
// against the fails-open paragraph above.
//
// Stopping the ACTION tier or its proxies is also refused outright by
// bothy-ops' guard.SEVERING; the sentence here is what the operator reads first.
// checks/declared-actions.mjs asserts every key below still warns.
const SELF: Record<string, string> = {
  traefik: 'BothyBox is served through Traefik. Stopping it takes this page down, and the way back is a terminal.',
  'bothy-web': 'This page is served by bothy-web. Stopping it takes this page down.',
  'bothy-files': 'BothyBox Files reads and writes through this. Stopping it leaves the editor unable to load or save.',
  'bothy-socket-read': 'BothyBox reads Docker through this, and every action begins by inspecting through it. Stopping it blinds every page that shows what is running.',
  'bothy-socket-write': 'Every container action goes through this. Stopping it leaves BothyBox unable to start anything again, including this.',
  'bothy-ops': 'Container and cluster actions run through this. Stopping it removes every action button, including the one that would start it again.',
  keycloak: 'Keycloak issues the session you are using. Stopping it means nobody can sign in again, including you.',
  'oauth2-proxy': 'Every role check goes through oauth2-proxy. Stopping it locks the editor and settings tiers.',
};

export function consequenceOf(container: string, verb: Verb): Consequence {
  if (verb === 'start') return { selfAffecting: false };
  const warning = SELF[container];
  return warning ? { selfAffecting: true, warning } : { selfAffecting: false };
}

export interface ActionResult {
  ok: boolean;
  container: string;
  verb: Verb;
  /** What the container's state was before, so the log reads as a transition. */
  from: string;
  to: string;
  /** Milliseconds the daemon took. Restart on a healthcheck-gated service is
   *  not instant, and a UI that claims done before the daemon does is lying. */
  tookMs: number;
}

export interface ActionRefusal {
  error: string;
  /** Set when the refusal is the role, so the UI can offer sign-in rather than
   *  an apology. */
  needsRole?: 'operator';
}

const BASE = '/-/api/control';

/** Rejects with an Error carrying `.status` on refusal. 403 means the role is
 *  missing, which is a fact about the session and not a failure of the page. */
export async function act(container: string, verb: Verb): Promise<ActionResult> {
  // DEV NEVER TOUCHES THE REAL DAEMON, and that is a safety property rather than
  // a stub waiting to be removed. `vite dev` proxies /-/api/* straight at the
  // live box (vite.config.ts), so with bothy-ops deployed, a stray click in
  // a dev tab would stop the edge on the machine somebody is working on. The
  // check is `import.meta.env.DEV`, which vite replaces with a literal `false`
  // in a build, so the import below is not in the shipped bundle at all.
  if (import.meta.env.DEV) {
    const { actMock } = await import('./actions.dev');
    return actMock(container, verb);
  }

  // apiFetch refuses to believe a 200 that is not JSON: the portal catch-all
  // answers any unrouted path with HTML, so a missing route reads as nothing
  // having answered (status 0) rather than as a page of HTML handed back as an
  // ActionResult. See lib/http.ts.
  return apiFetch<ActionResult>(`${BASE}/${verb}`, {
    body: { container },
    refused: (status) => `${verb} refused (${status})`,
    notService: `${verb} was answered by something that is not BothyBox Control`,
  });
}
