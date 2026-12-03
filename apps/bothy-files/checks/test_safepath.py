#!/usr/bin/env python3
"""Truth table for the write tier's security boundary.

Run: python3 checks/test_safepath.py

Every case here is an attack that must be REFUSED, or a legitimate edit that must
be ALLOWED. The point of the file is the first kind: a guard nobody has watched
reject something is a guard nobody should trust, and this repo has now been
bitten four times by checks that ran, were confident, and reported the opposite
of the truth.

The symlink cases are the ones that matter most, because they are the ones a
string-inspecting implementation passes cleanly. They are built on a REAL
filesystem with REAL symlinks rather than mocked, since mocking the thing under
test would prove only that the mock behaves as written.
"""
import os
import shutil
import sys
import tempfile

_SVC = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
_COMMON = os.path.join(os.path.dirname(_SVC), "bothy-common")
sys.path.insert(0, _SVC)
sys.path.insert(0, _COMMON)

# The policy is loaded at import and validates that every root is a real
# directory - so importing safepath on the HOST, where /repos/* does not exist,
# now fails by design. That is the fail-closed behaviour working; it just means
# this file has to bring its own policy.
#
# Which it should anyway. A unit test of the boundary that depends on the
# PRODUCTION policy tests two things at once and fails for the wrong reason when
# somebody edits a root. These cases override ROOTS per-section regardless; the
# policy below exists only to satisfy the loader.
_BOOT = tempfile.mkdtemp(prefix="safepath-boot-")
_POLICY = os.path.join(_BOOT, "policy.toml")
with open(_POLICY, "w") as _f:
    _f.write(
        f'[roots.docs]\npath = "{_BOOT}"\nwritable = true\n'
        f'[deny]\n'
        f'components = [".git", ".ssh", ".gnupg", "secrets", "node_modules", ".venv", "venv",'
        f' "__pycache__", ".mypy_cache", ".pytest_cache", "dist", "build",'
        f' ".next", ".turbo", ".cache", "target"]\n'
        f'[sensitive]\n'
        f'file_patterns = [".env", ".env.*", "*.env", "*.pem", "*.key", "*.p12",'
        f' "*.pfx", "*.jks", "*.keystore", "id_rsa", "id_dsa", "id_ecdsa",'
        f' "id_ed25519", "*.ppk", "*.kdbx", "*.gpg", "*.asc", ".netrc", ".pgpass",'
        f' ".htpasswd", ".git-credentials", "credentials", "credentials.*",'
        f' "*secret*", "*password*", "*.sqlite", "*.db", "realm-*.json",'
        f' "*-realm.json", "realm.json"]\n'
        f'wordy_patterns = ["*secret*", "*password*"]\n'
        f'prose_suffixes = [".md", ".markdown", ".rst"]\n'
        f'allow_files = [".env.example", ".env.sample", ".env.template",'
        f' ".env.test.example", ".env.local.template", ".env.production.template",'
        f' ".env.defaults"]\n'
        f'[[write.caution]]\nmatch = ["edge/dynamic/*.yml"]\n'
        f'level = "critical"\nnote = "go templates"\n'
        f'[[write.caution]]\nmatch = ["**/*.yml"]\n'
        f'level = "caution"\nnote = "service config"\n'
        f'[snapshots]\npath = "{_BOOT}"\n'
        # The config patcher's section (bothy-config merged in, 2026-09). Its
        # truth table is the last section of this file; this only has to load.
        f'[config]\nroots = ["docs"]\nsuffixes = [".yml", ".yaml"]\n'
        f'deny_prefixes = ["edge/dynamic/"]\n'
        f'deny_relpaths = ["monitoring/prometheus-web.yml"]\n'
        f'[config.fields]\n"dev.portal.project" = {{ kind = "compose-label" }}\n'
        f'[config.snapshots]\npath = "{_BOOT}"\n')
os.environ.setdefault("POLICY_FILE", _POLICY)

from bothy_common import safepath  # noqa: E402

bad = 0
def check(label, fn, *, expect_refused):
    global bad
    try:
        fn()
        ok = not expect_refused
        detail = "allowed"
    except safepath.PathRefused as e:
        ok = expect_refused
        detail = f"refused ({e})"
    except Exception as e:  # noqa: BLE001
        ok = False
        detail = f"UNEXPECTED {type(e).__name__}: {e}"
    if not ok:
        bad += 1
    want = "refuse" if expect_refused else "allow"
    print(f"{'PASS' if ok else 'FAIL'}  {label:<52} want={want:<7} {detail}")


tmp = tempfile.mkdtemp(prefix="safepath-")
root = os.path.join(tmp, "docs")
os.makedirs(os.path.join(root, "kb"))
os.makedirs(os.path.join(root, ".git"))
# A sibling whose name is a PREFIX of the root - the trailing-separator case.
os.makedirs(os.path.join(tmp, "docs-secret"))
open(os.path.join(root, "index.md"), "w").write("# hi\n")
open(os.path.join(root, "kb", "dns.md"), "w").write("# dns\n")
open(os.path.join(root, ".git", "config"), "w").write("[remote]\n")
open(os.path.join(tmp, "docs-secret", "keys.md"), "w").write("secret\n")
open(os.path.join(tmp, "outside.md"), "w").write("outside\n")
open(os.path.join(root, "script.sh"), "w").write("echo hi\n")

# Real symlinks, planted inside the root.
os.symlink(os.path.join(tmp, "outside.md"), os.path.join(root, "escape.md"))
os.symlink(tmp, os.path.join(root, "up"))
os.symlink(os.path.join(root, ".git"), os.path.join(root, "gitlink"))

safepath.ROOTS["docs"] = root
safepath.GIT_ROOTS["docs"] = root
R = lambda p, w=False: (lambda: safepath.resolve("docs", p, for_write=w))  # noqa: E731

print("── legitimate edits must work ──────────────────────────────────────")
check("a file at the root",              R("index.md"),        expect_refused=False)
check("a file in a subdirectory",        R("kb/dns.md"),       expect_refused=False)
check("writing a markdown file",         R("kb/dns.md", True), expect_refused=False)
check("a file that does not exist yet",  R("kb/new.md", True), expect_refused=False)

print("\n── climbing out ────────────────────────────────────────────────────")
check("dot-dot to the parent",           R("../outside.md"),          expect_refused=True)
check("dot-dot after a real prefix",     R("kb/../../outside.md"),    expect_refused=True)
check("deep dot-dot to /etc",            R("../../../../etc/passwd"), expect_refused=True)
check("an absolute path",                R("/etc/passwd"),            expect_refused=True)
# join() would silently discard the root for an absolute path, so this is the
# case that turns "read a doc" into "read anything".
check("absolute path to a real secret",  R("/etc/shadow"),            expect_refused=True)

print("\n── symlinks (a string check passes ALL of these) ────────────────────")
check("symlink pointing outside",        R("escape.md"),        expect_refused=True)
check("writing through that symlink",    R("escape.md", True),  expect_refused=True)
check("path THROUGH a symlinked dir",    R("up/outside.md"),    expect_refused=True)
check("symlink into .git",               R("gitlink/config"),   expect_refused=True)

print("\n── inside the root, but not content ────────────────────────────────")
check(".git by name",                    R(".git/config"),      expect_refused=True)
check("nested .git at depth",            R("kb/../.git/config"), expect_refused=True)

print("\n── the name-prefix trap ────────────────────────────────────────────")
# Without the trailing separator in the startswith() check, "/tmp/x/docs-secret"
# starts with "/tmp/x/docs" and this would be served.
check("sibling dir sharing a prefix",    R("../docs-secret/keys.md"), expect_refused=True)

