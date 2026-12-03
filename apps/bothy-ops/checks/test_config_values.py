#!/usr/bin/env python3
"""One allowlisted compose value: the decisions, as units.

Run: python3 checks/test_config_values.py

No docker and no network: the same throwaway git repository and catalog shape
test_groups.py uses, with `docker inspect` and `docker compose config --hash`
replaced by tables. What it pins down:

  THE CATALOG   every refusal in updates.load_catalog's config half - a name that
                reads as a credential, a locked file, a class outside
                CONFIG_CLASSES, a key that ALSO matches a [config_reasons]
                category (a row cannot both offer an Edit button and explain why
                it has none), a reasons table with no catch-all or with it not
                last, a keys table with no reasons beside it, and a pattern that
                would accept an empty, blank, multi-line, over-long or
                twelve-digit value
  THE REAL ONE  the SHIPPED updates.toml: the measurement in its header is true,
                every allowlisted pattern ACCEPTS THE VALUE THAT IS LIVE in this
                repository, and the one pattern's whitelist is exactly the set
                scripts/checks/dashboards.sh enforces for the same line
  THE LOCATOR   composeenv over a real file: one line changes, every comment
                survives byte-identical, a no-op is byte-identical, and each
                refusal - a quoted scalar, a folded scalar, an empty value, a
                `${...}` pointer into .env, a list-shaped environment block, a
                key that is not there, two environment blocks
  THE SPLICE    the four assertions, each shown refusing: a value that would
                change the line's shape, a newline, a value that moved another
                key, and a write onto a line that no longer reads what was read
  THE PLAN      the id is a hash of what the HOST read - file, service, key, the
                live value, the line, the container, the running image, HEAD - and
                NOT of the requested value; the git gate; a dirty file; a stopped
                container; and the live-value rule, which refuses the PLAN rather
                than drawing an Edit button no value could satisfy
  THE ROWS      every environment key of the component appears, a locked one with
                its category sentence and NO VALUE, an editable one with its
                pattern and its plan id
  THE SPOOL     `kind: "config"` with exact keys; a value that fails the pattern
                refused on the HOST out of the HOST's catalog; the night job's
                actor; a note; a typed confirmation; a stale plan id
  NO RESTORE    there is no code path from a config job to a data restore, and
                that is asserted on the source rather than hoped for
"""
import os
import re
import subprocess
import sys
import tempfile
import tomllib

HERE = os.path.dirname(os.path.abspath(__file__))
SVC = os.path.dirname(HERE)
REPO_ROOT = os.path.dirname(os.path.dirname(SVC))
sys.path.insert(0, SVC)
os.environ.setdefault("ADMIN_AUDIT_LOG", os.devnull)

import updates  # noqa: E402
import updater  # noqa: E402,F401
from updater import composeenv, configvalue, executor, hostio, plans, record, spool  # noqa: E402
from updater.config import Config  # noqa: E402

fails: list[str] = []


def ok(cond: bool, label: str) -> None:
    print(("  PASS  " if cond else "  FAIL  ") + label)
    if not cond:
        fails.append(label)


def refused(fn, needle: str, label: str, exc=plans.PlanRefused) -> None:
    try:
        fn()
    except exc as e:
        ok(needle.lower() in str(e).lower(), f"{label}  ({str(e)[:150]})")
        return
    ok(False, f"{label}  (it was ALLOWED)")


# ══ 1. the catalog's config half ══════════════════════════════════════════════

BASE = """
[policy]
window_start = "03:30"
window_end = "05:00"
require_backup = "stacks-backup.service"
require_doctor = true
max_auto_per_night = 1
pause_on_failure = true
discover_every_hours = 6

[components.web]
title = "Web"
class = "stateless"
source = "image"
pins = ["compose.yml:web", "compose.yml:side"]
apply = "just up-web"
dependants = []
changelog = "https://example.invalid/web/v{version}"
channel = "auto"
one_way = false
verify = ["body says web"]

[components.o2p]
title = "oauth2-proxy"
class = "boundary"
source = "image"
pins = ["compose.yml:o2p"]
apply = "just up-web"
dependants = []
changelog = "https://example.invalid/o2p/v{version}"
channel = "manual"
one_way = false
verify = ["viewer 202"]

[components.acl]
title = "socket proxies"
class = "stateless"
source = "image"
pins = ["apps/bothy/compose.socket-proxy.yml:socket-write"]
apply = "just up-apps"
dependants = []
changelog = "https://example.invalid/acl/v{version}"
channel = "manual"
one_way = false
verify = ["grants"]
"""

REASONS = """
[config_reasons.address]
label = "An address"
keys = ["PORT"]
meaning = "Where something else is, inside the image."

[config_reasons.rest]
label = "Not measured"
keys = []
files = []
meaning = "Nobody has measured what a wrong value here would do, so it is not offered."
"""

GOOD_KEY = """
[config_keys.web.MODE]
service = "web"
pattern = "fast|slow"
meaning = "How hard the web service tries, which nothing else depends on."

[config_keys.web.LEVEL]
service = "web"
pattern = "[1-9]"
meaning = "How much the web service logs, from 1 to 9, and nothing more."
"""


def load(extra_keys: str = GOOD_KEY, reasons: str = REASONS, base: str = BASE) -> updates.Catalog:
    return updates.load_catalog(tomllib.loads(base + reasons + extra_keys))


print("── THE CATALOG: what [config_keys] may never say ─────────────────")
cat = load()
ok(sorted(cat.config_keys) == ["web.LEVEL", "web.MODE"], f"two keys load: {sorted(cat.config_keys)}")
ck = cat.config_keys["web.MODE"]
ok(ck.file == "compose.yml" and ck.service == "web",
   "the FILE is derived from the pin that declares the service, never written in the catalog")
ok([r.name for r in cat.config_reasons] == ["address", "rest"], "the categories keep their declared order")
ok(cat.config_reason("PORT", "compose.yml").name == "address"
   and cat.config_reason("WHATEVER", "compose.yml").name == "rest",
   "the first category that matches wins, and the catch-all answers for everything else")

for bad, needle, label in [
    ('[config_keys.web.API_TOKEN]\nservice = "web"\npattern = "a|b"\nmeaning = "twenty characters of it"\n',
     "reads as a credential", "a key whose NAME reads as a credential"),
    ('[config_keys.web.MY_KEY]\nservice = "web"\npattern = "a|b"\nmeaning = "twenty characters of it"\n',
     "reads as a credential", "…including one that merely ends in _KEY"),
    ('[config_keys.o2p.MODE]\nservice = "o2p"\npattern = "a|b"\nmeaning = "twenty characters of it"\n',
     "may not have an editable config value", "a key on the AUTH BOUNDARY's class"),
    ('[config_keys.acl.POST]\nservice = "socket-write"\npattern = "0|1"\nmeaning = "twenty characters of it"\n',
     "permanently locked", "a key in the socket-proxy file, whatever its component or pattern"),
    ('[config_keys.web.PORT]\nservice = "web"\npattern = "80|8080"\nmeaning = "twenty characters of it"\n',
     "states why it cannot be edited", "a key that ALSO matches a [config_reasons] category"),
    ('[config_keys.web.MODE]\nservice = "nope"\npattern = "a|b"\nmeaning = "twenty characters of it"\n',
     "is not one of web's pinned services", "a service the component does not pin"),
    ('[config_keys.nobody.MODE]\nservice = "web"\npattern = "a|b"\nmeaning = "twenty characters of it"\n',
     "is not a component", "a component that is not in the catalog"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "a|b"\n',
     "needs exactly", "a key missing `meaning` - there are no defaults here"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "a|b"\nmeaning = "short"\n',
     "must say, in a sentence", "a `meaning` too short to be a sentence"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "[0-9]+"\nmeaning = "twenty characters of it"\n',
     "twelve-digit number", "an UNBOUNDED numeric pattern - the order-of-magnitude rule, generically"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = ".*"\nmeaning = "twenty characters of it"\n',
     "empty value", "a pattern that accepts anything at all"),
    # Long but NOT blank or empty, so it is the length bound that catches it and
    # not one of the other three: written as `.{1,70}` first, which the blank
    # trap caught, and a label that says "over-long" over a blank refusal is the
    # decorative-check failure mutants.sh exists for.
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "x{1,70}"\nmeaning = "twenty characters of it"\n',
     "over 64 characters", "a pattern that accepts an over-long value"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "(?s)a\\nb|fast"\nmeaning = "twenty characters of it"\n',
     "multi-line", "a pattern that accepts a newline"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "fast|[\\\\s]"\nmeaning = "twenty characters of it"\n',
     "blank value", "a pattern that accepts a blank value"),
    ('[config_keys.web.MODE]\nservice = "web"\npattern = "fast|("\nmeaning = "twenty characters of it"\n',
     "does not compile", "a pattern that is not a regex"),
]:
    refused(lambda b=bad: load(b), needle, label, exc=updates.CatalogError)

