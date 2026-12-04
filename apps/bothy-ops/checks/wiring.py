#!/usr/bin/env python3
"""The generated wiring is up to date, and says what the design promises.

Run: python3 checks/wiring.py      (needs PyYAML - the system python3 has it)

Static: reads files only. Everything here is a property you want to know BEFORE
the RBAC is applied or the edge file lands in a watched directory.

── what it asserts ─────────────────────────────────────────────────────────

  GENERATED scripts/gen-ops-wiring.py, re-run into a temp dir, produces exactly
            the committed edge/dynamic/bothy-ops.yml, k8s/rbac/bothy-kube.yaml,
            scripts/lib/bothy-kube-probes.sh and the UI's kube-catalog.dev.json.
            catalog.toml is the only hand-written copy; any drift fails here.
  RBAC      what the generated Role holds, asserted on the OUTPUT, independent
            of the generator: one Role + RoleBinding per namespace in
            guard.NAMESPACES and no other; no ClusterRole(Binding); no exec,
            attach, portforward, secrets, serviceaccounts/token, wildcards; no
            watch, update, deletecollection, escalate, bind, impersonate; create
            only on jobs, delete only on pods and jobs, patch only on
            deployments(/scale) and configmaps; configmaps only by resourceNames
            = the catalog's allowlist; nothing cluster-scoped; the subject is
            bothy/bothy-kube; the SA does not automount
  EDGE      edge/dynamic/bothy-ops.yml: one router per catalog id, one for the
            catalog, one per container verb, and no other; each rule an exact
            Path(); no Host, no PathPrefix, no doubled brace; the role
            middleware matches the catalog; the gates are defined in
            bothy-gates.yml and NOT redefined here
  ALLOWLIST the ConfigMap key allowlist (lock 2) and the generated Role (lock 3)
            agree on whether a key can be changed at all, in both directions;
            every pattern is a bounded range rather than `[0-9]+`; and every key
            resolves to a stated reason with the catch-all declared last
  PROBES    the can-i rows name every forbidden thing, and never spell a
            subresource as TYPE/NAME (which can-i silently misreads)
  COMPOSE   no ports; networks exactly opsnet + controlsocknet, and thales-scc
            only through the overlay; read-only root, no-new-privileges,
            cap_drop ALL, memory cap, healthcheck; the token mount is read-only,
            never auto-created, and lives only in the overlay; the job
            templates are a build context, not a mount
  TRAEFIK   edge/compose.yml puts traefik on opsnet and NOT on controlsocknet
            or thales-scc
  JUST      `just network` creates opsnet; `just up-apps` adds the overlay only
            when thales-scc exists; `just ops-wiring` exists
  UI        web/src/lib/kube-actions.ts carries NO hand-copied catalog
  IGNORE    the token directory is gitignored
  SOCKET    no edge/dynamic file names the settings socket (settings-store record
            s9.3); bothy-ops mounts nothing that holds it; every other container
            whose mounts hold it is pinned, with the reason it cannot read it

The kube ServiceAccount is still named `bothy-kube` in the cluster: it is an
identity with issued tokens, and renaming it with the container would have
revoked the live token for no security gain. That is the one place the old name
is deliberate.
"""
import glob
import json
import os
import re
import sys
import tomllib

HERE = os.path.dirname(os.path.abspath(__file__))
SVC = os.path.dirname(HERE)
REPO = os.path.dirname(os.path.dirname(SVC))
sys.path.insert(0, SVC)
sys.path.insert(0, os.path.join(os.path.dirname(SVC), "bothy-common"))

import guard  # noqa: E402

try:
    import yaml
except ImportError:
    print("  FAIL  PyYAML is not importable - run with the system python3 (python3-yaml)")
    sys.exit(1)

fails: list[str] = []


def ok(cond: bool, label: str) -> None:
    print(("  PASS  " if cond else "  FAIL  ") + label)
    if not cond:
        fails.append(label)


with open(os.path.join(SVC, "catalog.toml"), "rb") as fh:
    CAT = guard.load_catalog(tomllib.load(fh))

# ── GENERATED ───────────────────────────────────────────────────────────────
print("── GENERATED: the wiring is what catalog.toml generates ─────────")
import subprocess  # noqa: E402
import tempfile  # noqa: E402

