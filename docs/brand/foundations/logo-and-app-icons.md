# Logo and app icons

_Status as of 2026-12-01._

The mark, and every icon file that has to ship with a web product.

## The rule

**One source of truth for the geometry.** The mark is a set of coordinates.
Every raster is generated from those coordinates by a checked-in script, and
re-running it produces the same output. The moment a PNG is hand-edited, the SVG
and the PNG are two different logos and nothing will tell you.

**A second rendering is allowed; a second rendering nobody declared is not.** A
16px favicon and a large on-page mark have genuinely different constraints - a
2px stroke fills in at 16px, a filled mark cannot inherit `currentColor` - so one
mark drawn two ways is a legitimate answer. What is never legitimate is the two
drifting apart without anybody being able to say which numbers they still share.
So: name one rendering the source, state what both must have in common, state
every difference with its reason, and put a check on both halves. A comment that
says "if you change one, change the other" is not that check; it is a wish.

**Ship the whole set, not just a favicon.** The minimum for a web product:

| File | Why it exists |
|---|---|
| SVG favicon | Every current desktop browser prefers it; scales perfectly |
| 180x180 PNG | iOS home screen. Cannot be an SVG. Needs an opaque background |
| 192x192 PNG | Manifest / Android |
| 512x512 PNG | Manifest / splash |
| Maskable variant | Android crops icons to a platform shape; without this, yours gets clipped |
| Social image | Link previews. 1200x630 |

**Design it at 16px.** Render it at 16 pixels and look. Do not zoom out of a
512px version - that is a different rendering path and it flatters the mark.

**Do not bake a background into a mark meant to sit on your own page**, but do
give the app icons an opaque tile, because the OS puts them on unknown
wallpaper.

**A favicon cannot know the page theme.** It sits in the browser's tab strip.
Pick one treatment that works on both light and dark chrome rather than trying
to invert it - a mark that changes is a mark nobody recognises at a glance.

## Checklist

See [CHECKLIST.md § 3](../CHECKLIST.md#3-logo-and-app-icons).

## What Bothy decided, and why

**The mark is the Cube** (since 2026-12-01): an isometric box with a B cut out of
each visible side and an amber lid. One icon for the whole project - the
organisation avatar, the website, the console's tab and app icons. **BothyBox** is
the organisation and the site; **Bothy** is the product, and keeps its own
wordmark. The design's source is `src/brand/cube.ts` in
[BothyBox/website](https://github.com/BothyBox/website); the brand kit and its
rules are in [BothyBox/.github](https://github.com/BothyBox/.github/tree/main/brand).
It replaced the hut with the lit doorway.

**`apps/bothy-web/web/public/favicon.svg` is the console's copy of the geometry.**
`icon-maskable.svg` holds the same paths, full bleed at 80 %, and
`scripts/gen-icons.py` (resvg, `uv run scripts/gen-icons.py`) rasterises the two
files into all four PNGs:

| PNG | from | why |
|---|---|---|
| `icon-192.png`, `icon-512.png` | `favicon.svg` | the manifest's `purpose: any`; keeps the rounded tile and its transparent corners |
| `icon-maskable-512.png` | `icon-maskable.svg` | `purpose: maskable`; full bleed, so Android's own shape does the rounding |
| `apple-touch-icon.png` | `icon-maskable.svg` | iOS ignores `purpose` and masks whatever it is given - otherwise the tile is rounded twice and sits visibly inset |

**In the app the mark is painted from the theme.** `src/components/Brand.tsx`
repeats the four paths, with the faces in `currentColor` and the lid in
`--accent`, for the watermark in the Files empty state. The topbar carries the
wordmark alone.

**The colour literals in `public/*.svg` stay literals, deliberately** (ink
`#09090c`, paper `#f3f2ee`, amber `#ffd58a`). Those files are static assets with no
theme to read. The favicon tile is ink in both themes, per the rule above; in a
dark browser theme a faint rim keeps its edge visible.

## Dead ends

- **A house with a window.** Reads as the icon library's own `house`.
- **Hand-exported rasters.** Nothing would detect them going stale.
- **A second generator that re-declares the coordinates.** Tried with the old
  mark, shipped, and it drifted into drawing a different one. The fix is not "keep
  the copies in step", it is "do not keep a copy".

## How this is verified

`apps/bothy-web/checks/mark-geometry.mjs`, in the suite, with no build and no
browser:

- Both SVGs and `Brand.tsx` carry the same paths, character for character, and the
  component takes every colour from the theme.
- Each committed PNG is decoded and the boxes of its lid and lit face are measured
  against what its source SVG predicts, to two device pixels.
- Every PNG the manifest declares really is the size the manifest says.
- No other file may carry one of the mark's paths.
- `scripts/checks/mutants.sh` plants four breakages and requires the check to
  catch all four.

By hand, once, when the mark changes: render at 16px and look at it.
