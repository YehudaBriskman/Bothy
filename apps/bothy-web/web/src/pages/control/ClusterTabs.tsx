// The tabs of /control/cluster. One component per tab; the pure logic they draw
// from (topology, status, gating, the allowlist mirrors) is lib/cluster.ts, which
// checks/run.sh tests on its own.

import {
  Children, cloneElement, isValidElement, useEffect, useLayoutEffect, useMemo, useRef, useState,
  type ReactElement, type ReactNode,
} from 'react';
import { ChevronRight, History, ListTree, MoreHorizontal, Pencil, Play, RefreshCw, ScrollText, SlidersHorizontal, Trash2 } from 'lucide-react';
import {
  findSpec, kubeGet, kubeRefusalOf,
  type ClaimsResult, type ConfigMapResult, type DeleteJobResult, type DeletePodResult,
  type DeploymentsResult, type EventsResult, type IngressesResult, type JobLogsResult, type JobsResult,
  type KubeCatalog, type KubeRefusal, type LimitRangesResult, type PatchKeyResult, type PodRow, type PodsResult,
  type PoliciesResult, type QuotasResult, type RoutesResult, type RunTemplateResult, type ServicesResult,
} from '../../lib/kube-actions';
import { Link } from 'react-router-dom';
import { stripAnsi } from '../../lib/ansi';
import { useKubeRead, type ReadState } from '../../lib/kube-catalog';
import {
  ago, buildTopology, deploymentStatus, envProvenance, gate, jobStatus, podStatus, shortImage,
  entryAllows, type ClusterStatus, type Gate, type TopoNode,
} from '../../lib/cluster';
import { queryRange, fmtCores, fmtSize, type Series } from '../../lib/metrics';
import { EventList, KubeDialog, Refused, type KubeDialogTab } from '../../components/KubeActions';
import { Tabs } from '../../components/Tabs';
import { ConfirmDialog } from '../../components/KubeConfirm';
import { Dialog, useLingering } from '../../components/ui/Dialog';
import { Menu } from '../../components/ui/Menu';
import { Button } from '../../components/ui/Button';
import { Icon as SizedIcon, MENU_ICON } from '../../components/ui/Icon';
import { Loader } from '../../components/ui/Loader';

type Roles = string[];

// ── shared bits ─────────────────────────────────────────────────────────────

function Dot({ state }: { state: ClusterStatus }) {
  return <span className="cl-dot" data-state={state} aria-hidden="true" />;
}

const STATE_WORD: Record<ClusterStatus, string> = { up: 'healthy', warn: 'degraded', down: 'failing', off: 'off', unknown: 'unknown' };

/** The freshness line and the refusal note a polled read carries. */
function ReadHead<T>({ read, what, children }: { read: ReadState<T>; what: string; children?: ReactNode }) {
  return (
    <div className="cl-sub">
      <span className="dim cl-fresh">
        {read.at ? `${what} · updated ${ago(new Date(read.at).toISOString())}` : read.loading ? `Reading ${what.toLowerCase()}…` : what}
      </span>
      <span className="cl-sub-actions">
        {children}
        <Button variant="ghost" size="sm" onClick={read.reload} aria-label={`Refresh ${what}`}>
          <SizedIcon icon={RefreshCw} size="sm" /> Refresh
        </Button>
      </span>
    </div>
  );
}

/** A refusal. When the last good data is still on screen, say that it is stale. */
function Stale<T>({ read }: { read: ReadState<T> }) {
  if (!read.refusal) return null;
  return (
    <div className="cl-note-wrap">
      {read.data && <p className="sa-note cl-stale">Showing the last answer; the latest read failed.</p>}
      <Refused r={read.refusal} />
    </div>
  );
}

/** A column: its heading, whether it is numeric, and - for a control column
 *  that draws no visible heading - the name a screen reader reads instead.
 *  `label` overrides what the card form calls it, for a heading that is only
 *  unambiguous under the one above it ("Now", twice, on Pod metrics). */
type Col = string | { head?: string; num?: boolean; name?: string; label?: string };

