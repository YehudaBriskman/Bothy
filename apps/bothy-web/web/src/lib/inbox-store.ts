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
// on localStorage, exactly as it was before the server existed.
//
// THE LOCAL COPY IS ALSO THE MIRROR. While the server answers, every change is
// written to both, so a later failure falls back to the last state seen rather
// than to a stale one. The local value carries `synced: true` while it is a
// faithful mirror; it is false (or absent) once it holds anything the server has
// not taken - state from before the server existed, or a change whose PUT failed.
//
// THE ONE-TIME MERGE. On a load that reaches the server while the local copy is
// NOT synced, the two are merged (union; the earlier time wins) and put back once.
// Then the copy is synced and later loads take the server's word: merging on every
// load would resurrect marks another browser pruned when their cause cleared, and
// a notice that recurs must be new again, not pre-read (lib/inbox.ts).
//
// WRITES ARE OPERATIONS, NOT SNAPSHOTS. update() takes a function of the state
// (markRead, dismiss, reconcile ...). On a 409 - another tab or device wrote
// first - the server's document is read again and the SAME pending functions are
// replayed on it, so neither side's click is lost.
//
// Imports nothing but lib/inbox.ts and lib/http.ts (both import-free), so
// checks/inbox-store.mjs can compile and drive it in node (checks/run.sh).

import { EMPTY_STATE, inboxFrom, mergeInbox, parseInbox, sameInbox, type InboxState } from './inbox';
import { statusOf } from './http';

export const INBOX_URL = '/-/api/settings/inbox';

export type InboxBackend = 'pending' | 'server' | 'local';

interface ServerDoc { doc: unknown; version: number }

export interface InboxDeps {
  /** The raw local value, or null. */
  readLocal(): string | null;
  /** Write the local value (the writer JSON-encodes it). Must not throw. */
  writeLocal(value: InboxState & { synced: boolean }): void;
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
  /** Reach the server, merging local state into it once. Never rejects. */
  load(): Promise<void>;
  /** Apply an operation. Local at once; to the server in order, retried on 409. */
  update(op: (s: InboxState) => InboxState): Promise<void>;
  /** Another tab of this browser rewrote the local value. */
  fromLocal(raw: string | null): void;
}

/** Retries after a 409 before giving up on this round (the next update retries). */
const MAX_CONFLICT_RETRIES = 3;

const isSynced = (raw: string | null): boolean => {
  if (!raw) return false;
  try { return (JSON.parse(raw) as { synced?: unknown } | null)?.synced === true; } catch { return false; }
};

const versionOf = (d: ServerDoc): number => (typeof d?.version === 'number' && Number.isInteger(d.version) ? d.version : 0);

const plain = (s: InboxState): InboxState => ({ read: s.read, dismissed: s.dismissed, seen: s.seen });

type Op = (s: InboxState) => InboxState;

export function createInboxStore(deps: InboxDeps): InboxStore {
  let state: InboxState = parseInbox(deps.readLocal());
  let backend: InboxBackend = 'pending';
  /** The server's state at `version`: what pending operations replay on. */
  let base: InboxState = EMPTY_STATE;
  let version = 0;
  /** Operations the server has not taken yet. */
  let pending: Op[] = [];
  /** Operations made before the first load answered; replayed on whatever it finds. */
  let early: Op[] = [];
  let chain: Promise<void> = Promise.resolve();
  const subs = new Set<(s: InboxState, b: InboxBackend) => void>();

  const emit = () => { for (const fn of subs) fn(state, backend); };
  const setBackend = (b: InboxBackend) => { if (b !== backend) { backend = b; emit(); } };
  const writeLocal = (s: InboxState, synced: boolean) => deps.writeLocal({ ...plain(s), synced });
  /** Adopt `next` - unless it says what the current state already says, which would
   *  re-render every reader for nothing. */
  const set = (next: InboxState) => {
    if (next === state || sameInbox(next, state)) return;
    state = next;
    emit();
  };
  const replay = (ops: Op[], on: InboxState) => ops.reduce((s, op) => op(s), on);

  /** One step at a time, so a load never interleaves with a write. */
  const enqueue = (step: () => Promise<void>): Promise<void> => {
    chain = chain.then(step, step);
    return chain;
  };

  const fallBack = () => {
    setBackend('local');
    pending = [];
    writeLocal(state, false);
  };

  async function fetchServer(): Promise<void> {
    const d = await deps.get();
    base = inboxFrom(d.doc);
    version = versionOf(d);
  }

  /** PUT the pending operations, replayed on the server's state, until it sticks. */
  async function flush(): Promise<void> {
    for (let conflicts = 0; pending.length;) {
      const ops = pending.slice();
      const next = replay(ops, base);
      try {
        const d = await deps.put(plain(next), version);
        base = next;
        version = versionOf(d);
        pending = pending.slice(ops.length);
        if (!pending.length) { set(next); writeLocal(next, true); }
      } catch (e) {
        if (statusOf(e) === 409 && conflicts++ < MAX_CONFLICT_RETRIES) {
          try { await fetchServer(); } catch { fallBack(); return; }
          set(replay(pending, base));
          continue;
        }
        // Offline, gone, over a cap: keep the change here, NOT synced, so the next
        // load that reaches the server merges it in.
        fallBack();
        return;
      }
    }
  }

  async function loadStep(): Promise<void> {
    if (pending.length) return; // a write is in flight; a conflict re-reads on its own
    const local = deps.readLocal();
    try {
      await fetchServer();
    } catch {
      // No route, the catch-all's HTML, offline, signed out, a 5xx: this browser.
      if (backend !== 'server') { early = []; fallBack(); }
      return;
    }
    setBackend('server');
    const ops: Op[] = [];
    if (!isSynced(local)) {
      // The one-time merge: what this browser held, folded into the person's copy.
      const mine = parseInbox(local);
      if (!sameInbox(mergeInbox(base, mine), base)) ops.push((s) => mergeInbox(s, mine));
    }
    ops.push(...early);
    early = [];
    const next = replay(ops, base);
    if (sameInbox(next, base)) {
      set(base);
      writeLocal(base, true);
      return;
    }
    pending = ops;
    set(next);
    await flush();
  }

  return {
    state: () => state,
    backend: () => backend,
    subscribe(fn) { subs.add(fn); return () => { subs.delete(fn); }; },
    load: () => enqueue(loadStep),
    update(op) {
      const next = op(state);
      if (next === state) return chain;
      set(next);
      if (backend === 'pending') {
        // Keep the local copy's `synced` as it is: the load that is under way
        // replays this op on the server's state, so it is not lost either way.
        writeLocal(next, isSynced(deps.readLocal()));
        early.push(op);
        return chain;
      }
      if (backend === 'local') {
        writeLocal(next, false);
        return chain;
      }
      writeLocal(next, true); // the optimistic mirror; flush() un-syncs it if the PUT fails
      pending.push(op);
      return enqueue(flush);
    },
    fromLocal(raw) {
      set(parseInbox(raw));
    },
  };
}