ADDR = '[config_reasons.addr]\nlabel = "Addr"\nkeys = ["PORT"]\nmeaning = "where something else is, at length"\n'
CATCH = ('[config_reasons.rest]\nlabel = "Rest"\nkeys = []\nfiles = []\n'
         'meaning = "nobody measured this one, at length"\n')
refused(lambda: load(reasons=ADDR),
        "exactly one catch-all", "a reasons table with NO catch-all - a key could resolve to no sentence",
        exc=updates.CatalogError)
refused(lambda: load(reasons=CATCH + "\n" + ADDR),
        "must be declared", "the catch-all declared FIRST - it would answer for every named category",
        exc=updates.CatalogError)
refused(lambda: load(reasons=ADDR.replace('label = "Addr"', 'label = "A"') + CATCH),
        "3 to 40 characters", "a label too short to be a column heading", exc=updates.CatalogError)
refused(lambda: load(reasons=ADDR.replace('meaning = "where something else is, at length"',
                                          'meaning = "short"') + CATCH),
        "must say, in a sentence", "a reason with no sentence - the complaint this table answers",
        exc=updates.CatalogError)
refused(lambda: load(reasons=""), "come together",
        "[config_keys] with no [config_reasons] beside it - every locked row would have no sentence",
        exc=updates.CatalogError)
refused(lambda: load(extra_keys=""), "come together",
        "…and [config_reasons] with no [config_keys] is a table nothing consults",
        exc=updates.CatalogError)
ok(load(extra_keys="", reasons="").config_keys == {},
   "a catalog declaring NEITHER table is legal, and has no editable value")

print()
print("── THE SHIPPED CATALOG: the measurement, and the live value ──────")
real = updates.load(os.path.join(SVC, "updates.toml"))
ok(len(real.config_keys) >= 1, f"the shipped catalog allowlists {len(real.config_keys)} key(s)")
# The two hard-won rules of catalog.toml's [configmap_keys], over what SHIPS.
live_cfg = Config(repo=REPO_ROOT, catalog=os.path.join(SVC, "updates.toml"))
for cid, k in sorted(real.config_keys.items()):
    text = open(os.path.join(REPO_ROOT, k.file), encoding="utf-8").read()
    site = composeenv.locate(text, k.service, k.key, k.file)
    ok(not configvalue.value_ok(k, site.value),
       f"{cid}: the pattern ACCEPTS the value that is live ({site.value}) - a pattern that refuses it "
       "draws an Edit button on a row no value can satisfy")
    accepted = [v for v in ("", " ", "\n", "x" * 65, "1" * 12) if re.fullmatch(k.pattern, v)]
    ok(not accepted, f"{cid}: the pattern is bounded - it accepts none of {accepted or 'the generic traps'}")
# The measurement in updates.toml's own header, re-counted here, so the number in
# the comment cannot quietly stop being true.
total = 0
for root, _dirs, files in os.walk(REPO_ROOT):
    # RELATIVE to the repo root. This check also runs inside a git WORKTREE,
    # whose own path contains `.claude`, so an absolute-path skip matched every
    # directory and counted zero environment names - a measurement that agreed
    # with nothing and failed loudly, which is the direction to be wrong in.
    rel = os.path.relpath(root, REPO_ROOT)
    if rel.startswith((".git", ".claude")) or "node_modules" in rel:
        continue
    for fn in files:
        if re.fullmatch(r"compose(\.[a-z-]+)?\.yml", fn):
            total += len(composeenv._env_map(open(os.path.join(root, fn), encoding="utf-8").read()))
head = open(os.path.join(SVC, "updates.toml"), encoding="utf-8").read()
ok(f"declare {total} environment names" in head,
   f"[config_keys]'s header states the real count of environment names ({total})")

# The coupling that would otherwise drift silently: this pattern's whitelist and
# the set scripts/checks/dashboards.sh enforces for the SAME line. A pattern that
# allowed an upstream import would offer a value the build then rejects; one that
# allowed a missing file would put Grafana back on its stock Home page, which
# looks identical to the fault that line was added to fix.
gf = real.config_keys.get("grafana.GF_USERS_DEFAULT_HOME_DASHBOARD_PATH")
if gf is None:
    ok(True, "(the Grafana landing page is no longer allowlisted - this coupling does not apply)")
else:
    dash = open(os.path.join(REPO_ROOT, "scripts/checks/dashboards.sh"), encoding="utf-8").read()
    block = dash.split("HAND_WRITTEN = {", 1)[1].split("}", 1)[0]
    hand = set(re.findall(r'"([^"]+\.json)"', block))
    present = {f for f in os.listdir(os.path.join(REPO_ROOT, "monitoring/dashboards")) if f.endswith(".json")}
    allowed = {f for f in present | hand
               if re.fullmatch(gf.pattern, f"/var/lib/grafana/dashboards/{f}")}
    ok(allowed == hand & present,
       f"the landing-page pattern offers exactly dashboards.sh's HAND_WRITTEN files that exist: "
       f"{sorted(allowed)} vs {sorted(hand & present)}")
    ok(len(allowed) >= 2,
       f"…and more than one, so the row is a CHOICE rather than an Edit button with one option "
       f"({sorted(allowed)})")

# ══ 2. the locator and the splice, over a real file ══════════════════════════

print()
print("── THE LOCATOR: one line, and every comment byte-identical ───────")
FIXTURE = """name: t
services:

  # A comment that must survive every write below.
  web:
    image: example.invalid/web:1.0.0
    container_name: t-web
    environment:
      # Why MODE is what it is, which is the most valuable line in this block.
      MODE: fast
      LEVEL: 3            # a trailing comment, in a hand-aligned column
      QUOTED: "yes"
      FROM_ENV: ${WEB_HOST:-fallback}
      EMPTY:
      PORT: 8080
    labels:
      - dev.portal.project=T

  side:
    image: example.invalid/side:2.0.0
    container_name: t-side
    environment:
      MODE: fast
"""

site = composeenv.locate(FIXTURE, "web", "MODE", "compose.yml")
ok(site.value == "fast" and site.line == 10, f"MODE located at line {site.line} reading {site.value!r}")
out = composeenv.splice(FIXTURE, site, "slow")
before, after = FIXTURE.splitlines(), out.splitlines()
ok(sum(1 for a, b in zip(before, after) if a != b) == 1 and len(before) == len(after),
   "exactly one line differs, and the line count is unchanged")
ok(all(a == b for a, b in zip(before, after) if a.lstrip().startswith("#")),
   "every comment line is byte-identical - the guarantee stated directly")
ok(composeenv.locate(out, "side", "MODE", "compose.yml").value == "fast",
   "the OTHER service's MODE did not move - two keys with one name, and the right one changed")
ok(composeenv.splice(FIXTURE, site, "fast") == FIXTURE,
   "a no-op changes NO BYTES, which is what byte-identity means here")
lvl = composeenv.locate(FIXTURE, "web", "LEVEL", "compose.yml")
ok(lvl.value == "3", "a value with a trailing comment is located as the value alone")
ok("# a trailing comment, in a hand-aligned column" in composeenv.splice(FIXTURE, lvl, "7"),
   "…and the trailing comment and its hand-alignment survive the write")

for svc, key, needle, label in [
    ("web", "QUOTED", "quotes the value", "a quoted scalar - its source is longer than its value"),
    ("web", "FROM_ENV", "points at `.env`", "a `${...}` pointer into .env - where every secret in these files is"),
    ("web", "EMPTY", "sets it to nothing", "an empty value - 'unset' is a different state"),
    ("web", "ABSENT", "found 0 lines", "a key that is not written down - this writes values, it does not add them"),
    ("ghost", "MODE", "0 `environment:` blocks", "a service that is not there"),
]:
    refused(lambda s=svc, k=key: composeenv.locate(FIXTURE, s, k, "compose.yml"), needle, label,
            exc=composeenv.Refused)

