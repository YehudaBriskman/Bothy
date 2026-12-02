# /// script
# requires-python = ">=3.11"
# dependencies = ["playwright==1.55.0"]
# ///
"""The README screenshots, drawn from invented data.

    (cd apps/bothy-web/web && npm ci && npm run build)
    uv run scripts/screenshots.py                    # writes docs/assets/overview.png and files.png

The built console runs in a headless Chromium and every request it makes is answered here: the app from `dist/`,
the box from the made-up box below. NOTHING IS READ FROM THE MACHINE THIS RUNS ON, which is the point: a screenshot
of a real box publishes its project names, its file names and its owner's login.

CHROME names the browser to use; without it, the newest one in Playwright's own cache.
"""
import hashlib
import json
import math
import mimetypes
import os
import re
import sys
import time
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import sync_playwright

REPO = Path(__file__).resolve().parent.parent
DIST = REPO / "apps/bothy-web/web/dist"
OUT = REPO / "docs/assets"
ORIGIN = "http://box.test"
NOW = int(time.time())


def container(project, service, base, image, port=None, up=True, health=True):
    name = f"{project}-{service}" if project != service else service
    status = ("Up 6 days" + (" (healthy)" if health else "")) if up else "Exited (0) 2 days ago"
    return {
        # The console keys a container by the first 12 characters of its Id, so they must differ. A zero-padded
        # hash() made them all `000000000000`: one invented fault then flagged every card on the page.
        "Id": hashlib.sha256(name.encode()).hexdigest(),
        "Names": [f"/{name}"],
        "Image": image,
        "ImageID": "sha256:" + "0" * 64,
        "State": "running" if up else "exited",
        "Status": status,
        "Created": NOW - 600_000,
        "Ports": [{"IP": "0.0.0.0", "PrivatePort": port, "PublicPort": port, "Type": "tcp"}] if port and up else [],
        "Labels": {
            "com.docker.compose.project": project,
            "com.docker.compose.service": service,
            "com.docker.compose.project.config_files": f"{base}/{project}/compose.yml",
            "com.docker.compose.project.working_dir": f"{base}/{project}",
        },
        "Mounts": [],
        "NetworkSettings": {"Networks": {"devnet": {}}},
    }


STACK, APPS = "/srv/box/stacks", "/srv/box/projects"
CONTAINERS = [
    container("monitoring", "grafana", STACK, "grafana/grafana:13.3.2", 3000),
    container("monitoring", "victoriametrics", STACK, "victoriametrics/victoria-metrics:v1.157.0", 8428),
    container("monitoring", "loki", STACK, "grafana/loki:3.7.11", 3100, health=False),
    container("monitoring", "alloy", STACK, "grafana/alloy:v1.22.0", 12345),
    container("monitoring", "cadvisor", STACK, "cadvisor:v0.55.1", 8088),
    container("auth", "keycloak", STACK, "keycloak:26.8", 8180),
    container("auth", "oauth2-proxy", STACK, "oauth2-proxy:v7.15.6"),
    container("db", "postgres", STACK, "postgres:17.12", 5432),
    container("edge", "traefik", STACK, "traefik:v3.8.0", 80),
    container("shop", "web", APPS, "shop-web:dev", 4000),
    container("shop", "api", APPS, "shop-api:dev", 4001),
    container("shop", "worker", APPS, "shop-api:dev"),
    container("recipes", "web", APPS, "recipes:dev", 4100),
    container("recipes", "search", APPS, "meilisearch:v1.22", 7700),
    container("weather-station", "collector", APPS, "weather:dev", 4200, up=False),
    container("weather-station", "ui", APPS, "weather-ui:dev", 4201, up=False),
    container("bothy-web", "bothy-web", f"{STACK}/apps", "ghcr.io/bothybox/bothy-web", 8079),
]
# The console learns where the stack lives from the file service's own mount; that is what tells a project from a helper.
FILES_SERVICE = container("bothy-files", "bothy-files", f"{STACK}/apps", "ghcr.io/bothybox/bothy-files", 8100)
FILES_SERVICE["Mounts"] = [{"Type": "bind", "Source": STACK, "Destination": "/repos/stacks"}]
CONTAINERS.append(FILES_SERVICE)


