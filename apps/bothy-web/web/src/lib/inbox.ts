// The notifications inbox: what is read, what is dismissed, what counts as new.
//
// The NOTICES are not stored. They are computed from live state every poll - the
// same findings "Needs attention" always showed (pages/control/home.ts
// attentionList) - so a notice exists exactly as long as its cause does. What is
// stored is only what a person DID about one: read it, or dismissed it.
//
// A DISMISSAL IS FOR ONE VERSION OF A NOTICE, not for its subject. It is keyed on
// the fingerprint below - the finding's key plus its severity and its words - so
// "newest backup is 2d old", dismissed, comes back as "newest backup is 9d old".
// Dismissing a problem that then gets worse must not hide the worse one.
//
// When a cause clears, its read and dismissed marks are pruned. If it recurs
// tomorrow it is new again, which is the point of a notification.
//
// IMPORTS NOTHING, so checks/inbox.mjs can compile it alone (checks/run.sh).
// Where the state lives is the caller's business: lib/useInbox.tsx keeps it per
// browser today, and moves it to the settings service when that exists (#322).

export type Severity = 'critical' | 'warning' | 'notice';
export const SEVERITIES: readonly Severity[] = ['critical', 'warning', 'notice'];

/** The fields of a finding the inbox needs. home.ts's AttentionItem has them all. */
export interface Finding {
  key: string;
  severity: Severity;
  subject: string;
  what: string;
  to: string;
  where: string;
}

export interface InboxState {
  /** fingerprint -> when it was read (ms). */
  read: Record<string, number>;
  /** fingerprint -> when it was dismissed (ms). */
  dismissed: Record<string, number>;
  /** finding key -> when it was first seen (ms). Kept so "new since" survives a reload. */
  seen: Record<string, number>;
}

export const EMPTY_STATE: InboxState = { read: {}, dismissed: {}, seen: {} };

export interface Notice<F extends Finding = Finding> {
  finding: F;
  fingerprint: string;
  firstSeen: number;
  read: boolean;
  dismissed: boolean;
}

export const fingerprint = (f: Pick<Finding, 'key' | 'severity' | 'what'>): string =>
  `${f.key}\u0001${f.severity}\u0001${f.what}`;

const isRecord = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);
const numbers = (v: unknown): Record<string, number> => {
  const out: Record<string, number> = {};
  if (!isRecord(v)) return out;
  for (const [k, n] of Object.entries(v)) if (typeof n === 'number' && Number.isFinite(n)) out[k] = n;
  return out;
};

/** Parse stored state. Anything malformed reads as empty rather than throwing. */
export function parseInbox(raw: string | null): InboxState {
  if (!raw) return { read: {}, dismissed: {}, seen: {} };
  try {
    const j: unknown = JSON.parse(raw);
    if (!isRecord(j)) return { read: {}, dismissed: {}, seen: {} };
    return { read: numbers(j.read), dismissed: numbers(j.dismissed), seen: numbers(j.seen) };
  } catch {
    return { read: {}, dismissed: {}, seen: {} };
  }
}

/**
 * Remember first sightings and drop marks whose cause has cleared. Returns the
 * SAME object when nothing changed, so a caller can skip a write.
 *
 * `complete` must be false while any source is still loading or failed: a
 * finding missing from a partial list has not cleared, it is just unseen, and
 * pruning it then would bring back every dismissal on the next poll.
 */
export function reconcile(state: InboxState, findings: readonly Finding[], now: number, complete: boolean): InboxState {
  let changed = false;
  const seen = { ...state.seen };
  for (const f of findings) if (seen[f.key] == null) { seen[f.key] = now; changed = true; }
  if (!complete) return changed ? { ...state, seen } : state;

  const liveKeys = new Set(findings.map((f) => f.key));
  const liveFps = new Set(findings.map(fingerprint));
  const keep = (m: Record<string, number>, live: Set<string>) => {
    const out: Record<string, number> = {};
    for (const [k, v] of Object.entries(m)) { if (live.has(k)) out[k] = v; else changed = true; }
    return out;
  };
  const next = { read: keep(state.read, liveFps), dismissed: keep(state.dismissed, liveFps), seen: keep(seen, liveKeys) };
  return changed ? next : state;
}

/** Findings joined with what a person did about them, in the findings' order. */
export function noticesOf<F extends Finding>(findings: readonly F[], state: InboxState, now: number): Notice<F>[] {
  return findings.map((finding) => {
    const fp = fingerprint(finding);
    return {
      finding,
      fingerprint: fp,
      firstSeen: state.seen[finding.key] ?? now,
      read: state.read[fp] != null || state.dismissed[fp] != null,
      dismissed: state.dismissed[fp] != null,
    };
  });
}

export function markRead(state: InboxState, fps: readonly string[], now: number): InboxState {
  const read = { ...state.read };
  for (const fp of fps) read[fp] ??= now;
  return { ...state, read };
}

export function markUnread(state: InboxState, fp: string): InboxState {
  const read = { ...state.read };
  const dismissed = { ...state.dismissed };
  delete read[fp];
  delete dismissed[fp];
  return { ...state, read, dismissed };
}

export function dismiss(state: InboxState, fps: readonly string[], now: number): InboxState {
  const dismissed = { ...state.dismissed };
  for (const fp of fps) dismissed[fp] ??= now;
  return markRead({ ...state, dismissed }, fps, now);
}

export type Counts = Record<Severity, number> & { total: number };

/** Unread, undismissed notices by severity - what the bell counts. */
export function unreadCounts(notices: readonly Notice[]): Counts {
  const c: Counts = { critical: 0, warning: 0, notice: 0, total: 0 };
  for (const n of notices) {
    if (n.read || n.dismissed) continue;
    c[n.finding.severity]++;
    c.total++;
  }
  return c;
}

/** The worst severity among unread notices, or null. The bell's colour. */
export function worstUnread(notices: readonly Notice[]): Severity | null {
  const c = unreadCounts(notices);
  return SEVERITIES.find((s) => c[s] > 0) ?? null;
}

export type InboxFilter = { show: 'unread' | 'all' | 'dismissed'; severity: Severity | 'any' };

export function filterNotices<N extends Notice>(notices: readonly N[], f: InboxFilter): N[] {
  return notices.filter((n) =>
    (f.severity === 'any' || n.finding.severity === f.severity) &&
    (f.show === 'all' ? !n.dismissed : f.show === 'dismissed' ? n.dismissed : !n.read && !n.dismissed));
}