print("\n── write is no longer narrower than read, by extension ─────────────")
# It used to be: an allowlist of prose suffixes meant a shell script or a compose
# file could be READ and not WRITTEN. That is gone - [write] in policy.toml has
# the reasoning - so these now assert the OPPOSITE of what they used to, which is
# the point of leaving them here rather than deleting them. If a future change
# re-narrows writes by extension, these are what notice.
#
# Write is still narrower than read in every way that is a boundary rather than a
# preference: a read-only root, a symlink, and anything outside a root. Those are
# tested above and did not move.
check("reading a shell script",          R("script.sh"),        expect_refused=False)
check("WRITING a shell script",          R("script.sh", True),  expect_refused=False)
check("writing a compose file",          R("compose.yml", True), expect_refused=False)

print("\n── repo is mounted, but only the content dir is editable ───────────")
# The compose file mounts the WHOLE stacks repo, because git needs .git at the
# toplevel to commit. If ROOTS pointed at the repo instead of at docs/, every
# markdown file in the repo would become editable from a browser and nothing
# would look different. This asserts the two are genuinely separate.
repo = os.path.join(tmp, "repo")
os.makedirs(os.path.join(repo, "docs", "kb"))
os.makedirs(os.path.join(repo, ".git"))
open(os.path.join(repo, "README.md"), "w").write("# repo readme\n")
open(os.path.join(repo, "docs", "page.md"), "w").write("# page\n")
safepath.ROOTS["docs"] = os.path.join(repo, "docs")
safepath.GIT_ROOTS["docs"] = repo

check("a doc inside the content dir",    R("page.md"),              expect_refused=False)
check("README.md at the REPO toplevel",  R("../README.md"),         expect_refused=True)
check("writing README.md at toplevel",   R("../README.md", True),   expect_refused=True)
check("the repo's own .git",             R("../.git/config"),       expect_refused=True)

# git must still be pointed at the repo, or commits fail even though paths resolve.
res = safepath.resolve("docs", "page.md")
gr_ok = res.git_root == os.path.realpath(repo)
rel_ok = res.git_relpath == os.path.join("docs", "page.md")
print(f"{'PASS' if gr_ok else 'FAIL'}  {'git_root is the repo toplevel':<52} "
      f"want=allow   {res.git_root}")
print(f"{'PASS' if rel_ok else 'FAIL'}  {'git_relpath is repo-relative':<52} "
      f"want=allow   {res.git_relpath}")
bad += (0 if gr_ok else 1) + (0 if rel_ok else 1)

safepath.ROOTS["docs"] = root      # restore for the remaining cases
safepath.GIT_ROOTS["docs"] = root

print("\n── SECRETS: served, and MARKED rather than hidden ──────────────────")
# These used to be REFUSED. They are served now and labelled instead - see
# [sensitive] in policy.toml for the decision and for its one consequence that
# is not "my box, my files": ~/stacks/.env carries OAUTH2_COOKIE_SECRET, so
# being able to read it is equivalent to holding every role.
#
# What is tested here is therefore the LABEL, on exactly the names that used to
# be refused. A mark that silently stopped matching would restore none of the
# old protection and remove all of the new warning, and would look like nothing
# at all in a diff.
for name in [".env", ".env.production", ".env.local", "id_ed25519", "id_rsa",
             "key.pem", "cert.key", "server.p12", ".netrc", ".pgpass",
             ".git-credentials", "credentials.json", "my-secrets.yml",
             "db_password.txt", "sessions.sqlite", "app.db", "Key.PEM"]:
    open(os.path.join(root, name), "w").write("SENSITIVE\n")
    check(f"secret served: {name}", R(name), expect_refused=False)
    marked = safepath.is_sensitive_name(name)
    bad += 0 if marked else 1
    print(f"{'PASS' if marked else 'FAIL'}  {'  ...and marked sensitive: ' + name:<52} "
          f"want=True    {marked}")

# ...but a committed template is the file you READ to learn what to set, and
# hiding it makes the explorer worse for no gain. Allowed BY NAME so the
# exception can never widen to .env.production.
for name in [".env.example", ".env.sample", ".env.template"]:
    open(os.path.join(root, name), "w").write("PASSWORD=changeme\n")
    check(f"template allowed: {name}", R(name), expect_refused=False)

# A symlink NAMED innocuously but POINTING at a secret must be refused for what
# it reaches. This is the case that a name-only deny-list passes cleanly.
open(os.path.join(tmp, "real.env"), "w").write("SECRET=1\n")
os.symlink(os.path.join(tmp, "real.env"), os.path.join(root, "harmless.md"))
check("symlink named .md pointing at a secret", R("harmless.md"), expect_refused=True)

print("\n── prose is not a secret just because of a word in its name ────────")
# Found by running collect() over the real tree: a documentation page called
# "Change Password.md" was being hidden as a secret by the `*password*` pattern.
# `.md`/`.rst` are formats you write ABOUT credentials in; `.txt` is a format
# people leave them in, so it stays denied.
for name, want_marked in [
    ("Change Password.md", False), ("secrets.md", False), ("password.rst", False),
    ("db_password.txt", True), ("my-secrets.yml", True), ("api_secret.json", True),
]:
    open(os.path.join(root, name), "w").write("x\n")
    # Everything is served now, so the question is only whether it is LABELLED -
    # and a label on every page that merely mentions a password is a label
    # nobody reads, which is the same failure the refusal had.
    check(f"served: {name}", R(name), expect_refused=False)
    got = safepath.is_sensitive_name(name)
    ok = got is want_marked
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {'  marked: ' + name:<52} "
          f"want={str(want_marked):<7} {got}")

print("\n── archive manifests: collect() == what resolve() allows ───────────")
# THE invariant. collect() owns the walk precisely so a second implementation
# cannot forget the per-entry check; mutation-testing it by deleting the
# resolve() call puts .env straight into a downloadable archive (verified: 647
# members instead of 641, .env present).
os.makedirs(os.path.join(root, "sub"), exist_ok=True)
open(os.path.join(root, "sub", "ok.md"), "w").write("fine\n")
members, skipped = safepath.collect("docs", "", max_entries=10_000, max_total=10**12,
                                    for_archive=True)
names = {m.res.relpath for m in members}
denied_reasons = {s["path"]: s["why"] for s in skipped}
# AN ARCHIVE IS NOT A READ. Credential files are SERVED now - open ~/stacks/.env
# in the explorer and you get it - but they are still excluded from bulk
# downloads, because a zip is produced by one click on a parent folder and then
# travels somewhere nobody re-reads it. This is the single place where the
# `sensitive` mark is a refusal rather than a label, and it is the assertion that
# keeps the two apart.
for planted in [".env", "key.pem", "id_ed25519"]:
    ok = planted not in names
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {'excluded from a manifest: ' + planted:<52} "
          f"want=absent  {denied_reasons.get(planted, 'MISSING REASON')[:30]}")
# ...and the omission is REPORTED, not silent. An archive that quietly drops
# files is discovered by whoever restores it.
ok = all("credential" in denied_reasons.get(p, "") for p in [".env", "key.pem"])
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'...and each says why it was left out':<52} "
      f"want=stated  {denied_reasons.get('.env', '(none)')[:30]}")
# A DIRECTORY component is a different rule and did not change. `.git` is pruned
# during the walk, so nothing inside it is ever a member.
ok = ".git/config" not in names
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'still never in a manifest: .git/config':<52} "
      f"want=absent  {denied_reasons.get('.git/config', 'pruned')[:28]}")
