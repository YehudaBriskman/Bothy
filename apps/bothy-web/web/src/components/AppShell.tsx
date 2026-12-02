import { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import { NavLink, useLocation } from 'react-router-dom';
import {
  LayoutDashboard, Gauge, FolderTree,
  Search,
} from 'lucide-react';
import { usePortal } from '../lib/data';
import { RouteFade } from './RouteFade';
import { freshnessOf } from '../lib/freshness';
import { usePageScrolled, useScrollProgress, useScrollRestoration, useScrollShades } from '../lib/scroll';
import { Tooltip } from './Tooltip';
import { ThemeMenu } from './ThemeMenu';
import { Brand } from './Brand';
import { CommandPalette } from './CommandPalette';
import { UserMenu } from './UserMenu';
import { NotificationBell } from './notices/NotificationBell';
import { AttentionProvider } from '../lib/attention';
import { UpdateBanner } from './UpdateBanner';
import { UpdateActivityDock } from './UpdateActivity';
import { Icon as SizedIcon } from './ui/Icon';
import { Loader } from './ui/Loader';

// Three destinations, and they are three DATASETS rather than three views.
// Services, Access and Topology used to hold three of the five slots between
// them while rendering one dataset - the merged node list - which mis-stated
// what the box contains; they are now four entries in the Control sidebar. Files
// keeps its own slot because it genuinely is a different dataset with a
// different mental model: it reads and writes the box's own trees, which is a
// different job from watching containers.
const NAV = [
  { to: '/', label: 'Overview', Icon: LayoutDashboard, end: true },
  { to: '/control', label: 'Control', Icon: Gauge, end: false },
  { to: '/files', label: 'Files', Icon: FolderTree, end: false },
];

const NARROW = '(max-width: 1080px)';
const subscribeNarrow = (cb: () => void) => {
  const mq = window.matchMedia(NARROW);
  mq.addEventListener('change', cb);
  return () => mq.removeEventListener('change', cb);
};

export function AppShell() {
  const iconsOnly = useSyncExternalStore(subscribeNarrow, () => window.matchMedia(NARROW).matches, () => false);
  const { data, refresh } = usePortal();
  const loc = useLocation();
  const fresh = freshnessOf(data);

  // Mounted once, for the whole app: a new page starts at the top and Back
  // returns you where you were; every `.scroll-shade` container gets inner
  // shadows on the edge it can still travel towards; the left rail tracks how
  // far down the page you are; the sticky chrome shades only once the page has
  // scrolled under it. See lib/scroll.ts.
  useScrollRestoration();
  useScrollShades();
  usePageScrolled();
  const progress = useScrollProgress();
  const [paletteOpen, setPaletteOpen] = useState(false);
  // Giving focus back when the palette closes is ui/Dialog's job now, as it is
  // for every other modal - it captures the opener itself.

  // The `spin` state went with the refresh BUTTON: it existed to spin that
  // icon for 700ms so a click had visible feedback. `r` needs none - the numbers
  // change, which is the feedback.
  const doRefresh = useCallback(() => { refresh(); }, [refresh]);

  const openPalette = () => setPaletteOpen(true);
  const closePalette = () => setPaletteOpen(false);

  // ⌘K / Ctrl-K and "/" open the palette; "r" refreshes. The `typing` guard is
  // what keeps "r" from being unpressable inside the palette's own input.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.key === 'k' || e.key === 'K') && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        paletteOpen ? closePalette() : openPalette();
        return;
      }
      // `isContentEditable` is not decoration. A tagName test alone was right
      // for exactly as long as every text surface in the app was a <textarea>;
      // BothyFiles' editor is a CodeMirror instance, whose writable element is
      // `<div class="cm-content" contenteditable>`, and a tagName test says DIV.
      // The bug that produces is not subtle: typing `/` opens the command
      // palette and typing `r` refreshes the dashboard, in the middle of a word.
      // The `.cm-editor` clause covers the read-only view too, where the content
      // is deliberately NOT contenteditable but the keys still belong to it.
      const el = e.target instanceof HTMLElement ? e.target : null;
      const inEditor = !!el && (el.isContentEditable || !!el.closest('.cm-editor'));
      const typing = !!el && (/^(input|textarea|select)$/i.test(el.tagName) || inEditor);
      if (typing) {
        // Escape hands a plain form field back to the page. NOT the code editor:
        // there Escape already closes the find panel and collapses multiple
        // cursors, and blurring on top of that would throw the caret away every
        // time someone shuts a search.
        if (e.key === 'Escape' && !inEditor) el.blur();
        return;
      }
      if (e.key === '/') { e.preventDefault(); openPalette(); }
      else if (e.key === 'r') doRefresh();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  });

  const isMac = typeof navigator !== 'undefined' && /mac/i.test(navigator.platform);

  return (
    <AttentionProvider>
    <div className="shell">
      <div className="bg" aria-hidden="true">
        <span className="grid-lines" />
      </div>

      {/* How far down the page you are. Scaled rather than resized, and hidden
          outright when the page is too short to scroll. */}
      <div className="scroll-rail" aria-hidden="true" hidden={progress === 0}>
        <span className="scroll-rail-fill" style={{ transform: `scaleY(${progress})` }} />
      </div>

      {/* Skip link - one Tab press to content, past the ten stops in this bar.
          It matters again now that Control has a nav of its own inside the page.

          THE onClick IS THE WHOLE THING, and without it this link had never
          worked. The app is a <HashRouter>, so the fragment IS the route:
          following `#content` sets location.hash to "content", react-router
          normalises that to the path "/content", and the skip link - the app's
          first tab stop, the one control an assistive-technology user reaches
          first - navigated to the not-found page. It cannot be `href="#/…"`
          either, because that is a route and not an element. So the href stays
          as the honest statement of intent for anything reading the markup, and
          the default is prevented and the target focused directly. `main` needs
          tabIndex={-1} to be focusable at all; focusing rather than only
          scrolling is what actually moves the keyboard into the page. */}
      <a
        href="#content"
        className="skip-link"
        onClick={(e) => {
          e.preventDefault();
          const el = document.getElementById('content');
          el?.focus();
          el?.scrollIntoView();
        }}
      >
        Skip to content
      </a>

      <header className="topbar">
        <NavLink to="/" className="brand" end aria-label="BothyBox - overview">
          <Brand />
        </NavLink>

        {/* scroll-shade drives the horizontal edge fades when the row overflows.
            On touch, where neither hover nor focus-visible fires, the icon's
            accessible name is the label and the page title says where you are. */}
        <nav className="nav scroll-shade" aria-label="Primary">
          {NAV.map(({ to, label, Icon, end }) => {
            const link = (
              <NavLink
                key={to}
                to={to}
                end={end}
                className={({ isActive }) => `nav-item ${isActive ? 'on' : ''}`}
              >
                <SizedIcon icon={Icon} size="md" />
                <span className="nav-label">{label}</span>
              </NavLink>
            );
            // Icons only below 1080px: the label is visually hidden (still the
            // link's name) and floats in a Tooltip on hover and focus, instead
            // of reopening inside the row and shoving its neighbour (SYS-10).
            return iconsOnly ? <Tooltip key={to} label={label}>{link}</Tooltip> : link;
          })}
        </nav>

        <span className="topbar-spacer" />

        <Tooltip label={fresh.text}>
          <div className={`pill ${fresh.kind} topbar-pill`}>
            {/* Keyed on the state: a change re-mounts the dot and its ring
                pulses three times, then stops (SH-11). */}
            <span className="pulse" key={fresh.kind} />
            <span className="pill-short">{fresh.short}</span>
            {/* The poll failed and is retrying (lib/api.ts backs off, it never
                gives up): that is something in progress, so the connect orb
                sits beside the word. Silent - the tooltip and the word say it,
                and a live region in the top bar would talk every 10 seconds. */}
            {(fresh.kind === 'stale' || fresh.kind === 'down') && (
              <Loader state="connect" size="sm" label="retrying" labelHidden announce={false} className="pill-orb" />
            )}
          </div>
        </Tooltip>

        <button className="topbar-search" onClick={openPalette} aria-label="Search (Ctrl K)" aria-haspopup="dialog">
          <SizedIcon icon={Search} size="md" className="search-ico" />
          <span className="search-label">Search…</span>
          <span className="kbd">{isMac ? '⌘' : 'Ctrl '}K</span>
        </button>

        {/* THE REFRESH BUTTON IS GONE (2026-08-18). The page polls every 10s and
            refreshes on focus, so the button re-fetched data that was already
            about to arrive - a control whose honest label is "wait less". The
            keyboard `r` is kept for the one case the poll cannot cover: you just
            changed something outside the browser and want to see it now. */}
        {/* Every notice on the box, on every page (lib/attention.tsx). */}
        <NotificationBell />
        <ThemeMenu />
        {/* Last in the right cluster, and the only entry point to /settings -
            which is why it is not a nav slot. */}
        <UserMenu />
      </header>

      {/* The page transition: a cross-fade keyed on the SECTION, not on the
          path (components/RouteFade.tsx, SYS-8). The next page mounts at once
          and fades in over the leaving one; nothing waits for an exit.

          Keying on the full pathname re-mounted everything under <main> on every
          navigation, and once Control had a sidebar in there that meant the
          "persistent" nav faded out and back in on each of its own links. The
          section shell runs the same fade around its own body, so moving within
          Control still animates the part that changed. */}
      <RouteFade as="main" id="content" className="content" routeKey={loc.pathname.split('/')[1] ?? ''} />

      <CommandPalette open={paletteOpen} onClose={closePalette} />
      {/* "BothyBox updated - reload": the served build is no longer this tab's. */}
      <UpdateBanner />
      {/* WHAT THE BOX IS DOING, ON EVERY PAGE. A round indicator in the corner
          while an update job is being followed, which opens to the step it is on
          - the same store and the same words as the rail down the side of
          Settings > Updates (components/UpdateActivity.tsx).

          IT IS HERE AND NOWHERE ELSE, and that is the whole reason it exists:
          this is the only mount point in the app that survives a route change.
          RouteFade keeps two <main>s alive for ~120ms per navigation, so a live
          thing inside a page is duplicated and then unmounted every time you
          move - which is how the activity card came to stop existing the moment
          you left the page that started the job.

          It renders nothing at all when no job is being followed, and the store
          behind it makes no request until something tells it to follow one. */}
      <UpdateActivityDock />
    </div>
    </AttentionProvider>
  );
}