FOLDED = FIXTURE.replace("      MODE: fast\n", "      MODE: >-\n        fast\n", 1)
refused(lambda: composeenv.locate(FOLDED, "web", "MODE", "compose.yml"),
        "folded, block, anchor or tag", "a folded scalar, whose value is not on this line at all",
        exc=composeenv.Refused)
LIST = FIXTURE.replace("    environment:\n      # Why MODE", "    environment:\n      - MODE=fast\n      # Why MODE", 1)
refused(lambda: composeenv.locate(LIST, "web", "MODE", "compose.yml"),
        "list of `key=value`", "a list-shaped environment block - a shape nothing here writes",
        exc=composeenv.Refused)
TWICE = FIXTURE.replace("    labels:\n      - dev.portal.project=T\n",
                        "    environment:\n      MODE: fast\n", 1)
refused(lambda: composeenv.locate(TWICE, "web", "MODE", "compose.yml"),
        "2 `environment:` blocks", "two environment blocks - 'which one did you mean' has no answer",
        exc=composeenv.Refused)

print()
print("── THE SPLICE: the value guard, and then the three assertions ────")
for value, needle, label in [
    ("sl ow", "space", "a value with a space in it"),
    ("sl\now", "newline", "a value carrying a newline, which would split the line in two"),
    ('"slow"', "quote", "a value that quotes itself"),
    ("slow # and", "`#`", "a value that opens a comment"),
    ("", "empty", "an empty value"),
    (" slow", "leading or trailing space", "a value padded with space"),
]:
    refused(lambda v=value: composeenv.splice(FIXTURE, site, v), needle, label, exc=composeenv.Refused)

# THE THREE ASSERTIONS ON THE RESULT, each shown refusing. They cannot be reached
# by a value the guard above accepts - every such value produces a correct
# one-line splice - so they are reached the only way they can be, with a WRONG
# SPAN. That is the one fault the guard cannot see, and the fault
# apps/bothy-files/checks/composeenv_agrees.py exists to keep from ever happening.
#
# Without these three cases the assertions were unreachable, three mutants.sh rows
# guarding them could not fail, and the harness said so (2026-10-11).
def respan(start: int, end: int, line: int | None = None) -> composeenv.Site:
    return composeenv.Site(site.file, site.service, site.key, site.value,
                           site.line if line is None else line, site.text, start, end)


elsewhere = composeenv.locate(FIXTURE, "side", "MODE", "compose.yml")
for s, needle, label in [
    (respan(elsewhere.start, elsewhere.end), "the span did not write where the key is",
     "a span pointing at ANOTHER service's value of the same name"),
    (respan(site.start, site.end, site.line + 3), "not where the site recorded",
     "a span whose recorded LINE is not the line it writes on"),
    (respan(site.start, site.end + 1), "rather than only line",
     "a span that swallows the newline after the value, welding two lines into one"),
]:
    refused(lambda x=s: composeenv.splice(FIXTURE, x, "slow"), needle, label, exc=composeenv.Refused)

# ══ 3. the plan, the rows, the spool ═════════════════════════════════════════

print()
print("── THE PLAN: a hash of what the HOST read ────────────────────────")
TMP = tempfile.mkdtemp(prefix="bothy-config-unit-")
ORIGIN, RP = os.path.join(TMP, "origin.git"), os.path.join(TMP, "repo")
GIT = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"]


def git(*args: str) -> str:
    return subprocess.run([*GIT, *args], cwd=RP, check=True, capture_output=True, text=True).stdout.strip()


subprocess.run(["git", "init", "-q", "--bare", "-b", "main", ORIGIN], check=True)
subprocess.run(["git", "clone", "-q", ORIGIN, RP], check=True, capture_output=True)
git("checkout", "-q", "-b", "main")
with open(os.path.join(RP, "other.yml"), "w") as fh:
    fh.write("name: o\nservices:\n  acl:\n    image: example.invalid/acl:1.0.0\n"
             "    container_name: t-acl\n")
with open(os.path.join(RP, "compose.yml"), "w") as fh:
    fh.write(FIXTURE + "  o2p:\n    image: example.invalid/o2p:7.0.0\n    container_name: t-o2p\n")
with open(os.path.join(RP, "updates.toml"), "w") as fh:
    fh.write(BASE.replace('pins = ["apps/bothy/compose.socket-proxy.yml:socket-write"]',
                          'pins = ["other.yml:acl"]') + REASONS + GOOD_KEY)
git("add", ".")
git("commit", "-q", "-m", "pins")
git("push", "-q", "origin", "main")

cfg = Config(repo=RP, catalog=os.path.join(RP, "updates.toml"), state=os.path.join(TMP, "state"),
             backups=os.path.join(TMP, "backups"), textfile=os.path.join(TMP, "textfile"))
os.makedirs(cfg.spool, mode=0o700)
tcat = updates.load(cfg.catalog)
A = {"version": 1, "generatedAt": "2026-10-11T10:00:00Z", "components": {}}

RUNNING = {
    "t-web": ("example.invalid/web:1.0.0", "sha256:" + "1" * 64),
    "t-side": ("example.invalid/side:2.0.0", "sha256:" + "2" * 64),
    "t-o2p": ("example.invalid/o2p:7.0.0", "sha256:" + "6" * 64),
}
DIFFERS: set[str] = set()


def fake_container(name):
    if name not in RUNNING:
        return None
    img, iid = RUNNING[name]
    return {"name": name, "image": img, "imageId": iid, "state": "running", "health": "healthy",
            "labels": {"com.docker.compose.project": "t",
                       "com.docker.compose.service": name[len("t-"):]}}


def fake_project(repo, name, pin_file, pin_service):
    if name not in RUNNING:
        raise hostio.HostError(f"{name} is not running")
    want = {s: f"want-{s}" for s in ("web", "side", "o2p")}
    have = {s: (f"old-{s}" if s in DIFFERS else f"want-{s}") for s in want}
    return {"project": "t", "files": [os.path.join(repo, "compose.yml")], "wd": repo,
            "want": want, "have": have}


hostio.container = fake_container
hostio.compose_project = fake_project

p = configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A)
ok(p["kind"] == "config" and re.fullmatch(r"[a-f0-9]{24}", p["id"]),
   f"a plan of kind config with a 24-hex id: {p['id']}")
ok(p["from"] == {"value": "fast", "line": 10, "text": "      MODE: fast"},
   f"it records the value that is LIVE, its line and the whole line: {p['from']}")
ok(p["confirm"] == "click" and p["oneWay"] is False,
   "ONE CLICK: the level follows reversibility, and the host puts the value back by itself")
ok(p["pattern"] == "fast|slow" and p["image"] == "example.invalid/web:1.0.0",
   "the pattern and the RUNNING IMAGE are in the plan - an image that moves makes it stale")
ok("AUTOMATIC, and it is the host's" in p["revert"] and "No data is restored" in p["revert"],
   "the revert words say whose it is and that no data is restored")
ok(p["pinnedIn"] == ["o2p", "web"],
   f"it names every component pinned in the file - the cost a successful change leaves "
   f"behind, stated BEFORE the button: {p['pinnedIn']}")

base = configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A)["id"]
ok(base == p["id"], "two reads of an unchanged box compute the SAME id")
RUNNING["t-web"] = ("example.invalid/web:1.0.1", "sha256:" + "3" * 64)
ok(configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A)["id"] != base,
   "a container that moved to another image makes the plan STALE - the id covers what runs")
RUNNING["t-web"] = ("example.invalid/web:1.0.0", "sha256:" + "1" * 64)
ok(configvalue.plan("web", "LEVEL", cfg=cfg, catalog=tcat, available=A)["id"] != base,
   "another key on the same service is another plan")

refused(lambda: configvalue.plan("web", "PORT", cfg=cfg, catalog=tcat, available=A),
        "not an editable config value", "a key that is in the file and NOT on the list")
refused(lambda: configvalue.plan("o2p", "MODE", cfg=cfg, catalog=tcat, available=A),
        "not an editable config value", "a key on a component with no entry at all")
# THE SCOPE RULE, UNCHANGED. ConfigExecution._scope() is one call into
# executor.compose_scope with `mine` narrowed to the one service, so that is what
# is exercised here - with the same arguments, rather than through a Recorder and
# a job this check would otherwise have to stand up.
DIFFERS.add("side")
refused(lambda: executor.compose_scope(cfg, p["container"], p["file"], p["service"],
                                       {p["service"]}, tcat.components["web"].apply),
        "would also recreate",
        "the SCOPE rule, unchanged: another service of the project with a pending change refuses it, so "
        "a one-value change can never drag one along",
        exc=executor.Refuse)