GEN = os.path.join(REPO, "scripts", "gen-ops-wiring.py")
with tempfile.TemporaryDirectory(prefix="wiring-") as tmp:
    r = subprocess.run([sys.executable, GEN, "--out", tmp], capture_output=True, text=True)
    ok(r.returncode == 0, f"the generator runs ({r.returncode}{': ' + r.stderr.strip()[:200] if r.returncode else ''})")
    for rel in ("edge/dynamic/bothy-ops.yml", "k8s/rbac/bothy-kube.yaml", "scripts/lib/bothy-kube-probes.sh",
                "apps/bothy-web/web/src/lib/kube-catalog.dev.json"):
        try:
            want = open(os.path.join(tmp, rel), encoding="utf-8").read()
            have = open(os.path.join(REPO, rel), encoding="utf-8").read()
        except OSError as e:
            ok(False, f"{rel}: {e}")
            continue
        ok(want == have, f"{rel} is up to date (else: just ops-wiring)")

# ── RBAC ────────────────────────────────────────────────────────────────────
print()
print("── RBAC: what the generated Role holds ──────────────────────────")
docs = [d for d in yaml.safe_load_all(open(os.path.join(REPO, "k8s/rbac/bothy-kube.yaml"))) if d]
kinds = [d["kind"] for d in docs]
ok("ClusterRole" not in kinds and "ClusterRoleBinding" not in kinds, "no ClusterRole, no ClusterRoleBinding")
ok(set(kinds) <= {"Namespace", "ServiceAccount", "Role", "RoleBinding"}, f"only namespaced RBAC kinds: {sorted(set(kinds))}")

sa = [d for d in docs if d["kind"] == "ServiceAccount"]
ok(len(sa) == 1 and sa[0]["metadata"] == {**sa[0]["metadata"], "name": "bothy-kube", "namespace": "bothy"},
   "one ServiceAccount, bothy/bothy-kube")
ok(sa and sa[0].get("automountServiceAccountToken") is False, "the SA never automounts into a pod")

roles = [d for d in docs if d["kind"] == "Role"]
ok(sorted(r["metadata"]["namespace"] for r in roles) == sorted(guard.NAMESPACES),
   f"one Role per guard.NAMESPACES and no other: {sorted(r['metadata']['namespace'] for r in roles)}")
FORBIDDEN_RES = {"pods/exec", "pods/attach", "pods/portforward", "pods/proxy", "services/proxy", "secrets",
                 "serviceaccounts", "serviceaccounts/token", "namespaces", "nodes", "roles", "rolebindings",
                 "clusterroles", "clusterrolebindings", "*"}
FORBIDDEN_VERBS = {"*", "update", "deletecollection", "escalate", "bind", "impersonate", "watch", "proxy"}
WRITES = {"create": {("batch", "jobs")}, "delete": {("", "pods"), ("batch", "jobs")},
          "patch": {("apps", "deployments"), ("apps", "deployments/scale"), ("", "configmaps")}}
rule_sets = []
for r in roles:
    ns = r["metadata"]["namespace"]
    got: dict[tuple[str, str], set[str]] = {}
    for rule in r.get("rules", []):
        ok(set(rule) <= {"apiGroups", "resources", "verbs", "resourceNames"}, f"{ns}: no nonResourceURLs or unknown rule keys")
        ok("*" not in rule.get("apiGroups", []), f"{ns}: no wildcard apiGroup")
        for g in rule.get("apiGroups", []):
            for res in rule.get("resources", []):
                got.setdefault((g, res), set()).update(rule.get("verbs", []))
                if res == "configmaps":
                    ok(rule.get("resourceNames") == list(CAT.policy.configmaps),
                       f"{ns}: configmaps only by resourceNames {list(CAT.policy.configmaps)}")
    rule_sets.append(got)
    res_all = {res for _, res in got}
    verbs_all = set().union(*got.values()) if got else set()
    ok(not (res_all & FORBIDDEN_RES), f"{ns}: no exec/attach/portforward/secrets/tokens/namespaces/RBAC/wildcard")
    ok(not (verbs_all & FORBIDDEN_VERBS), f"{ns}: no watch/update/deletecollection/escalate/bind/impersonate")
    for verb, allowed in WRITES.items():
        holders = {k for k, v in got.items() if verb in v}
        ok(holders <= allowed, f"{ns}: {verb} only on {sorted(r for _, r in allowed)}: {sorted(r for _, r in holders)}")
    ok(verbs_all <= {"get", "list", "create", "delete", "patch"}, f"{ns}: verbs within get/list/create/delete/patch")
    # every grant is declared by at least one action - the Role holds nothing nobody asked for
    declared = {(g.group, g.resource) for a in CAT.values() for g in a.rbac}
    ok(set(got) == declared, f"{ns}: the Role's resources are exactly the declared ones")