# But a sensitive NAME is not a sensitive ROOT: ordinary files beside it are
# still collected, or the exclusion would be a folder-level denial by accident.
ok = "sub/ok.md" in names and "index.md" in names
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'neighbours of a secret are still collected':<52} "
      f"want=present {sorted(n for n in names if n.endswith('.md'))[:3]}")
# The SAME walk without for_archive keeps them, because search runs through it
# and a search that cannot see .env is a search that lies about the filesystem.
# This pair is the entire difference between "readable" and "downloadable in
# bulk", so it is asserted rather than left to the flag's name.
_search_members, _ = safepath.collect("docs", "", max_entries=10_000, max_total=10**12)
_search_names = {m.res.relpath for m in _search_members}
ok = ".env" in _search_names and "key.pem" in _search_names
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'...but the SEARCH walk still sees them':<52} "
      f"want=present {'.env' in _search_names}")
ok = "sub/ok.md" in names
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'but ordinary files ARE collected':<52} want=present {len(members)} members")
# every arcname must be safe for a naive extractor
bad_names = [m.arcname for m in members
             if m.arcname.startswith("/") or ".." in m.arcname.split("/")
             or "\\" in m.arcname]
ok = not bad_names
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'every arcname is extractor-safe':<52} want=safe    {bad_names[:2] or 'all clean'}")

print("\n── per-root top-level policy (the `home` root) ─────────────────────")
# Widening to "any folder you can cd into" meant mounting a home directory. A dry
# run against the REAL one before trusting it found .bash_history being served -
# the rule denied dot-DIRECTORIES and that is a dot-FILE. The fix could not be
# global: `stacks/.gitignore` and `.env.example` are opened on purpose, so
# "deny top-level dotfiles" is a property of the ROOT, not of the service.
home = os.path.join(tmp, "home")
os.makedirs(os.path.join(home, ".ssh"))
os.makedirs(os.path.join(home, "backups", "env"))
os.makedirs(os.path.join(home, "projects", "app"))
open(os.path.join(home, ".bash_history"), "w").write("export TOKEN=live\n")
open(os.path.join(home, ".bashrc"), "w").write("x\n")
open(os.path.join(home, ".ssh", "id_ed25519"), "w").write("KEY\n")
open(os.path.join(home, "backups", "env", "env-1"), "w").write("PASSWORD=live\n")
open(os.path.join(home, "projects", "app", "README.md"), "w").write("# app\n")
safepath.ROOTS["home"] = home
safepath.ROOT_POLICY["home"] = {"deny_toplevel_dots": True,
                                "deny_toplevel": frozenset({"backups"})}
H = lambda p: (lambda: safepath.resolve("home", p))  # noqa: E731

check("home: a top-level dot FILE",      H(".bash_history"),      expect_refused=True)
check("home: another top-level dotfile", H(".bashrc"),            expect_refused=True)
check("home: a top-level dot DIR",       H(".ssh/id_ed25519"),    expect_refused=True)
check("home: the backups directory",     H("backups/env/env-1"),  expect_refused=True)
check("home: ordinary project files",    H("projects/app/README.md"), expect_refused=False)
# Service credentials: a container's token dir, at any depth, in any root
# (2026-09-17 - apps/bothy-ops/secrets held the operator cluster token).
os.makedirs(os.path.join(home, "stacks", "apps", "ops", "secrets"))
open(os.path.join(home, "stacks", "apps", "ops", "secrets", "token"), "w").write("eyJ.live\n")
check("home: a nested secrets/ dir",     H("stacks/apps/ops/secrets/token"), expect_refused=True)

# ...and the SAME shapes must still be served from a repo root, or the explorer
# becomes useless for the thing it is mostly used on.
open(os.path.join(root, ".gitignore"), "w").write("node_modules\n")
os.makedirs(os.path.join(root, ".github"), exist_ok=True)
open(os.path.join(root, ".github", "ci.yml"), "w").write("on: push\n")
check("repo root: .gitignore is served",  R(".gitignore"),        expect_refused=False)
check("repo root: .github/ is served",    R(".github/ci.yml"),    expect_refused=False)

print("\n── one file, every root: a root NESTED in another (#540) ───────────")
# The stack repo moves to ~/projects/bothy (#544), so the same `.env` is reachable
# as stacks/.env, projects/bothy/.env and home/projects/bothy/.env. A root's rules
# used to be judged only through that root, so the second and third names served
# what the first refused. The fixture is that layout, on disk, with the SHIPPED
# stacks deny_paths - a fixture list would agree with the code by construction.
import tomllib as _tl0


def truth(label, ok, detail=""):
    global bad
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<52} {detail}")


with open(os.path.join(_SVC, "policy.toml"), "rb") as _f0:
    _SHIP_STACKS = _tl0.load(_f0)["roots"]["stacks"]
_SHIP_DENY = tuple(p.strip("/") for p in _SHIP_STACKS.get("deny_paths", []))
nest = os.path.join(tmp, "nest")              # plays $HOME
nproj = os.path.join(nest, "projects")        # plays ~/projects
nrepo = os.path.join(nproj, "bothy")          # plays the checkout, ~/projects/bothy
for d in ("apps/bothy-ops/secrets", "apps/bothy-files/audit", "monitoring/kube-auth",
          "edge/dynamic", "docs"):
    os.makedirs(os.path.join(nrepo, d), exist_ok=True)
os.makedirs(os.path.join(nproj, "other"), exist_ok=True)
_NEST_FILES = {
    ".env": "OAUTH2_COOKIE_SECRET=xxxxxxxxxxxxxxxxxxxxxxxx\n",
    ".env.backup": "POSTGRES_PASSWORD=xxxxxxxxxxxxxxxx\n",
    ".env.example": "POSTGRES_PASSWORD=changeme\n",
    "apps/bothy-ops/secrets/token": "xxxx.xxxx.xxxx\n",
    "apps/bothy-files/audit/writes.log": "who wrote what\n",
    "monitoring/prom-password.txt": "xxxxxxxx\n",
    "monitoring/oci-auth.env": "TOKEN=xxxxxxxx\n",
    "monitoring/kube-auth/config": "token: xxxx\n",
    "edge/dynamic/bothy-prom.yml": "headers: xxxx\n",
    "docs/index.md": "# docs\n",
    "README.md": "# bothy\n",
}
for rel, body in _NEST_FILES.items():
    open(os.path.join(nrepo, rel), "w").write(body)
open(os.path.join(nproj, "other", ".env"), "w").write("A=1\n")

safepath.ROOTS.update({"nstacks": nrepo, "nprojects": nproj, "nhome": nest})
safepath.ROOT_POLICY["nstacks"] = {"deny_toplevel_dots": False, "deny_toplevel": frozenset(),
                                   "deny_paths": _SHIP_DENY}
safepath.ROOT_POLICY["nprojects"] = {}
safepath.ROOT_POLICY["nhome"] = {"deny_toplevel_dots": True,
                                 "deny_toplevel": frozenset({"backups"})}
_VIA = {"nstacks": "", "nprojects": "bothy/", "nhome": "projects/bothy/"}
N = lambda r, p, w=False: (lambda: safepath.resolve(r, p, for_write=w))  # noqa: E731

truth("the shipped stacks root declares the live secrets",
      {".env", ".env.*", "apps/*/secrets", "apps/*/audit", "monitoring/kube-auth",
       "monitoring/prom-*.txt", "monitoring/oci-auth.env"} <= set(_SHIP_DENY), str(_SHIP_DENY[:3]))
truth("nesting is SEEN: projects contains the checkout",
      ("nstacks", "bothy") in safepath.nested_roots("nprojects"),
      str(safepath.nested_roots("nprojects")))
truth("...and home contains both",
      {("nstacks", "projects/bothy"), ("nprojects", "projects")} <= set(safepath.nested_roots("nhome")),
      str(safepath.nested_roots("nhome")))
