// Who is signed in, and what they may do.
//
// THERE IS NO `/-/api/me`, AND THERE DOES NOT NEED TO BE. oauth2-proxy already
// serves `/oauth2/userinfo` from the session cookie, and that route is already
// published by `oauth2-endpoints@file` (PathPrefix(`/oauth2/`), priority 100) so
// the login flow can reach its own callback. Measured against the live box, it
// returns exactly the fields a settings page needs:
//
//   {"user":"<subject uuid>","email":"…","groups":["viewer","editor","operator",
//    "offline_access","default-roles-devbox","uma_authorization"],
//    "preferredUsername":"devssh"}
//
// Signed out it is a 401 rather than a body, which is the same first-class result
// the file API already models - not an error, an invitation.
//
// THE ROLES HERE ARE FOR THE INTERFACE, NEVER FOR THE BOUNDARY. Hiding a button
// the user's role forbids is a courtesy that saves a round trip and a 403; the
// decision is taken at the edge by a forwardAuth middleware that reads a signed
// cookie and never trusts anything the browser says. If this file is ever the
// only thing standing between a user and an action, that action is unprotected.

/** Roles the realm defines. `shell` is never granted by the installer, but who
 *  holds it on a given box is the owner's call in Keycloak - so nothing here may
 *  say that nobody holds it (#529). `admin`
 *  (2026-12) sits above `operator` and is flat like the rest: it implies nothing,
 *  so an admin is granted `operator` alongside it, never through it. */
export type Role = 'viewer' | 'editor' | 'operator' | 'admin' | 'shell';

export const ROLE_MEANING: Record<Role, string> = {
  viewer: 'Read the box: browse files, search their contents, download bytes.',
  editor: 'Change a file on disk. Saves write straight to the working tree.',
  operator: 'Act on what is running - restart, stop and start a service.',
  admin: 'Change the lock policy for config editing - some locks guard root on the host. Gates nothing yet.',
  shell: 'An arbitrary terminal. Never granted by the installer, and gates nothing yet. Who holds it is decided in Keycloak.',
};

export interface Me {
  user: string;
  email: string;
  preferredUsername: string;
  /** Every group the token carries, Keycloak's own bookkeeping included. */
  groups: string[];
  /** Just the five the realm defines - what the interface actually reasons about. */
  roles: Role[];
}

/** The five, in the order they are always shown - least privilege first, so the
 *  Settings page reads as a ladder rather than as an unordered set. Exported
 *  because the page enumerates all five and this narrows the token to them: two
 *  copies of "which roles exist" is exactly how a UI comes to disagree with the
 *  realm about what a role is. */
export const ROLES: readonly Role[] = ['viewer', 'editor', 'operator', 'admin', 'shell'];

/** Narrow a token's `groups` to the realm's roles, in ladder order. Keycloak's own
 *  bookkeeping (`default-roles-devbox`, `offline_access`, ...) is dropped, and so
 *  is anything that merely CONTAINS a role name - membership is exact. */
export const rolesOf = (groups: readonly string[]): Role[] => ROLES.filter((k) => groups.includes(k));

/** Null when signed out. Never throws for a 401 - being signed out is ordinary. */
export async function fetchMe(signal?: AbortSignal): Promise<Me | null> {
  // DEV ONLY - a literal `false` after a build. `vite dev` does not proxy
  // /oauth2/*, so every dev session is signed out and the signed-in pages could
  // not be looked at while they were built. The same console override the action
  // dialogs already honour: localStorage['bothy-dev-roles'] = 'viewer,operator'.
  if (import.meta.env.DEV) {
    let raw: string | null = null;
    try { raw = localStorage.getItem('bothy-dev-roles'); } catch { raw = null; }
    if (raw !== null) {
      const groups = [...raw.split(',').map((r) => r.trim()).filter(Boolean), 'default-roles-devbox'];
      return {
        user: '00000000-0000-4000-8000-000000000000', email: 'dev@example.com',
        preferredUsername: 'dev', groups, roles: rolesOf(groups),
      };
    }
  }
  const r = await fetch('/oauth2/userinfo', {
    signal,
    headers: { Accept: 'application/json' },
    redirect: 'manual',
  });
  if (r.status === 401 || r.status === 403 || r.type === 'opaqueredirect') return null;
  if (!r.ok) throw new Error(`identity lookup failed: ${r.status}`);
  const raw = (await r.json()) as Partial<Me> & { groups?: string[] };
  const groups = raw.groups ?? [];
  return {
    user: raw.user ?? '',
    email: raw.email ?? '',
    preferredUsername: raw.preferredUsername ?? raw.email ?? 'unknown',
    groups,
    roles: rolesOf(groups),
  };
}

export const hasRole = (me: Me | null, role: Role): boolean => !!me?.roles.includes(role);

/** Whether to draw the lock-policy controls. Exactly `admin`: holding `operator`
 *  does not make you one, and - the realm being flat - being one does not make
 *  you an operator either. A courtesy for the interface; `sso-admin` at the edge
 *  is the decision. */
export const isAdmin = (me: Me | null): boolean => hasRole(me, 'admin');

/** Where to send someone who needs a session, returning them to this page. */
export const signInHref = (): string =>
  `/oauth2/sign_in?rd=${encodeURIComponent(location.pathname + location.search + location.hash)}`;
export const signOutHref = (): string => '/oauth2/sign_out?rd=%2F';
