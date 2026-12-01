import { useId, useState, type MouseEvent } from 'react';
import { Tooltip } from './Tooltip';

// The BothyBox mark: the Cube, an isometric box with a B on each visible side and a lit lid.
//
// public/favicon.svg is the source of its geometry (the tab, the manifest and the home screen all show it); the four
// paths below are copies, held identical by checks/mark-geometry.mjs. This rendering differs in paint only: the
// faces take `currentColor` and the lid takes `--brand`, so it works in every theme - in the topbar lockup and as the
// large, faint watermark in the Files empty state (pages/files/Editor.tsx). The Bs are cut out of the
// faces with a mask, so whatever is behind the mark shows through them.
const LID = 'M32 6L56 18L32 30L8 18Z';
const LEFT = 'M8 18L32 30V58L8 46Z';
const RIGHT = 'M32 30L56 18V46L32 58Z';
const LETTER = 'M4 4H12.97A4.83 4.83 0 0 1 12.97 13.66H13.33A5.67 5.67 0 0 1 13.33 25H4ZM9 7.6H10.67A2.13 2.13 0 0 1 10.67 11.86H9ZM9 15.46H11.03A2.97 2.97 0 0 1 11.03 21.4H9Z';

export function BothyMark({ size = 20 }: { size?: number }) {
  const cut = useId();
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      aria-hidden="true"
      focusable="false"
      className="brand-svg"
    >
      <mask id={cut} maskUnits="userSpaceOnUse" x="0" y="0" width="64" height="64">
        <rect width="64" height="64" fill="white" />
        <path fill="black" fillRule="evenodd" transform="matrix(1 .5 0 1 8 18)" d={LETTER} />
        <path fill="black" fillRule="evenodd" transform="matrix(1 -.5 0 1 32 30)" d={LETTER} />
      </mask>
      <g fill="currentColor" mask={`url(#${cut})`}>
        <path d={LEFT} />
        <path d={RIGHT} opacity=".72" />
      </g>
      {/* The one coloured element in the whole mark. */}
      <path className="brand-lid" d={LID} />
    </svg>
  );
}

/**
 * The topbar lockup: mark, wordmark, and the address you actually reached the
 * box at.
 *
 * The subtitle is read from `location.hostname` at RUN TIME and is never
 * written down. Two reasons, and the second is the important one: it is
 * honest - it shows the name layer when you came in by name and the bare IP when
 * you came in by IP, which is exactly the distinction that matters on this box
 * while the name layer is dormant - and this repo is public, so the tailnet
 * address does not belong in it. (The old lockup hardcoded "an address, not a name",
 * which was wrong for every visitor arriving on the IP.)
 */
/**
 * Copy text, on a page that is NOT a secure context.
 *
 * THIS IS THE WHOLE REASON THIS FUNCTION EXISTS. `navigator.clipboard` is
 * gated on `window.isSecureContext`: https, or localhost. This box is reached
 * over plain http on a tailnet IP, so on the address people actually use, the
 * API is UNDEFINED - not blocked, not throwing, simply absent.
 *
 * The first version was `navigator.clipboard?.writeText(...)`, and the optional
 * chaining turned that into a silent no-op: right-click did nothing, reported
 * nothing, and looked broken. It passed its test because the test ran against
 * http://localhost, which IS a secure context. Testing a browser API on the
 * wrong origin is the same class of mistake as testing a route on the wrong
 * host - the code is fine and the environment is the thing under test.
 *
 * So: the modern API when it exists, and the deprecated
 * `document.execCommand('copy')` when it does not. execCommand is deprecated
 * and works everywhere; the replacement is unavailable exactly where this app
 * runs. Returns whether it worked, because a copy that silently fails is worse
 * than one that says so.
 */
async function writeClipboard(text: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Permission denied, or a context that advertises the API and refuses it.
      // Fall through rather than give up - execCommand may still work.
    }
  }
  // The textarea must be IN the document and focusable for the selection to
  // take, but must not scroll the page or show. `readonly` stops a mobile
  // keyboard appearing for the instant it is focused.
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.setAttribute('readonly', '');
  ta.style.cssText = 'position:fixed;top:0;left:0;width:1px;height:1px;padding:0;border:0;opacity:0';
  document.body.appendChild(ta);
  const prev = document.activeElement as HTMLElement | null;
  ta.select();
  ta.setSelectionRange(0, text.length);
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } catch {
    ok = false;
  }
  ta.remove();
  prev?.focus?.();
  return ok;
}

export function Brand() {
  const where = typeof location !== 'undefined' ? location.hostname : '';
  const [copied, setCopied] = useState<'yes' | 'failed' | null>(null);

  // RIGHT-CLICK COPIES THE ADDRESS. The address is the thing people actually
  // want off this page - it is what you paste into another device's browser or
  // an ssh command - and it used to sit permanently under the wordmark as a
  // line of grey mono text, spending topbar width on something read once a day.
  //
  // The context menu is the right gesture for "give me this value": it is
  // already the copy gesture everywhere else, it needs no visible control, and
  // it cannot be hit by accident. preventDefault suppresses the browser menu,
  // whose own "Copy link address" would have copied the href - the route, not
  // the host.
  //
  // The tooltip SAYS SO, because a gesture nobody is told about is a gesture
  // nobody uses. That is the whole reason the hint is in the label rather than
  // left to be discovered.
  const copy = async (e: MouseEvent) => {
    e.preventDefault();
    if (!where) return;
    const ok = await writeClipboard(where);
    setCopied(ok ? 'yes' : 'failed');
    setTimeout(() => setCopied(null), 1400);
  };

  return (
    <Tooltip
      align="start"
      label={
        copied === 'yes' ? `Copied ${where}`
          : copied === 'failed' ? 'Could not copy - select it from the address bar'
            : `${where} - right-click to copy`
      }
    >
      {/* The word is still IN THE DOM. The wordmark is painted by a CSS mask on
          this element, so the glyphs are hidden visually (font-size: 0) but the
          text stays for a screen reader, for find-in-page, and for the moment
          the .svg 404s after a bad deploy - which is the difference between a
          nameless page and a broken one. */}
      <span className="brand-lockup" onContextMenu={copy}>
        <BothyMark size={26} />
        <b className="brand-wordmark">BothyBox</b>
      </span>
    </Tooltip>
  );
}