for _secret in (".env", ".env.backup", "apps/bothy-ops/secrets/token",
                "apps/bothy-files/audit/writes.log", "monitoring/prom-password.txt",
                "monitoring/oci-auth.env", "monitoring/kube-auth/config",
                "monitoring/kube-auth", "edge/dynamic/bothy-prom.yml"):
    for _r, _pre in _VIA.items():
        check(f"{_r[1:]}: {_pre}{_secret}"[:52], N(_r, _pre + _secret), expect_refused=True)
check("stacks: .env refused for WRITE too",       N("nstacks", ".env", True), expect_refused=True)
for _ok in ("README.md", "docs/index.md", ".env.example"):
    for _r, _pre in _VIA.items():
        check(f"{_r[1:]}: {_pre}{_ok} is served"[:52], N(_r, _pre + _ok), expect_refused=False)
# The inherited rules are the CHECKOUT's, and only inside it: another project's
# .env keeps the ordinary treatment - served and marked, not refused.
check("projects: ANOTHER project's .env is served",  N("nprojects", "other/.env"), expect_refused=False)
check("home: ANOTHER project's .env is served",      N("nhome", "projects/other/.env"), expect_refused=False)
# Through the walks too, not only resolve(): a listing must not offer the name,
# and an archive of the parent must not carry the bytes.
_ls = {e.res.relpath for e in safepath.list_dir("nprojects", "bothy")[1]}
truth("projects: a listing of bothy/ omits .env",
      "bothy/.env" not in _ls and "bothy/README.md" in _ls, str(sorted(_ls)[:4]))
_arc = {m.res.relpath for m in safepath.collect("nhome", "projects")[0]}
truth("home: an archive of projects/ carries no secret",
      not ({"projects/bothy/" + s for s in _NEST_FILES} - {"projects/bothy/README.md",
            "projects/bothy/docs/index.md", "projects/bothy/.env.example"}) & _arc
      and "projects/bothy/README.md" in _arc, f"{len(_arc)} members")

# SEPARATE MOUNTS, as in the container: /repos/stacks and /repos/projects are two
# directories that do not contain each other, and only the mount table knows they
# are the same host tree. Simulated with a mount table naming both as bind mounts
# of one filesystem, over two real copies of the tree (which is what a container
# sees: the same bytes, under two unrelated paths).
mnt = os.path.join(tmp, "mnt")
m_stacks, m_proj = os.path.join(mnt, "repos-stacks"), os.path.join(mnt, "repos-projects")
shutil.copytree(nrepo, m_stacks)
shutil.copytree(nproj, m_proj)


def _mountinfo(name, rows):
    p = os.path.join(tmp, name)
    with open(p, "w") as fh:
        fh.write("".join(r + "\n" for r in rows))
    return p


_ROOTFS = "1 0 0:1 / / rw - overlay overlay rw"
_saved_roots = {k: safepath.ROOTS.pop(k) for k in ("nstacks", "nprojects", "nhome")}
safepath.ROOTS.update({"mstacks": m_stacks, "mprojects": m_proj})
safepath.ROOT_POLICY["mstacks"] = safepath.ROOT_POLICY["nstacks"]
safepath.ROOT_POLICY["mprojects"] = {}
_real_mi = safepath.MOUNTINFO
safepath.MOUNTINFO = _mountinfo("mountinfo.same", [
    _ROOTFS,
    f"2 1 8:48 /srv/box/u/projects/bothy {m_stacks} rw - ext4 /dev/sdd rw",
    f"3 1 8:48 /srv/box/u/projects {m_proj} ro - ext4 /dev/sdd rw"])
check("mounts: projects/bothy/.env refused",           N("mprojects", "bothy/.env"), expect_refused=True)
check("mounts: projects/bothy/.../secrets refused",    N("mprojects", "bothy/apps/bothy-ops/secrets/token"), expect_refused=True)
check("mounts: stacks/.env refused",                   N("mstacks", ".env"), expect_refused=True)
check("mounts: projects/bothy/README.md served",       N("mprojects", "bothy/README.md"), expect_refused=False)
# The control: the same two directories on DIFFERENT filesystems are not nested,
# so the projects copy is served - proving the refusals above came from the
# mount table and not from something else.
safepath.MOUNTINFO = _mountinfo("mountinfo.diff", [
    _ROOTFS,
    f"2 1 8:48 /srv/box/u/projects/bothy {m_stacks} rw - ext4 /dev/sdd rw",
    f"3 1 8:64 /srv/box/u/projects {m_proj} ro - ext4 /dev/sde rw"])
check("mounts: different filesystems are NOT nested",  N("mprojects", "bothy/.env"), expect_refused=False)
# ...and a host path that merely shares a PREFIX is not nested either.
safepath.MOUNTINFO = _mountinfo("mountinfo.prefix", [
    _ROOTFS,
    f"2 1 8:48 /srv/box/u/projects-old/bothy {m_stacks} rw - ext4 /dev/sdd rw",
    f"3 1 8:48 /srv/box/u/projects {m_proj} ro - ext4 /dev/sdd rw"])
check("mounts: a name-prefix sibling is NOT nested",   N("mprojects", "bothy/.env"), expect_refused=False)
# An escaped space in the mount table (\040) still places the root.
safepath.MOUNTINFO = _mountinfo("mountinfo.space", [
    _ROOTFS,
    f"2 1 8:48 /srv/my\\040home/projects/bothy {m_stacks} rw - ext4 /dev/sdd rw",
    f"3 1 8:48 /srv/my\\040home/projects {m_proj} ro - ext4 /dev/sdd rw"])
check("mounts: an escaped space in a host path",       N("mprojects", "bothy/.env"), expect_refused=True)
# A SEPARATE FILESYSTEM MOUNTED INSIDE A ROOT: ~/projects on its own disk, under
# $HOME. Docker binds recursively, so /repos/home/projects is its own mount line,
# and the projects disk's paths are relative to THAT filesystem - the home root
# and the stacks root share no filesystem, so comparing the roots alone would
# miss it. The file is placed, not just the roots.
m_home = os.path.join(mnt, "repos-home")
shutil.copytree(nproj, os.path.join(m_home, "projects"))
safepath.ROOTS["mhome"] = m_home
safepath.ROOT_POLICY["mhome"] = {"deny_toplevel_dots": True, "deny_toplevel": frozenset()}
safepath.MOUNTINFO = _mountinfo("mountinfo.submount", [
    _ROOTFS,
    f"2 1 8:48 /srv/box/u {m_home} ro - ext4 /dev/sdd rw",
    f"3 2 8:64 / {m_home}/projects ro - ext4 /dev/sde rw",
    f"4 1 8:64 / {m_proj} ro - ext4 /dev/sde rw",
    f"5 1 8:64 /bothy {m_stacks} rw - ext4 /dev/sde rw"])
check("submount: home/projects/bothy/.env refused",    N("mhome", "projects/bothy/.env"), expect_refused=True)
check("submount: projects/bothy/.env refused",         N("mprojects", "bothy/.env"), expect_refused=True)
check("submount: home/projects/bothy/README.md served", N("mhome", "projects/bothy/README.md"), expect_refused=False)
safepath.ROOTS.pop("mhome")
# FAIL CLOSED: a mount table that cannot be read, or that covers no root, refuses
# everything rather than serving with the overlap unknown.
safepath.MOUNTINFO = os.path.join(tmp, "no-such-mountinfo")
check("mounts: unreadable mount table refuses",        N("mprojects", "bothy/README.md"), expect_refused=True)
safepath.MOUNTINFO = _mountinfo("mountinfo.partial", [
    f"2 1 8:48 /srv/box/u/projects/bothy {m_stacks} rw - ext4 /dev/sdd rw"])
