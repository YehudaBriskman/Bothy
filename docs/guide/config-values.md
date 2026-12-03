# Configuration values from the browser

Settings > Updates has a **Configuration** block: one card per component that has
at least one value you may change, listing every environment key of that
component's compose services. Each key is one of three things.

## 1. A literal the host may edit in place

`[config_keys]` in `apps/bothy-ops/updates.toml` is the reviewed list - each entry
has a bounded pattern and a sentence about what a wrong value does. An admin can
also unlock a whole category in **Settings > Locks**; its keys then take any
one-line value of up to 64 plain characters.

**Set it** asks the host to splice that one line in the compose file, run the
component's recipe, and check health and canaries. If the service does not come
back healthy, the host puts the old line back and runs the recipe again by itself,
whether or not the page is still open. A success leaves the line **uncommitted**:
commit it, because until you do the updater refuses an image update for every
component pinned in that file.

## 2. A value Settings holds

Some compose lines are only a pointer - `GF_SMTP_HOST: ${GF_SMTP_HOST:-}` - and the
value lives in `.env`, or since #318 in the settings store, which renders it to
`$STATE_ROOT/bothy/settings/run/rendered.env`. `just` reads, in order: the
environment, then Settings, then `.env`, then the pointer's own default. Such a key
is never spliced. When its category (**Written in .env**, or **A credential**) is
unlocked in Settings > Locks, its row shows:

- the variable Settings holds it as, and where the value in effect comes from
  (Settings, `.env` or the compose default);
- for a plain value, the value itself in an input; **Save and apply**;
- for a secret, **never the value**: **Replace…** opens an empty masked field,
  **Generate** asks Settings to make a random one it never shows.

**Save and apply** is two requests, and the dialog says so:

1. **Save** writes the variable into Settings through the settings service's own
   route, gate and checks (operator; a key it never takes from a browser is
   refused whatever any lock says; a second person's save in between is a 409).
2. **Apply** asks the host to put it into effect. The host reads the value the
   running container has now and keeps it - in memory and in a `0600` file in the
   snapshot directory, nowhere else - then runs the recipe. Every service of the
   compose project that points at the variable is recreated with it.

If the service does not come back healthy, the host runs the recipe **again with the
previous value in its environment**, which beats Settings for that one run. The
service then runs the old value again - **but Settings still holds the new one**, so
the next `just up` would apply it. The job's note says this; set the value back (or
fix it) in Settings. No data is ever restored, and nothing in the working tree
changes.

Asking to apply when the container already runs what Settings gives is refused as
"nothing to apply".

## 3. Locked, with a sentence

Everything else is a key name and the reason it is not offered - one sentence per
category from `[config_reasons]`. A locked row never carries a value. A few
pointers name a variable Settings never takes from a browser at all - the
bootstrap credentials, paths on the box, the sign-in - and those say so: they stay
in `.env` and are changed on the host.

## Who can do what

| | viewer | operator | admin |
|---|---|---|---|
| see the rows | yes | yes | yes |
| set a literal, save and apply a Settings value | - | yes | yes |
| unlock or relock a category (Settings > Locks) | - | - | yes |

A relock holds from the next request the host claims, whatever a page still shows.
The night job never changes a value.

## Related

- [Settings](settings.md) - every section of the page
- [SECURITY.md](../../SECURITY.md) rule 8 - the updater's boundary, and what each
  of these levers adds to it
