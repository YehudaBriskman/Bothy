// Make a theme without leaving the box.
//
// WHAT THIS IS, MECHANICALLY: a form over a token map, a live preview, and a
// writer that produces a .css file in apps/bothy-web/data/themes. Nothing
// here is a new storage format or a new write path - it composes two things
// that already exist. The file it writes is the same file you would have
// written by hand, and data/themes/README.md documents that format for people
// who would rather use an editor they already have.
//
// THE PREVIEW IS THE POINT. Picking colours from hex values in a form is
// guessing; the whole reason this page exists rather than a link to the file is
// that you can see the result while you choose. So the draft is applied to the
// document as you type - not to a swatch in the corner - and reverted when you
// leave. What you are looking at IS the theme.
//
// THE CONTRACT WARNS, IT DOES NOT REFUSE. BothyBox's own themes are held to the
// accent-vs-status separation and the contrast floors by a check that fails the
// build. A theme you made on your own box is yours: the same rules run, live,
// and say exactly what is wrong and why - and then you save it anyway if you
// want to. The rules exist to stop you making a mistake by accident, not to
// stop you making a decision.

import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { AlertTriangle, ArrowLeft, Check, Code2, Save, Trash2 } from 'lucide-react';
import { evaluateTheme, type Finding } from '../lib/contract';
import {
  activeValues, fromCss, GROUPS, isSimpleColour, requiredNames, slugify, toCss,
  type Draft,
} from '../lib/themeDraft';
import { THEME_DIR_HOST } from '../lib/customThemes';
import { deleteFile, isAuthError, readFile, writeFile } from '../lib/files';
import { hasRole } from '../lib/me';
import { useMe } from '../components/UserMenu';
import { useTheme } from '../lib/theme';
import { CodeBoundary } from '../components/CodeBoundary';
import type { CodeHandle } from './files/CodeSurface';
// The five --hl-* syntax tokens, which used to live in the Files shell. The pane
// below is the second surface in the app that renders code, and it is on a route
// that must not load that shell - see src/hl.css.
import '../hl.css';
import './ThemeEditor.css';
import { Button, buttonClass } from '../components/ui/Button';
import { Icon } from '../components/ui/Icon';
import { Loader } from '../components/ui/Loader';
import { ErrState, NeedsRole } from '../components/states';

const ROOT = 'stacks';
const dirOf = (id: string) => `${THEME_DIR_HOST}${id}.css`;

// The same CodeMirror surface the Files editor mounts, behind the same one line.
// This page is imported EAGERLY by App.tsx - it is a Settings route, not a lazy
// one - so a static import here would put 332 kB of editor in the entry chunk
// and charge it to everyone who opens the portal. `npm run build` printing
// CodeSurface-*.js as its own chunk is the check that it stayed out.
const CodeSurface = lazy(() => import('./files/CodeSurface'));

// The surface computes a cursor/selection stat on every transaction because the
// Files editor's status strip reads one. There is no strip here and no room for
// one beside the form, so this is where that fact is dropped. A module-level
// no-op rather than an inline arrow: the surface holds callbacks in a ref, and
// one that never changes identity is one less thing to reason about.
const NO_STAT = () => {};

// ── ST-2: an unsaved palette survives a navigation ───────────────────────────
//
// Leaving the editor threw the draft away without a word, and building a
// palette is twenty minutes of work - one mistaken click on the breadcrumb and
// it was gone. The brand's answer to a slip is an undo rather than a
// confirmation ("are you sure you want to leave?" on every navigation trains
// people to click through it), so the draft is KEPT and offered back.
//
// sessionStorage, not local: the draft belongs to this tab and this sitting.
// Keyed by the route id, so the new-theme draft and an edit of `deep-ocean` do
// not overwrite each other, and cleared the moment it has been saved or
// deliberately dropped.
const DRAFT_KEY = 'bothy-theme-draft-v1';

function draftKey(editing: string | null) {
  return `${DRAFT_KEY}:${editing ?? 'new'}`;
}

function readDraft(editing: string | null): Draft | null {
  try {
    const raw = sessionStorage.getItem(draftKey(editing));
    if (!raw) return null;
    const d = JSON.parse(raw) as Draft;
    // Shape-checked rather than trusted: this is storage a person can edit, and
    // a draft missing `tokens` would take the preview effect down with it.
    return d && typeof d === 'object' && d.tokens && typeof d.tokens === 'object' ? d : null;
  } catch { return null; }
}