check("mounts: a root no mount covers refuses",        N("mprojects", "bothy/README.md"), expect_refused=True)
safepath.MOUNTINFO = _real_mi
for _k in ("mstacks", "mprojects"):
    safepath.ROOTS.pop(_k)
safepath.ROOTS.update(_saved_roots)

print("\n── the walk must not look where policy will refuse ─────────────────")
# A performance bug expressed as a correctness invariant, because that is what it
# actually is: policy and traversal drifted apart. listing() pruned
# DENY_COMPONENTS during the walk while ROOT_POLICY denied .npm/.cache/.local at
# RESOLVE time, so the walk descended into all of them and paid a resolution plus
# a raised exception per file to discard it - 33,567 files visited to serve
# 3,474. Asserting "the walk visits roughly what it serves" catches that class
# returning, which a timing assertion would do flakily and a unit test of
# prune_dirs alone would miss entirely.
walkroot = os.path.join(tmp, "wr")
for d in (".npm/deep/deeper", ".cache/x", "backups/env", "src/lib", "src/.github"):
    os.makedirs(os.path.join(walkroot, d), exist_ok=True)
for d, n in ((".npm/deep/deeper", 40), (".cache/x", 40), ("backups/env", 10),
             ("src/lib", 5), ("src/.github", 2)):
    for i in range(n):
        open(os.path.join(walkroot, d, f"f{i}.txt"), "w").write("x")
safepath.ROOTS["wr"] = walkroot
safepath.ROOT_POLICY["wr"] = {"deny_toplevel_dots": True,
                              "deny_toplevel": frozenset({"backups"})}
visited = refused = 0
for dp, dn, fn in os.walk(walkroot):
    dn[:] = safepath.prune_dirs("wr", os.path.relpath(dp, walkroot), dn)
    for f in fn:
        visited += 1
        try:
            safepath.resolve("wr", os.path.relpath(os.path.join(dp, f), walkroot))
        except safepath.PathRefused:
            refused += 1
served = visited - refused
ok = visited < served * 2          # unpruned this is ~137 visited for 7 served
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'walk visits ~what it serves, not 20x more':<52} "
      f"want=lean    visited={visited} served={served} refused={refused}")
# ...and the pruning must not have hidden anything legitimate.
# 5 in src/lib + 2 in src/.github. The nesting matters: a dot directory is
# denied at a root's TOP level and allowed below it, which is what lets
# `stacks/.github/` open while `~/.ssh` does not.
ok = served == 7
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'and still serves src/ and a nested .github/':<52} "
      f"want=7       served={served}")

print("\n── the archive walk must use ROOT-relative paths ───────────────────")
# collect() passed a SUBTREE-relative path to prune_dirs, whose contract is
# root-relative. prune_dirs decides "am I at the top of this root" from that
# path, so archiving a subtree applied the ROOT's deny_toplevel rules at the
# SUBTREE's first level - and a pruned directory never reaches `skipped`, so the
# archive silently lacked content while claiming to list what it omitted.
wr2 = os.path.join(tmp, "wr2")
for d in ("projects/app/.github", "projects/app/src", ".cache/junk"):
    os.makedirs(os.path.join(wr2, d), exist_ok=True)
for d, n in (("projects/app/.github", "ci.yml"), ("projects/app/src", "main.ts"),
             (".cache/junk", "x")):
    open(os.path.join(wr2, d, n), "w").write("x")
safepath.ROOTS["wr2"] = wr2
safepath.GIT_ROOTS.pop("wr2", None)
safepath.ROOT_POLICY["wr2"] = {"deny_toplevel_dots": True,
                               "deny_toplevel": frozenset({"backups"})}

sub, _ = safepath.collect("wr2", "projects/app", max_entries=999, max_total=10**9)
subnames = {m.res.relpath for m in sub}
ok = any(".github" in n for n in subnames)
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'a subtree archive keeps ITS dot-dirs':<52} "
      f"want=present {sorted(subnames)}")

whole, _ = safepath.collect("wr2", "", max_entries=999, max_total=10**9)
ok = not any(".cache" in m.res.relpath for m in whole)
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'...while the ROOT still denies its own dot-dirs':<52} "
      f"want=absent  {len(whole)} members")

print("\n── the LAZY walk: one directory, contained at every level ──────────")
# The recursive listing is gone (2026-10) and two new walks replaced it:
# list_dir (one level) and find (bounded name search). Both are new SURFACES for
# every escape this file already tests on resolve(), and the lazy one carries a
# containment question the recursive one never had to answer - "is this entry
# really a child of the folder I asked about" - because a client builds a tree out
# of the answer and files each row under the parent it asked for.
#
# A REAL FILESYSTEM WITH REAL SYMLINKS, like the resolve() cases above, for the
# same reason: a string-inspecting implementation passes every one of these.
lz = os.path.join(tmp, "lz")
for d in ("docs/deep", "node_modules/pkg", ".cache/junk", "backups/old", "src"):
    os.makedirs(os.path.join(lz, d), exist_ok=True)
for rel in ("docs/a.md", "docs/deep/b.md", "docs/.env", "src/main.ts",
            "node_modules/pkg/index.js", ".cache/junk/x", "backups/old/dump.sql",
            "top.md",
            # A top-level dot FILE, and it is here for one reason: prune_dirs only
            # filters DIRECTORIES, so this walks straight past it and nothing but
            # the per-entry resolve() refuses it. That is not hypothetical - it is
            # how .bash_history was being served the first time the `home` root was
            # surveyed, past a dot-DIRECTORY-only rule. It is what makes the
            # resolve() call in both new walks observably load-bearing rather than
            # redundant with the prune.
            ".bash_history"):
    open(os.path.join(lz, rel), "w").write("x")
# Three symlinks, each a different shape of the same attack:
#   out      -> outside the root entirely
#   inward   -> a legal file under ANOTHER name, so its resolved path is not a
#               child of the folder being listed
#   dirlink  -> a directory, whose contents would be filed under the wrong parent
open(os.path.join(tmp, "outside.md"), "w").write("secret")
os.symlink(os.path.join(tmp, "outside.md"), os.path.join(lz, "docs/out.md"))
os.symlink(os.path.join(lz, "docs/deep/b.md"), os.path.join(lz, "docs/inward.md"))
os.symlink(os.path.join(lz, "docs/deep"), os.path.join(lz, "docs/dirlink"))
safepath.ROOTS["lz"] = lz
safepath.GIT_ROOTS.pop("lz", None)
safepath.ROOT_POLICY["lz"] = {"deny_toplevel_dots": True,
                              "deny_toplevel": frozenset({"backups"})}


def names(entries):
    return sorted(e.res.relpath for e in entries)


def expect(label, got, want, detail=""):
    global bad
    ok = got == want
    if not ok:
        bad += 1
    print(f"{'PASS' if ok else 'FAIL'}  {label:<52} "
          f"{'' if ok else f'want={want!r} '}got={got!r} {detail}")


_, top = safepath.list_dir("lz", "")
# ONE LEVEL. `docs/a.md` must NOT be here - that is the whole change, and a
# listing that still carried it would be the recursive walk with a filter on it.
expect("the root lists its own level only", names(top),
       ["docs", "src", "top.md"])
# .bash_history is NOT in that list, and the only thing that excluded it is the
# per-entry resolve(): prune_dirs filters directories, and this is a file.
expect("a top-level dot FILE is refused, not merely not-descended",
       any(".bash_history" in n for n in names(top)), False)