def loose(name, image, labels, ports=()):
    """A container started outside compose: what the console files as residue."""
    c = container(name, name, "/nowhere", image)
    c["Labels"] = labels
    c["Ports"] = [{"IP": "127.0.0.1", "PrivatePort": pr, "PublicPort": pu, "Type": "tcp"} for pr, pu in ports]
    return c


# One of each residue kind: a minikube node, two MCP servers with docker-invented names, and a plain `docker run`.
CONTAINERS += [
    loose("dev-cluster", "gcr.io/k8s-minikube/kicbase:v0.0.50",
          {"created_by.minikube.sigs.k8s.io": "true", "name.minikube.sigs.k8s.io": "dev-cluster"}, [(22, 32768), (8443, 32771)]),
    loose("brave_turing", "mcp/grafana", {"io.modelcontextprotocol.server.name": "io.github.grafana/mcp-grafana"}),
    loose("quirky_hopper", "mcp/grafana", {"io.modelcontextprotocol.server.name": "io.github.grafana/mcp-grafana"}),
    loose("code-scanner", "sonarqube:community", {}, [(9000, 9111)]),
]
VOLUMES = [("db_postgres-data", 2.4e9), ("monitoring_vm-data", 6.1e9), ("monitoring_loki-data", 1.3e9),
           ("shop_uploads", 0.8e9), ("recipes_search-index", 0.3e9)]
OWNERS = ["db-postgres", "monitoring-victoriametrics", "monitoring-loki", "shop-api", "recipes-search"]
for (volume, _), owner in zip(VOLUMES, OWNERS):
    next(c for c in CONTAINERS if c["Names"] == [f"/{owner}"])["Mounts"] = [
        {"Type": "volume", "Name": volume, "Destination": "/data"}]

README = """# Shop

The storefront, its API and the worker that sends receipts.

## Run it

```sh
docker compose up -d
```

The site answers on port 4000 and the API on 4001. BothyBox finds both by asking Docker.

## Layout

| Folder | What is in it |
|---|---|
| `web/` | The storefront |
| `api/` | Orders, products, receipts |

## Notes

- Receipts are retried three times.
- The database is the shared Postgres.
"""
FILES = [f"shop/{f}" for f in ("README.md", "compose.yml", "docs/deploy.md", "docs/receipts.md",
                               "api/server.ts", "web/index.html")] + ["recipes/README.md", "weather-station/README.md"]


def series(query):
    """A believable hour of one metric."""
    if "container_" in query:
        memory = "memory" in query
        rows = []
        for i, n in enumerate(["shop-api", "monitoring-grafana", "db-postgres", "recipes-search", "edge-traefik"]):
            scale = (640e6 if memory else 0.19) / (i + 1)
            values = [[NOW - 3600 + k * 30, str(scale * (1 + 0.1 * math.sin(k / 5 + i)))] for k in range(121)]
            rows.append({"metric": {"name": n}, "values": values})
        return {"status": "success", "data": {"resultType": "matrix", "result": rows}}
    base, swing = 14.0, 6.0
    if "MemAvailable" in query:
        base, swing = 31.0, 1.5
    elif "filesystem" in query:
        base, swing = (612e9, 0) if "size_bytes" not in query else (23.0, 0)
    elif "boot_time" in query:
        base, swing = 15 * 86400, 0
    elif "network" in query:
        base, swing = (42_000, 18_000) if "receive" in query else (96_000, 30_000)
    elif "load" in query:
        base, swing = 0.9, 0.4
    points = [
        [NOW - 3600 + i * 30, str(round(base + swing * (math.sin(i / 7) + 0.5 * math.sin(i / 2.3)), 3))]
        for i in range(121)
    ]
    return {"status": "success", "data": {"resultType": "matrix", "result": [{"metric": {}, "values": points}]}}


