// Where the inbox's marks live: the person's copy on the settings service, or,
// when that does not answer, this browser.
//
// WHY THE SERVER. Read and dismissed are what a PERSON did, and until 2026-12-02
// they were kept per browser (localStorage `bothy-inbox-v1`), so the laptop and
// the phone each had their own idea of what was new. The settings service now
// keeps one document per signed-in person (GET/PUT /-/api/settings/inbox, keyed
// by oauth2-proxy's identity header and nothing else - SECURITY.md rule 9).
//
// WHY STILL THE BROWSER. Not every box has that route: an older box, a box whose
// settings service is down, a dev tab whose proxy reaches a box without it, or no
// network at all. A 200 is not proof of a route either - the portal catch-all
// answers every unrouted /-/api path with HTML (lib/http.ts, status 0). In every
// one of those cases the inbox must still work, so any failure to LOAD leaves it
// on localStorage.
//
// WHAT THE BROWSER SENDS IS WHAT THE PERSON DID, NEVER A SNAPSHOT. A click (mark
// read, mark unread, dismiss) is written to a QUEUE in localStorage before its PUT
// is even tried, and leaves the queue only once a PUT carrying it succeeds. A
// load replays exactly that queue on the server's latest copy. The browser's
// whole state is never merged into the server's: a stale snapshot unioned in
// after a transient failure brings back what another device removed - an
// un-dismissed notice dismissed again, a mark pruned when its cause cleared
// back again, so a notice that recurs shows as already read (lib/inbox.ts).
// (Reviewer's finding on #520; the first version of this file did exactly that.)
//
// THE ONE EXCEPTION is the migration from the pre-server format (a value with
// no `v: 2`): its read and dismissed marks are turned into queued actions once,
// at construction, and drained like any others.
//
// Automatic changes (reconcile: first sightings, prunes) are NOT queued. They
// are re-derived from live findings on every poll, so a failed PUT of one loses
// nothing - and replaying a stale prune later could only be wrong.
//
// Imports nothing but lib/inbox.ts and lib/http.ts (both import-free), so
// checks/inbox-store.mjs can compile and drive it in node (checks/run.sh).

import {
  EMPTY_STATE, dismiss, inboxFrom, markRead, markUnread, sameInbox, type InboxState,
} from './inbox';
import { statusOf } from './http';

export const INBOX_URL = '/-/api/settings/inbox';

export type InboxBackend = 'pending' | 'server' | 'local';

/** Something a person did. Replayable on any copy: each is idempotent. */
export type InboxAction =
  | { t: 'read'; fps: string[]; at: number }
  | { t: 'dismiss'; fps: string[]; at: number }
  | { t: 'unread'; fp: string };

type Queued = InboxAction & { id: string };

/** The local value's format. Anything without it is the pre-server format. */
export const LOCAL_FORMAT = 2;
/** Oldest queued actions are dropped past this: a box that never gets the route. */
export const MAX_QUEUE = 500;

interface ServerDoc { doc: unknown; version: number }

export interface LocalValue extends InboxState { v: number; queue: Queued[] }

export interface InboxDeps {
  /** The raw local value, or null. */
  readLocal(): string | null;
  /** Write the local value (the writer JSON-encodes it). Must not throw. */
  writeLocal(value: LocalValue): void;
  /** GET the caller's document. Rejects with a `.status` (0 = nothing answered). */
  get(): Promise<ServerDoc>;
  /** PUT the caller's document. Rejects with a `.status`; 409 when stale. */
  put(doc: InboxState, ifVersion: number): Promise<ServerDoc>;
}

export interface InboxStore {
  state(): InboxState;
  backend(): InboxBackend;
  /** Called with every new state, and when the backend changes. Returns the unsubscribe. */
  subscribe(fn: (s: InboxState, backend: InboxBackend) => void): () => void;
  /** Reach the server and replay what is queued on it. Never rejects. */
  load(): Promise<void>;
  /** Something a person did: queued durably first, then sent. */
  act(a: InboxAction): Promise<void>;
  /** An automatic change (reconcile). Sent if the server is in use, never queued. */
  update(op: (s: InboxState) => InboxState): Promise<void>;
  /** Another tab of this browser rewrote the local value. */
  fromLocal(raw: string | null): void;
}

/** Retries after a 409 before giving up on this round. */
const MAX_CONFLICT_RETRIES = 3;

type Op = (s: InboxState) => InboxState;

const isRecord = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);
const strings = (v: unknown): string[] | null =>
  Array.isArray(v) && v.every((x) => typeof x === 'string') ? (v as string[]) : null;

function queuedFrom(v: unknown): Queued[] {
  if (!Array.isArray(v)) return [];
  const out: Queued[] = [];
  for (const x of v) {
    if (!isRecord(x) || typeof x.id !== 'string') continue;
    if ((x.t === 'read' || x.t === 'dismiss') && strings(x.fps) && typeof x.at === 'number') {
      out.push({ id: x.id, t: x.t, fps: strings(x.fps)!, at: x.at });
    } else if (x.t === 'unread' && typeof x.fp === 'string') {
      out.push({ id: x.id, t: 'unread', fp: x.fp });
    }
  }
  return out;
}

let seq = 0;
const newId = (): string => `${Date.now().toString(36)}-${(seq++).toString(36)}-${Math.random().toString(36).slice(2, 8)}`;