ok(len(rule_sets) == 2 and rule_sets[0] == rule_sets[1], "both namespaces get the same Role")

bindings = [d for d in docs if d["kind"] == "RoleBinding"]
ok(sorted(b["metadata"]["namespace"] for b in bindings) == sorted(guard.NAMESPACES),
   "one RoleBinding per namespace")
for b in bindings:
    ok(b["roleRef"] == {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "bothy-kube"}
       and b["subjects"] == [{"kind": "ServiceAccount", "name": "bothy-kube", "namespace": "bothy"}],
       f"{b['metadata']['namespace']}: binds Role bothy-kube to bothy/bothy-kube only")

# ── ALLOWLIST ───────────────────────────────────────────────────────────────
#
# The ConfigMap allowlist (lock 2) and the generated Role (lock 3) have to stay
# in step, and they drift in both directions.
#
# This matters because of what the 2026-10-07 widening showed: the Role ALREADY
# granted `configmaps: patch` on `thales`, so all 67 refusals came from the
# allowlist and none from the cluster. Nothing held the two together. Either half
# can now go wrong on its own:
#
#   · the table lists keys and the Role grants no patch - the UI draws an Edit
#     button on 22 rows and every save is a 502 naming the Role, which reads as a
#     cluster fault rather than as a missing grant;
#   · the Role grants patch and the table is empty - a write verb nothing can
#     reach, which is the kind of grant a reader of SECURITY.md counts against
#     this tier and nobody can account for.
#
# Asserted on the OUTPUT (the committed Role), not on the generator, for the same
# reason the rest of this file is.
print()
print("── ALLOWLIST: the keys and the generated Role stay in step ──────")
_cm_rules = [rule for r in roles for rule in r.get("rules", [])
             if "configmaps" in rule.get("resources", [])]
_cm_verbs = set().union(*(set(r.get("verbs", [])) for r in _cm_rules)) if _cm_rules else set()
ok(bool(CAT.policy.configmap_keys) == ("patch" in _cm_verbs),
   f"{len(CAT.policy.configmap_keys)} allowlisted keys and configmaps verbs "
   f"{sorted(_cm_verbs)} agree on whether a key can be changed at all")
ok(all(r.get("resourceNames") == list(CAT.policy.configmaps) for r in _cm_rules),
   f"every configmaps rule is resourceNames-limited to {list(CAT.policy.configmaps)}")
# A key is only reachable through an action that takes a configmap-key param, and
# that action can only name a ConfigMap on the `configmaps` list - which is also
# the Role's resourceNames. So an allowlist entry with no action to carry it is a
# promise nothing keeps.
_key_actions = [a.id for a in CAT.values()
                if any(q.type == "configmap-key" for q in a.params.values())]
ok(bool(CAT.policy.configmap_keys) == bool(_key_actions),
   f"the allowlist is reachable: {_key_actions or 'no action takes a configmap-key'}")
ok(all(a.target == "configmap" and a.role == "operator" and a.confirm == "type-name"
       for a in CAT.values() if a.id in _key_actions),
   "every action that names a key is an operator action confirmed by typing it")

# Each pattern is a BOUNDED range, asserted generically so a key added later
# cannot skip it. The dangerous input for a solver budget or a timeout was never
# a non-number: it is an order-of-magnitude typo, which starts the pod and then
# answers after the gateway already gave up on the caller.
for _k, _rule in sorted(CAT.policy.configmap_keys.items()):
    _holes = [repr(x) for x in ("", " ", "\n", "a\nb", "9" * 12, "0" * 12, "9" * 65, "a" * 65)
              if _rule.pattern.fullmatch(x)]
    ok(not _holes, f"{_k}: bounded - refuses empty, blank, multi-line, twelve digits "
                   f"and 65 characters{' / ACCEPTS ' + ', '.join(_holes) if _holes else ''}")