DIFFERS.clear()
ok(executor.compose_scope(cfg, p["container"], p["file"], p["service"], {p["service"]},
                          tcat.components["web"].apply).startswith("scope: only web"),
   "…and with nothing else pending it passes, naming the one service that changes")

with open(os.path.join(RP, "compose.yml"), "a") as fh:
    fh.write("# an uncommitted line\n")
refused(lambda: configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A),
        "has local changes",
        "a DIRTY pin file: the value this would put back is not the one main declares")
git("checkout", "-q", "--", "compose.yml")

RUNNING.pop("t-web")
refused(lambda: configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A),
        "is not running", "a stopped container - a change is never verified against a dead service")
RUNNING["t-web"] = ("example.invalid/web:1.0.0", "sha256:" + "1" * 64)

# THE LIVE-VALUE RULE, as a refusal rather than as a dead Edit button.
narrow = updates.load_catalog(tomllib.loads(
    BASE.replace('pins = ["apps/bothy/compose.socket-proxy.yml:socket-write"]', 'pins = ["other.yml:acl"]')
    + REASONS + '[config_keys.web.MODE]\nservice = "web"\npattern = "slow|slower"\n'
                'meaning = "twenty characters of it, at least"\n'))
refused(lambda: configvalue.plan("web", "MODE", cfg=cfg, catalog=narrow, available=A),
        "does not accept the value that is live",
        "a pattern that REFUSES the running value refuses the PLAN - never an Edit button no value satisfies")

print()
print("── THE ROWS: every key, and a locked one carries no value ────────")
rows = configvalue.rows("web", cfg=cfg, catalog=tcat, available=A)
# Keyed by (SERVICE, KEY), because that is a row's identity: `web` and `side` both
# set MODE here, exactly as Keycloak's two pinned services share four keys.
by = {(r["service"], r["key"]): r for r in rows}
ok(set(by) == {("web", k) for k in ("MODE", "LEVEL", "QUOTED", "FROM_ENV", "EMPTY", "PORT")}
   | {("side", "MODE")},
   f"every environment key of every pinned service of the component: {sorted(by)}")
ok(by[("web", "MODE")]["editable"] and by[("web", "MODE")]["planId"] == p["id"]
   and by[("web", "MODE")]["value"] == "fast",
   "an editable row carries its value, its pattern and its plan id")
ok(by[("web", "PORT")]["editable"] is False and by[("web", "PORT")]["reason"]["name"] == "address"
   and "value" not in by[("web", "PORT")],
   "a locked row carries its category sentence and NO VALUE - key names, never values (rule 7)")
ok(by[("web", "QUOTED")]["editable"] is False and by[("web", "QUOTED")]["reason"]["name"] == "rest",
   "a key nobody measured resolves to the catch-all, which always answers")
ok(by[("side", "MODE")]["editable"] is False,
   "`side`'s MODE is LOCKED although `web`'s is editable - the allowlist names the service, and a row "
   "whose service it does not name is not that row")
ok(configvalue.find_row({"rows": rows}, "web", "MODE") is by[("web", "MODE")]
   and configvalue.find_row({"rows": rows}, "side", "MODE") is by[("side", "MODE")],
   "find_row needs the service: by key alone the locked row would shadow the editable one, and every "
   "request for it would be refused for a value that is perfectly editable")

print()
print("── THE SPOOL: the host re-checks every field, out of its own catalog ─")
cdoc = {"version": 1, "component": "web", "ok": True, "discoveredAt": A["generatedAt"],
        "rows": [{"key": "MODE", "service": "web", "file": "compose.yml", "editable": True,
                  "value": "fast", "line": 10, "planId": p["id"], "plan": p,
                  "pattern": "fast|slow", "meaning": "x" * 20}]}


def req(**kw) -> dict:
    d = {"v": 1, "jobId": "a" * 32, "kind": "config", "component": "web", "key": "MODE",
         "value": "slow", "planId": p["id"], "confirm": True, "requestedBy": "me@example.com",
         "requestedAt": "2026-10-11T10:00:00Z"}
    d.update(kw)
    return d


ok(spool.is_config(req()) and not spool.is_group(req()),
   "a config request is told apart by its own `kind`, never by guessing from a key")
ok(spool.validate_shape(req(), "a" * 32 + ".json") is not None, "the exact shape is accepted")
ok(spool.validate_against_config(req(), tcat, cdoc).get("id") == p["id"],
   "…and it validates against the host's own rows")

for kw, needle, label in [
    ({"value": "sideways"}, "not one mode may take",
     "A VALUE THAT FAILS THE PATTERN, refused on the HOST out of the HOST's catalog"),
    ({"value": "x" * 70}, "1 to 64", "a value over the ceiling"),
    ({"value": "sl ow"}, "space", "a value with a space"),
    ({"value": 7}, "trimmed string", "a value that is not a string"),
    ({"key": "PORT"}, "not an editable config value", "a key that is not on the list"),
    ({"requestedBy": "auto"}, "never automatic", "THE NIGHT JOB's actor"),
    ({"confirm": "web"}, "one click", "a typed confirmation, which this plan never asks for"),
    ({"planId": "b" * 24}, "is not the current plan", "a plan id that is not the current one"),
]:
    def go(kw=kw):
        d = req(**kw)
        spool.validate_shape(d, "a" * 32 + ".json")
        spool.validate_against_config(d, tcat, cdoc)
    refused(go, needle, label, exc=spool.Invalid)

refused(lambda: spool.validate_shape({**req(), "note": "a note"}, "a" * 32 + ".json"),
        "not ['component'", "a maintenance note - the key set is exact", exc=spool.Invalid)
refused(lambda: spool.validate_shape({**req(), "extra": 1}, "a" * 32 + ".json"),
        "not ['component'", "any extra key at all", exc=spool.Invalid)
r = dict(req())
del r["value"]
refused(lambda: spool.validate_shape(r, "a" * 32 + ".json"),
        "not ['component'", "a request with no value", exc=spool.Invalid)

print()
print("── THE LOCK POLICY: an unlocked category, decided on the host ────")
from updater import lockpolicy  # noqa: E402

ok(lockpolicy.from_values({"lock_env_address": {"locked": False}, "lock_env_env_indirection": {"locked": False},
                           "lock_env_security": {"locked": True}, "lock_env_rest": {"locked": "false"},
                           "lock_configmap_address": {"locked": False}, "other": {"locked": False}})
   == frozenset({"address", "env-indirection"}),
   "from_values: only an explicit {locked: false} on an env switch unlocks, dashes restored")
ok(lockpolicy.from_values(None) == frozenset() and lockpolicy.from_values([1]) == frozenset(),
   "…and a garbled answer unlocks nothing")
ok(lockpolicy.unlocked(Config(repo=RP, catalog=cfg.catalog, unlocked=None)) == frozenset(),
   "no settings socket (BOTHY_LOCKS_SOCKET points nowhere in this suite) is NOTHING unlocked")

locked_rows = {(r["service"], r["key"]): r for r in
               configvalue.rows("web", cfg=cfg, catalog=tcat, available=A, unlocked=frozenset())}
ok(locked_rows[("web", "PORT")]["editable"] is False and "value" not in locked_rows[("web", "PORT")],
   "with every category locked, PORT is a locked row with no value - the box as before the policy")
pol = {(r["service"], r["key"]): r for r in
       configvalue.rows("web", cfg=cfg, catalog=tcat, available=A, unlocked=frozenset({"address", "rest"}))}
port = pol[("web", "PORT")]
ok(port["editable"] and port.get("policy") == "address" and port["pattern"] == updates.POLICY_PATTERN
   and port["value"] == "8080" and port["planId"],
   f"unlocking `address` makes PORT editable under the GENERIC pattern, with its value and a plan: {port.get('planId')}")
ok(pol[("web", "MODE")].get("policy") is None and pol[("web", "MODE")]["pattern"] == "fast|slow",
   "an allowlisted key keeps its own pattern; the policy never replaces a reviewed entry")
ok(pol[("side", "MODE")]["editable"] is False,
   "side's MODE stays locked: the key is allowlisted for `web`, and that entry is the whole answer for it")