function Table({ label, cols, children, empty }: { label: string; cols: Col[]; children: ReactNode; empty?: string | null }) {
  const heads = cols.map((c) => (typeof c === 'string' ? { head: c } : c));
  // At 640px and below every .tbl.as-cards row becomes a card and each cell
  // names its column from data-label (SYS-17). The labels are INJECTED here
  // from the column list rather than written on each <td>: twelve tables' worth
  // of hand-copied labels is twelve chances for a label to drift away from the
  // header above it. The first cell names the row, so it heads the card without
  // a label, and a column with no heading (the "…" menu) contributes none.
  const rows = Children.map(children, (row) => {
    if (!isValidElement(row) || row.type !== 'tr') return row;
    const r = row as ReactElement<{ children?: ReactNode }>;
    return cloneElement(r, undefined, Children.map(r.props.children, (cell, i) => {
      const head = heads[i]?.label ?? heads[i]?.head;
      if (i === 0 || !head || !isValidElement(cell)) return cell;
      const c = cell as ReactElement<Record<string, unknown>>;
      return c.props['data-label'] ? c : cloneElement(c, { 'data-label': head });
    }));
  });
  return (
    <div className="tbl-wrap scroll-shade cl-tbl" role="region" aria-label={label} tabIndex={0}>
      <table className="tbl as-cards">
        <thead>
          <tr>
            {heads.map((c, i) => (
              <th key={i} className={c.num ? 'num' : undefined} aria-label={c.head ? undefined : c.name}>{c.head}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows}
          {empty && <tr><td className="tbl-empty" colSpan={20}>{empty}</td></tr>}
        </tbody>
      </table>
    </div>
  );
}

function kv(m: Record<string, string> | null | undefined): string {
  const e = Object.entries(m ?? {});
  return e.length ? e.map(([k, v]) => `${k}=${v}`).join(', ') : '-';
}

function GatedButton({ g, onClick, title, denied, children }: { g: Gate; onClick: () => void; title: string; denied: string; children: ReactNode }) {
  if (g === 'hidden') return null;
  const on = g === 'enabled';
  return (
    <Button variant="ghost" size="sm" aria-disabled={on ? undefined : true}
      title={on ? title : denied} onClick={() => { if (on) onClick(); }}>
      {children}
    </Button>
  );
}

// ── topology ────────────────────────────────────────────────────────────────

export function TopologyTab({ ns }: { ns: string }) {
  const deps = useKubeRead<DeploymentsResult>('deployments', { namespace: ns }, 15_000);
  const svcs = useKubeRead<ServicesResult>('services', { namespace: ns }, 30_000);
  const routes = useKubeRead<RoutesResult>('routes', { namespace: ns }, 30_000);
  const ings = useKubeRead<IngressesResult>('ingresses', { namespace: ns }, 30_000);
  const topo = useMemo(
    () => buildTopology(deps.data?.deployments ?? [], svcs.data?.services ?? [], routes.data?.routes ?? [], ings.data?.ingresses ?? []),
    [deps.data, svcs.data, routes.data, ings.data],
  );
  const [open, setOpen] = useState<string | null>(null);
  const shownOpen = useLingering(open);
  const loading = !deps.data && deps.loading;
  const refusal = deps.refusal ?? svcs.refusal ?? routes.refusal ?? ings.refusal;

  return (
    <div className="cl-stack">
      <ReadHead read={deps} what="Deployment → Service → Route or Ingress" />
      {refusal && <Refused r={refusal} />}
      {loading && <Loader state="load" size="md" label="Reading the namespace…" />}
      {!loading && deps.data && <TopoGraph topo={topo} onOpen={setOpen} />}
      <p className="cl-legend dim">
        {(['up', 'warn', 'down', 'off'] as ClusterStatus[]).map((s) => (
          <span key={s}><Dot state={s} /> {STATE_WORD[s]}</span>
        ))}
      </p>
      {/* Mounted from the first open and driven by `open` after that (SYS-4):
          a dialog the consumer unmounts cannot animate out, and one that stays
          reverses a close that is interrupted. `shown` is what it draws while
          it is leaving, once `open` has already gone null. */}
      {shownOpen && (
        <KubeDialog open={open != null} target={{ namespace: ns, deployment: shownOpen }}
          onClose={() => setOpen(null)} onChanged={deps.reload} />
      )}
    </div>
  );
}

function TopoGraph({ topo, onOpen }: { topo: ReturnType<typeof buildTopology>; onOpen: (dep: string) => void }) {
  const box = useRef<HTMLDivElement>(null);
  const [paths, setPaths] = useState<{ d: string; key: string; state: ClusterStatus }[]>([]);
  const byId = useMemo(() => new Map([...topo.deployments, ...topo.services, ...topo.entries].map((n) => [n.id, n])), [topo]);

  // Edges are drawn from where the cards actually ARE, measured after layout,
  // so the graph follows the columns however the text wraps. Below 760px the
  // columns stack and the SVG is hidden (cluster.css): lines across a vertical
  // stack would cross everything, and each card lists its links in words anyway.
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => {
      const base = el.getBoundingClientRect();
      const out: { d: string; key: string; state: ClusterStatus }[] = [];
      for (const e of topo.edges) {
        const a = el.querySelector<HTMLElement>(`[data-node="${CSS.escape(e.from)}"]`);
        const b = el.querySelector<HTMLElement>(`[data-node="${CSS.escape(e.to)}"]`);
        if (!a || !b) continue;
        const ra = a.getBoundingClientRect();
        const rb = b.getBoundingClientRect();
        const x1 = ra.right - base.left;
        const y1 = ra.top + ra.height / 2 - base.top;
        const x2 = rb.left - base.left;
        const y2 = rb.top + rb.height / 2 - base.top;
        const mx = (x1 + x2) / 2;
        out.push({ key: `${e.from}>${e.to}`, d: `M${x1},${y1} C${mx},${y1} ${mx},${y2} ${x2},${y2}`, state: byId.get(e.to)?.status ?? 'unknown' });
      }
      setPaths(out);
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [topo, byId]);

  const linksOf = (n: TopoNode, dir: 'in' | 'out') => topo.edges
    .filter((e) => (dir === 'out' ? e.from === n.id : e.to === n.id))
    .map((e) => byId.get(dir === 'out' ? e.to : e.from)?.name)
    .filter(Boolean);

  const column = (title: string, nodes: TopoNode[], empty: string) => (
    <div className="cl-topo-col">
      <p className="cl-topo-h">{title}</p>
      {nodes.length === 0 && <p className="dim cl-topo-empty">{empty}</p>}
      {nodes.map((n) => {
        const out = linksOf(n, 'out');
        const body = (
          <>
            <span className="cl-topo-name"><Dot state={n.status} /><span className="mono">{n.name}</span>{n.kind !== 'deployment' && n.kind !== 'service' && <span className="ka-flag">{n.kind}</span>}</span>
            <span className="cl-topo-detail dim">{n.detail}</span>
            {out.length > 0 && <span className="cl-topo-links dim">→ {out.join(', ')}</span>}
            <span className="sr-only">{STATE_WORD[n.status]}</span>
          </>
        );
        // CL-23: a card that opens a dialog and a card that is a label read the
        // same - same surface, same border, same padding - so the only way to
        // find out which was which was to click. The clickable one carries a
        // chevron, which is the mark this app uses everywhere else for "there
        // is more of this through here".
        return n.kind === 'deployment' ? (
          <button key={n.id} type="button" className="cl-topo-node is-open" data-node={n.id} data-state={n.status} onClick={() => onOpen(n.name)} title={`Open ${n.name}`}>
            {body}
            <SizedIcon icon={ChevronRight} size="sm" className="cl-topo-go" aria-hidden />
          </button>
        ) : (
          <div key={n.id} className="cl-topo-node" data-node={n.id} data-state={n.status}>{body}</div>
        );
      })}
    </div>
  );

  return (
    <div className="cl-topo" ref={box}>
      <svg className="cl-topo-svg" aria-hidden="true">
        {paths.map((p) => <path key={p.key} d={p.d} data-state={p.state} />)}
      </svg>
      {column('Deployments', topo.deployments, 'No deployments.')}
      {column('Services', topo.services, 'No services.')}
      {column('Routes and ingresses', topo.entries, 'Nothing routes into this namespace.')}
    </div>
  );
}

// ── workloads ───────────────────────────────────────────────────────────────

export function WorkloadsTab({ ns, catalog, roles }: { ns: string; catalog: KubeCatalog; roles: Roles }) {
  const deps = useKubeRead<DeploymentsResult>('deployments', { namespace: ns }, 10_000);
  const [open, setOpen] = useState<{ dep: string; tab: KubeDialogTab } | null>(null);
  const shownOpen = useLingering(open);
  const rows = useMemo(() => {
    const rank: Record<ClusterStatus, number> = { down: 0, warn: 1, unknown: 2, off: 3, up: 4 };
    // Exception-first (docs/brand/patterns/data-display.md): what is wrong goes on top.
    return [...(deps.data?.deployments ?? [])].sort((a, b) => rank[deploymentStatus(a)] - rank[deploymentStatus(b)] || a.name.localeCompare(b.name));
  }, [deps.data]);
  const canChange = gate(roles, findSpec(catalog, 'rollout-restart'));

  return (
    <div className="cl-stack">
      <ReadHead read={deps} what={`${rows.length} deployment${rows.length === 1 ? '' : 's'}`} />
      <Stale read={deps} />
      {canChange === 'disabled' && <p className="sa-note">Read-only for you: changing workloads needs the operator role.</p>}
      <Table
        label="Deployments"
        cols={['Deployment', { head: 'Ready', num: true }, 'Image', { head: 'Rev', num: true }, 'Age', { name: 'Actions' }]}
        empty={deps.data && rows.length === 0 ? 'No deployments in this namespace.' : null}
      >
        {rows.map((d) => (
          <tr key={d.name}>
            <td>
              <span className="cl-cell-name">
                <Dot state={deploymentStatus(d)} />
                <button type="button" className="cl-link mono" onClick={() => setOpen({ dep: d.name, tab: 'actions' })}>{d.name}</button>
                {d.paused && <span className="ka-flag">paused</span>}
              </span>
            </td>
            <td className="num mono">{d.readyReplicas}/{d.replicas}</td>
            <td className="mono cl-img" title={d.images.map((i) => i.image).join('\n')}>{d.images.map((i) => shortImage(i.image)).join(', ')}</td>
            <td className="num mono">{d.revision ?? '-'}</td>
            <td className="dim">{ago(d.createdAt)}</td>
            <td className="cl-actions-cell"><RowMenu name={d.name} onPick={(tab) => setOpen({ dep: d.name, tab })} /></td>
          </tr>
        ))}
      </Table>
      {shownOpen && (
        <KubeDialog
          open={open != null} target={{ namespace: ns, deployment: shownOpen.dep }} initialTab={shownOpen.tab}
          onClose={() => setOpen(null)} onChanged={deps.reload}
        />
      )}
    </div>
  );
}

const MENU: { tab: KubeDialogTab; label: string; Icon: typeof History }[] = [
  { tab: 'actions', label: 'Restart, scale, pause, set image', Icon: SlidersHorizontal },
  { tab: 'history', label: 'History and roll back', Icon: History },
  { tab: 'pods', label: 'Pods', Icon: ListTree },
  { tab: 'logs', label: 'Logs', Icon: ScrollText },
];

/** The row's "…" menu. On ui/Menu since 2026-09-21: the old list was absolutely
 *  positioned inside the table's scroller and got clipped by it (design audit
 *  CL-1) - at 390px only one of these four items could be seen. */
function RowMenu({ name, onPick }: { name: string; onPick: (tab: KubeDialogTab) => void }) {
  return (
    <Menu
      trigger={(
        <button type="button" className="svc-act-btn cl-menu-btn" aria-label={`Actions for ${name}`} title={`Actions for ${name}`}>
          <SizedIcon icon={MoreHorizontal} size="md" />
        </button>
      )}
      items={MENU.map(({ tab, label, Icon }) => ({
        key: tab, label, icon: <SizedIcon icon={Icon} size={MENU_ICON} />, onSelect: () => onPick(tab),
      }))}
    />
  );
}

// ── pods ────────────────────────────────────────────────────────────────────

export function PodsTab({ ns, catalog, roles }: { ns: string; catalog: KubeCatalog; roles: Roles }) {
  const pods = useKubeRead<PodsResult>('pods', { namespace: ns }, 8_000);
  const [del, setDel] = useState<PodRow | null>(null);
  const shownDel = useLingering(del);
  const [logs, setLogs] = useState<PodRow | null>(null);
  const shownLogs = useLingering(logs);
  const spec = findSpec(catalog, 'delete-pod');
  const g = gate(roles, spec);
  const rows = useMemo(() => {
    const rank: Record<ClusterStatus, number> = { down: 0, warn: 1, unknown: 2, up: 3, off: 4 };
    return [...(pods.data?.pods ?? [])].sort((a, b) => rank[podStatus(a)] - rank[podStatus(b)] || a.name.localeCompare(b.name));
  }, [pods.data]);

  return (
    <div className="cl-stack">
      <ReadHead read={pods} what={`${rows.length} pod${rows.length === 1 ? '' : 's'}`} />
      <Stale read={pods} />
      <Table
        label="Pods"
        cols={['Pod', 'Status', { head: 'Ready', num: true }, { head: 'Restarts', num: true }, 'Owner', 'Age', { name: 'Actions' }]}
        empty={pods.data && rows.length === 0 ? 'No pods in this namespace.' : null}
      >
        {rows.map((p) => (
          <tr key={p.name}>
            <td><span className="cl-cell-name"><Dot state={podStatus(p)} /><span className="mono">{p.name}</span></span></td>
            <td>{p.status}</td>
            <td className="num mono">{p.readyContainers}/{p.totalContainers}</td>
            <td className="num mono" data-hot={p.restarts > 5 ? 'true' : undefined}>{p.restarts}</td>
            <td className="dim">{p.owner ? `${p.owner.kind} ${p.owner.name}` : '-'}</td>
            <td className="dim">{ago(p.createdAt)}</td>
            <td className="cl-actions-cell">
              <span className="cl-row-btns">
                {(p.owner?.kind === 'Deployment' || p.owner?.kind === 'Job') && (
                  <Button variant="ghost" size="sm" onClick={() => setLogs(p)}><SizedIcon icon={ScrollText} size="sm" /> Logs</Button>
                )}
                {p.deletable && (
                  <GatedButton g={g} onClick={() => setDel(p)} title={`Delete ${p.name}`} denied="Deleting a pod needs the operator role">
                    <SizedIcon icon={Trash2} size="sm" /> Delete
                  </GatedButton>
                )}
              </span>
            </td>
          </tr>
        ))}
      </Table>
      {shownDel && spec && (
        <ConfirmDialog
          open={del != null}
          spec={spec} req={{ namespace: ns, pod: shownDel.name }} what={shownDel.name} onClose={() => setDel(null)} onDone={pods.reload}
          // A deleted pod takes its row, and the Delete button that opened
          // this, with it: fall back to the table rather than to <body>.
          returnFocusTo={() => document.querySelector<HTMLElement>('[role="region"][aria-label="Pods"]')}
          goLabel="Delete this pod"
          consequence={shownDel.owner
            ? `${shownDel.name} is deleted and ${shownDel.owner.kind} ${shownDel.owner.name} replaces it. With one replica, requests fail until the new pod is ready.`
            : `${shownDel.name} is deleted.`}
          describe={(r: DeletePodResult) => ({ line: `Deleted ${r.deleted}.`, sub: r.owner ? `${r.owner.kind} ${r.owner.name} replaces it.` : undefined })}
        />
      )}
      {shownLogs?.owner?.kind === 'Deployment' && (
        <KubeDialog open={logs != null} target={{ namespace: ns, deployment: shownLogs.owner.name }}
          initialTab="logs" initialPod={shownLogs.name} onClose={() => setLogs(null)} onChanged={pods.reload} />
      )}
      {shownLogs?.owner?.kind === 'Job' && (
        <JobLogsDialog open={logs != null} ns={ns} job={shownLogs.owner.name} onClose={() => setLogs(null)} />
      )}
    </div>
  );
}

// ── jobs ────────────────────────────────────────────────────────────────────

export function JobsTab({ ns, catalog, roles }: { ns: string; catalog: KubeCatalog; roles: Roles }) {
  const jobs = useKubeRead<JobsResult>('jobs', { namespace: ns }, 8_000);
  const [logs, setLogs] = useState<string | null>(null);
  const shownLogs = useLingering(logs);
  const [del, setDel] = useState<string | null>(null);
  const shownDel = useLingering(del);
  const [run, setRun] = useState<string | null>(null);
  const shownRun = useLingering(run);
  const [template, setTemplate] = useState(catalog.jobTemplates[0] ?? '');
  const delSpec = findSpec(catalog, 'delete-job');
  const runSpec = findSpec(catalog, 'run-template');
  const rows = jobs.data?.jobs ?? [];

  return (
    <div className="cl-stack">
      <ReadHead read={jobs} what={`${rows.length} job${rows.length === 1 ? '' : 's'}`}>
        {runSpec && gate(roles, runSpec) !== 'hidden' && (
          <span className="cl-run">
            <label className="sr-only" htmlFor="cl-template">Job template</label>
            <select id="cl-template" className="ka-input mono ka-select" value={template} onChange={(e) => setTemplate(e.target.value)}>
              {catalog.jobTemplates.map((t) => <option key={t} value={t}>{t}</option>)}
            </select>
            <GatedButton g={gate(roles, runSpec)} onClick={() => setRun(template)} title={`Run the ${template} template`} denied="Running a job needs the operator role">
              <SizedIcon icon={Play} size="sm" /> Run template
            </GatedButton>
          </span>
        )}
      </ReadHead>
      <Stale read={jobs} />
      <Table
        label="Jobs"
        cols={['Job', 'Status', 'Template', 'Image', 'Started', { name: 'Actions' }]}
        empty={jobs.data && rows.length === 0 ? 'No jobs. Completed jobs are removed a day after they finish.' : null}
      >
        {rows.map((j) => (
          <tr key={j.name}>
            <td><span className="cl-cell-name"><Dot state={jobStatus(j.status)} /><span className="mono">{j.name}</span></span></td>
            <td>{j.status}{j.failed > 0 && j.status !== 'Failed' ? ` (${j.failed} failed)` : ''}</td>
            <td className="mono">{j.template ?? <span className="dim">-</span>}</td>
            <td className="mono cl-img">{j.images.map((i) => shortImage(i.image)).join(', ')}</td>
            <td className="dim">{ago(j.startTime ?? j.createdAt)}</td>
            <td className="cl-actions-cell">
              <span className="cl-row-btns">
                <Button variant="ghost" size="sm" onClick={() => setLogs(j.name)}><SizedIcon icon={ScrollText} size="sm" /> Logs</Button>
                <GatedButton g={gate(roles, delSpec)} onClick={() => setDel(j.name)} title={`Delete ${j.name}`} denied="Deleting a job needs the operator role">
                  <SizedIcon icon={Trash2} size="sm" /> Delete
                </GatedButton>
              </span>
            </td>
          </tr>
        ))}
      </Table>
      {shownLogs && <JobLogsDialog open={logs != null} ns={ns} job={shownLogs} onClose={() => setLogs(null)} />}
      {shownDel && delSpec && (
        <ConfirmDialog
          open={del != null}
          spec={delSpec} req={{ namespace: ns, job: shownDel }} what={shownDel} onClose={() => setDel(null)} onDone={jobs.reload}
          returnFocusTo={() => document.querySelector<HTMLElement>('[role="region"][aria-label="Jobs"]')}
          goLabel="Delete this job"
          consequence={`${shownDel} is deleted, and its pods and their logs with it (in the background). A job that is still running is stopped.`}
          describe={(r: DeleteJobResult) => ({ line: `Deleted ${r.deleted}.`, sub: 'Its pods are removed in the background.' })}
        />
      )}
      {shownRun && runSpec && (
        <ConfirmDialog
          open={run != null}
          spec={runSpec} req={{ namespace: ns, template: shownRun }} what={shownRun} onClose={() => setRun(null)} onDone={jobs.reload}
          goLabel={`Run ${shownRun} in ${ns}`}
          consequence={`A new Job is created in ${ns} from the ${shownRun} template shipped with BothyBox, on the backend deployment's current image.${shownRun === 'migrate' ? ' It changes the database schema.' : ' It writes to the database.'}`}
          describe={(r: RunTemplateResult) => ({ line: `Started ${r.job}.`, sub: `Template ${r.template}, image ${r.image}. Its logs are on the Jobs tab.` })}
        />
      )}
    </div>
  );
}

function JobLogsDialog({ open, ns, job, onClose }: { open: boolean; ns: string; job: string; onClose: () => void }) {
  const [container, setContainer] = useState<string | undefined>(undefined);
  const [previous, setPrevious] = useState(false);
  const [nonce, setNonce] = useState(0);
  const [res, setRes] = useState<JobLogsResult | null>(null);
  const [refusal, setRefusal] = useState<KubeRefusal | null>(null);
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    // Not while it is closed: the dialog stays mounted between uses now, and a
    // closed dialog re-reading a job's logs is a request nobody asked for.
    if (!open) return;
    let live = true;
    setLoading(true);
    setRefusal(null);
    kubeGet<JobLogsResult>('job-logs', { namespace: ns, job, tail: 500, container, previous: previous ? 'true' : undefined })
      .then((r) => { if (live) setRes(r); })
      .catch((e) => { if (live) { setRes(null); setRefusal(kubeRefusalOf(e, { title: 'Read the logs of', role: 'viewer' }, job)); } })
      .finally(() => { if (live) setLoading(false); });
    return () => { live = false; };
  }, [open, ns, job, container, previous, nonce]);
  return (
    <Dialog open={open} size="lg" onOpenChange={(o) => { if (!o) onClose(); }} title={<span className="sa-title">Job logs <span className="mono">{job}</span></span>} description="The last 500 lines the job's pod wrote.">
      <div className="ka-body">
        <div className="ka-row ka-row-between">
          <div className="ka-row">
            {res && res.containers.length > 1 && (
              <label className="ka-inline">
                <span className="ka-label">Container</span>
                <select className="ka-input mono ka-select" value={container ?? res.container} onChange={(e) => setContainer(e.target.value)}>
                  {res.containers.map((c) => <option key={c} value={c}>{c}</option>)}
                </select>
              </label>
            )}
            <label className="ka-check"><input type="checkbox" checked={previous} onChange={(e) => setPrevious(e.target.checked)} /> Previous instance</label>
          </div>
          <Button variant="ghost" size="sm" onClick={() => setNonce((n) => n + 1)}><SizedIcon icon={RefreshCw} size="sm" /> Refresh</Button>
        </div>
        <p className="sa-note">{loading ? <Loader state="load" size="sm" label="Reading logs…" /> : res ? <>From <span className="mono">{res.pod} / {res.container}</span></> : null}</p>
        {refusal && <Refused r={refusal} />}
        {/* CL-13: a job's pod writes the same SGR escapes a deployment's does. */}
        <pre className="ka-log mono" tabIndex={0} aria-label={`Logs of ${job}`}>{res?.lines.length ? res.lines.map(stripAnsi).join('\n') : loading ? '' : 'No output.'}</pre>
      </div>
    </Dialog>
  );
}

