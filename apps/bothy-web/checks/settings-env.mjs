// Writing a .env key into the settings store (lib/settings-env.ts), for
// Settings > Updates' Settings-backed rows. Each rule here fails SILENTLY in the UI:
//
//   * every write carries the field's CURRENT if_version, read just before it -
//     without one the service 400s, with a stale one a second person's save is
//     lost without anybody knowing;
//   * a secret goes to /settings/secret (and its version comes from
//     /settings/secrets), never to /settings/value, whose answer carries values;
//   * Generate sends NO value at all;
//   * a 403 shows the SERVICE's own sentence (NEVER_HTTP, a locked category),
//     and a 409 says somebody else saved first.
//
// Drives the REAL apiFetch (lib/http.ts) through a stubbed global fetch. Run from
// checks/run.sh, which compiles settings-env.ts with its one import next door.
import {
  envValueProblem, settingsWriteRefusal, storeSourceLabel, versionOf, writeEnv, writeRequest,
  SETTINGS_GENERATE_URL, SETTINGS_MODULES_URL, SETTINGS_SECRET_URL, SETTINGS_SECRETS_URL, SETTINGS_VALUE_URL,
} from './settings-env-mod.mjs';
import { ApiRefused } from './settings-env-http.mjs';

let fails = 0;
const eq = (label, got, want) => {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (!ok) fails++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${label.padEnd(70)} ${ok ? '' : `got ${JSON.stringify(got)} want ${JSON.stringify(want)}`}`);
};
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

console.log('── versions, shapes and words ─────────────────────────────────');
eq('an unset field writes with if_version 0', versionOf({ set: false, version: 4 }), 0);
eq('a set field writes with its version', versionOf({ set: true, version: 4 }), 4);
eq('no field at all is 0', versionOf(undefined), 0);
eq('a value goes to PUT /settings/value', writeRequest('GF_SMTP_HOST', { kind: 'value', value: 'h' }, 2),
  { url: SETTINGS_VALUE_URL, method: 'PUT', body: { module: 'env', key: 'GF_SMTP_HOST', if_version: 2, value: 'h' } });
eq('a secret goes to PUT /settings/secret', writeRequest('X', { kind: 'secret', value: 's' }, 1).url, SETTINGS_SECRET_URL);
eq('generate is a POST that carries no value',
  writeRequest('X', { kind: 'generate' }, 3),
  { url: SETTINGS_GENERATE_URL, method: 'POST', body: { module: 'env', key: 'X', if_version: 3 } });
eq('a single quote is refused (the renderer writes KEY=\'value\')', !!envValueProblem("a'b", false), true);
eq('a line break is refused', !!envValueProblem('a\nb', true), true);
eq('a non-secret over 256 characters is refused', !!envValueProblem('x'.repeat(257), false), true);
eq('an empty secret is refused', !!envValueProblem('', true), true);
eq('a plain value passes', envValueProblem('smtp.example.org:587', false), null);
eq('the store source reads as Settings', storeSourceLabel('store'), 'Settings');
eq('the default source says so', storeSourceLabel('default'), 'the compose default');

console.log('── refusals, in words ─────────────────────────────────────────');
eq('a 409 says somebody saved first', settingsWriteRefusal(new ApiRefused(409, 'version conflict', true)).startsWith('Somebody saved'), true);
eq("a service 403 is the service's own sentence",
  settingsWriteRefusal(new ApiRefused(403, 'this .env key is set on the host only', true)), 'this .env key is set on the host only');
eq("an edge 403 names the operator role", settingsWriteRefusal(new ApiRefused(403, 'Forbidden', false)).includes('operator'), true);

console.log('── the wire: version read fresh, then the write ───────────────');
const calls = [];
let meta = { secrets: [{ module: 'env', key: 'GF_SMTP_PASSWORD', is_secret: true, set: true, version: 7 }],
  modules: { env: [{ module: 'env', key: 'GF_SMTP_HOST', is_secret: false, set: true, version: 2, value: 'a' }] } };
globalThis.fetch = async (url, init = {}) => {
  calls.push({ url, method: init.method ?? 'GET', body: init.body ? JSON.parse(init.body) : null });
  if (url === SETTINGS_SECRETS_URL) return json(200, { secrets: meta.secrets });
  if (url === SETTINGS_MODULES_URL) return json(200, { modules: meta.modules, render: null });
  const b = JSON.parse(init.body);
  if (b.key === 'STALE') return json(409, { error: 'version conflict', conflict: true });
  return json(200, { field: { module: 'env', key: b.key, is_secret: url !== SETTINGS_VALUE_URL, set: true, version: b.if_version + 1 } });
};
await writeEnv('GF_SMTP_PASSWORD', { kind: 'secret', value: 'typed-secret' });
eq('a secret: its version is read from /settings/secrets, then PUT /settings/secret',
  calls.map((c) => [c.url, c.method]), [[SETTINGS_SECRETS_URL, 'GET'], [SETTINGS_SECRET_URL, 'PUT']]);
eq('…with that version as if_version', calls[1].body.if_version, 7);
calls.length = 0;
await writeEnv('GF_SMTP_HOST', { kind: 'value', value: 'smtp.b' });
eq('a value: its version from /settings/modules, then PUT /settings/value',
  calls.map((c) => [c.url, c.method, c.body?.if_version ?? null]), [[SETTINGS_MODULES_URL, 'GET', null], [SETTINGS_VALUE_URL, 'PUT', 2]]);
calls.length = 0;
await writeEnv('NEW_ONE', { kind: 'generate' });
eq('generate a key never set: if_version 0, and no value in the body',
  [calls[1].url, calls[1].body.if_version, 'value' in calls[1].body], [SETTINGS_GENERATE_URL, 0, false]);
let err = null;
try { await writeEnv('STALE', { kind: 'value', value: 'x' }); } catch (e) { err = e; }
eq('a stale save rejects with the 409, for the row to say so', err instanceof ApiRefused && err.status, 409);

console.log(fails ? `settings-env: ${fails} FAILED` : 'settings-env: all passed');
process.exit(fails ? 1 : 0);