for k, why in (("QUOTED", "a quoted scalar"), ("FROM_ENV", "a ${...} pointer"), ("EMPTY", "an empty value")):
    ok(pol[("web", k)]["editable"] and pol[("web", k)]["planId"] is None and pol[("web", k)].get("reason"),
       f"unlocked `rest`: {k} ({why}) is editable in principle and has NO plan - the splice refuses it, "
       f"and the row says why: {str(pol[('web', k)].get('reason'))[:80]}")
pp = configvalue.plan("web", "PORT", cfg=cfg, catalog=tcat, available=A, unlocked=frozenset({"address"}))
ok(pp["policy"] == "address" and pp["id"] == port["planId"],
   "the plan names the category, and the row's plan id is the plan's")
refused(lambda: configvalue.plan("web", "PORT", cfg=cfg, catalog=tcat, available=A, unlocked=frozenset()),
        "not an editable config value", "relocked: no plan")
refused(lambda: configvalue.plan("web", "PORT", cfg=cfg, catalog=tcat, available=A,
                                 unlocked=frozenset({"address"}), service="side"),
        "not an editable config value", "a service that does not set the key: no plan")
for cat in ("socket-acl", "boundary", "secret", "env-indirection"):
    ok(cat in updates.POLICY_NEVER | updates.POLICY_NEEDS_STORE, f"{cat} can never be unlocked as a splice")
ok(updates.policy_key(tcat, "acl", "X", "socket-write", "apps/bothy/compose.socket-proxy.yml",
                      frozenset({"rest"})) is None
   and updates.policy_key(tcat, "web", "X", "web", "edge/dynamic/x.yml", frozenset({"rest"})) is None,
   "a denied file is never editable, whatever is unlocked")
for v, good in (("8081", True), ("http://h:1/a", True), ("1" * 12, False), ("$HOME", False), ("a b", False),
                ("x" * 65, False), ("a'b", False), ("a#b", False)):
    ok(bool(re.fullmatch(updates.POLICY_PATTERN, v)) is good, f"POLICY_PATTERN {'accepts' if good else 'refuses'} {v[:20]!r}")

pdoc = {"version": 1, "component": "web", "ok": True, "discoveredAt": A["generatedAt"],
        "rows": [{"key": "PORT", "service": "web", "file": "compose.yml", "editable": True, "policy": "address",
                  "value": "8080", "line": 15, "planId": pp["id"], "plan": pp,
                  "pattern": updates.POLICY_PATTERN, "meaning": "x"}]}
preq = req(key="PORT", value="8081", planId=pp["id"])
ok(spool.validate_against_config(preq, tcat, pdoc, frozenset({"address"})).get("id") == pp["id"],
   "the spool accepts a policy key while the HOST's policy says unlocked")
refused(lambda: spool.validate_against_config(preq, tcat, pdoc, frozenset()), "locked in settings > locks",
        "RELOCKED between the row and the claim: the host refuses, whatever the row said", exc=spool.Invalid)
refused(lambda: spool.validate_against_config(req(key="PORT", value="$HOME", planId=pp["id"]), tcat, pdoc,
                                              frozenset({"address"})),
        "not one", "a `$` value is refused by the generic pattern on the host", exc=spool.Invalid)
bad = {**pdoc, "rows": [{**pdoc["rows"][0], "file": "apps/bothy/compose.socket-proxy.yml"}]}
refused(lambda: spool.validate_against_config(preq, tcat, bad, frozenset({"address"})),
        "not an editable", "a row naming a denied file is refused, whatever it claims", exc=spool.Invalid)

_ts = open(os.path.join(REPO_ROOT, "apps/bothy-web/web/src/lib/updates.ts"), encoding="utf-8").read()
_fate = _ts[_ts.index("export function lockFate"):][:500]
_line = {w: next((ln for ln in _fate.splitlines() if f"return '{w}'" in ln), "") for w in ("never", "store")}
ok(all(f"'{c}'" in _line["never"] for c in updates.POLICY_NEVER)
   and all(f"'{c}'" in _line["store"] for c in updates.POLICY_NEEDS_STORE),
   "the console's lockFate() names the same never / needs-the-store categories as updates.py")

print()
print("── bothy-ops: a host row that names a category is re-checked ─────")
row_in = {"component": "web", **pdoc["rows"][0]}
served = updates._config_row(row_in, tcat)
ok(served["editable"] and served["pattern"] == updates.POLICY_PATTERN and served["policy"] == "address",
   "a row whose category this catalog derives too is served editable, under the generic pattern")
ok(updates._config_row({**row_in, "policy": "rest"}, tcat)["editable"] is False,
   "a row naming a category this catalog does NOT derive for the key is served locked")
ok(updates._config_row({**row_in, "pattern": ".*"}, tcat)["pattern"] == updates.POLICY_PATTERN,
   "the pattern comes from this process, never from the row")

print()
print("── THE EXECUTOR: it recomputes the plan, and the WRITE re-locates ─")


def mode_in(path: str) -> str:
    return re.search(r"^      MODE: (\S+)$", open(path, encoding="utf-8").read(), re.M).group(1)


COMPOSE_AT = os.path.join(RP, "compose.yml")

# composeenv.write RE-LOCATES and refuses unless the line still reads exactly what
# the caller read - pins.replace()'s rule, for a different kind of line. Between
# reading a value and writing it, somebody may have edited the file in Files, and
# a write that assumed otherwise discards their change silently.
refused(lambda: composeenv.write(RP, "compose.yml", "web", "MODE",
                                 "      MODE: something-else", "something-else", "slow"),
        "no longer reads exactly", "a write whose anchor LINE is stale", exc=composeenv.Refused)
refused(lambda: composeenv.write(RP, "compose.yml", "web", "MODE",
                                 "      MODE: fast", "slow", "slow"),
        "not the expected", "a write whose expected VALUE is stale", exc=composeenv.Refused)
ok(mode_in(COMPOSE_AT) == "fast", "…and neither of them wrote a byte")

# THE STALENESS CHECK IN THE EXECUTOR, which is a different check from the spool's:
# the row and the request can agree on a plan id the HOST no longer computes - a
# file edited in Files, a container moved to another image - and run_one is where
# that is caught, AFTER validate_against_config has passed. No docker needed: the
# job is refused at `validate`, before anything runs.
hostio.ensure_dir(cfg.configs, 0o700)
# The executor recomputes the plan from the host's own files, which includes
# available.json - so it has to exist, or the refusal is "nothing discovered yet"
# and the row would pass for a reason that is not the one it claims.
hostio.write_json(cfg.available, A)
hostio.write_json(os.path.join(cfg.configs, "web.json"), {
    "version": 1, "component": "web", "ok": True, "discoveredAt": A["generatedAt"],
    "rows": [{"key": "MODE", "service": "web", "file": "compose.yml", "editable": True,
              "value": "fast", "line": 10, "planId": "c" * 24, "pattern": "fast|slow",
              "meaning": "x" * 20, "plan": {**p, "id": "c" * 24}}]})
JID = "b" * 32
hostio.write_json(os.path.join(cfg.spool, f"{JID}.json"),
                  {"v": 1, "jobId": JID, "kind": "config", "component": "web", "key": "MODE",
                   "value": "slow", "planId": "c" * 24, "confirm": True,
                   "requestedBy": "me@example.com", "requestedAt": "2026-10-11T10:00:00Z"})
state = executor.run_one(cfg, f"{JID}.json")
why = (next((h for h in record.history(cfg, 10) if h["id"] == JID), {}) or {}).get("error") or ""
ok(state == "refused" and "is stale" in why,
   f"a plan id the ROW agrees with but the host no longer computes -> refused: {why[:110]!r}")
ok(mode_in(COMPOSE_AT) == "fast" and os.listdir(cfg.spool) == [],
   "…the file was not touched, and the request was claimed")

print()
print("── THE REVERT, as a unit: the old value goes back ────────────────")
# ConfigExecution.rollback() with no docker. The recipe and the health-and-canary
# check are the only two things it reaches into the box with, so those are
# stubbed; everything else is the real thing, and THE FILE IS REAL. What this
# holds that checks/e2e_config.py also holds end to end is the part a mutation
# can be planted on cheaply: that the value written back is the OLD one, read off
# the line this job itself wrote.
RECIPES: list[str] = []


def fake_recipe(self, timeout=None):
    RECIPES.append("ran")


