#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["resvg-py==0.2.1"]
# ///
"""Rasterise the app icons from the two SVGs that define them.

    uv run scripts/gen-icons.py

THE POINT OF THIS FILE is that the geometry lives in exactly one place. Before
it, `favicon.svg` carried a comment saying "the same geometry as
scripts/gen-icons.py - if you change one, change both" and that script did not
exist; the PNGs beside it had been produced by something nobody recorded. A mark
maintained in two places drifts, and nothing in a build catches it, because no
test renders a favicon.

Sources, and why there are two:

  favicon.svg        A ROUNDED TILE. Used as-is for the browser tab, and
                     rasterised for icon-192/512.
  icon-maskable.svg  FULL BLEED, mark scaled to 0.8. Android applies its own
                     shape - circle, squircle, teardrop - and anything outside
                     the centred circle of 80% diameter is cut.

  apple-touch-icon   iOS IGNORES `purpose: maskable` and applies its own mask to
                     whatever it is given, so it takes the full-bleed art too -
                     otherwise the rounded tile is rounded a second time.

RASTERISER. resvg, through the pinned `resvg-py` wheel that the script header names, so `uv run` fetches it and
nothing else needs installing. Headless Chromium did this before and hung on screenshots on this box.
"""

from __future__ import annotations

import pathlib

import resvg_py

ROOT = pathlib.Path(__file__).resolve().parent.parent
PUBLIC = ROOT / "apps/bothy-web/web/public"

# (source svg, output png, pixel size). Sizes are the manifest's, plus the one
# Apple asks for.
JOBS = [
    ("favicon.svg", "icon-192.png", 192),
    ("favicon.svg", "icon-512.png", 512),
    ("icon-maskable.svg", "icon-maskable-512.png", 512),
    ("icon-maskable.svg", "apple-touch-icon.png", 180),
]


def sized(svg: str, size: int) -> str:
    """The SVG with an intrinsic size, which is what resvg draws at."""
    return svg.replace('viewBox="0 0 64 64"', f'viewBox="0 0 64 64" width="{size}" height="{size}"', 1)


def main() -> int:
    for src, out, size in JOBS:
        png = resvg_py.svg_to_bytes(svg_string=sized((PUBLIC / src).read_text(encoding="utf-8"), size))
        (PUBLIC / out).write_bytes(bytes(png))
        print(f"  {src:22} -> {out:26} {size}x{size}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
