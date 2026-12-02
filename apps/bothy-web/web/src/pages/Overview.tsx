import { Fragment, useMemo, useState, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import {
  ExternalLink, AlertTriangle, ArrowRight, HardDrive,
  FolderTree, BarChart3, type LucideIcon,
} from 'lucide-react';
import { usePortal, needsAttention, healthOf, expectedUp } from '../lib/data';
import { dfReport, type DfReport, type SystemDf } from '../lib/df';
import {
  systemsOf, sectionsOf, uiPorts, diskVolumes, fmtBytes,
  type System, type UiLink,
} from '../lib/systems';
import { SystemMatrix, type MatrixGroup } from '../components/SystemMatrix';
import { SystemDialog } from '../components/SystemDialog';
import { useLingering } from '../components/ui/Dialog';
import { QuickView } from '../components/QuickView';
import { Vitals } from '../components/Vitals';
import { TopContainers } from '../components/TopContainers';
import { Tabs, TabGroup, TabPanel } from '../components/Tabs';
import { StatusBar, BarGauge, type Seg, type GaugeRow } from '../components/viz';
import { KNOWN_SERVICES, type PortalNode, type Status } from '../lib/discover';
import { serviceLink, systemLink, kindLabelOf } from '../lib/links';
import { Skeleton, firstPoll } from '../components/states';
import { ServiceIcon, StatusIcon, STATUS_LABEL } from '../lib/icons';
import { useLayout } from '../lib/usePrefs';
import { orderSections } from '../lib/prefs';
import './Overview.css';
import { Icon as SizedIcon, IconBox } from '../components/ui/Icon';
import { Button } from '../components/ui/Button';
import { Loader } from '../components/ui/Loader';

// A bare colour dot is not a status. StatusIcon does this correctly elsewhere;
// these lists used raw <span className="dot"> with no accessible name at all.
function Dot({ status }: { status: Status }) {
  return (
    <>
      <span className="dot" data-state={status} aria-hidden="true" />
      <span className="sr-only">{STATUS_LABEL[status]}</span>
    </>
  );
}

// A Grafana-style panel: compact header (icon + title + right-aligned meta) over
// a fixed-height body that scrolls internally, so the page never grows unbounded.
function Panel({
  title, meta, Icon, className, children, footer, id,
}: {
  title: string;
  meta?: ReactNode;
  Icon?: LucideIcon;
  className?: string;
  children: ReactNode;
  /** Summary strip along the bottom - the same idea as a chart's legend row. */
  footer?: ReactNode;
  id?: string;
}) {
  return (
    <section className={`ov-panel ${className ?? ''}`} id={id}>
      <header className="ov-panel-head">
        {Icon && <SizedIcon icon={Icon} size="sm" className="ov-panel-ico" />}
        <h2 className="ov-panel-title">{title}</h2>
        {meta != null && <span className="ov-panel-meta">{meta}</span>}
      </header>
      <div className="ov-panel-body scroll-shade">{children}</div>
      {footer != null && <footer className="ov-panel-foot">{footer}</footer>}
    </section>
  );
}

// ── quick links ──────────────────────────────────────────────────────────────
// Borderless. Seven bordered tiles read as seven competing buttons and ate a
// full-width row for a 15px label each; a navigation strip should recede.
//
// Matched by CONTAINER NAME and anchored to a PORT - except the first entry,
// which is INTERNAL. Files is a route in this app, not a service on a port, so it
// carries `to` instead of `port` and opens in the same tab. It leads the strip
// because it is the one destination here that is BothyBox's own.
//
// Both changed on 2026-08-12, when the name layer was retired. This
// list used to match services by hostname and fall back to a `hostUrl()` lookup
// - so when the routers went away, `n.host` became null for everything, the
// match failed, and the whole strip collapsed to the two hard-coded anchors.
// The port is the durable identifier: it is what you actually type.
//
// `port` is the fallback only. A discovered container's own published port wins,
// so if a service is ever moved the link follows it without editing this list.
interface QuickItem {
  key: string; label: string; Icon?: LucideIcon; port?: number; primary?: boolean;
  /** An in-app route. Mutually exclusive with `port`: this one is not a service
   *  and has no container to discover, so it is never matched or falsified. */
  to?: string;
}
const QUICK_ITEMS: QuickItem[] = [
  { key: 'files', label: 'Files', Icon: FolderTree, to: '#/files', primary: true },
  { key: 'grafana', label: 'Grafana', Icon: BarChart3, port: 3000, primary: true },
  // Prometheus:9090 REMOVED 2026-09-23, four days after VictoriaMetrics replaced
  // it (monitoring/compose.yml; the old service survives only behind a
  // `legacy-prometheus` profile, so nothing listens on 9090). It is the same
  // defect as kafka-ui below, and it outlived the rule written to stop it
  // because the rule was applied to the list and not to the entries in it.
  { key: 'victoriametrics', label: 'Metrics', port: 8428 },
  // dozzle:8080 and portainer:9000 came out on 2026-08-17 with those services.
  // The quick strip already has a rule for this - it only links what discovery
  // can SEE, so a stopped service silently drops out and no link 404s. Removing
  // the entries as well is about the strip not describing the box it used to be.
  // kafka-ui:8081 REMOVED 2026-08-12 with kafka itself (retired as idle, zero
  // topics). It was still rendering a link to a port nothing listens on - see
  // the fallback rule below, which is the reason it survived the retirement.
  { key: 'cadvisor', label: 'cAdvisor', port: 8082 },
];

function QuickLinks({ nodes, discoveryFailed }: { nodes: PortalNode[]; discoveryFailed: boolean }) {
  const links = useMemo(
    () =>
      QUICK_ITEMS.map((item) => {
        // An internal route needs no discovery and cannot be "gone".
        if (item.to) return { ...item, node: undefined, url: item.to, status: null };
        const node = nodes.find(
          (n) =>
            n.browsable && n.url &&
            (n.container?.name === item.key || n.name.toLowerCase().includes(item.key)),
        );
        // Same construction as lib/discover's containerUrl: the port on whatever
        // address the portal itself was opened at, so these work from the tailnet
        // IP, MagicDNS or localhost without knowing which one is in use.
        // The fallback exists for "discovery is DOWN", not for "the service is
        // gone" - and until now it could not tell those apart, so it invented a
        // link for anything with a hardcoded port. kafka-ui kept a confident
        // entry in this bar for hours after kafka was deleted, pointing at 8081
        // where nothing listens.
        //
        // If we have nodes at all, discovery is working, so a service missing
        // from them is genuinely absent and gets no link. Only when the node list
        // is empty AND the APIs have actually failed is guessing better than
        // showing an empty bar.
        //
        // `discoveryFailed` was `nodes.length === 0` alone until 2026-09-23, and
        // an empty node list is also what the first poll looks like - so the bar
        // guessed on EVERY cold load, for the 3-4 s before discovery answered,
        // which is exactly when a reader is most likely to click it. The guess
        // belongs to the broken box, not to the loading one.
        const fallback = item.port && nodes.length === 0 && discoveryFailed
          ? `http://${location.hostname}:${item.port}`
          : null;
        return { ...item, node, url: node?.url ?? fallback, status: node?.status ?? null };
      }).filter((l) => l.url),
    [nodes, discoveryFailed],
  );
  return (
    <nav className="ov-ql" aria-label="Quick links">
      {links.map(({ key, label, Icon, url, status, node, primary, to }) => (
        <a
          key={key}
          className={`ov-ql-item ${primary ? 'is-primary' : ''}`}
          href={url!}
          // An in-app route stays in this tab; a service on another port is a
          // different origin and keeps opening in a new one.
          {...(to ? {} : { target: '_blank', rel: 'noopener noreferrer' })}
        >
          <span className="ov-ql-ico">
            {node ? <ServiceIcon node={node} size="md" />
              : Icon ? <SizedIcon icon={Icon} size="md" /> : null}
          </span>
          <span className="ov-ql-label">{label}</span>
          {status && status !== 'up' && <Dot status={status} />}
        </a>
      ))}
    </nav>
  );
}

// ── the status line ──────────────────────────────────────────────────────────
// One line, not a 160px card.
//
// WHAT THIS REPLACED, AND WHY. The hero used to state the same ratio four
// times - a 46px number, a part-to-whole bar, a written legend, and a "Healthy
// %" stat cell - and then surround it with four more cells. Two of those cells
// were duplicates of things on the same screen (`Systems` is countable in the
// matrix immediately below; `Data` repeated the Data & disk panel header), and
// `Trend` was a session-only ring buffer that read "collecting…" on every fresh
// load and has been obsolete since real metrics arrived. That is the footprint
// rule inverted: the loudest element on the page carried the least information,
// and it pushed the graphs that carry the most below the fold.
//
// WORSE, IT CONTRADICTED ITSELF. With 7 services `unknown`, the page showed
// "Healthy 68%" beside "Needs a look: none" and "Everything meant to be running
// is up". All three at once, six pixels apart. `unknown` means WE HAVE NOT
// CHECKED - those are the @file host routes with no container to inspect - so
// it is neither a pass nor a fault, and the old copy silently treated it as
// both. Unverified services now get their own count and their own sentence.
//
// AND IT COLLAPSED THREE THINGS INTO ONE WORD (2026-09-23). "29 up · 19 off"
// counted, as a single number called "off": two services parked on purpose
// (prometheus and promtail, the monitoring rollback profiles), one init
// container that had just reported success, and ten containers from projects
// nobody has run since August. Only the first is "off". The strip now names all
// three, and says in one line that none of them is counted against the box's
// health - which is the sentence that makes the numbers checkable against the
// systems below rather than merely large.
function StatusLine({
  up, unknown, stopped, done, dormant, expected, attentionN, segs, aside, degraded,
}: {
  up: number; unknown: number; stopped: number; done: number; dormant: number;
  expected: number; attentionN: number;
  segs: Seg[]; aside: Seg[]; degraded: string[];
}) {
  // The claim is scoped to what actually reported in. Saying "everything is up"
  // while a third of the box is unverified is the bug this wording fixes.
  //
  // `verified > 0` is SH-3: with nothing reporting in, `up >= verified` is
  // 0 >= 0, and the line read "All 0 services that report in are up" under a
  // green check - the page's most confident state, produced by knowing nothing
  // at all. Zero verified services is not good news.
  const verified = expected - unknown;
  const allVerifiedUp = verified > 0 && up >= verified && attentionN === 0;

  // The three states that are not a claim about health, in the order they are
  // read out below. Built as a list so the sentence and the counts cannot
  // disagree about which of them is non-zero.
  const asideCounts = ([
    [stopped, 'off'], [done, 'done'], [dormant, 'dormant'],
  ] as const).filter(([n]) => n > 0);
  const asideTotal = stopped + done + dormant;

  return (
    <section className={`ov-status ${attentionN ? 'is-warn' : ''}`}>
      <div className="ov-status-head">
        <span className="ov-status-counts">
          <b className="tnum">{up}</b>
          <span className="ov-status-lbl">up</span>
          {unknown > 0 && (
            <>
              <span className="ov-status-sep">·</span>
              <b className="tnum is-unknown">{unknown}</b>
              <span className="ov-status-lbl">unverified</span>
            </>
          )}
          {asideCounts.map(([n, word]) => (
            <Fragment key={word}>
              <span className="ov-status-sep">·</span>
              <b className="tnum is-off">{n}</b>
              <span className="ov-status-lbl">{word}</span>
            </Fragment>
          ))}
        </span>
        {/* `aside` keeps switched-off services OUT of the bar's whole, so the
            bar and the counts beside it describe the same population. */}
        <StatusBar segs={segs} aside={aside} height={8} />
      </div>

      <p className="ov-status-note">
        {attentionN > 0 ? (
          <>
            <StatusIcon status="down" size="sm" />
            <a href="#needs-attention">
              {attentionN} service{attentionN === 1 ? '' : 's'} need{attentionN === 1 ? 's' : ''} a look
            </a>
          </>
        ) : (
          <>
            <StatusIcon status={allVerifiedUp ? 'up' : 'unknown'} size="sm" />
            {allVerifiedUp
              ? `All ${verified} services that report in are up.`
              : verified === 0
                ? 'Nothing has reported in yet.'
                : `${up} of ${verified} confirmed up.`}
          </>
        )}
        {unknown > 0 && (
          <span className="ov-status-sub">
            {unknown} can’t be verified - host routes with no container to ask.
          </span>
        )}
        {/* The half of the population the fraction above deliberately excludes,
            named rather than lumped. Without this line the reader has no way to
            check the big number against the systems below: `up / expected`
            leaves out a third of the box, and until it says which third and why,
            the honest reaction to it is suspicion. */}
        {asideTotal > 0 && (
          <span className="ov-status-sub">
            {asideCounts.map(([n, w]) => `${n} ${w}`).join(', ')} - not counted:{' '}
            {[
              stopped ? 'switched off on purpose' : '',
              done ? 'a one-shot that finished' : '',
              dormant ? 'not run in over a fortnight' : '',
            ].filter(Boolean).join(', ')}.
          </span>
        )}
      </p>

      {degraded.length > 0 && (
        <p className="ov-status-degraded">
          <SizedIcon icon={AlertTriangle} size="sm" />
          {degraded.join(' and ')} unreachable - these numbers cover only what is still visible.
        </p>
      )}
    </section>
  );
}

// ── exceptions ───────────────────────────────────────────────────────────────
// Not a panel any more. "Needs attention" spent a fixed grid cell whether or not
// it had anything to say, which is backwards for the one section on the page
// that should be invisible on a healthy box and impossible to miss on a sick
// one. It is now a strip directly under the hero, rendered only when non-empty;
// the clear case is one line inside the hero.
function AttentionStrip({ attention }: { attention: PortalNode[] }) {
  if (!attention.length) return null;
  return (
    <section className="ov-attn" id="needs-attention" aria-label="Needs attention">
      <h2 className="ov-attn-h">
        <SizedIcon icon={AlertTriangle} size="sm" />
        Needs attention
        <span className="ov-attn-n">{attention.length}</span>
        {/* The services that are down, here; every notice, with read and
            dismiss, in the Inbox the bell opens. */}
        <Link to="/inbox" className="ov-attn-all">All notifications</Link>
      </h2>
      <div className="ov-attn-list">
        {attention.map((n) => (
          <Link to={serviceLink(n)} className="ov-alert" key={n.id}>
            <IconBox size="sm">{(g) => <ServiceIcon node={n} size={g} />}</IconBox>
            <span className="ov-alert-name">{n.name}</span>
            <StatusIcon status={n.status} />
            <span className="ov-alert-why">{n.status === 'down' ? 'down' : n.status === 'stopped' ? 'stopped' : kindLabelOf(n).label}</span>
            <SizedIcon icon={ArrowRight} size="sm" className="ov-alert-arrow" />
          </Link>
        ))}
      </div>
    </section>
  );
}

// Stack and project UIs in ONE panel - two panels of the same shape competing
// for the same row was the duplication, not the content.
function UiBody({ stack, project }: { stack: UiLink[]; project: UiLink[] }) {
  // Open on a tab that HAS something. It used to always open on "Projects",
  // which was fine while the @file host routes made that list non-empty - and
  // the moment those went away (2026-08-12) the panel greeted you with
  // "Nothing browsable here" while ten stack UIs sat one click away, unseen.
  // A default that is empty is a default that is wrong.
  const [tab, setTab] = useState<'project' | 'stack'>(project.length ? 'project' : 'stack');
  const links = tab === 'project' ? project : stack;
  return (
    <div className="ov-ui">
      {/* A REAL TABLIST, not the hand-rolled `.seg-toggle` this used to be. That
          was a row of buttons with `role="group"` and `aria-pressed`, so a screen
          reader heard two unrelated toggles instead of "tab 1 of 2" and the arrow
          keys did nothing - the exact pattern components/Tabs.tsx's own header
          says it was written to replace. Its count also rode in `.ov-seg-n`,
          which has NO rule anywhere in the tree, so it rendered unstyled; `Tabs`
          gives it `.tab-n`.
          The panel one cell to the right (Busiest containers) has been on `Tabs`
          since it was written, so until now this row of the dashboard carried two
          selectors that did the same job and looked and behaved differently. */}
      <TabGroup>
        <Tabs
          label="Which UIs"
          value={tab}
          onChange={(k) => setTab(k as 'project' | 'stack')}
          tabs={[
            { key: 'project', label: 'Projects', count: project.length },
            { key: 'stack', label: 'Stack', count: stack.length },
          ]}
        />
        <TabPanel tabKey={tab} active>
          {!links.length ? (
            <p className="ov-uicol-empty">Nothing browsable here.</p>
          ) : (
            <ul className="ov-uilist">
              {links.map((l) => (
                <li key={l.id} className="ov-uirow">
                  <Dot status={l.status} />
                  <Link className="ov-uirow-name" to={serviceLink({ id: l.id })}>{l.name}</Link>
                  <span className="ov-uirow-host">{l.host ?? (l.port != null ? `:${l.port}` : '-')}</span>
                  <a className="ov-uirow-open" href={l.url} target="_blank" rel="noopener noreferrer" aria-label={`Open ${l.name} in a new tab`}>
                    <SizedIcon icon={ExternalLink} size="sm" />
                  </a>
                </li>
              ))}
            </ul>
          )}
        </TabPanel>
      </TabGroup>
    </div>
  );
}

// Disk as a COMPARISON, not a list of numbers: every row is a bar against the
// largest, so "what is eating the disk" is answerable without reading.
//
// AND IT SAYS WHICH OF FOUR STATES IT IS IN (2026-10-11): never measured,
// measuring, measured at a known time, or failed. It is the only panel on this
// page whose data does not arrive with the poll - /system/df takes ~4.6s against
// the lists' 0.2s and is asked for at most every 120s (lib/df.ts) - so it is the
// only panel that has to say where its numbers came from. It used to say nothing
// at all, and that is the half of the 2026-10-11 bug which kept the other half
// hidden: a timed-out measurement rendered "No persistent volumes." on a box
// with fourteen of them, and then, once that was fixed, one sentence about a
// timeout stood in for every possible failure.
function DiskBody({ systems, df, report, onMeasure }: {
  systems: System[];
  df: SystemDf | null;
  report: DfReport;
  onMeasure: () => void;
}) {
  const { rows, orphanRows } = useMemo(() => {
    const vols = diskVolumes(df, systems);
    const bySystem = new Map<string, { system: System; bytes: number; vols: number }>();
    const orphans: GaugeRow[] = [];
    for (const v of vols) {
      if (v.system) {
        const cur = bySystem.get(v.system.key) ?? { system: v.system, bytes: 0, vols: 0 };
        cur.bytes += v.bytes ?? 0;
        cur.vols += 1;
        bySystem.set(v.system.key, cur);
      } else if (v.refCount === 0 && (v.bytes ?? 0) > 0) {
        orphans.push({
          key: v.name, label: <span className="mono">{v.name}</span>, value: v.bytes ?? 0,
          display: fmtBytes(v.bytes), sub: 'no mount', muted: true,
        });
      }
    }
    const rows: GaugeRow[] = [...bySystem.values()]
      .sort((a, b) => b.bytes - a.bytes)
      .map(({ system, bytes, vols }) => ({
        key: system.key,
        label: system.title,
        value: bytes,
        display: fmtBytes(bytes),
        sub: `${vols} vol${vols === 1 ? '' : 's'}`,
        accent: system.accent,
        href: systemLink(system.key),
      }));
    return { rows, orphanRows: orphans };
  }, [systems, df]);

  // "None" and "could not read" are DIFFERENT ANSWERS and this said the first
  // when it meant the second. diskVolumes() returns [] for a null df, so a
  // timed-out /system/df rendered "No persistent volumes." on a box with
  // fourteen of them holding 2.1 GB - a confident statement of something the
  // page did not know. Observed: it happened while an image was building, which
  // is exactly when df is slowest.
  //
  // That confusion is now structurally impossible rather than guarded against:
  // `report.hasNumbers` is true only when a measurement actually succeeded, so
  // the sentence below is reached only with a real answer in hand, and zero
  // volumes really does mean zero volumes.
  if (!report.hasNumbers) {
    return (
      // aria-busy on the region, role=status inside the Loader - the pairing
      // docs/brand/patterns/feedback.md asks for, and the one Skeleton does for
      // its callers. This state is not a skeleton (there is no shape to
      // reserve), so it says it itself.
      <div className="ov-disk-state" aria-busy={report.phase === 'measuring' ? true : undefined}>
        {report.phase === 'measuring'
          // Bare, not plated: a Loader over content is plated and a Loader alone
          // in an empty box is not (docs/brand/patterns/feedback.md). There is
          // nothing underneath it here - that is what this state IS.
          ? <Loader state="load" size="md" label={report.message ?? undefined} />
          : (
            <>
              <p className="ov-uicol-empty">{report.message}</p>
              <Button variant="ghost" size="sm" onClick={onMeasure}>
                {report.phase === 'failed' ? 'Measure again' : 'Measure now'}
              </Button>
            </>
          )}
      </div>
    );
  }
  if (!rows.length && !orphanRows.length) return <p className="ov-uicol-empty">No persistent volumes.</p>;
  // one scale across BOTH sections, so an orphan bar is comparable to a system's
  const max = Math.max(1, ...rows.map((r) => r.value), ...orphanRows.map((r) => r.value));

  return (
    <div className="ov-disk">
      <BarGauge
        rows={rows}
        max={max}
        renderRow={(r, body) => <Link to={r.href!} className="vz-gauge-inner">{body}</Link>}
      />
      {orphanRows.length > 0 && (
        <>
          <div className="ov-disk-sep">
            Unattached <span className="ov-disk-sep-n">{orphanRows.length}</span>
            <span className="ov-disk-sep-hint">mounted by nothing</span>
          </div>
          <BarGauge rows={orphanRows} max={max} />
        </>
      )}
    </div>
  );
}

// `Service mix` and `Recent activity` are DELETED, not moved.
//
// Service mix was a histogram of how many web / db / cache services exist. It is
// a fact about the box's composition that changes maybe twice a month, given a
// permanent panel on the page you look at to answer "is anything broken right
// now". Recent activity listed containers started in the last 30 minutes, which
// on a box that stays up for days is empty almost always - a panel whose usual
// state is "No restarts since the box came up" is spending a grid cell to say
// nothing. Both remain derivable (groupByType / recentlyStarted are still
// exported and still tested); neither earns standing room on the Overview.

// ── page ─────────────────────────────────────────────────────────────────────
export function Overview() {
  const { data, refresh, df, measureDf } = usePortal();
  const systems = useMemo(() => systemsOf(data.nodes), [data.nodes]);
  // The system whose quick-lookup dialog is open. Held by key rather than by
  // object so the dialog follows the LIVE system across a poll - holding the
  // object froze it at the instant it was clicked, and this page repolls every
  // ten seconds, so an open dialog showed stale statuses.
  const [openKey, setOpenKey] = useState<string | null>(null);
  const openSystem = useMemo(
    () => systems.find((s) => s.key === openKey) ?? null,
    [systems, openKey],
  );
  // What the dialog draws while it animates OUT, after openKey went null - and
  // keeping it the same element is what lets a quick re-open reverse the exit
  // instead of starting a new entrance (SYS-4, R3.2).
  const shownSystem = useLingering(openSystem);
  const { stack, project } = useMemo(() => uiPorts(data.nodes), [data.nodes]);
  // Computed once and shared: the hero's count, the strip's list and the
  // matrix's per-system flag all read from this one result.
  const attention = useMemo(() => needsAttention(data.nodes), [data.nodes]);
  const attentionN = attention.length;
  const attentionIds = useMemo(() => new Set(attention.map((n) => n.id)), [attention]);
  const bothDown = data.nodes.length === 0 && data.fails > 0;
  const loading = firstPoll(data);

  const { diskTotal, volumeCount } = useMemo(() => {
    const vols = diskVolumes(df.value, systems);
    let sum = 0; let any = false;
    for (const v of vols) if (v.bytes != null) { sum += v.bytes; any = true; }
    return { diskTotal: any ? sum : null, volumeCount: vols.length };
  }, [systems, df.value]);
  // The one place the measurement's words are decided (lib/df.ts, a truth table
  // in checks/loading-states.mjs). Read from the clock and recomputed every
  // render rather than memoised: it contains an AGE, and the only thing that has
  // to be true of "measured 2m ago" is that it was true when it was painted. The
  // 10s discovery poll is what repaints it, which is also why the age is coarse
  // (seconds, then minutes) rather than a ticking second hand nothing drives.
  const disk = dfReport(df, Date.now());

  const counts = useMemo(() => healthOf(data.nodes), [data.nodes]);

  // Services that are meant to be up right now. Stopped ones are excluded from
  // the hero's denominator and from the healthy %: with them in, switching a
  // project off pushed the headline number down and the box read as broken when
  // it was merely idle.
  const expected = expectedUp(counts);

  // The bar's whole == the number's denominator. Stopped is shown, but detached.
  const segs: Seg[] = [
    { key: 'up', n: counts.up, label: 'up' },
    { key: 'starting', n: counts.starting, label: 'starting' },
    { key: 'down', n: counts.down, label: 'down' },
    { key: 'unknown', n: counts.unknown, label: 'unknown' },
  ];
  // Three segments, not one. They are all outside the bar's whole - none of them
  // is a service failing to be up - but they are outside it for three different
  // reasons, and a single grey block saying "19" was the whole of the problem.
  const aside: Seg[] = [
    { key: 'stopped', n: counts.stopped, label: 'off' },
    { key: 'done', n: counts.done, label: 'done' },
    { key: 'dormant', n: counts.dormant, label: 'dormant' },
  ];

  const degraded = useMemo(
    () => [...new Set(data.errors.map((e) => e.src.split(' ')[0]))],
    [data.errors],
  );

  // Two display levels: section (BothyBox, Projects) over subgroup (Core,
  // Helpers). Each system's placement is decided in discovery - placement.yml,
  // then its labels, then a default from its kind - so this page only arranges.
  //
  // BothyBox used to be pulled out of the inventory here (`s.key !== 'bothy'`) and
  // demoted to a line beneath it, on the argument that the page you are reading
  // cannot report its own server down. That still holds for bothy-web, but
  // BothyBox is now a whole section - its edge, auth, file tier and control tier -
  // and most of those CAN fail while this page renders, so they are shown like
  // everything else, under their own heading.
  // Settings > Layout & navigation, per browser: which section leads, and which
  // of the optional panels are drawn. The status line and the attention strip
  // are not optional - see OVERVIEW_PANELS in lib/prefs.ts.
  const [layout] = useLayout();
  const hide = (id: string) => (layout.hiddenPanels as string[]).includes(id);
  const groups = useMemo<MatrixGroup[]>(
    () => orderSections(sectionsOf(systems), layout.sectionOrder),
    [systems, layout.sectionOrder],
  );

  // Built from location.hostname, so the floor works from the tailnet IP,
  // MagicDNS or localhost - whichever the reader reached the box by. It used to
  // be a table of name-layer names, which is to say the emergency page offered
  // addresses that had not resolved since August.
  const floorLinks = KNOWN_SERVICES.map(([name, port]) => ({
    id: name, name, url: `http://${location.hostname}:${port}`,
  }));

  return (
    <div className="overview">
      {bothDown && (
        <div className="state err ov-offline">
          <h4>Can't reach the APIs</h4>
          <p>Showing known service names only - live status, ports and projects are unavailable. The links below still work if the services do.</p>
          {/* SH-3: a way to ask again. The poll backs off and retries by
              itself, but a reader looking at a page that says "can't reach"
              has no way to find out whether that is still true, and reloading
              the tab is the thing this button exists to make unnecessary. */}
          <div className="state-acts ov-offline-acts">
            <Button variant="ghost" onClick={refresh}>Try again</Button>
          </div>
          <div className="ov-quick">
            {floorLinks.map((n) => (
              <a key={n.id} className="ov-quick-item" href={n.url} target="_blank" rel="noopener noreferrer">
                <span className="ov-quick-name">{n.name}</span>
                <SizedIcon icon={ExternalLink} size="sm" className="ov-quick-ext" />
              </a>
            ))}
          </div>
        </div>
      )}

      <div className="ov-body">
        <div className="ov-topline">
          <h1 className="sr-only">Overview</h1>
          <QuickLinks nodes={data.nodes} discoveryFailed={bothDown} />
        </div>

        {loading ? (
          <Skeleton variant="overview" state="search" label="Discovering what is running…" />
        ) : (
          <>
            {/* Order is the page's hierarchy. "Is anything broken" is the
                question this page exists for, so it is first and it is the
                largest type on the screen. "How is the machine doing" is second.
                Everything below is detail behind those two. */}
            <StatusLine
              up={counts.up}
              unknown={counts.unknown}
              stopped={counts.stopped}
              done={counts.done}
              dormant={counts.dormant}
              expected={expected}
              attentionN={attentionN}
              segs={segs}
              aside={aside}
              degraded={degraded}
            />

            {!hide('quickview') && <QuickView />}

            <AttentionStrip attention={attention} />

            <SystemMatrix
              groups={groups}
              attentionIds={attentionIds}
              onOpen={(s) => setOpenKey(s.key)}
            />

            {/* The graphs. Deliberately BELOW the health answer: "is anything
                broken" is the question this page exists for, and a row of charts
                above it would be three pretty things standing in front of the
                one sentence you came to read. */}
            {!hide('vitals') && <Vitals />}

            {!(hide('ui') && hide('disk') && hide('top')) && <div className="ov-dash">
              {!hide('ui') && <Panel
                title="Open a UI"
                Icon={ExternalLink}
                meta={stack.length + project.length}
                footer={
                  <>
                    <span><b>{project.length}</b> project</span>
                    <span className="sep" aria-hidden="true">·</span>
                    <span><b>{stack.length}</b> stack</span>
                    <span className="right">opens in a new tab</span>
                  </>
                }
              >
                <UiBody stack={stack} project={project} />
              </Panel>}

              {!hide('disk') && <Panel
                title="Data & disk"
                Icon={HardDrive}
                /* Amber ONLY when there is nothing to show. With a stale
                   measurement on screen the chip IS a real number, and painting
                   a real number amber says the number is wrong when what failed
                   is the attempt to replace it - the footer says that, in words.
                   (These two .is-warn rules have been in Overview.css, unused by
                   any panel, since they were written.)

                   Asked of the STATE, not of the words: this read
                   `disk.meta === 'no sizes'`, so rewording one sentence in
                   lib/df.ts would have turned the amber off and nothing would
                   have said so. */
                className={disk.phase === 'failed' && !disk.hasNumbers ? 'is-warn' : undefined}
                meta={disk.meta ?? fmtBytes(diskTotal)}
                footer={
                  <>
                    {/* A COUNT IS A CLAIM. Before the first measurement lands
                        this read "0 volumes", which is the same sentence the
                        panel used to print as "No persistent volumes." - said
                        quietly, in the footer, on a box with fourteen of them.
                        volumeCount comes from the measurement, so it has a
                        number only when the measurement does. */}
                    <span><b>{disk.hasNumbers ? volumeCount : '-'}</b> volumes</span>
                    <span className="sep" aria-hidden="true">·</span>
                    <span>total <b>{diskTotal != null ? fmtBytes(diskTotal) : '-'}</b></span>
                    {/* PROVENANCE, always, in every state - the thing this panel
                        did not have. "nearly silent by design" is how a call
                        that had outgrown its budget went unnoticed for days. */}
                    <span className="right ov-disk-prov" data-stale={disk.stale ? 'true' : undefined}>
                      {disk.provenance}
                    </span>
                    {/* DISABLED while a measurement runs rather than removed:
                        it is the last thing in the footer, so taking it away
                        moved nothing else - but it did take the control out
                        from under the pointer that had just pressed it, and
                        gave nothing back. Disabled holds its place and is
                        announced. */}
                    {disk.hasNumbers && (
                      <Button variant="ghost" size="sm" onClick={measureDf} disabled={!disk.canMeasure}>
                        Re-measure
                      </Button>
                    )}
                  </>
                }
              >
                <DiskBody systems={systems} df={df.value} report={disk} onMeasure={measureDf} />
              </Panel>}

              {!hide('top') && <TopContainers />}
            </div>}
          </>
        )}
      </div>

      <SystemDialog
        system={shownSystem}
        open={openSystem != null}
        onOpenChange={(o) => !o && setOpenKey(null)}
      />
    </div>
  );
}
