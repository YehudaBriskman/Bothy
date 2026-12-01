import { useCallback, useMemo, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { ChevronRight, HardDrive } from 'lucide-react';
import { motion } from 'framer-motion';
import { usePortal, healthOf } from '../lib/data';
import { dfReport } from '../lib/df';
import { riseIn } from '../lib/motion';
import { useMotionReduced } from '../lib/useMotionReduced';
import { groupByType, systemsOf, findSystem, volumeSize, systemDiskBytes, fmtBytes } from '../lib/systems';
import { TypeIcon } from '../lib/icons';
import { ServiceTable } from '../components/ServiceTable';
import { PortsTab } from '../components/PortsTab';
import { RoutesTab } from '../components/RoutesTab';
import { Tabs, TabGroup, TabPanel } from '../components/Tabs';
import { SystemName } from '../components/SystemName';
import type { Drift } from '../lib/config';
import './Detail.css';
import { Icon, IconBox } from '../components/ui/Icon';
import { buttonClass } from '../components/ui/Button';
import { NotFound, Skeleton, firstPoll } from '../components/states';

const KIND_LABEL: Record<'project' | 'stack' | 'infra', string> = {
  project: 'Project',
  stack: 'Stack service',
  infra: 'Infra',
};

export function ProjectDetail() {
  const { name = '' } = useParams();
  const { data, df: dfState } = usePortal();
  const reduce = useMotionReduced();

  // Which half of the Reachability panel is showing. Not persisted: it is a
  // view of one page, not a fact about the box.
  //
  // NULL MEANS "nobody has picked", which is not the same as "Routes". The
  // initial value was 'routes', and the tab strip only offers a tab that has
  // rows - so on a system with ports and no routes (postgres, redis, every
  // exporter) the selected half was one that did not exist, and the panel
  // rendered its header, a single "Ports 1" tab, and an empty box under it. The
  // choice is resolved below, once the two counts are known.
  const [reachPick, setReachPick] = useState<'routes' | 'ports' | null>(null);

  // WHETHER THE FILE IS AHEAD OF THE CONTAINER, reported up by the Name panel.
  //
  // The heading below is drawn from the container's label, so when somebody has
  // renamed this system and nothing has been recreated yet, the biggest word on
  // the page is the stale one. That is the honest thing to show - it IS what is
  // running - and it is also exactly where the correction belongs, so the panel
  // hands its comparison up rather than the page fetching the file a second time
  // and inventing a second opinion about it.
  //
  // STAMPED WITH THE SYSTEM IT IS ABOUT. React Router reuses this component when
  // only the `:name` param changes, so a bare piece of state would survive the
  // navigation and print one system's pending rename under another system's
  // title for as long as it took the new panel to answer. Carrying the name with
  // the answer makes that impossible rather than unlikely.
  const [drift, setDrift] = useState<{ for: string; drift: Drift | null } | null>(null);
  const onDrift = useCallback((d: Drift | null) => setDrift({ for: name, drift: d }), [name]);
  const pending = drift && drift.for === name ? drift.drift : null;

  // The system rollup owns title, kind, accent and volumes - derive it once so
  // the header, chips and data card all agree.
  // findSystem, not a `.find(s => s.key === name)`: the param is whatever was in
  // somebody's bookmark, and after a regroup that is an IDENTITY rather than a
  // display key. See findSystem() for why the fallback is the whole point.
  const system = useMemo(
    () => findSystem(systemsOf(data.nodes), name),
    [data.nodes, name],
  );
  const nodes = system?.nodes ?? [];

  const routerNames = new Set(nodes.filter((n) => n.route).map((n) => n.route!.router));
  const routers = data.routers.filter((r) => routerNames.has(r.name));
  // Matched on the system rollup, not on the raw param, and on IDENTITY as well
  // as display key. Filtering `p.group === name` meant this section came back
  // empty for any system reached by an old URL, and - before allPorts() started
  // honouring `dev.portal.group` - for any system assembled with that label.
  const ports = data.ports.filter(
    (p) => p.group === system?.key || (p.system != null && system?.identities.includes(p.system)),
  );
  const h = healthOf(nodes);

  // An explicit pick, but only while it still names a tab that is on screen -
  // this component is reused when only the `:name` param changes, so a choice
  // made on a routed system would otherwise follow the reader to one with ports
  // only and blank the panel again.
  const reach =
    reachPick && (reachPick === 'routes' ? routers.length : ports.length)
      ? reachPick
      : routers.length
        ? 'routes'
        : 'ports';

  const sections = useMemo(() => groupByType(nodes), [nodes]);

  // WHAT BOTHY CANNOT START, and the command that can.
  //
  // The action tier acts on CONTAINERS: a declared service whose container
  // exists is one POST away from running, and its row carries the control that
  // does it. A declared service with no container is a different thing entirely -
  // starting it means CREATING it, which is /containers/create, which the write
  // socket proxy refuses by holding CONTAINERS=0 so that a compromise of the
  // console cannot build a privileged container (apps/bothy/compose.socket-proxy.yml).
  //
  // So the page says so, and prints the command the project declared for itself.
  // The alternative shapes were both worse: a Start button that 403s teaches
  // people to distrust the buttons, and silence leaves the reader to work out
  // why some rows have a control and others do not.
  const declaredProject = useMemo(
    () => data.projects.find(
      (p) => p.key === system?.key || (system?.identities ?? []).includes(p.key),
    ),
    // `system` rather than its two fields: identities is a fresh array on every
    // poll, so listing it here would recompute this on every render anyway while
    // reading as though it did not.
    [data.projects, system],
  );
  // Only services this page cannot act on AND that are not already running. A
  // declared host process (a `just dev` harness) has no container either and
  // belongs here for the same reason: it is started by the same command.
  //
  // The `declared:` prefix is the id nodeOf() builds in lib/projects.ts - it is
  // what separates a declared service from a discovered container that happens
  // to be filed under the same system.
  const unstartable = nodes.filter(
    (n) => n.id.startsWith('declared:') && !n.container
      && n.status !== 'up' && n.status !== 'starting',
  );

  // Panels rise in; they never start invisible (lib/motion.ts riseIn, SYS-11).
  const rise = (i: number) => riseIn(i, reduce);

  // The first poll has not answered yet: discovery is in progress, which is
  // not the same thing as "not found" (design audit SYS-18). Shown as the
  // search Loader over the page's skeleton, never as a false 404.
  if (!system && firstPoll(data)) {
    return <div className="page detail"><Skeleton variant="detail" state="search" label="Discovering what is running…" /></div>;
  }
  if (!system) {
    return (
      <div className="page detail">
        <Link to="/" className="back-link"><Icon icon={ChevronRight} size="md" style={{ transform: 'rotate(180deg)' }} /> Systems</Link>
        <NotFound
          title="No such system"
          what="Nothing running here is grouped under"
          value={name}
          hint="It may have been stopped, or the name is misspelled."
          actions={<Link className={buttonClass({ variant: 'ghost' })} to="/">All systems</Link>}
        />
      </div>
    );
  }

  const accStyle = { ['--acc' as string]: `var(${system.accent})` } as React.CSSProperties;
  // The disk measurement arrives on its own cadence now (lib/df.ts), so this
  // page says where its sizes came from too - the same words the Overview's
  // panel uses, from the same function. It used to say " · sizes unavailable",
  // which covered "never asked", "asking", "it failed" and "it failed four
  // minutes after answering" with one phrase.
  const disk = dfReport(dfState, Date.now());
  const df = dfState.value;
  const totalBytes = systemDiskBytes(df, system);
  let panel = 0;

  return (
    <div className="page detail" style={accStyle}>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/">Systems</Link>
        <Icon icon={ChevronRight} size="sm" className="sep" />
        <span className="here">{system.title}</span>
      </nav>

      <motion.header className="detail-head" {...riseIn(-1, reduce)}>
        <div className="detail-head-meta">
          <h1>
            <span className="acc-bar" />
            {system.title}
            <span className={`kind-badge kind-${system.kind}`}>{KIND_LABEL[system.kind]}</span>
          </h1>
          <div className="detail-head-row">
            <span className="dim" style={{ fontSize: 'var(--fs-sm)' }}>
              {h.up}/{h.total} up · {ports.length} {ports.length === 1 ? 'port' : 'ports'} · {routers.length} {routers.length === 1 ? 'route' : 'routes'} · {system.volumes.length} {system.volumes.length === 1 ? 'volume' : 'volumes'}
            </span>
          </div>
          {/* One line, and only when it is true. The title above is what is
              RUNNING; this says what the file says instead, and points at the
              panel that explains it. No link and no button - the panel is on
              this page, and a second Apply affordance up here would be a second
              thing to keep honest. */}
          {pending && (
            <p className="detail-drift">
              Renamed to &ldquo;{pending.declared}&rdquo; in the compose file, and not yet applied -
              see Name, below.
            </p>
          )}
        </div>
      </motion.header>

      <div className="dgrid" style={{ marginTop: 'var(--sp-4)' }}>
        {/* The Health panel is DELETED. It restated, in a 156px panel, the
            "N/M up · N ports · N routes · N volumes" line already printed 60px
            above it in the header - the same numbers, one bar and a row of
            tags. A rollup that duplicates its own page subtitle is not a
            rollup, it is an echo. The header line IS the rollup. */}

        {/* Services - split into sections by type. */}
        <motion.section className="panel span-12" {...rise(panel++)}>
          <div className="panel-h">Services <span className="sub">{h.total}</span></div>
          <div className="panel-b">
            {/* The type + status filter bar is DELETED. It offered up to ten
                chips to filter a table whose median length on this box is 2
                rows and whose longest is 6 - the controls were bigger than the
                data they controlled, and every chip carried a count that was
                already visible as a row. Type is a SECTION heading below and
                status is a column; both are readable without filtering. The
                Services page keeps its filter bar, where 27 rows justify it. */}
            {sections.length === 0 ? (
              // With no filters left, empty means the system really has nothing
              // in it - so there is no "clear filters" escape hatch to offer.
              <div className="svc-empty">
                <p>No services discovered in this system.</p>
              </div>
            ) : (
              <div className="type-sections">
                {sections.map((sec) => (
                  <section className="type-section" key={sec.type}>
                    <div className="type-head">
                      <IconBox size="sm">{(g) => <TypeIcon type={sec.type} size={g} />}</IconBox>
                      <span className="type-label">{sec.label}</span>
                      <span className="type-cnt">{sec.nodes.length}</span>
                    </div>
                    {/* showGroup=false: every row on a system page would repeat
                        the same group the page is already titled with */}
                    <ServiceTable nodes={sec.nodes} showGroup={false} label={`${sec.label} services`} />
                  </section>
                ))}
              </div>
            )}
          </div>
        </motion.section>

        {/* Data - this system's volumes and their sizes */}
        {system.volumes.length > 0 && (
          <motion.section className="panel span-12" {...rise(panel++)}>
            <div className="panel-h">
              Data <span className="sub">{fmtBytes(totalBytes)} · {disk.provenance}</span>
            </div>
            <div className="panel-b panel-tbl">
              <div className="tbl-wrap scroll-shade">
                <table className="tbl as-cards vol-tbl">
                  <thead>
                    <tr>
                      <th>Volume</th>
                      <th>Mounted at</th>
                      <th className="num">Size</th>
                    </tr>
                  </thead>
                  <tbody>
                    {system.volumes.map((v) => {
                      const size = volumeSize(df, v.name);
                      return (
                        <tr key={v.name}>
                          <td className="vol-name"><IconBox size="sm">{(g) => <Icon icon={HardDrive} size={g} />}</IconBox><span className="mono">{v.name}</span></td>
                          <td className="mono dim" data-label="Mounted at">{v.destination || '-'}</td>
                          <td className="mono num" data-label="Size">{df ? fmtBytes(size) : '-'}</td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          </motion.section>
        )}

        {/* Reachability - routes and ports in ONE panel.
            They answer the same question ("how is this reached?") and were two
            stacked panels of identical shape, so the page asked you to scroll
            past one to discover whether the other existed. Same merge as the
            top-level Access page, same reasoning. */}
        {(routers.length > 0 || ports.length > 0) && (
          <motion.section className="panel span-12" {...rise(panel++)}>
            <div className="panel-h">
              Reachability <span className="sub">{routers.length + ports.length}</span>
            </div>
            {/* TabGroup: the tablist and its panels share one id prefix, so a
                page that has these tabs AND a dialog with tabs of the same
                names cannot end up with two elements carrying one id (CL-18). */}
            <div className="panel-b panel-tbl">
              <TabGroup>
              <Tabs
                label="How this system is reached"
                value={reach}
                onChange={(k) => setReachPick(k as 'routes' | 'ports')}
                tabs={[
                  ...(routers.length ? [{ key: 'routes', label: 'Routes', count: routers.length }] : []),
                  ...(ports.length ? [{ key: 'ports', label: 'Ports', count: ports.length }] : []),
                ]}
              />
              {/* compact: the panel header already scopes and counts these, so
                  the embedded tables drop their own search box and chips */}
              <TabPanel tabKey="routes" active={reach === 'routes' && routers.length > 0}>
                <RoutesTab routers={routers} nodes={nodes} compact />
              </TabPanel>
              <TabPanel tabKey="ports" active={reach === 'ports' && ports.length > 0}>
                <PortsTab ports={ports} query="" compact />
              </TabPanel>
              </TabGroup>
            </div>
          </motion.section>
        )}

        {/* Starting what has never been started - the honest half of #91.
            Only when there is something here BothyBox genuinely cannot start; a
            project whose containers all exist has nothing to read and gets no
            panel. */}
        {declaredProject?.start && unstartable.length > 0 && (
          <motion.section className="panel span-12" {...rise(panel++)}>
            <div className="panel-h">
              Starting this project
              <span className="sub">
                {unstartable.length} {unstartable.length === 1 ? 'service' : 'services'} BothyBox cannot start
              </span>
            </div>
            <div className="panel-b">
              <p className="start-why">
                {/* Mono, so a sentence that opens on a list of service names
                    reads as identifiers rather than as a lowercase mistake. */}
                <span className="mono">{unstartable.map((n) => n.name).join(', ')}</span>{' '}
                {unstartable.length === 1 ? 'has' : 'have'} no container for Docker to start - starting
                {unstartable.length === 1 ? ' it' : ' them'} means creating one, and BothyBox deliberately
                cannot create containers. The socket proxy behind Restart, Stop and Start is granted four
                container paths and nothing else, so a create never reaches the daemon even if this page
                asked for one.
              </p>
              <p className="start-run">Run this yourself:</p>
              {/* The declaration's own command, verbatim. Not composed here, and
                  not a form: `project.dev.yml` is the allowlist, and a project
                  opts in by declaring one. */}
              <code className="mono start-cmd">{declaredProject.start}</code>
              {declaredProject.root && (
                <p className="start-where">
                  in <span className="mono">{declaredProject.root}</span>, over Tailscale SSH.
                </p>
              )}
              {/* #91's own warning, and it is not theoretical: a clone in /tmp
                  ran `just up` once and ADOPTED this box's running stack, because
                  compose project names are global to the daemon. The directory is
                  half of what decides that name, which is why it is printed. */}
              <p className="start-warn">
                Compose project names are global to the daemon, so running this from a different checkout
                of the same repository can adopt and recreate containers that are already up. The path
                above is the one this project declared.
              </p>
            </div>
          </motion.section>
        )}

        {/* Name - the one field a form may change here, and the pending state
            that follows a change to it.
            LAST, on purpose. Renaming a system is done a handful of times in the
            life of the box, and Services and Reachability are why anybody opens
            this page; a settings block above them would put the rarest thing
            first. When it does matter - when the file is ahead of the container -
            the header carries a line saying so, which is where somebody
            confused by the title is already looking. */}
        <motion.section className="panel span-12" {...rise(panel++)}>
          <div className="panel-h">
            Name
            <span className="sub">{pending ? 'Written, not yet applied' : 'What BothyBox calls this system'}</span>
          </div>
          <div className="panel-b">
            {/* Keyed on the system, so a draft typed on one page does not follow
                the reader to another system's form when only the route param
                changes and React keeps the instance. */}
            <SystemName key={name} nodes={nodes} onDrift={onDrift} />
          </div>
        </motion.section>
      </div>
    </div>
  );
}