def fake_check(self, image_id, phase):
    return True, "stubbed: healthy, canaries green", True


executor.Execution._recipe = fake_recipe
executor.Execution.check = fake_check


def path_of() -> str:
    return os.path.join(RP, "compose.yml")


def mode_now() -> str:
    return re.search(r"^      MODE: (\S+)$", open(path_of(), encoding="utf-8").read(), re.M).group(1)


fresh = configvalue.plan("web", "MODE", cfg=cfg, catalog=tcat, available=A)
rec = record.Recorder(cfg, record.new_job(
    {"jobId": "d" * 32, "component": "web", "planId": fresh["id"], "requestedBy": "me@example.com",
     "requestedAt": "2026-10-11T10:00:00Z"}, "d" * 32 + ".json", record.CONFIG_STEPS))
ex = configvalue.ConfigExecution(cfg, rec, tcat.components["web"], fresh, "slow")
ex.step("edit", ex.edit)
ok(mode_now() == "slow" and ex.edited, f"the edit wrote the new value: MODE: {mode_now()}")
state = ex.rollback(RuntimeError("the canary said no"))
ok(state == "rolled_back", f"the job's result is rolled_back ({state})")
ok(mode_now() == "fast", f"THE OLD VALUE IS BACK: MODE: {mode_now()}")
ok(subprocess.run(["git", "status", "--porcelain"], cwd=RP, capture_output=True,
                  text=True).stdout.strip() == "",
   "…and the tree is clean, so nothing is left pending")
ok(len(RECIPES) == 1, f"the recipe ran once, to put the old value into effect ({len(RECIPES)})")
steps = {s["name"]: s["state"] for s in rec.job["steps"]}
ok(steps.get("rollback") == "ok" and "restore" not in steps,
   f"a `rollback` step, and no `restore` step at all: {steps}")
ok("is back to fast" in (rec.job.get("note") or "") and "clean again" in (rec.job.get("note") or ""),
   f"the note says the value is back and the tree is clean: {(rec.job.get('note') or '')[:120]!r}")

print()
print("── NO RESTORE: there is no path from a config job to one ─────────")
src = open(os.path.join(SVC, "updater", "configvalue.py"), encoding="utf-8").read()
code = "\n".join(ln for ln in src.splitlines() if not ln.lstrip().startswith("#"))
ok(".restore(" not in code and "always_restore" not in code,
   "configvalue.py never calls a class's restore, and never reads always_restore - a config job "
   "cannot lose data, because a restore is the only step that can")
ok("NO DATA RESTORE" in src, "…and the branch where an image job WOULD restore says so in words")
ok("restore" not in record.CONFIG_STEPS and "edit" in record.CONFIG_STEPS
   and "pull" not in record.CONFIG_STEPS,
   f"the job's step list has an `edit` where an image job pulls, and no `restore` to reach: "
   f"{record.CONFIG_STEPS}")

print()
print("── A VALUE SETTINGS HOLDS: rows, re-derivation, spool, the job ───")
# envapply.py. Its own throwaway repo: one component whose compose lines are
# `${VAR}` pointers into Settings, a second service of the same project pointing
# at one of them, and a key whose var the store never takes over HTTP. The
# store's half is a real rendered.env under a temporary STATE_ROOT; docker is
# tables, as above.
import dataclasses  # noqa: E402
import json as _json  # noqa: E402

from updater import envapply, install  # noqa: E402

CANARY_OLD = "old-Secret-c4n4ry-0001"
CANARY_NEW = "new-Secret-c4n4ry-0002"
ETMP = tempfile.mkdtemp(prefix="bothy-envapply-unit-")
EORIGIN, ERP = os.path.join(ETMP, "origin.git"), os.path.join(ETMP, "repo")
os.environ["STATE_ROOT"] = os.path.join(ETMP, "stateroot")
for _k in ("GF_SMTP_HOST", "GF_SMTP_PASSWORD", "GF_SMTP_FROM_NAME"):
    os.environ.pop(_k, None)


def egit(*args: str) -> str:
    return subprocess.run([*GIT, *args], cwd=ERP, check=True, capture_output=True, text=True).stdout.strip()


ECOMPOSE = """name: e
services:
  app:
    image: example.invalid/app:1.0.0
    container_name: e-app
    environment:
      GF_SMTP_HOST: ${GF_SMTP_HOST:-}
      GF_SMTP_PASSWORD: ${GF_SMTP_PASSWORD:-}
      GF_SMTP_FROM_NAME: ${GF_SMTP_FROM_NAME:-Grafana}
      ADMIN_PASSWORD: ${POSTGRES_PASSWORD}
      MODE: fast
  mail:
    image: example.invalid/mail:1.0.0
    container_name: e-mail
    environment:
      RELAY: ${GF_SMTP_HOST:-localhost}
"""
ECAT = BASE.split("[components.web]")[0] + """
[components.app]
title = "App"
class = "stateless"
source = "image"
pins = ["compose.yml:app"]
apply = "just up-e"
dependants = []
changelog = "https://example.invalid/app/v{version}"
channel = "manual"
one_way = false
verify = ["ok"]

[config_reasons.secret]
label = "A credential"
keys = [".*PASSWORD.*"]
meaning = "It is a credential, or it names where one is read from."

[config_reasons.env-indirection]
label = "Written in .env"
keys = ["GF_SMTP_.*"]
meaning = "Its value is written in the gitignored `.env`, and the compose line only points at it."

[config_reasons.rest]
label = "Not measured"
keys = []
files = []
meaning = "Nobody has measured what a wrong value here would do, so it is not offered."

[config_keys.app.MODE]
service = "app"
pattern = "fast|slow"
meaning = "How hard the app tries, which nothing else depends on."
"""
subprocess.run(["git", "init", "-q", "--bare", "-b", "main", EORIGIN], check=True)
subprocess.run(["git", "clone", "-q", EORIGIN, ERP], check=True, capture_output=True)
egit("checkout", "-q", "-b", "main")
with open(os.path.join(ERP, "compose.yml"), "w") as fh:
    fh.write(ECOMPOSE)
with open(os.path.join(ERP, "updates.toml"), "w") as fh:
    fh.write(ECAT)
with open(os.path.join(ERP, ".gitignore"), "w") as fh:
    fh.write(".env\n")
egit("add", ".")
egit("commit", "-q", "-m", "e")
egit("push", "-q", "origin", "main")
with open(os.path.join(ERP, ".env"), "w") as fh:
    fh.write("GF_SMTP_HOST=smtp.dotenv.example\n")

ALL = frozenset({"secret", "env-indirection"})
ecfg = Config(repo=ERP, catalog=os.path.join(ERP, "updates.toml"), state=os.path.join(ETMP, "state"),
              backups=os.path.join(ETMP, "backups"), textfile=os.path.join(ETMP, "textfile"), unlocked=ALL)
os.makedirs(ecfg.spool, mode=0o700)
ecat = updates.load(ecfg.catalog)
RENDERED = os.path.join(os.environ["STATE_ROOT"], "bothy", "settings", "run", "rendered.env")
os.makedirs(os.path.dirname(RENDERED))


def render(**kv: str) -> None:
    with open(RENDERED, "w") as fh:
        fh.write("# rendered by bothy-settings\n" + "".join(f"{k}='{v}'\n" for k, v in kv.items()))
    os.chmod(RENDERED, 0o600)


# What each container RUNS. The fake recipe recreates both services of project
# `e` from the chain `just` would read, with an ENVIRONMENT override on top -
# which is exactly what the rollback passes.
CENV = {"e-app": {"GF_SMTP_HOST": "smtp.dotenv.example", "GF_SMTP_PASSWORD": CANARY_OLD,
                  "GF_SMTP_FROM_NAME": "Grafana", "ADMIN_PASSWORD": "pg", "MODE": "fast"},
        "e-mail": {"RELAY": "smtp.dotenv.example"}}
ERUN = {"e-app": ("example.invalid/app:1.0.0", "sha256:" + "a" * 64),
        "e-mail": ("example.invalid/mail:1.0.0", "sha256:" + "b" * 64)}
EDRIFT: set[str] = set()


def e_container(name):
    if name not in ERUN:
        return None
    img, iid = ERUN[name]
    return {"name": name, "image": img, "imageId": iid, "state": "running", "health": "healthy",
            "labels": {"com.docker.compose.project": "e", "com.docker.compose.service": name[2:]}}