expect("...and subdirectories come back as entries",
       sorted(e.res.relpath for e in top if e.is_dir), ["docs", "src"])
# node_modules is a DENY_COMPONENT, .cache is a top-level dot, backups is named -
# all three pruned at the level they appear on rather than refused one file at a
# time, which is the 1.4s bug prune_dirs exists for.
expect("denied directories are not offered at all",
       [n for n in names(top) if n in ("node_modules", ".cache", "backups")], [])

_, inside = safepath.list_dir("lz", "docs")
# `.env` is SERVED and MARKED, here as everywhere - [sensitive] in policy.toml.
expect("a folder lists its files and its subfolders", names(inside),
       ["docs/.env", "docs/a.md", "docs/deep"])
expect("the credential-shaped name is listed, not hidden",
       any(e.res.relpath == "docs/.env" for e in inside), True)
# The three symlinks: none of them appears, and the reasons differ.
expect("a symlink OUT of the root is skipped",
       any(e.res.relpath.endswith("out.md") for e in inside), False)
expect("a symlink to a file ELSEWHERE in the root is skipped",
       any("inward" in e.res.relpath for e in inside), False,
       "(its resolved path is docs/deep/b.md - not a child of docs)")
expect("a symlinked DIRECTORY is not offered",
       any("dirlink" in e.res.relpath for e in inside), False)
# THE INVARIANT a lazy client depends on, asserted directly rather than inferred
# from the three cases above: every row is a direct child of the folder asked for.
for rel in ("", "docs", "docs/deep"):
    _, kids = safepath.list_dir("lz", rel)
    parents = {os.path.dirname(e.res.relpath) for e in kids}
    expect(f"every entry of {rel or '<root>'!r} is its direct child",
           parents - {rel}, set())

print()
for label, path in (("dot-dot out of the root", "../.."),
                    ("dot-dot after a real prefix", "docs/../../.."),
                    ("an absolute path", "/etc"),
                    ("a FILE listed as a folder", "top.md"),
                    ("a folder that is not there", "nope"),
                    ("a DENIED subtree, asked for by name", "node_modules"),
                    ("a denied top-level dot, by name", ".cache"),
                    ("a named denied top level", "backups"),
                    ("the symlinked directory, by name", "docs/dirlink")):
    check(f"list_dir refuses: {label}", lambda p=path: safepath.list_dir("lz", p),
          expect_refused=True)
    check(f"find refuses:     {label}",
          lambda p=path: safepath.find("lz", p, match=lambda n: True),
          expect_refused=True)

print()
# find() resolves ONLY the names that match, which is what makes it 17x faster
# than filtering collect(). The property that has to survive that: the set it
# returns is a SUBSET of collect()'s over the same subtree - same prune, same
# resolve, same symlink rule.
hits, scanned, stopped = safepath.find("lz", "", match=lambda n: True)
members, _sk = safepath.collect("lz", "", max_entries=9999, max_total=10**9)
expect("find returns no path collect() would not",
       sorted(set(names(hits)) - {m.res.relpath for m in members}), [])
expect("...and finds every one of them", set(names(hits)),
       {m.res.relpath for m in members})
# ONCE EACH, and not as a set: a symlink resolves to its target's path, so
# following one returns the same bytes a second time under a name the caller did
# not ask about - and a set comparison cannot see that at all.
expect("...each exactly once", len(names(hits)), len(set(names(hits))))
expect("find is recursive where list_dir is not",
       "docs/deep/b.md" in names(hits), True)
expect("find skips the symlinks too",
       [n for n in names(hits) if "out.md" in n or "inward" in n], [])
expect("find reports nothing when it ran to the end", stopped, None,
       f"scanned={scanned}")
# THE BOUND IS ON MATCHES AND IT IS REPORTED. This is the property that replaces
# MAX_LISTING: the old cap silently described a 19,273-file root with 4,000 rows,
# and the only honest way to stop early is to say you did.
few, _s, stopped = safepath.find("lz", "", match=lambda n: True, limit=2)
expect("find stops at its limit", len(few), 2)
expect("...and says so", (stopped or {}).get("reason"), "too many matches")
expect("...with the limit in the facts", (stopped or {}).get("limit"), 2)
# Suffix filtering, which is what /docs is: the candidate set wikilink resolution
# and the reader's library are built from.
docs_only, _s, _st = safepath.find("lz", "", suffixes=(".md",))
expect("a suffix filter answers for documents only", names(docs_only),
       ["docs/a.md", "docs/deep/b.md", "top.md"])

print("\n── the policy file itself ──────────────────────────────────────────")
# The rules are DECLARED now, in policy.toml, so the file is part of the
# boundary and gets linted like one. The point of these is that a policy edit
# cannot quietly widen access: it either loads and matches what is asserted
# here, or the service refuses to start.
import subprocess as _sp, tempfile as _tf, textwrap as _tw

_HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

def _load(policy_text, label, want_fail):
    global bad
    with _tf.NamedTemporaryFile("w", suffix=".toml", delete=False) as f:
        f.write(policy_text)
        p = f.name
    r = _sp.run([sys.executable, "-c",
                 "import sys; sys.path.insert(0, %r); from bothy_common import safepath" % _COMMON],
                env={**os.environ, "POLICY_FILE": p}, capture_output=True, text=True)
    failed = r.returncode != 0
    ok = failed == want_fail
    bad += 0 if ok else 1
    why = (r.stderr.strip().splitlines() or [""])[-1][:52]
    print(f"{'PASS' if ok else 'FAIL'}  {label:<52} "
          f"want={'refuse' if want_fail else 'load':<7} {why if failed else 'loaded'}")
    os.unlink(p)

# FAIL CLOSED. Each of these must stop the service, because the alternative is a
# service running with a policy nobody wrote - and the only safe fallback is
# "serve nothing", which looks broken and gets worked around.
_DENY = '[deny]\ncomponents=[]\n'
_SENS = '[sensitive]\nfile_patterns=[]\n'
# The smallest [config] that loads. Appended to every policy below that is meant
# to LOAD, so each "refused" case is refused for the reason its label names.
_CFG = ('[config]\nroots=["x"]\nsuffixes=[".yml"]\ndeny_prefixes=[]\ndeny_relpaths=[]\n'
        '[config.fields]\n"f"={kind="compose-label"}\n[config.snapshots]\npath="/tmp"\n')
_load("this is not toml [[[", "malformed policy is refused", True)
_load(_DENY + _SENS, "a policy with no roots is refused", True)
_load('[roots.x]\npath="/nope/not/here"\n' + _DENY + _SENS,
      "a root that is not mounted is refused", True)
# [write] is now OPTIONAL - it carries only the caution table, and a policy with
# no cautions is a policy that warns about nothing, not one that permits nothing.
# [sensitive] is the one that must be present, because a missing marker list
# would silently stop labelling credentials.
_load('[roots.x]\npath="/tmp"\n' + _DENY + '[snapshots]\npath="/tmp"\n' + _CFG,
      "a policy missing [sensitive] is refused", True)
_load('[roots.x]\npath="/tmp"\n' + _DENY + _SENS + '[snapshots]\npath="/tmp"\n' + _CFG,
      "a policy with no [write] LOADS - cautions are optional", False)
# The undo net is checked like a root: declared but not mounted stops the
# service. A net that is silently absent is discovered on the day it was needed.
_load('[roots.x]\npath="/tmp"\n' + _DENY + _SENS,
      "a policy with no [snapshots] is refused", True)
_load('[roots.x]\npath="/tmp"\n' + _DENY + _SENS + '[snapshots]\npath="/nope/not/here"\n' + _CFG,
      "an unmounted snapshot directory is refused", True)
