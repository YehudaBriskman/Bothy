// Every finding on the box, computed once for the whole app, and the inbox over it.
//
// UNTIL 2026-12-02 THIS LIVED INSIDE THE CONTROL LANDING. The page polled the
// cluster, the edge, updates and backups itself and built "Needs attention"
// from them, so the list existed only while that one page was open - a bell in
// the top bar had nothing to count. The polls and the derivation moved here,
// unchanged, and the landing reads them from this context instead of starting
// its own: one poll per source, whatever page is open.
//
// The inbox (read, dismissed, first seen) is lib/inbox.ts over this list. Its
// state is kept per browser for now; when the settings service exists (#322)
// it moves there and follows the person rather than the browser.

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { usePortal, needsAttention } from './data';
import type { PortalNode } from './discover';
import { useDataPrefs } from './usePrefs';
import { useOperator } from './session';
import { fetchUpdates, type UpdatesStatus } from './updates';
import { fetchBackups } from './admin';
import { KUBE_NAMESPACES } from './kube-actions';
import { readRaw, writeJson } from './prefs';
import { usePolled, type Source } from '../components/control-home/usePolled';
import { loadCluster, loadEdge } from '../components/control-home/sources';
import {
  attentionList, backupSummary, emptyNamespaces, gatesFor, portCollisions, updatesSummary,
  type AttentionItem, type Gates, type RouteProblem,
} from '../pages/control/home';
import {
  dismiss as dismissIn, markRead as markReadIn, markUnread as markUnreadIn, noticesOf, parseInbox, reconcile,
  type InboxState, type Notice,
} from './inbox';

/** The audited reads: never more often than this, whatever the poll interval. */
const AUDITED_MIN_MS = 5 * 60_000;

export const INBOX_KEY = 'bothy-inbox-v1';

type Loaded<F> = F extends (signal: AbortSignal) => Promise<infer T> ? T : never;

export interface Attention {
  gates: Gates;
  cluster: Source<Loaded<typeof loadCluster>>;
  edge: Source<Loaded<typeof loadEdge>>;
  updates: Source<UpdatesStatus>;
  backups: Source<Loaded<typeof fetchBackups>>;
  attentionNodes: PortalNode[];
  routeProblems: RouteProblem[];
  updatesSummary: ReturnType<typeof updatesSummary> | null;
  backupSummary: ReturnType<typeof backupSummary> | null;
  /** Every finding, most urgent first. */
  items: AttentionItem[];
  /** Sources that did not answer - the list covers only what is still visible. */
  degraded: string[];
  /** Sources still loading that could add rows. */
  pending: boolean;
  /** When the freshest source answered (ms). */
  now: number;
  /** Bumped by a page's Refresh: every source re-reads now. */
  tick: number;
  refreshAll: () => void;
  // ── the inbox ──
  notices: Notice<AttentionItem>[];
  markRead: (fps: string[]) => void;
  markUnread: (fp: string) => void;
  dismiss: (fps: string[]) => void;
}

const Ctx = createContext<Attention | null>(null);