def e_project(repo, name, pin_file, pin_service):
    want = {s: f"want-{s}" for s in ("app", "mail", "other")}
    return {"project": "e", "files": [os.path.join(repo, "compose.yml")], "wd": repo, "want": want,
            "have": {s: (f"old-{s}" if s in EDRIFT else f"want-{s}") for s in want}}


hostio.container = e_container
hostio.compose_project = e_project
hostio.container_env = lambda name: dict(CENV[name]) if name in CENV else None
hostio.docker_root = lambda: ETMP

ECALLS: list[dict] = []
BREAK = {"verify": False}


def e_recipe(self, timeout=None, env=None):
    ECALLS.append(dict(env or {}))
    saved = {k: os.environ.get(k) for k in (env or {})}
    os.environ.update(env or {})
    try:
        host, _ = envapply.effective("GF_SMTP_HOST", ":-", "", ERP)
        relay, _ = envapply.effective("GF_SMTP_HOST", ":-", "localhost", ERP)
        pw, _ = envapply.effective("GF_SMTP_PASSWORD", ":-", "", ERP)
    finally:
        for k, v in saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
    CENV["e-app"].update(GF_SMTP_HOST=host, GF_SMTP_PASSWORD=pw)
    CENV["e-mail"]["RELAY"] = relay


def e_check(self, image_id, phase):
    if BREAK["verify"] and phase == "verify":
        return False, f"canary failed - and the bad output echoed {CANARY_NEW}", True
    return True, "stubbed: healthy, canaries green", True


def e_snapshot(self, into=None):
    os.makedirs(ecfg.snapshots, mode=0o700, exist_ok=True)
    d = os.path.join(ecfg.snapshots, f"snap-{len(os.listdir(ecfg.snapshots))}")
    os.makedirs(d, mode=0o700)
    self.rec.set(snapshot=d)
    return f"{d}: stubbed"


executor.Execution._recipe = e_recipe
executor.Execution.check = e_check
executor.Execution.snapshot = e_snapshot
executor.Execution._backups = lambda self: "backups: stubbed"
render(GF_SMTP_PASSWORD=CANARY_NEW)

# ── the rows the host writes ──
erows = {(r["service"], r["key"]): r for r in configvalue.rows("app", cfg=ecfg, catalog=ecat, available=A,
                                                                unlocked=ALL)}
h_row, p_row = erows[("app", "GF_SMTP_HOST")], erows[("app", "GF_SMTP_PASSWORD")]
ok(h_row["editable"] is False and h_row["store"]["var"] == "GF_SMTP_HOST"
   and h_row["store"]["secret"] is False and h_row["store"]["value"] == "smtp.dotenv.example"
   and h_row["store"]["source"] == ".env" and h_row["store"]["planId"],
   f"an unlocked non-secret pointer: never a splice, a `store` field with the effective value and where it "
   f"comes from: {h_row['store'].get('source')}")
ok(p_row["store"]["secret"] is True and "value" not in p_row["store"] and p_row["store"]["source"] == "store"
   and p_row["store"]["planId"],
   "an unlocked SECRET pointer: a `store` field that carries NO value at all")
ok(sorted(p_row["store"]["services"]) == ["app"] and sorted(h_row["store"]["services"]) == ["app", "mail"],
   f"the services that change are every one pointing at the var: {h_row['store'].get('services')}")
ok(erows[("app", "GF_SMTP_FROM_NAME")]["store"]["source"] == "default"
   and erows[("app", "GF_SMTP_FROM_NAME")]["store"]["value"] == "Grafana",
   "a var nothing sets resolves to the pointer's default, and says so")
adm = erows[("app", "ADMIN_PASSWORD")]
ok("store" not in adm and adm.get("storeNever") == "POSTGRES_PASSWORD",
   "a pointer at a NEVER_HTTP var stays locked, and says which var - no store field")
ok("store" not in erows[("app", "MODE")], "an allowlisted literal is a splice row, never a store row")
lrows = {(r["service"], r["key"]): r for r in configvalue.rows("app", cfg=ecfg, catalog=ecat, available=A,
                                                                unlocked=frozenset({"env-indirection"}))}
ok("store" not in lrows[("app", "GF_SMTP_PASSWORD")] and "store" in lrows[("app", "GF_SMTP_HOST")],
   "with `secret` locked, the secret's row has no store field; the non-secret one still does")
ok(all("store" not in r for r in configvalue.rows("app", cfg=ecfg, catalog=ecat, available=A,
                                                   unlocked=frozenset())),
   "everything locked: no row carries a store field")
blob = _json.dumps(list(erows.values()))
ok(CANARY_NEW not in blob and CANARY_OLD not in blob,
   "no secret value - the store's or the running one - is anywhere in the host's rows")

# ── bothy-ops re-derives every part of a host's store field ──
served = updates._config_row({"component": "app", **p_row}, ecat)
ok(served["store"]["secret"] is True and "value" not in served["store"] and served["store"]["planId"],
   "bothy-ops serves the secret's store field, with no value")
ok(updates._config_row({"component": "app", **h_row}, ecat)["store"]["value"] == "smtp.dotenv.example",
   "…and the non-secret's effective value")
forged = {"component": "app", **p_row, "store": {**p_row["store"], "value": CANARY_NEW}}
ok("value" not in updates._config_row(forged, ecat)["store"],
   "a host row that SMUGGLES a value into a secret's field: bothy-ops drops it")
for label, bad_row in [
    ("the secret flag flipped", {**p_row, "store": {**p_row["store"], "secret": False}}),
    ("a NEVER_HTTP var", {**p_row, "store": {**p_row["store"], "var": "POSTGRES_PASSWORD"}}),
    ("a var that is not an env key", {**p_row, "store": {**p_row["store"], "var": "NOT_A_FIELD"}}),
    ("a category this catalog does not derive",
     {**p_row, "store": {**p_row["store"], "category": "env-indirection"}}),
    ("another service", {**p_row, "store": {**p_row["store"], "service": "mail"}}),
    ("a key that is not a store category",
     {**erows[("app", "MODE")], "store": {**p_row["store"], "key": "MODE"}}),
]:
    ok("store" not in updates._config_row({"component": "app", **bad_row}, ecat),
       f"a FORGED host store field is served locked: {label}")
ok(updates._config_row({"component": "app", **adm}, ecat).get("storeReason") == updates.STORE_NEVER_TEXT,
   "a NEVER_HTTP pointer is served with bothy-ops' own sentence saying why")


# ── the request writer's refusals (bothy-ops) ──
class _H:
    pass


def asked(who: str, body: dict):
    try:
        updates.request_env_apply(_H(), who, body)
    except updates.Refused as e:
        return e
    return None


EB = {"kind": "env-apply", "component": "app", "service": "app", "key": "GF_SMTP_HOST", "confirm": True}
for body, status, label in [
    ({k: v for k, v in EB.items() if k != "confirm"}, 400, "no confirm"),
    ({**EB, "value": "x"}, 400, "a VALUE in the request - it never carries one"),
    ({**EB, "service": "a b"}, 400, "a malformed service"),
]:
    e = asked("me@example.com", body)
    ok(e is not None and e.status == status, f"request: {label} -> {getattr(e, 'status', 'ALLOWED')}")
e = asked("auto", EB)
ok(e is not None and e.status == 403, "request: the night job's actor is refused, 403")
_saved = (updates.CATALOG, updates.UPDATES_DIR)
updates.CATALOG, updates.UPDATES_DIR = ecat, ecfg.state
hostio.ensure_dir(ecfg.configs, 0o700)
hostio.write_json(os.path.join(ecfg.configs, "app.json"), {
    "version": 1, "component": "app", "ok": True, "discoveredAt": A["generatedAt"],
    "rows": [adm, {**erows[("app", "MODE")], "store": {**p_row["store"], "key": "MODE"}}]})
for key, label in (("ADMIN_PASSWORD", "a NEVER_HTTP pointer"), ("MODE", "a forged store field on a literal")):
    e = asked("me@example.com", {**EB, "key": key})
    ok(e is not None and e.status == 403, f"request: {label} -> {getattr(e, 'status', 'ALLOWED')} "
                                          f"({str(e)[:90]})")
updates.CATALOG, updates.UPDATES_DIR = _saved

# ── the spool, on the host ──
pid = p_row["store"]["planId"]
edoc = {"version": 1, "component": "app", "ok": True, "discoveredAt": A["generatedAt"],
        "rows": list(erows.values())}