// ── config ──────────────────────────────────────────────────────────────────

export function ConfigTab({ ns, catalog, roles }: { ns: string; catalog: KubeCatalog; roles: Roles }) {
  // CL-21: this was `catalog.configmaps[0]` with no picker, so a second entry in
  // the catalog's allowlist would have been unreachable from the page that exists
  // to show it. One ConfigMap draws no selector - a tablist over one tab is
  // furniture - and the name is already stated in the heading either way.
  const [asked, setAsked] = useState('');
  const name = catalog.configmaps.includes(asked) ? asked : catalog.configmaps[0] ?? '';
  const cm = useKubeRead<ConfigMapResult>(name ? 'configmap' : null, { namespace: ns, configmap: name }, 30_000);
  // Only for provenance: which deployments read this ConfigMap, so "why can't I
  // change this" can answer "this comes from here, and here is what reads it".
  // h_deployments has shipped `configmaps` per deployment since 2026-09 and the
  // UI never read it. No new grant - `deployments` is a viewer action already.
  const deps = useKubeRead<DeploymentsResult>('deployments', { namespace: ns }, 60_000);
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState('');
  const [restart, setRestart] = useState(true);
  const [confirm, setConfirm] = useState<{ key: string; value: string; restart: boolean; from: string } | null>(null);
  // What the dialog draws while it animates out, after the state went null.
  const shownConfirm = useLingering(confirm);
  const [filter, setFilter] = useState('');
  const patchG = gate(roles, findSpec(catalog, 'patch-key'));
  const all = cm.data?.data ?? [];
  const rows = all.filter((e) => !filter || e.key.toLowerCase().includes(filter.toLowerCase()));
  const editable = all.filter((e) => e.editable).length;
  // `exists: false` is a namespace with no ConfigMap by this name - a real state
  // (thales-dev has none and no workloads either), so the tab reads as EMPTY. It
  // used to render the apiserver's 404 and read as broken.
  const absent = cm.data?.exists === false;
  const prov = envProvenance(name, deps.data?.deployments ?? []);
  // Only the categories this ConfigMap actually uses, each explained ONCE. A row
  // carries its short label; repeating the same sentence down 48 rows is noise,
  // and the brand's "say it once" is the rule that settles it.
  const used = new Set(all.filter((e) => !e.editable && e.reason).map((e) => e.reason as string));
  const legend = catalog.configmapReasons.filter((r) => used.has(r.name));

  const start = (key: string, value: string) => { setEditing(key); setDraft(value); };
  // CL-12: leaving the editor puts focus back on the Edit button of the row it
  // was opened from. Cancel REPLACES that button with itself, so without this
  // focus fell to <body> - the same defect the dialogs had, one row down. The
  // row is found by its key rather than held as a ref, because a poll can
  // replace the row between opening the editor and closing it.
  const stop = () => {
    const key = editing;
    setEditing(null);
    if (!key) return;
    requestAnimationFrame(() => {
      document.querySelector<HTMLElement>(`tr[data-cm-key="${CSS.escape(key)}"] .cl-actions-cell button`)?.focus();
    });
  };
  const spec = confirm ? findSpec(catalog, confirm.restart ? 'patch-key-and-restart' : 'patch-key') : null;

  // An installed box names its ConfigMap with the cluster module's
  // --cluster-configmap (#582); without it the catalog lists none and the
  // service refuses every ConfigMap action, so the tab says so instead of
  // drawing an empty table under a nameless heading.
  if (catalog.configmaps.length === 0) {
    return (
      <div className="cl-stack">
        <p className="sa-note">
          No ConfigMap is editable on this box. Name one with the cluster module&apos;s{' '}
          <span className="mono">--cluster-configmap</span> input.
        </p>
      </div>
    );
  }

  return (
    <div className="cl-stack">
      {catalog.configmaps.length > 1 && (
        <Tabs
          label="ConfigMap" value={name} onChange={setAsked}
          tabs={catalog.configmaps.map((c) => ({ key: c, label: c }))}
        />
      )}
      <ReadHead read={cm} what={absent
        ? `No ConfigMap ${name} in ${ns}`
        : `ConfigMap ${name} · ${all.length} keys, ${editable} editable here`}
      />
      {/* A 404 from the read is not a fault here, so it is not drawn as one. Any
          other refusal still is. */}
      {!absent && <Stale read={cm} />}
      {absent ? (
        // Three different situations, and only one of them is quiet. A
        // deployment whose pod template NAMES a ConfigMap that is not there has
        // pods that cannot start, so that case is the loud one and must not be
        // worded as "nothing reads it" - which is what the first draft said,
        // while three deployments declared it.
        <p className="sa-note cl-cm-absent">
          <span className="mono">{ns}</span> has no ConfigMap <span className="mono">{name}</span>
          {prov.readers.length > 0
            ? <>, and <span className="mono">{prov.readers.join(', ')}</span> {prov.readers.length === 1 ? 'declares' : 'declare'} it.
                {' '}{prov.readers.length === 1 ? 'Its pods' : 'Their pods'} cannot start until it exists.</>
            : prov.others.length > 0
              ? `, and none of the ${prov.others.length} deployments here declares one.`
              : ', and no workloads that would read one.'}
          {' '}Its keys live in the manifests until something is deployed here.
        </p>
      ) : (
      <>
      <div className="tbl-filter">
        <label className="tbl-search">
          <span className="sr-only">Filter keys</span>
          <input value={filter} onChange={(e) => setFilter(e.target.value)} placeholder="Filter keys" spellCheck={false} />
        </label>
      </div>
      <Table
        label={`ConfigMap ${name}`}
        cols={['Key', 'Value', { name: 'Edit or why not' }]}
        empty={cm.data && rows.length === 0 ? (filter ? `No key matches "${filter}".` : 'The ConfigMap is empty.') : null}
      >
        {rows.map((e) => {
          const isEditing = editing === e.key;
          const ok = entryAllows(catalog, e, draft);
          return (
            <tr key={e.key} data-editable={e.editable ? 'true' : undefined} data-cm-key={e.key}>
              <td className="mono cl-key">
                {e.key}
                {e.editable && e.policy
                  ? <Link className="cl-key-why" to="/settings/locks?block=lock-policy">{e.reasonLabel}: open in Locks</Link>
                  : e.editable && e.meaning && <span className="cl-key-why dim">{e.meaning}</span>}
              </td>
              <td className="mono cl-val">
                {isEditing ? (
                  <form
                    className="cl-edit"
                    onSubmit={(ev) => { ev.preventDefault(); if (ok && draft !== e.value) setConfirm({ key: e.key, value: draft, restart, from: e.value }); }}
                    // Escape cancels, wherever the caret is inside the row. An
                    // inline editor that only closes through a button is one
                    // the reader has to aim at to get out of (CL-12).
                    onKeyDown={(ev) => { if (ev.key === 'Escape') { ev.stopPropagation(); stop(); } }}
                  >
                    <input
                      className="ka-input mono" value={draft} autoFocus spellCheck={false} aria-label={`New value for ${e.key}`}
                      aria-invalid={!ok} onChange={(ev) => setDraft(ev.target.value)}
                    />
                    <label className="ka-check"><input type="checkbox" checked={restart} onChange={(ev) => setRestart(ev.target.checked)} /> and restart</label>
                    <Button size="sm" type="submit" disabled={!ok || draft === e.value}>Save</Button>
                    <Button variant="ghost" size="sm" onClick={stop}>Cancel</Button>
                    {!ok && (e.policy
                      ? <span className="ka-hint ka-bad">One line, up to 256 characters</span>
                      : <span className="ka-hint ka-bad">Must match <span className="mono">{e.pattern}</span></span>)}
                  </form>
                ) : (
                  <span className="cl-wrap">{e.value === '' ? <span className="dim">(empty)</span> : e.value}</span>
                )}
              </td>
              <td className="cl-actions-cell">
                {e.editable ? (!isEditing && (
                  <GatedButton g={patchG} onClick={() => start(e.key, e.value)} title={`Change ${e.key}`} denied="Changing a key needs the operator role">
                    <SizedIcon icon={Pencil} size="sm" /> Edit
                  </GatedButton>
                )) : (
                  // The affordance 48 rows did not have. The short label only -
                  // the sentence behind it is in the legend below, once per
                  // category, and both come from the catalog rather than from a
                  // list here that could disagree with it.
                  <span className="cl-why dim">
                    {e.reasonLabel ?? 'Set in the manifests'}
                    {e.policyRefused && ' · open, but its value is several lines or very long'}
                  </span>
                )}
              </td>
            </tr>
          );
        })}
      </Table>
      <p className="sa-note">
        {editable} of {all.length} keys can be changed here. Pods read the ConfigMap when they
        start, so a change without a restart applies on their next restart. This is your project's
        configuration, so every category starts open; an admin can lock one in <Link to="/settings/locks?block=lock-policy">Settings › Locks</Link>,
        and a lock applies at the next change. A multi-line value is changed in the manifests.
      </p>
      {legend.length > 0 && (
        <dl className="cl-why-legend">
          {legend.map((r) => (
            <div key={r.name}>
              <dt>{r.label}</dt>
              <dd>{r.meaning}</dd>
            </div>
          ))}
        </dl>
      )}
      {/* Where a value a process sees actually comes from. Two of the three
          answers are invisible in a ConfigMap listing, so they are stated rather
          than left to be discovered. */}
      <dl className="cl-why-legend cl-prov">
        <div>
          <dt>From this ConfigMap</dt>
          <dd>
            {prov.readers.length
              ? <>Read by <span className="mono">{prov.readers.join(', ')}</span>.{prov.others.length
                  ? <> <span className="mono">{prov.others.join(', ')}</span> {prov.others.length === 1 ? 'does' : 'do'} not read it, so a change here leaves {prov.others.length === 1 ? 'it' : 'them'} alone.</> : null}</>
              : 'No deployment in this namespace reads it.'}
          </dd>
        </div>
        <div>
          <dt>From a pod spec</dt>
          <dd>Some names are set literally in a deployment&apos;s pod template and are in no ConfigMap. Nothing here edits a pod template, so those are not on this tab at all.</dd>
        </div>
        <div>
          <dt>From a Secret</dt>
          <dd>A Secret&apos;s value reaches a process only as a FILE. A Kyverno policy denies <span className="mono">secretKeyRef</span> and <span className="mono">envFrom.secretRef</span> in these namespaces, so not even a cluster administrator can inject one as an environment variable.</dd>
        </div>
      </dl>
      </>
      )}
      {shownConfirm && spec && (
        <ConfirmDialog
          open={confirm != null}
          spec={spec} req={{ namespace: ns, configmap: name, key: shownConfirm.key, value: shownConfirm.value }} what={shownConfirm.key}
          onClose={() => { setConfirm(null); stop(); }} onDone={cm.reload}
          // The Save button that opened this is gone once editing ends; the
          // row's Edit button comes back in its place.
          returnFocusTo={() => document.querySelector<HTMLElement>(`tr[data-cm-key="${CSS.escape(shownConfirm.key)}"] .cl-actions-cell button`)}
          goLabel={shownConfirm.restart ? `Set ${shownConfirm.key} and restart` : `Set ${shownConfirm.key}`}
          consequence={`${shownConfirm.key} in ${ns}/${name} changes from "${shownConfirm.from}" to "${shownConfirm.value}".${shownConfirm.restart ? ' Every deployment that reads this ConfigMap is then restarted, one pod at a time.' : ' Running pods keep the old value until they restart.'}`}
          describe={(r: PatchKeyResult) => ({
            line: `${r.key} is now ${r.to}.`,
            sub: r.restarted ? `Restarting ${r.restarted.join(', ') || 'nothing'}.` : `Was ${r.from ?? '(unset)'}. Applies when the pods next restart.`,
          })}
        />
      )}
    </div>
  );
}

