# Brand core

_Status as of 2026-12-01._

The name, who it is for, and how it speaks. Everything else in this tree is
downstream of this file.

## The rule

**Pick a name nobody else in your space has taken, and check.** Not "it sounds
unused" - actually search for it as a software project, on the package
registries you would publish to, and as a product. Record where you looked and
when, because "it was free in 2026" is the useful form of that claim.

**Write one canonical description string, and use the same bytes everywhere.**
The page description, the manifest description and the repository description
should be byte-identical. Three near-identical sentences is how a product ends
up describing itself three slightly different ways, and it is invisible until
someone sees two of them side by side.

**Decide the voice as three adjectives and three anti-adjectives.** The
anti-adjectives do more work than the adjectives - "not chatty" is actionable
in a way that "clear" is not.

**Own your vocabulary.** One word per concept, and a written boundary between
words that are nearly synonyms. The state words are the ones that always go
wrong: if "down" and "stopped" are not defined against each other, they will be
used interchangeably and the interface will lie.

## Checklist

See [CHECKLIST.md § 2](../CHECKLIST.md#2-brand-core).

## What BothyBox decided, and why

**The name.** BothyBox. A bothy is a small hut in the Scottish hills, left
unlocked, that anyone can shelter in; the box is the machine you put it on. That
is what it is: one machine that quietly holds everything, not a service anybody
sells. Identifiers keep the short word (`bothy`, `BothyBox/bothy`, `BOTHY_*`), so
nothing that is typed or stored had to move.

**The line under the lockup is the address.** It is read from `location.hostname`
at run time - whatever the visitor actually typed - and is never written into the
repository, which is public.

**The words, each with one job.** Use these bytes; do not write a variant.

| Line | Job | Where |
|---|---|---|
| One box. Nothing hidden. | The tagline | Banners, preview cards, the website hero, the organisation |
| Home for everything you run. | The description | Repository and page descriptions, manifests, the README |
| The list writes itself. | The proof | Wherever discovery is shown or explained |

**Voice.** Precise, plain, unhurried. Not chatty, not reassuring, not clever.
The interface is read by one person who already knows how the box works and
wants a fact; it should not perform friendliness at them.

**Vocabulary the product owns.** The state words are defined against each other
and the boundaries are load-bearing:

| Word | Means | Does not mean |
|---|---|---|
| `up` | Running, and confirmed so | - |
| `down` | Meant to be up and is not - a non-zero exit, a restart loop, an unhealthy check | Switched off |
| `stopped` | Switched off on purpose - a clean exit, created, paused | Broken |
| `unknown` | **We have not checked.** A statement about the portal's knowledge | Broken |
| `starting` | Confirmed to be coming up | - |

**Never say:** "down" for a service somebody deliberately stopped. That single
misuse put five containers and six routes into a "needs attention" list, none of
which was a problem, and it is the reason the boundary above is written down.

**The distinction between "the box" and "BothyBox".** BothyBox is the product you
open in a browser. The box, or dev box, is the machine it runs on.

## Dead ends

- **Naming it after the hostname.** The name layer was the name for a year and
  broke the moment the access model changed: do not name a product after an
  address.
- **Picking a name without checking.** The first four candidates that felt right
  were all taken by real projects.
- **Two names, one for the product and one for the site.** Every page then had to
  decide which it was, and they drifted.