# And every non-editable key resolves to a stated reason, with the catch-all last
# so nothing can fall off the end. The UI reads these rather than keeping a list.
ok(len(CAT.policy.configmap_reasons) > 1 and not CAT.policy.configmap_reasons[-1].patterns,
   f"{len(CAT.policy.configmap_reasons)} reason categories, catch-all last")
ok(CAT.policy.reason_for("SOMETHING_TALS_ADDS_LATER") is not None,
   "a key nobody has written down yet still resolves to a reason")


# ── PROBES ──────────────────────────────────────────────────────────────────
print()
print("── PROBES: the can-i table asks the right questions ─────────────")
probes = [ln.split() for ln in open(os.path.join(REPO, "scripts/lib/bothy-kube-probes.sh"), encoding="utf-8")
          if ln.startswith("probe ")]
ok(all(len(pr) in (5, 6) and pr[1] in ("yes", "no") for pr in probes), f"{len(probes)} well-formed probe rows")
ok(not any("/" in pr[3] and pr[3].split("/")[0] in ("pods", "deployments.apps") for pr in probes),
   "no subresource spelled TYPE/NAME (can-i reads `pods/exec` as a pod named exec)")
nos = {(pr[2], pr[3], pr[5] if len(pr) == 6 else "") for pr in probes if pr[1] == "no"}
for verb, res, sub in (("create", "pods", "--exec"), ("get", "pods", "--exec"), ("create", "pods", "--attach"),
                       ("create", "pods", "--portforward"), ("get", "secrets", ""), ("list", "secrets", ""),
                       ("create", "namespaces", ""), ("delete", "namespaces", ""),
                       ("escalate", "roles.rbac.authorization.k8s.io", ""), ("watch", "pods", "")):
    ok((verb, res, sub) in nos, f"the table asserts `no` for {verb} {res} {sub}".rstrip())
gt = open(os.path.join(REPO, "scripts/gen-kube-token.sh"), encoding="utf-8").read()
ok("scripts/lib/bothy-kube-probes.sh" in gt and "--subresource" in gt,
   "just kube-token sources the generated rows and passes --subresource")

# ── EDGE ────────────────────────────────────────────────────────────────────
print()
print("── EDGE: one exact Path per catalog id and per verb ─────────────")
edge_dir = os.path.join(REPO, "edge/dynamic")
edge_src = open(os.path.join(edge_dir, "bothy-ops.yml"), encoding="utf-8").read()
ok("{{" not in edge_src, "no doubled brace anywhere (Go template would void the file)")
edge = yaml.safe_load(edge_src)["http"]
routers = edge["routers"]
KUBE_P, CONTROL_P = "bothy-ops-kube-", "bothy-ops-control-"
ok(all(k.startswith((KUBE_P, CONTROL_P)) for k in routers),
   f"every router is a kube action or a container verb: {sorted(routers)}")
ids_from_routers = {k[len(KUBE_P):] for k in routers if k.startswith(KUBE_P)}
verbs_from_routers = {k[len(CONTROL_P):] for k in routers if k.startswith(CONTROL_P)}
ok(ids_from_routers == set(CAT) | {"catalog"}, f"kube routers == catalog ids + catalog: {len(ids_from_routers)}")
ok(verbs_from_routers == set(guard.VERBS), f"control routers == guard.VERBS: {sorted(verbs_from_routers)}")
ROLE_MW = {"viewer": "sso-viewer", "operator": "sso-operator"}
for name, r in routers.items():
    if name.startswith(KUBE_P):
        aid, path, role = name[len(KUBE_P):], f"/-/api/kube/{name[len(KUBE_P):]}", None
        role = CAT[aid].role if aid in CAT else ("viewer" if aid == "catalog" else None)
    else:
        aid, path, role = name[len(CONTROL_P):], f"/-/api/control/{name[len(CONTROL_P):]}", "operator"
    ok(r["rule"] == f"Path(`{path}`)", f"{name}: exact Path(`{path}`)")
    ok("Host" not in r["rule"] and "PathPrefix" not in r["rule"] and "Regexp" not in r["rule"],
       f"{name}: no Host, PathPrefix or Regexp")
    if role:
        ok(r["middlewares"] == ["bothy-ops-strip", "ops-deidentify", ROLE_MW[role], "sso-errors"],
           f"{name}: middlewares strip, deidentify, {ROLE_MW[role]}, sso-errors")
    ok(r["service"] == "bothy-ops" and r.get("entryPoints") == ["web"], f"{name}: service bothy-ops on web")