// ── network ─────────────────────────────────────────────────────────────────

export function NetworkTab({ ns }: { ns: string }) {
  const svcs = useKubeRead<ServicesResult>('services', { namespace: ns }, 30_000);
  const routes = useKubeRead<RoutesResult>('routes', { namespace: ns }, 30_000);
  const ings = useKubeRead<IngressesResult>('ingresses', { namespace: ns }, 30_000);
  const pols = useKubeRead<PoliciesResult>('networkpolicies', { namespace: ns }, 60_000);
  return (
    <div className="cl-stack">
      <Section title="Services" read={svcs}>
        <Table label="Services" cols={['Service', 'Type', 'Cluster IP', 'Ports', 'Selector']} empty={svcs.data?.services.length === 0 ? 'No services.' : null}>
          {svcs.data?.services.map((s) => (
            <tr key={s.name}>
              <td className="mono">{s.name}</td><td>{s.type}</td><td className="mono">{s.clusterIP}</td>
              <td className="mono">{s.ports.map((p) => `${p.port}${p.targetPort !== p.port ? `→${p.targetPort}` : ''}/${p.protocol}${p.nodePort ? ` (node ${p.nodePort})` : ''}`).join(', ')}</td>
              <td className="mono dim">{kv(s.selector)}</td>
            </tr>
          ))}
        </Table>
      </Section>
      <Section title="Routes" read={routes}>
        <Table label="Routes" cols={['Route', 'Host', 'Service', 'TLS']} empty={routes.data?.routes.length === 0 ? 'No routes.' : null}>
          {routes.data?.routes.map((r) => (
            <tr key={r.name}>
              <td className="mono">{r.name}</td><td className="mono cl-wrap">{r.host}{r.path ?? ''}</td>
              <td className="mono">{r.service}{r.targetPort ? `:${r.targetPort}` : ''}</td><td>{r.tls ?? <span className="dim">none</span>}</td>
            </tr>
          ))}
        </Table>
      </Section>
      <Section title="Ingresses" read={ings}>
        <Table label="Ingresses" cols={['Ingress', 'Class', 'Rules']} empty={ings.data?.ingresses.length === 0 ? 'No ingresses.' : null}>
          {ings.data?.ingresses.map((i) => (
            <tr key={i.name}>
              <td className="mono">{i.name}</td><td>{i.className ?? <span className="dim">default</span>}</td>
              <td className="mono cl-wrap">{i.rules.map((r) => `${r.host ?? '*'}${r.path ?? '/'} → ${r.service}${r.port ? `:${r.port}` : ''}`).join('; ')}</td>
            </tr>
          ))}
        </Table>
      </Section>
      <Section title="Network policies" read={pols}>
        <Table label="Network policies" cols={['Policy', 'Pods', 'Types', 'Allows']} empty={pols.data?.policies.length === 0 ? 'No network policies: every pod may reach every other.' : null}>
          {pols.data?.policies.map((p) => (
            <tr key={p.name}>
              <td className="mono">{p.name}</td><td className="mono">{Object.keys(p.podSelector).length ? kv(p.podSelector) : 'all pods'}</td>
              <td>{p.policyTypes.join(', ')}</td>
              <td className="cl-wrap">{[...p.ingress.map((x) => `in: ${x}`), ...p.egress.map((x) => `out: ${x}`)].join('; ') || <span className="dim">nothing (deny)</span>}</td>
            </tr>
          ))}
        </Table>
      </Section>
    </div>
  );
}

