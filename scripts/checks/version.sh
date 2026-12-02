#!/usr/bin/env bash
# VERSION and the newest git tag must agree.
#
# WHY A FILE AND NOT JUST `git describe`. `git describe` needs a git checkout
# with tags. A tarball from the Releases page has neither, and that is exactly
# how somebody who is not a contributor gets BothyBox - so the version has to be
# readable from the tree itself. The file is the source of truth; the tag is how
# git and GitHub find it.
#
# TWO COPIES MEANS THEY CAN DISAGREE, which is what this checks. The failure is
# quiet and nasty: `bothy version` reports 2026.8.1 while the box is running
# 2026.9.2, so a bug report names the wrong release and the maintainer looks at
# the wrong code.
#
# THERE IS A THIRD COPY, and it is the one most people read: the release badge at
# the top of README.md. It drifted from a FOURTH copy - the `VERSION` row in the
# README's repo map still said `2026.8.1` on 2026-09-23, with the badge four
# hundred lines above it already reading v2026.9.0, so the same file answered the
# question two ways. The row has been deleted (a fact nobody acts on should stop
# existing rather than be checked) and the badge, which people do act on, is
# held here.
#
# ── the scheme, and why ─────────────────────────────────────────────────────
#
# Semantic versioning, MAJOR.MINOR.PATCH, from v0.1.0 (owner decision,
# 2026-12-02). No leading zeros, no prerelease suffix. 0.x while the product is
# young: MINOR for anything a user notices, PATCH for fixes only.
#
# Releases up to v2026.12.2 were numbered by date (YEAR.MONTH.N). Their tags
# stay, and every one of them counts as OLDER than every semantic version: the
# updater, the CLI and the checks below all follow that rule, because a plain
# version sort puts 2026.12.2 above 0.1.0.
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

fails=0
check() { if [ "$2" = ok ]; then printf 'PASS  %s\n' "$1"; else printf 'FAIL  %s  %s\n' "$1" "$3"; fails=$((fails+1)); fi; }

[ -f VERSION ] || { echo "FAIL  no VERSION file at the repo root"; exit 1; }
v=$(tr -d '[:space:]' < VERSION)

# The shape, checked before anything is compared - a malformed version makes
# every later message confusing.
if printf '%s' "$v" | grep -Eq '^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
  check "VERSION is MAJOR.MINOR.PATCH (semver, no leading zeros)" ok
else
  check "VERSION is MAJOR.MINOR.PATCH (semver, no leading zeros)" no "got '$v'"; echo; echo "$fails problem(s)"; exit 1
fi

# The README badge. `shields.io/badge/release-v<version>-<colour>` - the version
# is the middle field, and a badge URL is not something anybody re-reads when
# they bump VERSION.
badge=$(grep -oE 'img\.shields\.io/badge/release-v[0-9]+\.[0-9]+\.[0-9]+-' README.md | head -1)
if [ -z "$badge" ]; then
  check "README.md carries a release badge" no "none found - it was renamed or removed, so nothing holds it to VERSION any more"
else
  badge=${badge#*release-v}; badge=${badge%-}
  if [ "$badge" = "$v" ]; then
    check "README.md's release badge is v$v" ok
  else
    check "README.md's release badge is v$v" no "the badge says v$badge"
  fi
fi

if ! git rev-parse --git-dir >/dev/null 2>&1; then
  echo
  echo "not a git checkout - VERSION is $v, and there is no tag to compare it to."
  exit $((fails > 0 ? 1 : 0))
fi

# The newest tag by version order, not by date: a patch tagged late must not
# outrank a later release. Dated tags (v2026.12.2 and before) are older than
# every semantic one, so they count only while no semantic tag exists.
semver_tags=$(git tag --list 'v*' | grep -E '^v(0|[1-9][0-9]{0,2})\.[0-9]+\.[0-9]+$')
if [ -n "$semver_tags" ]; then
  newest=$(printf '%s\n' "$semver_tags" | sort -V | tail -1)
else
  newest=$(git tag --sort=-v:refname | head -1)
fi

if [ -z "$newest" ]; then
  # NOT A FAILURE. A repo that has never released is a legitimate state, and
  # failing on it would block the very change that introduces versioning.
  echo "NOTE  no release tags yet - VERSION is $v; \`just release\` cuts the first"
else
  # NOT EQUALITY - "VERSION >= newest tag". Requiring them equal fails every time
  # somebody bumps VERSION in one commit and tags in the next, which is the
  # documented order and the whole reason `just release` refuses to do both.
  #
  # BEHIND is the real fault: a tag exists for a version the tree does not claim,
  # so a checkout at that tag reports something older than itself.
  top=$(printf '%s\nv%s\n' "$newest" "$v" | sort -V | tail -1)
  case "$newest" in v[0-9][0-9][0-9][0-9].*) top="v$v" ;; esac  # a dated tag is older than any semver
  if [ "$top" = "v$v" ]; then
    if [ "$newest" = "v$v" ]; then
      check "VERSION matches the newest tag ($newest)" ok
    else
      echo "NOTE  VERSION is $v, newest tag is $newest - a release is pending"
    fi
  else
    check "VERSION is not behind the newest tag" no "VERSION=$v but $newest exists"
  fi
fi

echo
if [ "$fails" -eq 0 ]; then echo "ok - version $v"; else
  echo "$fails problem(s). VERSION is the source of truth; the tag must match it."
fi
exit $((fails > 0 ? 1 : 0))