mws = edge.get("middlewares", {})
ok(not ({"sso-viewer", "sso-editor", "sso-operator", "sso-admin", "sso-errors"} & set(mws)),
   "no gate is redefined here")
gates = yaml.safe_load(open(os.path.join(edge_dir, "bothy-gates.yml"), encoding="utf-8"))["http"]["middlewares"]
# sso-admin (2026-12) is defined ahead of its first router: the lock-policy
# switches will sit behind it. Until then it is referenced by nothing, which is
# safe only because oauth2-proxy fails closed and the gate is never borrowed.
ok(set(gates) == {"sso-viewer", "sso-editor", "sso-operator", "sso-admin"},
   f"bothy-gates.yml defines exactly the four gates: {sorted(gates)}")
for role in ("viewer", "editor", "operator", "admin"):
    ok(gates.get(f"sso-{role}", {}).get("forwardAuth", {}).get("address", "").endswith(f"allowed_groups={role}"),
       f"sso-{role} asks oauth2-proxy for group {role}")
others = {}
for fn in sorted(os.listdir(edge_dir)):
    if fn.endswith(".yml") and fn != "bothy-gates.yml":
        others[fn] = open(os.path.join(edge_dir, fn), encoding="utf-8").read()
for mw in ("sso-viewer", "sso-editor", "sso-operator", "sso-admin"):
    defs = [fn for fn, src in others.items() if re.search(rf"^\s{{4}}{mw}:\s*$", src, re.M)]
    ok(not defs, f"{mw} is defined ONLY in bothy-gates.yml (also in: {defs or 'nowhere'})")
ok(re.search(r"^\s{4}sso-errors:\s*$", others.get("auth.yml", ""), re.M) is not None,
   "sso-errors is still defined in auth.yml")
ok(set(mws["ops-deidentify"]["headers"]["customRequestHeaders"]) >= {"X-Auth-Request-Email", "X-Auth-Request-User",
   "X-Auth-Request-Groups"}, "client X-Auth-Request-* headers are stripped")
ok(edge["services"]["bothy-ops"]["loadBalancer"]["servers"] == [{"url": "http://bothy-ops:8097"}],
   "service points at bothy-ops:8097 (over opsnet)")
ign = open(os.path.join(edge_dir, ".gitignore"), encoding="utf-8").read()
for fn in ("bothy-ops.yml", "bothy-gates.yml"):
    ok(re.search(rf"^!{re.escape(fn)}$", ign, re.M) is not None,
       f"edge/dynamic/.gitignore allow-lists {fn} (the directory denies `*`)")
for fn in ("bothy-control.yml", "bothy-kube.yml"):
    ok(not os.path.exists(os.path.join(edge_dir, fn)), f"the retired {fn} is gone")

# ── COMPOSE ─────────────────────────────────────────────────────────────────
print()
print("── COMPOSE: no port, one way in, locked down ────────────────────")
comp = yaml.safe_load(open(os.path.join(SVC, "compose.yml")))
svc = comp["services"]["bothy-ops"]
ok(list(comp["services"]) == ["bothy-ops"], "exactly one service")
ok("ports" not in svc and "expose" not in svc, "no ports published")
ok(sorted(svc["networks"]) == ["controlsocknet", "opsnet"],
   f"networks exactly opsnet + controlsocknet: {svc['networks']}")
ok(all(comp["networks"][n].get("external") for n in ("opsnet", "controlsocknet")),
   "both networks are external (created by just network)")
ok("thales-scc" not in comp.get("networks", {}),
   "thales-scc is NOT in compose.yml - a missing external network would fail the whole project")
ok(svc.get("read_only") is True, "read-only root filesystem")
ok("no-new-privileges:true" in svc.get("security_opt", []), "no-new-privileges")
ok(svc.get("cap_drop") == ["ALL"], "cap_drop ALL")
ok(svc.get("deploy", {}).get("resources", {}).get("limits", {}).get("memory"), "a memory cap")
ok("healthcheck" in svc, "a healthcheck")
ok(svc.get("build", {}).get("additional_contexts", {}).get("jobtemplates") == "../../k8s/job-templates",
   "the job templates are a BUILD context (baked into the image), not a mount")
