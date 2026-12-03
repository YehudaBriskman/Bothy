"""Which kind of box this updater runs on (docs/plans/thin-bothy/update-paths.md, #538).

  checkout   (the default) a git checkout on `main`: what runs is what `main`
             pins, and Bothy itself moves to the newest green tag ahead of HEAD.
             Every box before #538, and every dev box after it.
  installed  `bothy install` and `bothy host install --with updater`: a binary, a
             receipt and a release manifest, and NO checkout. What runs is what
             the release manifest names; the only thing to update is the release,
             and `bothy update` does it (updater/release.py).

The layout is read from ONE variable, BOTHY_LAYOUT, which only the installed
box's EnvironmentFile sets (`<root>/host/host.env`, written by `bothy host
install`). Absent or anything else is the checkout. Nothing guesses it from what
happens to be on disk: a receipt beside a checkout is the `ambiguous` case of
update-paths.md section 2, and neither updater should guess there.

On an installed box no code path may run git: hostio.run() refuses it (the
structural half), and the release source never asks (the honest half).
"""

from __future__ import annotations

import os

CHECKOUT = "checkout"
INSTALLED = "installed"


def current() -> str:
    return INSTALLED if os.environ.get("BOTHY_LAYOUT") == INSTALLED else CHECKOUT


def installed() -> bool:
    return current() == INSTALLED