def api(path, query):
    if path.endswith("/traefik/http/routers") or path.endswith("/traefik/http/services"):
        return []
    if path.endswith("/docker/containers/json"):
        return CONTAINERS
    if path.endswith("/docker/system/df"):
        return {"Images": [], "Containers": [],
                "Volumes": [{"Name": n, "UsageData": {"Size": int(v), "RefCount": 1}} for n, v in VOLUMES], "BuildCache": [], "LayersSize": 0}
    if path.endswith("/prom/query_range"):
        return series(query.get("query", [""])[0])
    if path.endswith("/api/me") or path.endswith("/oauth2/userinfo"):
        groups = ["viewer", "editor", "operator"]
        return {"user": "alex", "email": "alex@example.com", "preferredUsername": "alex", "groups": groups}
    if path.endswith("/files/roots"):
        return {"roots": [{"key": "notes", "label": "notes"}, {"key": "projects", "label": "projects"}]}
    if path.endswith("/files/docs"):
        root = query.get("root", ["projects"])[0]
        docs = [{"path": f, "size": 900, "readable": True} for f in FILES if f.endswith(".md")]
        return {"root": root, "files": docs if root == "projects" else [], "scanned": len(docs), "stopped": None}
    if path.endswith("/files/links"):
        return {"root": "projects", "docs": {}, "stopped": None, "scanned": 0}
    if path.endswith("/files/tree"):
        at = query.get("path", [""])[0]
        seen = {}
        for f in FILES:
            if at and not f.startswith(at + "/"):
                continue
            head, _, tail = f[len(at) + 1 if at else 0 :].partition("/")
            full = f"{at}/{head}" if at else head
            seen[full] = {"path": full, "dir": True} if tail else {"path": full, "size": 900, "readable": True}
        return {"root": query.get("root", ["projects"])[0], "path": at, "files": list(seen.values())}
    if path.endswith("/files/read"):
        return {
            "root": query.get("root", ["projects"])[0], "path": query.get("path", ["shop/README.md"])[0],
            "content": README, "size": len(README), "lang": "markdown", "mtime": NOW - 3600, "writable": True,
            "sha": "0" * 40,
        }
    return None


def serve(route, missing):
    url = urlsplit(route.request.url)
    if f"{url.scheme}://{url.netloc}" != ORIGIN:
        return route.abort()
    if url.path.startswith(("/-/api/", "/oauth2/")):
        body = api(url.path, parse_qs(url.query))
        if body is None:
            missing.add(url.path)
            return route.fulfill(status=404, content_type="application/json", body="{}")
        return route.fulfill(status=200, content_type="application/json", body=json.dumps(body))
    file = (DIST / url.path.lstrip("/")).resolve()
    if not (file.is_file() and DIST in file.parents):
        file = DIST / "index.html"
    kind = mimetypes.guess_type(file.name)[0] or "application/octet-stream"
    return route.fulfill(status=200, content_type=kind, body=file.read_bytes())


def browser():
    if os.environ.get("CHROME"):
        return os.environ["CHROME"]
    found = sorted(
        (Path.home() / ".cache/ms-playwright").glob("chromium-*/chrome-linux64/chrome"),
        key=lambda p: int(re.search(r"chromium-(\d+)", str(p)).group(1)),
    )
    return str(found[-1]) if found else None


def main():
    if not (DIST / "index.html").is_file():
        sys.exit("build the console first: (cd apps/bothy-web/web && npm ci && npm run build)")
    out = Path(sys.argv[1]) if len(sys.argv) > 1 else OUT
    out.mkdir(parents=True, exist_ok=True)
    missing = set()
    with sync_playwright() as p:
        # The last value is text that is only there once the slowest part of the page has drawn.
        for name, path, scheme, size, ready in [
            ("overview", "/", "dark", (1280, 900), "peak"),
            ("files", "/#/files?root=projects&path=shop%2FREADME.md", "dark", (1280, 900), "On this page"),
        ]:
            # One browser each: headless Chromium can hand a second page the first one's last frame.
            b = p.chromium.launch(executable_path=browser())
            page = b.new_page(viewport={"width": size[0], "height": size[1]}, color_scheme=scheme, reduced_motion="reduce")
            errors = []
            page.on("pageerror", lambda e: errors.append(str(e)))
            page.route("**/*", lambda route: serve(route, missing))
            page.goto(ORIGIN + path)
            # Headless Chromium here draws a frame only when something asks for one, and the charts wait for frames. A
            # throwaway screenshot is that ask. Polled by hand for the same reason.
            for _ in range(30):
                page.wait_for_timeout(2000)
                page.screenshot(timeout=120_000)
                if ready.lower() in page.inner_text("body").lower():
                    break
            else:
                sys.exit(f"{name}: {ready!r} never appeared")
            page.wait_for_timeout(3000)
            page.screenshot(path=str(out / f"{name}.png"), timeout=120_000)
            print(f"wrote {out / name}.png", *errors[:3], sep="\n  ")
            b.close()
    if missing:
        print("not answered:", *sorted(missing), sep="\n  ")


if __name__ == "__main__":
    main()