ok(not any("job-templates" in str(v) for v in svc.get("volumes", [])), "and never mounted at run time")
ok("traefik.enable=false" in svc.get("labels", []), "traefik.enable=false (no auto router)")
ok(not str(svc.get("user", "")).startswith("0") and "root" not in str(svc.get("user", "")), "not root")
vols = svc["volumes"]
ok(not any("docker.sock" in str(v) for v in vols), "no docker socket")
ok(not any(isinstance(v, dict) and v.get("target") == "/secrets" for v in vols),
   "no token mount in the base file - it rides with the cluster network")

tokm = [v for v in vols if isinstance(v, dict) and v.get("target") == "/tokens"]
ok(len(tokm) == 1 and tokm[0].get("read_only") is True and tokm[0].get("bind", {}).get("create_host_path") is False
   and tokm[0].get("source") == "${STATE_ROOT:-${HOME}/.local/state}/bothy/tokens",
   "the token store is mounted READ-ONLY, never auto-created, from the state root (the host mints, the service reads)")
env = svc.get("environment", {})
ok(env.get("BOTHY_TOKEN_STATE") == "/tokens" and env.get("BOTHY_TOKEN_AUDIT_LOG", "").startswith("/audit/"),
   "the service reads /tokens and logs denied bearers to the writable audit mount, not the read-only one")
ok(not any(isinstance(v, dict) and v.get("target") == "/tokens" and not v.get("read_only") for v in vols)
   and not any(isinstance(v, str) and "/tokens" in v for v in vols), "no read-write path to the token store from the service")
_just, _boot = open(os.path.join(REPO, "justfile")).read(), open(os.path.join(REPO, "scripts/bootstrap.sh")).read()
ok('mkdir -p -m 700 "$state/bothy/tokens"' in _just and 'bothy/tokens" && chmod 700' in _boot,
   "up-apps and bootstrap create the token directory 700 (an absent one would fail the mount)")

over = yaml.safe_load(open(os.path.join(SVC, "compose.cluster.yml")))
osvc = over["services"]["bothy-ops"]
ok(list(over["services"]) == ["bothy-ops"], "the overlay touches bothy-ops only")
ok(sorted(osvc["networks"]) == ["controlsocknet", "opsnet", "thales-scc"],
   f"the overlay adds thales-scc and nothing else: {osvc['networks']}")
ok(over["networks"]["thales-scc"].get("external") is True, "thales-scc is external (created by minikube)")
sec = [v for v in osvc.get("volumes", []) if isinstance(v, dict) and v.get("target") == "/secrets"]
ok(len(sec) == 1 and sec[0].get("read_only") is True and sec[0].get("bind", {}).get("create_host_path") is False,
   "the token mount is read-only and never auto-created")
# The default (unset BOTHY_OPS_SECRETS, scripts/lib/paths.tsv) is the spelling that
# resolves from apps/bothy AND apps/bothy-ops; scripts/checks/live-paths.sh renders it.
ok(sec and sec[0].get("source") == "${BOTHY_OPS_SECRETS:-../bothy-ops/secrets}",
   "the token source defaults to the spelling that resolves from apps/bothy AND apps/bothy-ops")
ok(not any("docker.sock" in str(v) for v in osvc.get("volumes", [])), "the overlay adds no docker socket")

tr = yaml.safe_load(open(os.path.join(REPO, "edge/compose.yml")))["services"]["traefik"]
ok("opsnet" in tr["networks"], "traefik is on opsnet")
ok("thales-scc" not in tr["networks"], "traefik is NOT on thales-scc (no route to the apiserver)")
ok("controlsocknet" not in tr["networks"], "traefik is NOT on controlsocknet (no route to the write proxy)")
for gone in ("controlnet", "kubenet", "confignet"):
    ok(gone not in tr["networks"], f"traefik no longer joins the retired {gone}")

# The realm's roles, statically - a mistake here does not fail any unit test, it
# fails Keycloak's FIRST-BOOT import, and the container exits before anything
# can say why (2026-12: a 271-character role description, the column is 255).
realm_roles = json.load(open(os.path.join(REPO, "auth/realm-devbox.json")))["roles"]["realm"]
long_desc = [r["name"] for r in realm_roles if len(r.get("description", "")) > 255]
ok(not long_desc, f"every realm role description fits Keycloak's 255-character column: {long_desc or 'all do'}")
ok(all(r.get("composite") is False for r in realm_roles),
   "every realm role is flat (composite: false) - shell must never be reachable through another role")

