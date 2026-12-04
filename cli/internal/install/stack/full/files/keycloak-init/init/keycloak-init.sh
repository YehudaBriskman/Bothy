#!/bin/bash
# keycloak-init on an INSTALLED box with the settings-admin module (#596):
# the entrypoint `bash /bothy-init/keycloak-init.sh "<the repo's command>"`.
#
#   1. The repo's own keycloak-init (auth/compose.yml), UNCHANGED: compose
#      passes its command as $1 and it runs exactly as on the dev box (master
#      sslRequired, VERIFY_PROFILE, the first login and its roles).
#   2. The Keycloak client `bothy-admin`, made as the dev box's
#      scripts/keycloak-admin-client.sh makes it: confidential, service account
#      only, holding realm-management `view-users` and NOTHING else (any other
#      realm-management role, and any BothyBox realm role, is removed).
#   3. ITS secret, as Keycloak holds it, written to /admin-client (bothy-ops
#      mounts that directory read-only): 0600 in 0700, as the installing user.
#
# THE SECRET IS KEYCLOAK'S, NOT THE INSTALLER'S. A new client gets one Keycloak
# generates; an existing client keeps its own (the update below sends no
# `secret`). So a box migrated from a checkout reads the checkout's secret, and
# `bothy migrate --back` finds the realm and the checkout's
# apps/bothy-ops/secrets file still agreeing. The body is the dev box script's,
# word for word, for the same reason. Rotating: regenerate the secret on client
# bothy-admin in the Keycloak console, then run keycloak-init again (any
# `bothy update`, or `docker compose up keycloak-init` in the stack dir).
#
# The secret is never printed and never on a command line: it goes from
# kcadm's output into a shell variable, and from printf (a builtin) into a
# file. Only a changed secret rewrites the file (its age is what Settings >
# Credentials shows).
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: $0 '<the repo keycloak-init command>'" >&2; exit 2; }
bash -c "$1"

umask 077
out=/admin-client
cfg="$(mktemp /tmp/kcadm-bothy-admin.XXXXXX)"
trap 'rm -f "$cfg"' EXIT
kc() { /opt/keycloak/bin/kcadm.sh "$@" --config "$cfg"; }
kc config credentials --server http://keycloak:8080 --realm master \
  --user "$KC_ADMIN_USER" --password "$KC_ADMIN_PASSWORD" >/dev/null

# Confidential, service account only. No browser flow, no direct grant, no
# redirect URI: the one thing it can do is the client-credentials grant.
body='{
  "clientId": "bothy-admin",
  "name": "BothyBox Settings (read users and roles)",
  "description": "bothy-ops admin.py - GET /-/api/admin/users. Service account holds realm-management view-users ONLY. Managed by scripts/keycloak-admin-client.sh.",
  "enabled": true,
  "protocol": "openid-connect",
  "publicClient": false,
  "bearerOnly": false,
  "standardFlowEnabled": false,
  "implicitFlowEnabled": false,
  "directAccessGrantsEnabled": false,
  "serviceAccountsEnabled": true,
  "frontchannelLogout": false,
  "clientAuthenticatorType": "client-secret",
  "redirectUris": [],
  "webOrigins": []
}'

id="$(kc get clients -r devbox -q clientId=bothy-admin --fields id --format csv --noquotes | head -1)"
if [ -z "$id" ]; then
  printf '%s' "$body" | kc create clients -r devbox -f - >/dev/null
  id="$(kc get clients -r devbox -q clientId=bothy-admin --fields id --format csv --noquotes | head -1)"
  echo "devbox realm: created client bothy-admin"
else
  printf '%s' "$body" | kc update "clients/$id" -r devbox -f - >/dev/null
  echo "devbox realm: client bothy-admin already existed - re-asserted its shape, kept its secret"
fi
[ -n "$id" ] || { echo "devbox realm: client bothy-admin is missing after create" >&2; exit 1; }

sa="$(kc get "clients/$id/service-account-user" -r devbox --fields username --format csv --noquotes)"
[ -n "$sa" ] || { echo "devbox realm: no service-account user for bothy-admin" >&2; exit 1; }

# Exactly view-users from realm-management. Anything else granted to this
# service account from realm-management is REMOVED, not merely reported -
# view-clients, for one, would let its token read every client secret.
kc add-roles -r devbox --uusername "$sa" --cclientid realm-management --rolename view-users >/dev/null
extra="$(kc get-roles -r devbox --uusername "$sa" --cclientid realm-management --fields name --format csv --noquotes \
          | grep -vx view-users || true)"
for r in $extra; do
  kc remove-roles -r devbox --uusername "$sa" --cclientid realm-management --rolename "$r" >/dev/null
  echo "devbox realm: REMOVED unexpected realm-management role $r from $sa"
done
# And no BothyBox realm role: its token must never pass a gate.
held="$(kc get-roles -r devbox --uusername "$sa" --fields name --format csv --noquotes)"
for r in viewer editor operator admin shell; do
  if printf '%s\n' "$held" | grep -qx "$r"; then
    kc remove-roles -r devbox --uusername "$sa" --rolename "$r" >/dev/null
    echo "devbox realm: REMOVED realm role $r from $sa"
  fi
done
echo "devbox realm: $sa holds realm-management view-users and no other client role"

# The admin API's audience (Keycloak 26.8), as scripts/keycloak-admin-client.sh
# does it (#598): the admin REST API accepts a token only when it carries the
# client scope kc-admin-api, whose mapper adds the admin API URL to `aud`;
# without it every call answers 401 and Settings > Users answers 502. Keycloak
# makes the scope a default only of its own admin clients, so this client is
# given it. Idempotent; a Keycloak without the scope has nothing to add.
scope_id="$(kc get client-scopes -r devbox --fields id,name --format csv --noquotes | grep ',kc-admin-api$' | cut -d, -f1 || true)"
if [ -n "$scope_id" ]; then
  kc update "clients/$id/default-client-scopes/$scope_id" -r devbox -b '{}' >/dev/null
  echo "devbox realm: bothy-admin's tokens carry kc-admin-api (the admin API's audience)"
else
  echo "devbox realm: no kc-admin-api client scope in this Keycloak - nothing to add"
fi

secret="$(kc get "clients/$id/client-secret" -r devbox --fields value --format csv --noquotes)"
[ -n "$secret" ] || { echo "devbox realm: client bothy-admin has no secret" >&2; exit 1; }
chmod 700 "$out"
file="$out/keycloak-admin-client-secret"
if [ -f "$file" ] && [ "$(cat "$file")" = "$secret" ]; then
  echo "admin client secret: $file unchanged"
else
  tmp="$(mktemp "$out/.keycloak-admin.XXXXXX")"
  printf '%s' "$secret" > "$tmp"
  chmod 600 "$tmp"
  mv -f "$tmp" "$file"
  echo "admin client secret: wrote $file (0600; bothy-ops reads it on its next token fetch)"
fi
chmod 600 "$file"