function Section<T>({ title, read, children }: { title: string; read: ReadState<T>; children: ReactNode }) {
  return (
    <section className="cl-section" aria-label={title}>
      <h2 className="cl-h2">{title}</h2>
      <Stale read={read} />
      {!read.data && read.loading ? <Loader state="load" size="sm" label={`Reading ${title.toLowerCase()}…`} /> : read.data ? children : null}
    </section>
  );
}

// ── storage ─────────────────────────────────────────────────────────────────

export function StorageTab({ ns }: { ns: string }) {
  const pvcs = useKubeRead<ClaimsResult>('persistentvolumeclaims', { namespace: ns }, 30_000);
  const quotas = useKubeRead<QuotasResult>('resourcequotas', { namespace: ns }, 60_000);
  const limits = useKubeRead<LimitRangesResult>('limitranges', { namespace: ns }, 60_000);
  return (
    <div className="cl-stack">
      <Section title="Volume claims" read={pvcs}>
        <Table label="Volume claims" cols={['Claim', 'Status', { head: 'Size', num: true }, 'Access', 'Class', 'Volume']} empty={pvcs.data?.claims.length === 0 ? 'No volume claims.' : null}>
          {pvcs.data?.claims.map((c) => (
            <tr key={c.name}>
              <td><span className="cl-cell-name"><Dot state={c.phase === 'Bound' ? 'up' : c.phase === 'Pending' ? 'warn' : 'down'} /><span className="mono">{c.name}</span></span></td>
              <td>{c.phase}</td><td className="num mono">{c.capacity ?? c.requested ?? '-'}</td>
              <td className="mono">{c.accessModes.join(', ')}</td><td className="mono">{c.storageClass ?? '-'}</td>
              <td className="mono dim cl-wrap">{c.volume ?? '-'}</td>
            </tr>
          ))}
        </Table>
      </Section>
      <Section title="Resource quotas" read={quotas}>
        <Table label="Resource quotas" cols={['Quota', 'Resource', { head: 'Used', num: true }, { head: 'Limit', num: true }]} empty={quotas.data?.quotas.length === 0 ? 'No quotas: the namespace can use whatever the node has.' : null}>
          {quotas.data?.quotas.flatMap((q) => Object.keys(q.hard).sort().map((r, i) => (
            <tr key={`${q.name}-${r}`}>
              <td className="mono">{i === 0 ? q.name : ''}</td><td className="mono">{r}</td>
              <td className="num mono">{q.used[r] ?? '-'}</td><td className="num mono">{q.hard[r]}</td>
            </tr>
          )))}
        </Table>
      </Section>
      <Section title="Limit ranges" read={limits}>
        <Table label="Limit ranges" cols={['Range', 'Type', 'Default', 'Default request', 'Max']} empty={limits.data?.limitRanges.length === 0 ? 'No limit ranges.' : null}>
          {limits.data?.limitRanges.flatMap((l) => l.limits.map((x, i) => (
            <tr key={`${l.name}-${i}`}>
              <td className="mono">{i === 0 ? l.name : ''}</td><td>{x.type}</td>
              <td className="mono">{kv(x.default)}</td><td className="mono">{kv(x.defaultRequest)}</td><td className="mono">{kv(x.max)}</td>
            </tr>
          )))}
        </Table>
      </Section>
    </div>
  );
}

