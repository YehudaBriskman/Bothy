# bothy-settings: the settings and secrets store as a service (docs/plans/settings-store.md s4, s5).
#
# BUILT FROM apps/ (compose: `context: ..`), so bothy_common can be copied in.
# apps/.dockerignore is an allowlist: a new file here must be named there too.
#
# ONE third-party dependency, `cryptography` (AES-256-GCM), installed from
# requirements.txt with every hash pinned and binary wheels only, so the build
# can neither fetch a different file nor compile one. Everything else is stdlib.
#
# The same image runs twice (compose.yml): `bothy-settings-init`, which creates
# the key and database once and exits, and `bothy-settings`, the long-running
# service that mounts the key directory READ-ONLY.
FROM python:3.15-alpine@sha256:0f9552bb28711333da16915ec146f5e6bb44a7fdac9ced15dc17c2e0206346dd

WORKDIR /app

COPY bothy-settings/requirements.txt ./
RUN pip install --no-cache-dir --only-binary=:all: --require-hashes -r requirements.txt

COPY bothy-common/bothy_common ./bothy_common
COPY bothy-settings/bothy_settings/*.py ./bothy_settings/
COPY bothy-settings/server.py bothy-settings/sockserve.py bothy-settings/init.py ./

# Non-root and never able to become root (compose adds no-new-privileges and
# drops every capability). compose sets the uid to ${PUID}, so the key file and
# the database are owned by the human who owns the checkout (record s6.1).
RUN adduser -D -u 1000 app
USER app

ENV PORT=8100
EXPOSE 8100

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD python3 -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8100/healthz',timeout=2).status==200 else 1)"

CMD ["python3", "-u", "server.py"]

ARG REVISION=unknown
LABEL org.opencontainers.image.revision=$REVISION