/** Read the local value. A pre-server value's marks become queued actions, once. */
export function readLocalValue(raw: string | null): { state: InboxState; queue: Queued[]; legacy: boolean } {
  if (!raw) return { state: EMPTY_STATE, queue: [], legacy: false };
  let j: unknown;
  try { j = JSON.parse(raw); } catch { return { state: EMPTY_STATE, queue: [], legacy: false }; }
  const state = inboxFrom(j);
  if (isRecord(j) && j.v === LOCAL_FORMAT) return { state, queue: queuedFrom(j.queue), legacy: false };
  const queue: Queued[] = [
    ...Object.entries(state.read).map(([fp, at]): Queued => ({ id: newId(), t: 'read', fps: [fp], at })),
    ...Object.entries(state.dismissed).map(([fp, at]): Queued => ({ id: newId(), t: 'dismiss', fps: [fp], at })),
  ];
  return { state, queue, legacy: true };
}

export function applyAction(s: InboxState, a: InboxAction): InboxState {
  if (a.t === 'read') return markRead(s, a.fps, a.at);
  if (a.t === 'dismiss') return dismiss(s, a.fps, a.at);
  return markUnread(s, a.fp);
}

const versionOf = (d: ServerDoc): number => (typeof d?.version === 'number' && Number.isInteger(d.version) ? d.version : 0);

const plain = (s: InboxState): InboxState => ({ read: s.read, dismissed: s.dismissed, seen: s.seen });

export function createInboxStore(deps: InboxDeps): InboxStore {
  const first = readLocalValue(deps.readLocal());
  let state: InboxState = first.state;
  let backend: InboxBackend = 'pending';
  /** The server's copy at `version`: what the queue and transient ops replay on. */
  let base: InboxState = EMPTY_STATE;
  let version = 0;
  /** Automatic changes not yet sent. In memory only. */
  let transient: Op[] = [];
  let chain: Promise<void> = Promise.resolve();
  const subs = new Set<(s: InboxState, b: InboxBackend) => void>();

  const emit = () => { for (const fn of subs) fn(state, backend); };
  const setBackend = (b: InboxBackend) => { if (b !== backend) { backend = b; emit(); } };
  /** Adopt `next` - unless it says what the current state already says. */
  const set = (next: InboxState) => {
    if (next === state || sameInbox(next, state)) return;
    state = next;
    emit();
  };
  /** The durable queue, read fresh: another tab of this browser may have added to it. */
  const queue = (): Queued[] => readLocalValue(deps.readLocal()).queue;
  const persist = (s: InboxState, q: Queued[]) =>
    deps.writeLocal({ v: LOCAL_FORMAT, ...plain(s), queue: q.slice(-MAX_QUEUE) });
  /** The server's copy with everything not yet sent replayed on it. */
  const display = (q: Queued[] = queue()) => transient.reduce((s, op) => op(s), q.reduce(applyAction, base));

  // The pre-server format is converted once, here: its marks are now queued actions.
  if (first.legacy) persist(state, first.queue);

  const enqueue = (step: () => Promise<void>): Promise<void> => {
    chain = chain.then(step, step);
    return chain;
  };

  const fallBack = () => {
    setBackend('local');
    transient = [];
    persist(state, queue()); // the queue stays: it is sent when the server answers again
  };

  async function fetchServer(): Promise<void> {
    const d = await deps.get();
    base = inboxFrom(d.doc);
    version = versionOf(d);
  }

  /** PUT the queue and the transient ops, replayed on the server's copy, until it sticks. */
  async function flush(): Promise<void> {
    for (let conflicts = 0; ;) {
      const q = queue();
      const ops = transient.slice();
      if (!q.length && !ops.length) return;
      const next = ops.reduce((s, op) => op(s), q.reduce(applyAction, base));
      try {
        const d = await deps.put(plain(next), version);
        base = next;
        version = versionOf(d);
        transient = transient.slice(ops.length);
        // Only now does a sent action leave the queue - by id, so one another tab
        // queued meanwhile stays.
        const sent = new Set(q.map((x) => x.id));
        const rest = queue().filter((x) => !sent.has(x.id));
        const shown = display(rest);
        set(shown);
        persist(shown, rest);
      } catch (e) {
        if (statusOf(e) === 409 && conflicts++ < MAX_CONFLICT_RETRIES) {
          try { await fetchServer(); } catch { fallBack(); return; }
          set(display());
          continue;
        }
        // Offline, gone, over a cap: the queue keeps the clicks for the next load.
        fallBack();
        return;
      }
    }
  }

  async function loadStep(): Promise<void> {
    if (transient.length) return; // a write is in flight; a conflict re-reads on its own
    try {
      await fetchServer();
    } catch {
      // No route, the catch-all's HTML, offline, signed out, a 5xx: this browser.
      if (backend !== 'server') fallBack();
      return;
    }
    setBackend('server');
    const q = queue();
    const shown = display(q);
    set(shown);
    persist(shown, q);
    if (q.length) await flush();
  }

  return {
    state: () => state,
    backend: () => backend,
    subscribe(fn) { subs.add(fn); return () => { subs.delete(fn); }; },
    load: () => enqueue(loadStep),
    act(a) {
      const next = applyAction(state, a);
      // Durable BEFORE anything is sent: a tab closed mid-PUT still has it queued.
      persist(next, [...queue(), { ...a, id: newId() }]);
      set(next);
      return backend === 'server' ? enqueue(flush) : chain;
    },
    update(op) {
      const next = op(state);
      if (next === state) return chain;
      set(next);
      persist(next, queue());
      if (backend !== 'server') return chain; // pending: re-derived after the load
      transient.push(op);
      return enqueue(flush);
    },
    fromLocal(raw) {
      set(readLocalValue(raw).state);
    },
  };
}