// ── events ──────────────────────────────────────────────────────────────────

export function EventsTab({ ns }: { ns: string }) {
  // Polled, not watched: the Role grants no `watch`, and a 15s poll that pauses
  // in a hidden tab is all a person reading this needs.
  const ev = useKubeRead<EventsResult>('namespace-events', { namespace: ns, limit: 200 }, 15_000);
  const [warnOnly, setWarnOnly] = useState(false);
  const events = (ev.data?.events ?? []).filter((e) => !warnOnly || e.type === 'Warning');
  const warnings = (ev.data?.events ?? []).filter((e) => e.type === 'Warning').length;
  return (
    <div className="cl-stack">
      <ReadHead read={ev} what={`${ev.data?.events.length ?? 0} events, newest first`}>
        <span className="chips">
          <button type="button" className={warnOnly ? '' : 'on'} aria-pressed={!warnOnly} onClick={() => setWarnOnly(false)}>All</button>
          <button type="button" className={warnOnly ? 'on' : ''} aria-pressed={warnOnly} onClick={() => setWarnOnly(true)}>Warnings <span className="n">{warnings}</span></button>
        </span>
      </ReadHead>
      <Stale read={ev} />
      {ev.data && events.length === 0 && <p className="sa-note">{warnOnly ? 'No warnings.' : 'Nothing recent. Events expire after an hour.'}</p>}
      {events.length > 0 && <div className="cl-card"><EventList events={events} /></div>}
    </div>
  );
}