def ereq(**kw) -> dict:
    d = {"v": 1, "jobId": "e" * 32, "kind": "env-apply", "component": "app", "service": "app",
         "key": "GF_SMTP_PASSWORD", "planId": pid, "confirm": True, "requestedBy": "me@example.com",
         "requestedAt": "2026-12-03T10:00:00Z"}
    d.update(kw)
    return d


ok(spool.is_env_apply(ereq()) and not spool.is_config(ereq())
   and spool.validate_shape(ereq(), "e" * 32 + ".json") is not None,
   "an env-apply request is told apart by its `kind`, and its exact shape passes")
ok(spool.validate_against_env(ereq(), ecat, edoc, ALL) is not None, "…and it validates against the host's row")
refused(lambda: spool.validate_shape({**ereq(), "value": "x"}, "e" * 32 + ".json"), "not ['component'",
        "an env-apply request carrying a VALUE is malformed", exc=spool.Invalid)
for kw, unl, needle, label in [
    ({}, frozenset({"env-indirection"}), "locked", "RELOCKED between the row and the claim"),
    ({"requestedBy": "auto"}, ALL, "never automatic", "the night job's actor"),
    ({"planId": "f" * 24}, ALL, "not the current plan", "a stale plan id"),
    ({"key": "ADMIN_PASSWORD"}, ALL, "not a value settings holds", "a NEVER_HTTP row"),
    ({"service": "mail"}, ALL, "no config row", "a service the row is not for"),
]:
    refused(lambda kw=kw, unl=unl: spool.validate_against_env(ereq(**kw), ecat, edoc, unl), needle,
            f"spool: {label}", exc=spool.Invalid)
refused(lambda: envapply.plan("app", "app", "ADMIN_PASSWORD", cfg=ecfg, catalog=ecat, unlocked=ALL),
        "not a key settings takes", "plan: a NEVER_HTTP var has no plan")
refused(lambda: envapply.plan("app", "app", "GF_SMTP_PASSWORD", cfg=ecfg, catalog=ecat,
                              unlocked=frozenset({"env-indirection"})),
        "locked", "plan: relocked, no plan")


# ── the job ──
def ejob(jid: str):
    fresh = envapply.plan("app", "app", "GF_SMTP_PASSWORD", cfg=ecfg, catalog=ecat, unlocked=ALL)
    rec_ = record.Recorder(ecfg, record.new_job(
        {"jobId": jid, "component": "app", "planId": fresh["id"], "requestedBy": "me@example.com",
         "requestedAt": "2026-12-03T10:00:00Z"}, jid + ".json", record.ENV_STEPS))
    return envapply.EnvExecution(ecfg, rec_, ecat.components["app"], fresh), rec_


def record_text(rec_) -> str:
    out = _json.dumps(rec_.job)
    for p_ in (ecfg.status_file, ecfg.history_file, ecfg.audit_file):
        try:
            out += open(p_, encoding="utf-8").read()
        except OSError:
            pass
    return out


ex_, rec_ = ejob("1" * 32)
ECALLS.clear()
st_ = ex_.go()
ok(st_ == "succeeded" and CENV["e-app"]["GF_SMTP_PASSWORD"] == CANARY_NEW and ECALLS == [{}],
   f"SUCCESS: the recipe ran once with nothing added to its environment, and the service runs what Settings "
   f"holds ({st_}: {rec_.job.get('error')})")
snap = os.path.join(rec_.job.get("snapshot") or "/nonexistent", "env.json")
ok(os.path.exists(snap) and oct(os.stat(snap).st_mode & 0o777) == "0o600"
   and _json.load(open(snap))["oldValue"] == CANARY_OLD,
   "the OLD value is in <snapshot>/env.json, 0600 - the one place it is written")
ok(CANARY_OLD not in record_text(rec_) and CANARY_NEW not in record_text(rec_),
   "…and in no record, step, note, history line or audit line")

ex_, rec_ = ejob("2" * 32)
ok(ex_.go() == "refused" and "nothing to apply" in (rec_.job.get("error") or ""),
   f"NOTHING TO APPLY: the container already runs what Settings gives -> refused: "
   f"{(rec_.job.get('error') or '')[:90]!r}")

render(GF_SMTP_PASSWORD=CANARY_OLD + "x")
ex_, rec_ = ejob("3" * 32)
ex_.cfg = dataclasses.replace(ecfg, unlocked=frozenset({"env-indirection"}))
ok(ex_.go() == "refused" and "locked" in (rec_.job.get("error") or ""),
   f"RELOCKED between the claim and pre-flight -> refused: {(rec_.job.get('error') or '')[:90]!r}")

EDRIFT.add("other")
ex_, rec_ = ejob("4" * 32)
ok(ex_.go() == "refused" and "other" in (rec_.job.get("error") or ""),
   "SCOPE: another service of the project with a pending change refuses it; the ones pointing at the var do not")
EDRIFT.clear()

# Verify fails: the old value goes back through the recipe's ENVIRONMENT.
CENV["e-app"]["GF_SMTP_PASSWORD"] = CANARY_OLD
render(GF_SMTP_PASSWORD=CANARY_NEW)
BREAK["verify"] = True
ECALLS.clear()
ex_, rec_ = ejob("5" * 32)
st_ = ex_.go()
BREAK["verify"] = False
ok(st_ == "rolled_back", f"a verify that fails ends rolled_back ({st_})")
ok(ECALLS == [{}, {"GF_SMTP_PASSWORD": CANARY_OLD}],
   "the rollback ran the recipe AGAIN with VAR=<the old value> in its environment")
ok(CENV["e-app"]["GF_SMTP_PASSWORD"] == CANARY_OLD, "…and the service runs the previous value again")
note = rec_.job.get("note") or ""
ok("Settings still" in note and "next" in note and "set it back" in note.lower(),
   f"the note says Settings still holds the new value and the next `just up` would apply it: {note[:120]!r}")
steps_ = {s["name"]: s["state"] for s in rec_.job["steps"]}
ok(steps_.get("rollback") == "ok" and "restore" not in steps_ and "edit" not in steps_,
   f"a `rollback` step, no `restore`, no `edit`: {steps_}")
ok(CANARY_OLD not in record_text(rec_) and CANARY_NEW not in record_text(rec_),
   "THE CANARY: neither secret value is anywhere in the job record, the history or the audit log - even though "
   "the failing check's own detail echoed the new one")

# The claim path, end to end through run_one: a stale plan id is refused there.
hostio.write_json(os.path.join(ecfg.configs, "app.json"), {**edoc})
hostio.write_json(ecfg.available, A)
hostio.write_json(os.path.join(ecfg.spool, "6" * 32 + ".json"), ereq(jobId="6" * 32, planId="d" * 24))
st_ = executor.run_one(ecfg, "6" * 32 + ".json")
ok(st_ == "refused", f"run_one: a request whose plan id is not the host row's is refused ({st_})")
hostio.write_json(os.path.join(ecfg.spool, "7" * 32 + ".json"), ereq(jobId="7" * 32))
st_ = executor.run_one(ecfg, "7" * 32 + ".json")
h7 = next((h for h in record.history(ecfg, 20) if h["id"] == "7" * 32), {})
ok(st_ == "succeeded" and CENV["e-app"]["GF_SMTP_PASSWORD"] == CANARY_NEW
   and [s["name"] for s in _json.load(open(ecfg.status_file))["job"]["steps"]] == [
       "validate", "preflight", "snapshot", "apply", "verify", "record"],
   f"run_one: claimed, the plan recomputed, the ENV step list, applied ({st_}: {h7.get('error')})")
ok(updates._job(h7, steps=False) is not None and CANARY_NEW not in _json.dumps(h7),
   "…its history line is one bothy-ops serves, and carries no value")
src_e = open(os.path.join(SVC, "updater", "envapply.py"), encoding="utf-8").read()
code_e = "\n".join(ln for ln in src_e.splitlines() if not ln.lstrip().startswith("#"))
ok(".restore(" not in code_e and "always_restore" not in code_e and "restore" not in record.ENV_STEPS,
   "envapply.py has no path to a data restore")
ok("apps/bothy-settings/bothy_settings/envkeys.py" in install.UPDATER_PATHS,
   "envkeys.py is installed beside the updater, which loads it by path")

print()
print(f"config-value units: {'all passed' if not fails else str(len(fails)) + ' FAILED'}")
sys.exit(1 if fails else 0)