function writeDraft(editing: string | null, d: Draft | null) {
  try {
    if (d) sessionStorage.setItem(draftKey(editing), JSON.stringify(d));
    else sessionStorage.removeItem(draftKey(editing));
  } catch { /* private mode: the draft is simply not kept */ }
}

export function ThemeEditor() {
  const { id: routeId } = useParams<{ id: string }>();
  const nav = useNavigate();
  const { me } = useMe();
  const { setSelection, rescan } = useTheme();
  const editing = routeId && routeId !== 'new' ? routeId : null;

  const names = useMemo(() => requiredNames(), []);
  const [draft, setDraft] = useState<Draft | null>(null);
  // The draft found in storage for this route, if it is not what the file says.
  const [kept, setKept] = useState<Draft | null>(null);
  const [baseMtime, setBaseMtime] = useState<number | undefined>();
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<{ tone: 'ok' | 'bad' | 'info'; text: string } | null>(null);
  const [showCss, setShowCss] = useState(false);

  // ── the raw-CSS pane's text ───────────────────────────────────────────────
  //
  // Null means "show the file derived from the form". A string means somebody is
  // typing in the pane and THAT text is what the pane shows, whatever toCss()
  // would have produced from the draft it parsed into.
  //
  // WHY THAT IS NEEDED, and what breaks without it. `css` below is derived:
  // toCss(draft). The pane parses what you type straight back into the draft, so
  // one keystroke runs the whole loop -
  //     keystroke -> fromCss -> setDraft -> toCss -> back into the pane
  // - and `toCss(fromCss(x))` is not x. It re-aligns the value column, re-emits
  // the group headings, drops any comment you wrote, and throws away a
  // declaration that has no `;` yet, which is every declaration halfway through
  // being typed.
  //
  // In a <textarea> that cost a caret jump to the end. In CodeMirror it is
  // worse: the surface REPLACES its whole document whenever an incoming `value`
  // differs from the last one it emitted (CodeSurface.tsx, the `[value]`
  // effect), so the half-typed line would disappear and the caret would land at
  // offset 0 - on every keystroke that normalises anything. That is an editor
  // that eats what you type.
  //
  // So while the pane is being typed in it owns its own text, the surface only
  // ever sees back exactly what it emitted, and its `[value]` effect stays
  // asleep. The parse still runs, so the form fields and the live preview follow
  // along keystroke by keystroke. This drops back to null - and the pane
  // re-derives - the moment the draft changes from anywhere ELSE, which is a
  // finite list: `set`, `setToken`, the load effect, and closing the pane. The
  // reset is written at each of those rather than inferred from a diff, because
  // "did this draft come from the pane" is not a question a diff can answer.
  const [typedCss, setTypedCss] = useState<string | null>(null);
  // A failed chunk load pins the pane to the plain textarea for the rest of the
  // session rather than re-attempting the import on every render.
  const [cssPlain, setCssPlain] = useState(false);

  const mayWrite = hasRole(me, 'editor');

  // ST-14: "touched" so an empty field is not scolded before it has been
  // filled in once. Save sets it, which is how a straight-to-Save attempt gets
  // the message.
  const nameRef = useRef<HTMLInputElement>(null);
  const [nameTouched, setNameTouched] = useState(false);
  const nameBad = nameTouched && !(draft?.id || slugify(draft?.name ?? ''));

  // ── load ──────────────────────────────────────────────────────────────────
  useEffect(() => {
    let alive = true;
    if (!editing) {
      // A new theme starts from what is currently on screen. Seeding from a
      // fixed palette would put you on BothyBox Dark while the page showed
      // something else, and the first thing you would do is undo that.
      setTypedCss(null);
      const back = readDraft(null);
      setDraft(back ?? {
        id: '', name: '', note: '', tokens: activeValues(names),
        appearance: document.documentElement.getAttribute('data-theme') === 'light'
          ? 'light' : 'dark',
      });
      setKept(null);
      return;
    }
    // ST-1: the draft is dropped BEFORE the read, not left standing until one
    // succeeds. Without this, navigating from a theme to an id that does not
    // exist kept the previous theme's tokens on screen under the heading
    // "Editing does-not-exist", with Save and Delete live over a file that was
    // never opened. `notice` is cleared with it, or the last read's error
    // outlives the read that replaced it.
    setDraft(null);
    setNotice(null);
    readFile(ROOT, dirOf(editing))
      .then((f) => {
        if (!alive) return;
        setTypedCss(null);
        const fromFile = fromCss(editing, f.content);
        setDraft(fromFile);
        // ST-2: offered, never applied behind your back. The file is what the
        // page shows; the draft is a button that says there is another version
        // of this, and what it was.
        const back = readDraft(editing);
        setKept(back && JSON.stringify(back) !== JSON.stringify(fromFile) ? back : null);
        // Carried so the save can send it back as baseMtime. Without it, two
        // tabs editing the same theme would silently overwrite each other -
        // the conflict check is the reason the write path is worth using.
        setBaseMtime(f.mtime);
      })
      .catch((e) => {
        if (!alive) return;
        setDraft(null);
        setNotice({
          tone: 'bad',
          text: isAuthError(e) ? 'Your session expired. Sign in and reload.'
            : `Could not open ${dirOf(editing)} — ${e instanceof Error ? e.message : 'unknown error'}`,
        });
      });
    return () => { alive = false; };
  }, [editing, names]);

  // ST-2: the draft is written as it changes, so leaving the page - by the
  // breadcrumb, the back button, a link in the top bar - does not throw it
  // away. A `null` draft is the moment before the file has loaded, which is
  // not a draft and must not overwrite one.
  useEffect(() => {
    if (draft) writeDraft(editing, draft);
  }, [draft, editing]);

  // ── live preview ──────────────────────────────────────────────────────────
  //
  // Applied to the document element as inline custom properties, which beat any
  // stylesheet, so the whole app repaints as you drag a colour. Torn down on
  // unmount - and the teardown removes exactly the properties this page set,
  // rather than clearing style, because the shell sets its own (pane widths)
  // and wiping those would be a different bug.
  const applied = useRef<string[]>([]);
  useEffect(() => {
    if (!draft) return;
    const el = document.documentElement;
    for (const p of applied.current) el.style.removeProperty(p);
    const now: string[] = [];
    for (const [k, v] of Object.entries(draft.tokens)) {
      if (!v) continue;
      el.style.setProperty(k, v);
      now.push(k);
    }
    applied.current = now;
  }, [draft]);

  useEffect(() => () => {
    const el = document.documentElement;
    for (const p of applied.current) el.style.removeProperty(p);
    applied.current = [];
  }, []);

  // ── the contract, live ────────────────────────────────────────────────────
  const findings: Finding[] = useMemo(() => {
    if (!draft) return [];
    return evaluateTheme(draft.tokens, draft.appearance, { required: names });
  }, [draft, names]);
  const problems = findings.filter((f) => f.level === 'fail');

  const css = useMemo(() => (draft ? toCss(
    { ...draft, id: draft.id || slugify(draft.name) || 'untitled' }, names,
  ) : ''), [draft, names]);

  // Both of these are "the draft changed from the FORM", which is precisely the
  // case the CSS pane must re-derive for: what it is showing no longer describes
  // the theme. See `typedCss` above.
  const set = useCallback((patch: Partial<Draft>) => {
    setDraft((d) => (d ? { ...d, ...patch } : d));
    setTypedCss(null);
    setNotice(null);
  }, []);
  const setToken = useCallback((k: string, v: string) => {
    setDraft((d) => (d ? { ...d, tokens: { ...d.tokens, [k]: v } } : d));
    setTypedCss(null);
    setNotice(null);
  }, []);

  // ── save ──────────────────────────────────────────────────────────────────
  const save = async () => {
    if (!draft || busy) return;
    const id = draft.id || slugify(draft.name);
    if (!id) {
      // ST-14: the field, not a notice at the top of the page. Focus goes to
      // the thing that has to change.
      setNameTouched(true);
      nameRef.current?.focus();
      return;
    }
    setBusy(true);
    setNotice(null);
    const out = await writeFile(
      ROOT, dirOf(id), toCss({ ...draft, id }, names),
      `theme: ${draft.name || id}`, baseMtime,
    );
    setBusy(false);
    switch (out.kind) {
      case 'saved':
        writeDraft(editing, null);
        setKept(null);
        setBaseMtime(out.res.mtime);
        // Selecting it is the confirmation that it worked: the page you are
        // looking at is now painted by the FILE rather than by the preview.
        // A reload is what re-lists the directory, so the picker catches up.
        setSelection(id);
        setNotice({
          tone: 'ok',
          text: `Saved to ${dirOf(id)}. It is your active theme now; reload to see it in the picker.`,
        });
        if (!editing) nav(`/settings/theme/${id}`, { replace: true });
        break;
      case 'conflict':
        setNotice({
          tone: 'bad',
          text: 'The file changed on disk since this page opened it. Reload to pick up that version - saving now would discard it.',
        });
        break;
      case 'auth':
        setNotice({ tone: 'bad', text: 'Your session expired. Sign in and try again.' });
        break;
      default:
        setNotice({ tone: 'bad', text: out.message });
    }
  };

  // ── delete ────────────────────────────────────────────────────────────────
  //
  // ACT, THEN OFFER THE UNDO (ST-15, decision 7). This used to raise a native
  // confirm() - a modal the app cannot style, cannot place and cannot make
  // keyboard-consistent - to guard an action that is recoverable twice over:
  // the service snapshots the outgoing bytes, and the editor is holding the
  // whole file in `css` as it deletes it. A confirmation is what you owe
  // someone when you cannot give them the thing back; here we can, so
  // Appearance is handed the bytes and shows "Deleted X - Undo".
  const remove = async () => {
    if (!editing || busy) return;
    setBusy(true);
    const out = await deleteFile(ROOT, dirOf(editing), baseMtime);
    setBusy(false);
    if (out.kind === 'saved') {
      // Off this theme before it stops existing. Leaving the selection pointing
      // at a deleted file is survivable - resolveSelection falls back - but the
      // picker would show it selected until the next reload, which reads as the
      // delete not having worked.
      setSelection('bothy-dark');
      rescan();
      nav('/settings/appearance', { state: { deleted: { id: editing, name: draft?.name || editing, css } } });
      return;
    }
    setNotice({
      tone: 'bad',
      text: out.kind === 'auth' ? 'Your session expired. Sign in and try again.'
        : 'message' in out ? out.message : 'The delete was refused.',
    });
  };

  if (!draft) {
    return (
      <div className="page theme-editor">
        <div className="page-head"><div><h1>Theme</h1></div></div>
        {/* The shared error state, with a way out (SYS-18). This used to be a
            bare sentence: a page whose only content was "Could not open X" and
            no link anywhere - the reader's only exit was the browser's back
            button, on a route they may have arrived at directly. */}
        {notice ? (
          <ErrState
            title="Could not open that theme"
            body={notice.text}
            actions={<Link className={buttonClass({ variant: 'ghost' })} to="/settings/appearance">Back to Appearance</Link>}
          />
        ) : <Loader state="load" size="lg" label="Reading the theme…" />}
      </div>
    );
  }

  const id = draft.id || slugify(draft.name);

  return (
    <div className="page theme-editor">
      <div className="page-head">
        <div>
          <button type="button" className="te-back" onClick={() => nav('/settings/appearance')}>
            <Icon icon={ArrowLeft} size="sm" /> Settings
          </button>
          <h1>{editing ? `Editing ${draft.name || editing}` : 'New theme'}</h1>
          <p className="page-sub">
            Every change is live on this page. Nothing is written until you save.
          </p>
        </div>
        <div className="te-actions">
          {/* Closing the pane drops what was typed in it, so reopening starts from
              the canonical file again. The buffer exists to stop the surface
              fighting a caret mid-word; it is not a second draft. */}
          <Button onClick={() => { setShowCss((v) => !v); setTypedCss(null); }}>
            <Icon icon={Code2} size="md" /> {showCss ? 'Hide' : 'Show'} CSS
          </Button>
          {editing && (
            <Button variant="danger" disabled={!mayWrite || busy}
              onClick={remove}>
              <Icon icon={Trash2} size="md" /> Delete
            </Button>
          )}
          <Button variant="primary" onClick={save} disabled={!mayWrite || busy}>
            <Icon icon={Save} size="md" /> {busy ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </div>

      {/* Role first, because it changes what the rest of the page can do. Absent
          rather than a disabled button with no explanation. */}
      {!mayWrite && (
        <NeedsRole
          title="You can build and preview a theme here, but not save it."
          what="Writing a theme file"
          role="editor"
          detail="Everything below still works - the preview is live - you just cannot write the file."
        />
      )}

      {kept && (
        <p className="te-note te-info" role="status">
          <Icon icon={AlertTriangle} size="md" />
          <span>
            There is an unsaved version of this theme from earlier in this tab.
          </span>
          <span className="te-note-acts">
            <Button size="sm" onClick={() => { setTypedCss(null); setDraft(kept); setKept(null); }}>Restore it</Button>
            <Button variant="ghost" size="sm" onClick={() => { writeDraft(editing, null); setKept(null); }}>Discard it</Button>
          </span>
        </p>
      )}

      {notice && (
        <p className={`te-note te-${notice.tone}`}>
          {notice.tone === 'ok' ? <Icon icon={Check} size="md" /> : <Icon icon={AlertTriangle} size="md" />}
          <span>{notice.text}</span>
        </p>
      )}

      <section className="panel">
        <h2 className="panel-h">Identity</h2>
        <div className="panel-b te-identity">
          {/* ST-14: named BEFORE Save, not after. A theme with no name cannot
              be written (the id is derived from it), and the only place that
              was said was a red notice at the top of the page after a save you
              had already committed to - by which point you had filled in a
              palette. The field says it on blur, and Save focuses it. */}
          <label className="te-field">
            <span>Name</span>
            <input
              ref={nameRef}
              type="text" value={draft.name} placeholder="Deep Ocean"
              aria-invalid={nameBad || undefined}
              aria-describedby={nameBad ? 'te-name-why' : undefined}
              onChange={(e) => { set({ name: e.target.value }); setNameTouched(false); }}
              onBlur={() => setNameTouched(true)}
            />
            {nameBad && <small id="te-name-why" className="te-bad-hint">A theme needs a name - it is what the file is called.</small>}
          </label>
          <label className="te-field">
            <span>File</span>
            <input
              type="text" value={id} placeholder="deep-ocean"
              // The id is the filename AND a CSS selector, so it is normalised
              // as you type rather than validated on save - being told "that
              // name is invalid" after filling in a whole palette is the worst
              // possible moment to learn it.
              onChange={(e) => set({ id: slugify(e.target.value) })}
              disabled={!!editing}
            />
            <small>{dirOf(id || 'untitled')}</small>
          </label>
          <label className="te-field">
            <span>Appearance</span>
            <select
              value={draft.appearance}
              onChange={(e) => set({ appearance: e.target.value as 'dark' | 'light' })}
            >
              <option value="dark">Dark</option>
              <option value="light">Light</option>
            </select>
            <small>Decides which base palette loads first, and the contrast rules applied below.</small>
          </label>
          <label className="te-field te-wide">
            <span>Note</span>
            <input
              type="text" value={draft.note} placeholder="One line, shown under the name in the picker."
              onChange={(e) => set({ note: e.target.value })}
            />
          </label>
        </div>
      </section>

      <Report findings={findings} problems={problems.length} />

      {showCss && (
        <section className="panel">
          <h2 className="panel-h">The file</h2>
          <div className="panel-b">
            <p className="set-note">
              This is exactly what gets written. Editing it here re-reads the tokens,
              so the form and the file cannot disagree.
            </p>
            <CssPane
              value={typedCss ?? css}
              plain={cssPlain}
              onFail={() => {
                setCssPlain(true);
                setNotice({
                  tone: 'info',
                  text: 'The code editor could not be loaded, so this is a plain text box. '
                    + 'Everything else on the page is unaffected; a reload usually fixes it.',
                });
              }}
              onChange={(next) => {
                setTypedCss(next);
                const parsed = fromCss(id || 'untitled', next);
                setDraft((d) => (d ? { ...d, ...parsed, id: d.id } : d));
              }}
            />
          </div>
        </section>
      )}

      {GROUPS.map((g) => (
        <section className="panel" key={g.title}>
          <h2 className="panel-h">{g.title}</h2>
          <div className="panel-b">
            <p className="set-note">{g.note}</p>
            <div className="te-grid">
              {g.tokens.filter((t) => names.includes(t)).map((t) => (
                <TokenField
                  key={t}
                  name={t}
                  value={draft.tokens[t] ?? ''}
                  bad={problems.some((p) => p.id.includes(t.replace(/^--/, '')))}
                  onChange={(v) => setToken(t, v)}
                />
              ))}
            </div>
          </div>
        </section>
      ))}
    </div>
  );
}

// ── the raw file, in the editor the Files window uses ────────────────────────
//
// The one place in this app where somebody types CODE rather than a value, and
// it was the only code-shaped input still on a bare <textarea>. What it gains is
// behaviour, not decoration: line numbers, a caret model that can hold more than
// one range, an undo stack, bracket matching and a find panel over a file whose
// interesting lines all look alike (`--st-up-fg: #4ade80;` forty times).
//
// `lang="css"` is a real answer, not a placeholder: cmlang.ts builds its
// language out of the RULES table in highlight.tsx, which has a `css` entry, so
// property names, hex values, at-rules and comments are all tagged. The colours
// those tags resolve to are the five --hl-* properties, imported at the top of
// this file.
function CssPane({ value, plain, onChange, onFail }: {
  value: string;
  plain: boolean;
  onChange: (next: string) => void;
  onFail: () => void;
}) {
  // The surface publishes focus/find/goto through this. Nothing on this page
  // drives it - the find panel is opened from inside the editor by its own
  // keymap - but the prop has no default, and a ref that is never read is
  // cheaper than a component that has to explain a missing one.
  const handle = useRef<CodeHandle | null>(null);

  // Also the Suspense fallback, so the chunk arriving swaps a working text box
  // for a working editor rather than a spinner for anything.
  const fallback = (
    <>
      <label className="sr-only" htmlFor="te-css">The theme file, as CSS</label>
      <textarea
        id="te-css"
        className="te-css mono"
        value={value}
        spellCheck={false}
        onChange={(e) => onChange(e.target.value)}
      />
    </>
  );

  if (plain) return fallback;

  return (
    <div className="te-code">
      <CodeBoundary fallback={fallback} onFail={onFail}>
        <Suspense fallback={fallback}>
          <CodeSurface
            value={value}
            lang="css"
            editable
            onChange={onChange}
            onStat={NO_STAT}
            handleRef={handle}
            // Read by EditorView.contentAttributes as the aria-label on the
            // contenteditable, which is the only name a screen reader gets for
            // it - the <h2> above is not associated with it by anything.
            label="The theme file, as CSS - editable"
          />
        </Suspense>
      </CodeBoundary>
    </div>
  );
}

/** One token. A colour well only when the value is a plain hex - a gradient, an
 *  rgba() or a shadow recipe would be silently destroyed by a colour input,
 *  which rewrites whatever it is given as #rrggbb. */
function TokenField({ name, value, bad, onChange }: {
  name: string; value: string; bad: boolean; onChange: (v: string) => void;
}) {
  const simple = isSimpleColour(value);
  return (
    <div className={`te-token ${bad ? 'is-bad' : ''}`}>
      <label className="te-token-name mono" htmlFor={`tok${name}`}>{name}</label>
      <div className="te-token-row">
        {simple && (
          <input
            type="color" value={value} aria-label={`${name} colour`}
            onChange={(e) => onChange(e.target.value)}
          />
        )}
        <input
          id={`tok${name}`}
          type="text" className="mono" value={value} spellCheck={false}
          onChange={(e) => onChange(e.target.value)}
        />
      </div>
    </div>
  );
}

/** The contract's verdict, live. Failures first and expanded; the passes are
 *  collapsed behind a count, because a wall of green is how a report stops being
 *  read - and the failures are the only rows anyone acts on. */
function Report({ findings, problems }: { findings: Finding[]; problems: number }) {
  const [all, setAll] = useState(false);
  const fails = findings.filter((f) => f.level === 'fail');
  const allows = findings.filter((f) => f.level === 'allow');
  const passes = findings.filter((f) => f.level === 'pass');

  return (
    <section className="panel">
      <h2 className="panel-h">
        Contrast and collisions
        <span className={`te-badge ${problems ? 'is-bad' : 'is-ok'}`}>
          {problems ? `${problems} to look at` : 'all clear'}
        </span>
      </h2>
      <div className="panel-b">
        <p className="set-note">
          The same rules BothyBox holds its own themes to, run against yours as you type.
          They are advice here, not a gate — you can save a theme that breaks them.
        </p>
        {fails.map((f) => (
          <div className="te-finding is-fail" key={f.id}>
            <Icon icon={AlertTriangle} size="sm" />
            <span><b>{f.label}</b> {f.detail}</span>
          </div>
        ))}
        {allows.map((f) => (
          <div className="te-finding is-allow" key={f.id}>
            <span><b>{f.label}</b> — {f.detail}</span>
          </div>
        ))}
        {passes.length > 0 && (
          <>
            <button type="button" className="te-more" onClick={() => setAll((v) => !v)}>
              {all ? 'Hide' : `Show ${passes.length}`} passing checks
            </button>
            {all && passes.map((f) => (
              <div className="te-finding is-pass" key={f.id}>
                <Icon icon={Check} size="sm" />
                <span><b>{f.label}</b> {f.detail}</span>
              </div>
            ))}
          </>
        )}
      </div>
    </section>
  );
}