// ── metrics ─────────────────────────────────────────────────────────────────

const RANGE_SECONDS = 3600;
const STEP = 60;

async function podSeries(query: string, signal: AbortSignal): Promise<Series[]> {
  if (import.meta.env.DEV) {
    // The dev server would proxy this to the live box; the stand-in answers in
    // Prometheus' own shape so the page is drawn from the same parser.
    const { promMock } = await import('../../lib/kube-actions.dev');
    const end = Math.floor(Date.now() / 1000);
    const doc = promMock(query, end - RANGE_SECONDS, end, STEP) as { data: { result: { metric: Record<string, string>; values: [number, string][] }[] } };
    return doc.data.result.map((r, i) => ({ key: `${r.metric.pod}-${i}`, label: r.metric.pod, points: r.values.map(([t, v]) => ({ t, v: Number(v) })) }));
  }
  return queryRange(query, { seconds: RANGE_SECONDS, step: STEP, labelKeys: ['pod'], signal });
}

/** The cAdvisor queries. Pod-level only: the kubelet's cAdvisor on this cri-dockerd node leaves `container` empty (monitoring/scrape.d/kubernetes.yml). */
export function clusterQueries(ns: string): { cpu: string; mem: string } {
  const sel = `job="kubelet-cadvisor",cluster="thales-scc",namespace="${ns.replace(/[\\"]/g, '')}",pod!=""`;
  return {
    cpu: `sum by (pod) (rate(container_cpu_usage_seconds_total{${sel}}[5m]))`,
    mem: `sum by (pod) (container_memory_working_set_bytes{${sel}})`,
  };
}