# The config patcher's section fails closed exactly as bothy-config's own policy
# did before the merge. A merge is not a reason to relax a loader.
_BASE = '[roots.x]\npath="/tmp"\n' + _DENY + _SENS + '[snapshots]\npath="/tmp"\n'
_load(_BASE, "a policy with no [config] is refused", True)
_load(_BASE + _CFG.replace('"f"={kind="compose-label"}\n', ''),
      "a [config] with no fields is refused (nothing patchable)", True)
_load(_BASE + _CFG.replace('"f"={kind="compose-label"}', '"f"={max_length=3}'),
      "a config field with no kind is refused", True)
_load(_BASE + _CFG.replace('roots=["x"]', 'roots=["nowhere"]'),
      "[config].roots naming an undeclared root is refused", True)
_load(_BASE + _CFG.replace('[config.snapshots]\npath="/tmp"', '[config.snapshots]\npath="/nope/not/here"'),
      "an unmounted config-trash is refused", True)
# deny_paths (#540) must be relative globs a resolved relpath can match. One that
# can never match - absolute, or with `..` - would load as a wall with no bricks.
for _dp, _why in (('["/etc/x"]', "an absolute deny_paths entry is refused"),
                  ('["a/../b"]', "a dot-dot deny_paths entry is refused"),
                  ('[""]', "an empty deny_paths entry is refused"),
                  ('".env"', "a deny_paths that is not a list is refused")):
    _load(_BASE.replace('path="/tmp"\n', 'path="/tmp"\ndeny_paths=' + _dp + '\n', 1) + _CFG,
          _why, True)
_load(_BASE.replace('path="/tmp"\n', 'path="/tmp"\ndeny_paths=[".env", "apps/*/secrets"]\n', 1)
      + _CFG, "a well-formed deny_paths loads", False)
# ...and a valid one loads, or the cases above would pass for the wrong reason.
_load(_BASE + _CFG, "a valid policy loads", False)

# The shipped policy must still say what the boundary needs it to say.
_ship = {}
with open(os.path.join(_HERE, "policy.toml"), "rb") as _f:
    import tomllib as _tl
    _ship = _tl.load(_f)
_writable = {k for k, v in _ship["roots"].items() if v.get("writable")}
ok = _writable == {"stacks", "notes"}
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'only stacks and notes are writable':<52} "
      f"want=2       {sorted(_writable)}")
ok = _ship["roots"]["home"].get("deny_toplevel_dots") is True
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'home still denies top-level dot entries':<52} "
      f"want=True    {_ship['roots']['home'].get('deny_toplevel_dots')}")
# The write allowlist is gone on purpose; assert it has not crept back, because
# re-adding it would silently make every non-prose file read-only again.
ok = "suffixes" not in _ship.get("write", {})
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'no extension allowlist has crept back':<52} "
      f"want=absent  {sorted(_ship.get('write', {}))}")
# policy.toml is writable now, so the thing that used to be a refusal has to be
# a warning instead - and the warning has to be the loud one.
#
# Asserted against the SHIPPED table rather than through caution_for(), which is
# bound to this file's small fixture policy. Getting that wrong would have made
# these pass by describing the fixture.
def _ship_caution(rel):
    """First matching shipped rule, by the same first-match-wins order."""
    import fnmatch as _fn
    for r in _ship.get("write", {}).get("caution", []):
        for pat in r["match"]:
            tail = pat[3:] if pat.startswith("**/") else None
            hit = (_fn.fnmatch(rel, tail) or _fn.fnmatch(rel, "*/" + tail)) if tail \
                else _fn.fnmatch(rel, pat)
            if hit:
                return r
    return None

for rel, want_level, needle in [
    ("apps/bothy-files/policy.toml", "critical", "fails closed"),
    # The ordering that makes the whole table correct: the most dangerous file in
    # the repo must not fall through to the generic YAML rule below it.
    ("edge/dynamic/bothy-api.yml", "critical", "template"),
    ("monitoring/prometheus.yml", "caution", "running service"),
    ("scripts/backup.sh", "critical", "runs as a command"),
    ("docs/kb/access.md", None, ""),
]:
    _c = _ship_caution(rel)
    got = _c["level"] if _c else None
    ok = got == want_level and (not needle or needle in " ".join(_c["note"].split()).lower())
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {'caution: ' + rel:<52} "
          f"want={str(want_level):<8} {got}")

print("\n── the advisory scanner: ADVISORY, and measured ────────────────────")
# scan_for_secret marks a file; it never refuses one. That was decided by running
# the blocking version over all 3,369 readable text files on this box: it flagged
# 45, and the top hits were .env.example, auth/compose.yml and several READMEs -
# the files you most need to open in an explorer. Two of three sampled were
# outright false positives. These cases pin that behaviour so it cannot silently
# become a blocker, or silently stop noticing.
_fp = [
    ("a placeholder with a suffix",     "PASSWORD=changeme-generate-one"),
    ("a shell interpolation",           "POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?set it}"),
    ("prose about a secret",            "Set POSTGRES_PASSWORD in .env before starting."),
    ("an angle-bracket placeholder",    'client_secret: "<your-client-secret>"'),
    ("a short value",                   "password=abc"),
]
for label, text in _fp:
    got = safepath.scan_for_secret(text)
    ok = got is None
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {'not flagged: ' + label:<52} want=quiet   {got or 'quiet'}")

_tp = [
    ("a long opaque client secret",  '"clientSecret": "kJ8x2mQ9vB4nR7wZ1pL6yT3hF5gD0sA8"'),
    ("a bcrypt hash",                "password: $2a$11$wmPDdQ2QqFmNLLiWMDz5DTCypmXzW"),
    ("a PEM private key block",      "-----BEGIN RSA PRIVATE KEY-----\nMIIE..."),
]
for label, text in _tp:
    got = safepath.scan_for_secret(text)
    ok = got is not None
    bad += 0 if ok else 1
    print(f"{'PASS' if ok else 'FAIL'}  {'flagged: ' + label:<52} want=flag    {got or 'quiet'}")

# The file that proved a name-based list is a filter, not a boundary: it was
# served to an authenticated viewer WITH a live client secret in it, and nothing
# in its name suggested anything.
#
# It is served again now, deliberately, and the same fact reads differently: a
# name list was a poor WALL and is a perfectly good LABEL, because a label that
# misses a file costs a missing warning rather than a leak.
open(os.path.join(root, "realm-devbox.json"), "w").write('{"secret":"x"}')
check("keycloak realm export served",   R("realm-devbox.json"), expect_refused=False)
_m = safepath.is_sensitive_name("realm-devbox.json")
bad += 0 if _m else 1
print(f"{'PASS' if _m else 'FAIL'}  {'  ...and marked sensitive':<52} want=True    {_m}")

print("\n── malformed input ─────────────────────────────────────────────────")
check("empty path",                      R(""),                 expect_refused=True)
check("whitespace only",                 R("   "),              expect_refused=True)
check("null byte",                       R("index.md\x00.txt"), expect_refused=True)
check("unknown root",
      lambda: safepath.resolve("nope", "index.md"),             expect_refused=True)