bothy = yaml.safe_load(open(os.path.join(REPO, "apps/bothy/compose.yml")))
inc = sorted(i["path"] if isinstance(i, dict) else i for i in bothy.get("include", []))
ok(inc == sorted(["../bothy-web/compose.yml", "../bothy-files/compose.yml",
                  "../bothy-ops/compose.yml", "../bothy-settings/compose.yml",
                  "./compose.socket-proxy.yml"]),
   f"apps/bothy/compose.yml includes exactly web, files, ops, settings and the proxies: {inc}")

just = open(os.path.join(REPO, "justfile"), encoding="utf-8").read()
ok("docker network create opsnet" in just, "`just network` creates opsnet")
for gone in ("controlnet", "kubenet", "confignet"):
    ok(f"docker network create {gone}" not in just, f"`just network` no longer creates {gone}")
ok(re.search(r"^ops-wiring", just, re.M) is not None and "gen-ops-wiring.py" in just,
   "`just ops-wiring` regenerates the wiring")
ok(re.search(r"^up-kube", just, re.M) is None, "`just up-kube` is gone - up-apps covers the cluster")
upapps = just.split("\nup-apps", 1)[1].split("\n\n", 1)[0] if "\nup-apps" in just else ""
ok("docker network inspect thales-scc" in upapps and "apps/bothy-ops/compose.cluster.yml" in upapps,
   "`just up-apps` adds compose.cluster.yml only when thales-scc exists")
ok(re.search(r"^apps/bothy-ops/secrets/$", open(os.path.join(REPO, ".gitignore")).read(), re.M) is not None,
   "apps/bothy-ops/secrets/ is gitignored")
_dign = [ln.strip() for ln in open(os.path.join(REPO, "apps/.dockerignore"), encoding="utf-8")
         if ln.strip() and not ln.lstrip().startswith("#")]
ok(bool(_dign) and _dign[0] == "*" and all(ln.startswith("!") for ln in _dign[1:])
   and not any("secrets" in ln or "audit" in ln for ln in _dign),
   "apps/.dockerignore is an allowlist, so the cluster token never enters a build context")

# ── the settings socket: no route to it (settings-store record s9.3) ─────────
# bothy-settings serves a read-only unix socket at <state>/bothy/settings/run/
# settings.sock for HOST processes - this updater's guard first. Nothing a browser
# reaches may reach it: no edge file names it, and no container but bothy-settings
# mounts a directory that holds it. A READ-ONLY bind mount does not stop connect()
# on a socket (verified with a container, 2026-12-02), so "ro" is no defence here;
# what keeps another container out is the 0700 run/ directory plus the service's
# SO_PEERCRED check, which serves its own uid (${PUID}) and nobody else.
_DEFAULTS = {"STATE_ROOT": "/HOME/.local/state", "HOME_ROOT": "/HOME", "HOME": "/HOME",
             "NOTES_ROOT": "/HOME/claude-notes", "PROJECTS_ROOT": "/HOME/projects",
             "XDG_CONFIG_HOME": "/HOME/.config"}


def _resolve(src: str, compose_dir: str) -> str:
    """A compose bind source with every ${VAR:-default} at its default, HOME as /HOME."""
    prev = None
    while prev != src:
        prev = src
        src = re.sub(r"\$\{([A-Z_]+)(?::-([^${}]*))?\}",
                     lambda m: _DEFAULTS.get(m.group(1), m.group(2) or f"/UNSET-{m.group(1)}"), src)
    if not src.startswith("/"):
        src = os.path.normpath(os.path.join("/REPO", compose_dir, src))
    return os.path.normpath(src)


def _split_short(v: str) -> list[str]:
    """SRC:DST[:MODE] split on the colons OUTSIDE ${...} (the `:-` of a default is inside)."""
    parts, cur, depth = [], "", 0
    for ch in v:
        depth += ch == "{"
        depth -= ch == "}"
        if ch == ":" and depth == 0:
            parts.append(cur)
            cur = ""
        else:
            cur += ch
    return parts + [cur]