export function MetricsTab({ ns }: { ns: string }) {
  const [state, setState] = useState<{ cpu: Series[]; mem: Series[]; err: string | null; at: number | null }>({ cpu: [], mem: [], err: null, at: null });
  // CL-22: every other tab has a Refresh, through ReadHead. This one polls
  // every 30s and offered no way to ask NOW - which is the thing you want after
  // a restart, and the one moment a 30s wait feels like a broken page.
  const [nonce, setNonce] = useState(0);
  useEffect(() => {
    const ac = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const q = clusterQueries(ns);
    const run = () => {
      Promise.all([podSeries(q.cpu, ac.signal), podSeries(q.mem, ac.signal)]).then(
        ([cpu, mem]) => setState({ cpu, mem, err: null, at: Date.now() }),
        (e) => { if (!ac.signal.aborted) setState((s) => ({ ...s, err: e instanceof Error ? e.message : String(e) })); },
      ).finally(() => { if (!ac.signal.aborted && !document.hidden) timer = setTimeout(run, 30_000); });
    };
    run();
    return () => { ac.abort(); clearTimeout(timer); };
  }, [ns, nonce]);

  const pods = [...new Set([...state.cpu, ...state.mem].map((s) => s.label))].sort();
  const cpuOf = (p: string) => state.cpu.find((s) => s.label === p);
  const memOf = (p: string) => state.mem.find((s) => s.label === p);
  const maxCpu = Math.max(0.001, ...state.cpu.flatMap((s) => s.points.map((x) => x.v)));
  const maxMem = Math.max(1, ...state.mem.flatMap((s) => s.points.map((x) => x.v)));

  return (
    <div className="cl-stack">
      <div className="cl-sub">
        <span className="dim cl-fresh">CPU and memory per pod, last hour · kubelet cAdvisor{state.at ? ` · updated ${ago(new Date(state.at).toISOString())}` : ''}</span>
        <span className="cl-sub-actions">
          <Button variant="ghost" size="sm" onClick={() => setNonce((n) => n + 1)} aria-label="Refresh metrics">
            <SizedIcon icon={RefreshCw} size="sm" /> Refresh
          </Button>
        </span>
      </div>
      {state.err && <p className="sa-note cl-stale">Metrics are not available right now ({state.err}).{state.at ? ' Showing the last answer.' : ''}</p>}
      {!state.at && !state.err && <Loader state="load" size="md" label="Reading metrics…" />}
      {state.at && pods.length === 0 && <p className="sa-note">No pod series for {ns}. The kubelet-cadvisor scrape may be down.</p>}
      {pods.length > 0 && (
        <Table label="Pod metrics" cols={['Pod', 'CPU', { head: 'Now', label: 'CPU now', num: true }, 'Memory', { head: 'Now', label: 'Memory now', num: true }]}>
          {pods.map((p) => {
            const c = cpuOf(p);
            const m = memOf(p);
            const cNow = c?.points.at(-1)?.v;
            const mNow = m?.points.at(-1)?.v;
            return (
              <tr key={p}>
                <td className="mono cl-wrap">{p}</td>
                <td><Spark points={c?.points ?? []} max={maxCpu} kind="cpu" label={`CPU of ${p}`} /></td>
                <td className="num mono">{cNow != null ? fmtCores(cNow) : '-'}</td>
                <td><Spark points={m?.points ?? []} max={maxMem} kind="mem" label={`Memory of ${p}`} /></td>
                <td className="num mono">{mNow != null ? fmtSize(mNow) : '-'}</td>
              </tr>
            );
          })}
        </Table>
      )}
    </div>
  );
}

/** A 120×28 sparkline, scaled against the namespace's peak so rows compare. */
function Spark({ points, max, kind, label }: { points: { t: number; v: number }[]; max: number; kind: 'cpu' | 'mem'; label: string }) {
  const W = 120;
  const H = 28;
  if (points.length < 2) return <span className="dim">-</span>;
  const t0 = points[0].t;
  const span = Math.max(1, points[points.length - 1].t - t0);
  const d = points.map((p, i) => `${i ? 'L' : 'M'}${((p.t - t0) / span * W).toFixed(1)},${(H - 2 - (p.v / max) * (H - 4)).toFixed(1)}`).join(' ');
  return (
    <svg className="cl-spark" data-kind={kind} width={W} height={H} viewBox={`0 0 ${W} ${H}`} role="img" aria-label={label}>
      <path d={`${d} L${W},${H} L0,${H} Z`} className="cl-spark-area" />
      <path d={d} className="cl-spark-line" />
    </svg>
  );
}