print("\n── the shipped [config]: what a FORM may reach ─────────────────────")
_cfg = _ship.get("config", {})
for label, cond, got in [
    ("config patches exactly one root: stacks", _cfg.get("roots") == ["stacks"], _cfg.get("roots")),
    ("config patches YAML only", sorted(_cfg.get("suffixes", [])) == [".yaml", ".yml"],
     _cfg.get("suffixes")),
    ("edge/dynamic/ is unreachable to a form", "edge/dynamic/" in _cfg.get("deny_prefixes", []),
     _cfg.get("deny_prefixes")),
    ("the bcrypt file is excluded by path",
     "monitoring/prometheus-web.yml" in _cfg.get("deny_relpaths", []), _cfg.get("deny_relpaths")),
    # The label, plus placement.yml's four (Settings > Services & placement). A
    # widening here must be a deliberate edit to this list as well as the policy.
    ("exactly the declared patchable fields", sorted(_cfg.get("fields", {})) == [
        "dev.portal.project", "placement.group", "placement.section", "placement.subgroup", "placement.title"],
     sorted(_cfg.get("fields", {}))),
    ("every placement field is scoped to placement.yml and nothing else",
     all(v.get("paths") == ["apps/bothy-collector/placement.yml"]
         for k, v in _cfg.get("fields", {}).items() if k.startswith("placement.")),
     {k: v.get("paths") for k, v in _cfg.get("fields", {}).items()}),
    ("no field is class C (volumes, privileged, command, ...)",
     not any(seg in ("volumes", "privileged", "cap_add", "command", "entrypoint", "network_mode",
                     "image", "ports", "environment", "user")
             for k in _cfg.get("fields", {}) for seg in k.split(".")),
     sorted(_cfg.get("fields", {}))),
    ("config-trash is a DIFFERENT net from the editor's",
     _cfg.get("snapshots", {}).get("path") not in (None, _ship["snapshots"]["path"]),
     _cfg.get("snapshots", {}).get("path")),
]:
    bad += 0 if cond else 1
    print(f"{'PASS' if cond else 'FAIL'}  {label:<52} {got}")

# ══ the config patcher's truth table ════════════════════════════════════════
#
# Formerly apps/bothy-config/checks/test_safepath.py, which ran against that
# service's COPY of safepath.py and existed to notice the copy drifting. There is
# no copy any more: resolve_config() calls resolve() and narrows it. Every case
# that file asserted is here, against the real function, so a hole closed in
# resolve() is closed for forms in the same edit.
print("\n══ config: resolve_config() ═════════════════════════════════════════")

ctmp = tempfile.mkdtemp(prefix="bothy-config-")
croot = os.path.join(ctmp, "stacks")
coutside = os.path.join(ctmp, "outside")
for d in (croot, coutside,
          os.path.join(croot, "edge", "dynamic"),
          os.path.join(croot, "monitoring"),
          os.path.join(croot, ".git")):
    os.makedirs(d, exist_ok=True)
open(os.path.join(croot, "compose.yml"), "w").write("services: {}\n")
open(os.path.join(croot, "edge", "dynamic", "bothy-files.yml"), "w").write("http: {}\n")
open(os.path.join(croot, "monitoring", "prometheus-web.yml"), "w").write("basic_auth_users: {}\n")
open(os.path.join(croot, ".git", "config.yml"), "w").write("x: 1\n")
open(os.path.join(croot, "notes.md"), "w").write("# not yaml\n")
open(os.path.join(croot, "db-password.yml"), "w").write("x: 1\n")
open(os.path.join(coutside, "compose.yml"), "w").write("services: {}\n")
# REAL symlinks, because the whole point is that a string check cannot see them.
os.symlink(coutside, os.path.join(croot, "link-out"))
os.symlink(os.path.join(coutside, "compose.yml"), os.path.join(croot, "innocent.yml"))
os.symlink(os.path.join(croot, "edge", "dynamic", "bothy-files.yml"),
           os.path.join(croot, "shortcut.yml"))

safepath.ROOTS["stacks"] = croot
safepath.ROOTS["readonly"] = croot
safepath.GIT_ROOTS["stacks"] = croot
safepath.WRITABLE_ROOTS = frozenset({"stacks"})
safepath.CONFIG_ROOTS = frozenset({"stacks", "readonly"})
C = lambda p, w=True, r="stacks": (lambda: safepath.resolve_config(r, p, for_write=w))  # noqa: E731

print("── the ordinary case ──────────────────────────────────────────────")
check("config: a compose file in the root",   C("compose.yml"),   expect_refused=False)
check("config: the same file, ./-prefixed",   C("./compose.yml"), expect_refused=False)

print("── climbing out ───────────────────────────────────────────────────")
check("config: dot-dot to the parent",        C("../outside/compose.yml"), expect_refused=True)
check("config: dot-dot after a legit prefix", C("edge/../../outside/compose.yml"), expect_refused=True)
check("config: an absolute path",             C("/etc/passwd"), expect_refused=True)
check("config: an absolute path to real yaml", C(os.path.join(coutside, "compose.yml")),
      expect_refused=True)
check("config: a null byte",                  C("compose.yml\x00.md"), expect_refused=True)
check("config: an empty path",                C(""), expect_refused=True)
check("config: an unknown root",              C("compose.yml", r="nowhere"), expect_refused=True)
# The one case the merge ADDED: a root the editor may open and a form may not.
safepath.ROOTS["notes"] = croot
check("config: a real root that is not a config root", C("compose.yml", r="notes"),
      expect_refused=True)

print("── symlinks: refused for where they POINT ─────────────────────────")
check("config: a symlinked DIRECTORY out",    C("link-out/compose.yml"), expect_refused=True)
check("config: a symlinked FILE out",         C("innocent.yml"), expect_refused=True)
check("config: a symlink INTO a denied dir",  C("shortcut.yml"), expect_refused=True)
check("config: ...and READING through it",    C("shortcut.yml", w=False), expect_refused=True)

print("── policy: what may be patched at all ─────────────────────────────")
check("config: a markdown file",              C("notes.md"), expect_refused=True)
check("config: anything under edge/dynamic",  C("edge/dynamic/bothy-files.yml"), expect_refused=True)
check("config: a file denied by exact path",  C("monitoring/prometheus-web.yml"), expect_refused=True)
check("config: a secret-shaped filename",     C("db-password.yml"), expect_refused=True)
check("config: ...even for a READ",           C("db-password.yml", w=False), expect_refused=True)
check("config: anything inside .git",         C(".git/config.yml"), expect_refused=True)
check("config: a read-only root",             C("compose.yml", r="readonly"), expect_refused=True)
check("config: ...which is still READABLE",   C("compose.yml", w=False, r="readonly"),
      expect_refused=False)

print("── the prefix trap ────────────────────────────────────────────────")
os.makedirs(croot + "-secret", exist_ok=True)
open(os.path.join(croot + "-secret", "compose.yml"), "w").write("services: {}\n")
check("config: a sibling sharing the root's name prefix", C("../stacks-secret/compose.yml"),
      expect_refused=True)

print("── the config undo net is its own ─────────────────────────────────")
ctrash = os.path.join(ctmp, "config-trash")
os.makedirs(ctrash)
_net = safepath.SnapshotNet(dir=ctrash, keep=20, max_age=86400, max_bytes=1024)
_kept = safepath.snapshot("stacks", "compose.yml", os.path.join(croot, "compose.yml"),
                          b"services: {x: 1}\n", net=_net)
ok = bool(_kept) and _kept.startswith(os.path.realpath(ctrash) + os.sep)
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'a config snapshot lands in config-trash':<52} {_kept}")
open(os.path.join(croot, "big.yml"), "w").write("x" * 2048)
_big = safepath.snapshot("stacks", "big.yml", os.path.join(croot, "big.yml"), b"y", net=_net)
ok = _big is None
bad += 0 if ok else 1
print(f"{'PASS' if ok else 'FAIL'}  {'...and honours that net own size ceiling':<52} {_big}")

shutil.rmtree(ctmp, ignore_errors=True)
shutil.rmtree(tmp, ignore_errors=True)
print(f"\n{bad} FAILED" if bad else "\nall pass")
sys.exit(1 if bad else 0)
