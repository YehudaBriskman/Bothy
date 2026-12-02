// The config lock policy, kept in the settings service (apps/bothy-settings,
// bothy_settings/locks.py). GET is open to a viewer; PUT is behind the edge's
// sso-admin gate, so a non-admin's switch is drawn disabled and the edge would
// refuse it anyway.

import { apiFetch } from './http';

export type LockScope = 'env' | 'configmap';

export interface LockRow {
  scope: LockScope;
  category: string;
  label: string;
  locked: boolean;
  /** Never unlocked from a browser: the socket allowlist and the way in. */
  host_only: boolean;
  version: number;
  updated_at: string | null;
  updated_by: string | null;
}

export const LOCKS_URL = '/-/api/settings/locks';
export const LOCK_URL = '/-/api/settings/lock';

export const SCOPE_TITLE: Record<LockScope, string> = {
  env: 'Compose environment values',
  configmap: 'Kubernetes ConfigMap keys',
};

export async function fetchLocks(signal?: AbortSignal): Promise<LockRow[]> {
  const d = await apiFetch<{ locks: LockRow[] }>(LOCKS_URL, { signal });
  return Array.isArray(d.locks) ? d.locks : [];
}

export async function setLock(row: LockRow, locked: boolean): Promise<LockRow[]> {
  const d = await apiFetch<{ locks: LockRow[] }>(LOCK_URL, {
    method: 'PUT',
    body: { scope: row.scope, category: row.category, locked, if_version: row.version },
  });
  return Array.isArray(d.locks) ? d.locks : [];
}
