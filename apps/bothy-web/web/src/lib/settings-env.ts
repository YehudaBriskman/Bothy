// Writing one of the stack's .env keys into the settings store (module `env`,
// apps/bothy-settings/bothy_settings/envkeys.py), for Settings > Updates.
//
// THE STORE IS THE WRITER, AND ITS GATES ARE ITS OWN. The settings service
// refuses a key in envkeys.NEVER_HTTP whatever any lock says, refuses a non-secret
// unless the `env-indirection` lock is open and a secret unless `secret` is, and
// renders run/rendered.env after every write (server.py). This module sends the
// write and reports the service's own sentence when it says no; it decides
// nothing. Putting the saved value INTO EFFECT is a separate request to the
// updater (lib/updates.ts applyEnv), because the store never restarts anything.
//
// EVERY WRITE CARRIES if_version (the service 400s one without), read fresh from
// the service just before the write - so two people saving the same key lose
// exactly one save, and the loser is told so (409), never silently overwritten.
//
// A SECRET NEVER COMES BACK. GET /settings/secrets says whether one is set and its
// version, never its value; a write's answer carries no value either. The value a
// person types travels once, in the PUT body, and is not kept by this module.
//
// THIS MODULE IMPORTS ONLY ./http, so checks/run.sh can compile it standalone and
// drive it over a stubbed fetch (checks/settings-env.mjs).

import { apiFetch, ApiRefused } from './http';

export const ENV_MODULE = 'env';
export const SETTINGS_MODULES_URL = '/-/api/settings/modules';
export const SETTINGS_SECRETS_URL = '/-/api/settings/secrets';
export const SETTINGS_VALUE_URL = '/-/api/settings/value';
export const SETTINGS_SECRET_URL = '/-/api/settings/secret';
export const SETTINGS_GENERATE_URL = '/-/api/settings/secret/generate';

/** What the service says about one field (store.Meta). `value` only on a non-secret. */
export interface FieldMeta {
  module: string;
  key: string;
  is_secret: boolean;
  set: boolean;
  version: number | null;
  updated_at?: string | null;
  updated_by?: string | null;
  value?: unknown;
}

/** One write: a non-secret's value, a secret typed by a person, or one the service generates. */
export type EnvWrite =
  | { kind: 'value'; value: string }
  | { kind: 'secret'; value: string }
  | { kind: 'generate' };

/** The if_version a write must carry: the field's version when set, 0 when it is not. */
export function versionOf(meta: FieldMeta | null | undefined): number {
  return meta && meta.set ? (meta.version ?? 0) : 0;
}

/** The value as the renderer can write it (envkeys.check_value), or why not. */
export function envValueProblem(value: string, secret: boolean): string | null {
  if (/['\n\r\0]/.test(value)) return 'A value may not contain a single quote, a line break or NUL.';
  if (!secret && value.length > 256) return 'A value is at most 256 characters.';
  if (secret && value.length === 0) return 'Type the new secret, or generate one.';
  return null;
}

/** Where the value the next `just up` reads comes from, in words. */
export function storeSourceLabel(source: string | null | undefined): string {
  switch (source) {
    case 'store': return 'Settings';
    case '.env': return '.env';
    case 'default': return 'the compose default';
    case 'environment': return 'the updater\'s environment';
    default: return 'unknown';
  }
}

/** The request one write is - exported so the check can hold its shape. */
export function writeRequest(key: string, w: EnvWrite, ifVersion: number):
  { url: string; method: 'PUT' | 'POST'; body: Record<string, unknown> } {
  const base = { module: ENV_MODULE, key, if_version: ifVersion };
  if (w.kind === 'generate') return { url: SETTINGS_GENERATE_URL, method: 'POST', body: base };
  return {
    url: w.kind === 'secret' ? SETTINGS_SECRET_URL : SETTINGS_VALUE_URL,
    method: 'PUT',
    body: { ...base, value: w.value },
  };
}

/** The field's current version, read from the list that carries it. */
export async function envVersion(key: string, secret: boolean, signal?: AbortSignal): Promise<number> {
  if (secret) {
    const d = await apiFetch<{ secrets?: FieldMeta[] }>(SETTINGS_SECRETS_URL, { signal });
    return versionOf((d.secrets ?? []).find((m) => m.module === ENV_MODULE && m.key === key));
  }
  const d = await apiFetch<{ modules?: Record<string, FieldMeta[]> }>(SETTINGS_MODULES_URL, { signal });
  return versionOf((d.modules?.[ENV_MODULE] ?? []).find((m) => m.key === key));
}

/** Write one env key in the store. Rejects with the service's ApiRefused. */
export async function writeEnv(key: string, w: EnvWrite): Promise<FieldMeta | null> {
  const v = await envVersion(key, w.kind !== 'value');
  const r = writeRequest(key, w, v);
  const d = await apiFetch<{ field?: FieldMeta }>(r.url, { method: r.method, body: r.body });
  return d.field ?? null;
}

/** A refused write, as one sentence for the row. The service's own words when it gave some. */
export function settingsWriteRefusal(e: unknown): string {
  if (e instanceof ApiRefused) {
    if (e.status === 409) {
      return 'Somebody saved this value in Settings first. Reload to see the current one before saving again.';
    }
    if (e.status === 403) {
      return e.fromService ? e.message
        : 'Saving to Settings needs the operator role, and the edge refused this one.';
    }
    if (e.status === 0) return `Settings did not answer: ${e.message}`;
    return e.message;
  }
  return e instanceof Error ? e.message : String(e);
}