export function AttentionProvider({ children }: { children: ReactNode }) {
  const { data } = usePortal();
  const [prefs] = useDataPrefs();
  const { me, loading: sessionLoading } = useOperator();
  const gates = gatesFor(me?.roles ?? null, sessionLoading);
  const [tick, setTick] = useState(0);

  const pollMs = prefs.pollSeconds * 1000;
  const auditedMs = Math.max(pollMs, AUDITED_MIN_MS);
  const cluster = usePolled(loadCluster, { enabled: true, everyMs: pollMs, tick });
  const edge = usePolled(loadEdge, { enabled: true, everyMs: pollMs, tick });
  const updates = usePolled(fetchUpdates, { enabled: gates.updates, everyMs: auditedMs, tick });
  const backups = usePolled(fetchBackups, { enabled: gates.backups, everyMs: auditedMs, tick });

  const now = Math.max(data.at, cluster.at, edge.at, updates.at) || Date.now();
  const attentionNodes = useMemo(() => needsAttention(data.nodes), [data.nodes]);

  const routeProblems = useMemo<RouteProblem[]>(() => {
    const out: RouteProblem[] = [];
    for (const r of data.routers) if (r.status && r.status !== 'enabled') out.push({ router: r.name, state: 'disabled', status: r.status });
    // Orphan routes, scoped exactly as needsAttention scopes them: a route whose
    // whole system is switched off is that system being off, not a fault.
    for (const n of attentionNodes) {
      if (n.kind !== 'orphan-route' || !n.route) continue;
      if (out.some((p) => p.router === n.route!.router)) continue;
      out.push({ router: n.route.router, state: n.route.provider === 'file' ? 'unknown' : 'no-container' });
    }
    return out;
  }, [data.routers, attentionNodes]);

  const us = useMemo(() => (updates.data ? updatesSummary(updates.data.components) : null), [updates.data]);
  const bs = useMemo(() => (backups.data ? backupSummary(backups.data, now) : null), [backups.data, now]);

  const items = useMemo(() => attentionList({
    down: attentionNodes.filter((n) => n.status === 'down').map((n) => ({ id: n.id, name: n.name, groupTitle: n.groupTitle || n.group })),
    routes: routeProblems,
    collisions: portCollisions(data.ports),
    cluster: cluster.data ? {
      reporting: cluster.data.reporting,
      nodeReady: cluster.data.nodeReady,
      node: cluster.data.node,
      emptyNamespaces: emptyNamespaces(KUBE_NAMESPACES, cluster.data.podsByNs, cluster.data.namespaces),
    } : null,
    updates: us?.facts ?? null,
    backups: bs?.facts ?? null,
  }), [attentionNodes, routeProblems, data.ports, cluster.data, us, bs]);

  const degraded = useMemo(() => [
    ...new Set(data.errors.map((e) => e.src.split(' ')[0])),
    ...(cluster.state === 'error' ? ['Cluster metrics'] : []),
    ...(updates.state === 'error' ? ['Updates'] : []),
    ...(backups.state === 'error' ? ['Backups'] : []),
  ], [data.errors, cluster.state, updates.state, backups.state]);
  const pending = [cluster, updates, backups].some((s) => s.state === 'loading') || data.at === 0;

  // ── the inbox ────────────────────────────────────────────────────────────
  const [inbox, setInbox] = useState<InboxState>(() => parseInbox(readRaw(INBOX_KEY)));
  const save = useCallback((next: InboxState) => { setInbox(next); writeJson(INBOX_KEY, next); }, []);
  const complete = !pending && degraded.length === 0;
  useEffect(() => {
    const next = reconcile(inbox, items, Date.now(), complete);
    if (next !== inbox) save(next);
  }, [items, complete, inbox, save]);
  // Another tab of this browser marked something read: follow it.
  useEffect(() => {
    const onStorage = (e: StorageEvent) => { if (e.key === INBOX_KEY) setInbox(parseInbox(e.newValue)); };
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  }, []);

  const notices = useMemo(() => noticesOf(items, inbox, Date.now()), [items, inbox]);

  const value: Attention = {
    gates, cluster, edge, updates, backups, attentionNodes, routeProblems,
    updatesSummary: us, backupSummary: bs, items, degraded, pending, now, tick,
    refreshAll: () => setTick((t) => t + 1),
    notices,
    markRead: (fps) => save(markReadIn(inbox, fps, Date.now())),
    markUnread: (fp) => save(markUnreadIn(inbox, fp)),
    dismiss: (fps) => save(dismissIn(inbox, fps, Date.now())),
  };
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export function useAttention(): Attention {
  const v = useContext(Ctx);
  if (!v) throw new Error('useAttention outside <AttentionProvider>');
  return v;
}