_SETTINGS_DIR = _resolve("${STATE_ROOT:-${HOME}/.local/state}/bothy/settings", "")
_covering = {}
for _cf in sorted(set(glob.glob(os.path.join(REPO, "**", "compose*.yml"), recursive=True))):
    _rel = os.path.relpath(_cf, REPO)
    if "node_modules" in _rel or _rel.startswith(".") or _rel == "apps/bothy-settings/compose.yml":
        continue
    for _name, _svc in ((yaml.safe_load(open(_cf, encoding="utf-8")) or {}).get("services") or {}).items():
        for _v in _svc.get("volumes") or []:
            if isinstance(_v, dict):
                _src, _ro = _v.get("source"), bool(_v.get("read_only"))
            else:
                _parts = _split_short(str(_v))
                _src, _ro = _parts[0], len(_parts) > 2 and "ro" in _parts[2].split(",")
            if not _src or ("/" not in _src and "$" not in _src):
                continue  # a named volume
            _r = _resolve(_src, os.path.dirname(_rel))
            if _SETTINGS_DIR == _r or _SETTINGS_DIR.startswith(_r.rstrip("/") + "/"):
                _covering[f"{_rel}:{_name}"] = (_r, _ro, str(_svc.get("user", "")))
for _ops in ("compose.yml", "compose.cluster.yml", "compose.admin.yml"):
    ok(not any(k.startswith(f"apps/bothy-ops/{_ops}:") for k in _covering),
       f"bothy-ops' {_ops} mounts nothing that holds the settings state dir (or its socket)")
# Every OTHER container whose mounts hold the settings dir, pinned, with why it cannot
# read the socket. A new one fails here until someone writes its reason down.
#   bothy-files   SAME uid (${PUID}), ${HOME_ROOT:-$HOME} read-only. With the default
#                 STATE_ROOT under $HOME it CAN connect: a known gap, SECURITY.md rule 9.
#                 Its own policy denies top-level dot entries, so no browser request
#                 makes it touch ~/.local; only code running inside it could.
#   cadvisor      root (no `user:`): refused by the uid check.
#   node-exporter the image's nobody (65534): stopped by run/ 0700, and by the uid check.
_expected = {"apps/bothy-files/compose.yml:bothy-files": ("/HOME", True, "${PUID:-1000}:${PGID:-1000}"),
             "monitoring/compose.yml:cadvisor": ("/", True, ""),
             "monitoring/compose.yml:node-exporter": ("/", True, "")}
ok(_covering == _expected,
   f"only bothy-files (home, ro), cadvisor and node-exporter (/, ro) mount a dir holding the settings socket: {_covering}")
_named = [os.path.relpath(p, REPO) for p in sorted(glob.glob(os.path.join(REPO, "edge", "dynamic", "*")))
          if os.path.isfile(p) and re.search(r"settings\.sock|bothy/settings|/state/run|unix:",
                                             open(p, encoding="utf-8", errors="replace").read())]
ok(not _named, f"no edge/dynamic file names the settings socket, its directory or a unix: backend: {_named}")
ok(not any("bothy/settings" in str(v) or "settings.sock" in str(v) for v in tr.get("volumes", [])),
   "traefik mounts nothing of the settings store")

# ── UI ──────────────────────────────────────────────────────────────────────
print()
print("── UI: the catalog is fetched, never copied ─────────────────────")
ts_path = os.path.join(REPO, "apps/bothy-web/web/src/lib/kube-actions.ts")
ts = open(ts_path, encoding="utf-8").read()
ok(re.search(r"\{\s*id:\s*'rollout-restart'", ts) is None and "KUBE_CATALOG: readonly" not in ts,
   "kube-actions.ts carries no hand-copied catalog entries")
ok("/-/api/kube" in ts, "kube-actions.ts talks to /-/api/kube")
# #582: the namespaces too. The Services row button, the Control landing's
# cluster card and its attention list read the catalog's `namespaces`, so an
# installed box draws its own --cluster-namespaces. No copy of the dev box's
# scope may come back anywhere in the UI's source (the .dev mocks aside).
_web = os.path.join(REPO, "apps/bothy-web/web/src")
_lit = [os.path.relpath(os.path.join(d, f), REPO) for d, _, fs in os.walk(_web) for f in fs
        if f.endswith((".ts", ".tsx")) and ".dev." not in f
        and re.search(r"KUBE_NAMESPACES|\[\s*'thales-dev'\s*,\s*'thales-pre-prod'\s*\]",
                      open(os.path.join(d, f), encoding="utf-8").read())]
ok(not _lit, f"no UI source holds the namespace scope as a literal: {_lit}")

print()
if fails:
    print(f"FAILED: {len(fails)}")
    sys.exit(1)
print("wiring: all passed")
