// Where the inbox's marks live (lib/inbox-store.ts). Each rule here fails
// SILENTLY in the UI:
//
//   * a box without the settings route (older box, service down, offline, or the
//     portal catch-all answering HTML) must keep the inbox working per browser -
//     otherwise every click is lost on reload and nothing says so;
//   * what reaches the server after a failure is what the person DID, never the
//     browser's whole state - a stale snapshot unioned in brings back what another
//     device removed, and a pruned mark brought back pre-reads a recurring notice;
//   * a click is durable before its PUT, so a tab closed mid-request keeps it;
//   * a 409 replays the click on the newer copy, not drops or clobbers it.
//
// Drives the REAL apiFetch (lib/http.ts) through a stubbed global fetch, so the
// "a 200 of HTML is no route" rule is the one the app runs. Run from
// checks/run.sh, which compiles inbox-store.ts with its two imports next door.
import { createInboxStore, INBOX_URL } from './inbox-store-mod.mjs';
import { apiFetch } from './inbox-store-http.mjs';

let fails = 0;
const eq = (label, got, want) => {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (!ok) fails++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${label.padEnd(64)} ${ok ? '' : `got ${JSON.stringify(got)} want ${JSON.stringify(want)}`}`);
};

const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
const html = () => new Response('<!doctype html><title>Bothy</title>', { status: 200, headers: { 'Content-Type': 'text/html' } });
const EMPTY = () => ({ read: {}, dismissed: {}, seen: {} });

/** A settings service in memory: one document, a version, and a log of calls. */
function server(start = { doc: EMPTY(), version: 0 }) {
  const srv = { doc: start.doc, version: start.version, calls: [], down: false, mode: 'json', onPut: null };
  srv.fetch = async (url, init = {}) => {
    const method = init.method ?? 'GET';
    srv.calls.push(method);
    if (srv.down) throw new TypeError('Failed to fetch');
    if (srv.mode === 'html') return html();
    if (srv.mode === 'status') return json(srv.status, { error: 'no' });
    if (url !== INBOX_URL) return json(404, { error: 'no such endpoint' });
    if (method === 'GET') return json(200, { doc: srv.doc, version: srv.version, updated_at: null });
    if (srv.onPut) srv.onPut();
    const body = JSON.parse(init.body);
    if (body.if_version !== srv.version) return json(409, { error: 'version conflict', conflict: true });
    srv.doc = body.doc;
    srv.version += 1;
    return json(200, { doc: srv.doc, version: srv.version, updated_at: 'now' });
  };
  return srv;
}

/** A browser: one localStorage value, and the store wired as attention.tsx wires it.
 *  Every browser's requests go to `srv` (fetch is looked up per call). */
function browser(srv, raw = null) {
  const b = { raw };
  globalThis.fetch = (u, i) => current.fetch(u, i);
  current = srv;
  b.store = createInboxStore({
    readLocal: () => b.raw,
    writeLocal: (v) => { b.raw = JSON.stringify(v); },
    get: () => apiFetch(INBOX_URL),
    put: (doc, ifVersion) => apiFetch(INBOX_URL, { method: 'PUT', body: { doc, if_version: ifVersion } }),
  });
  b.local = () => JSON.parse(b.raw);
  b.queued = () => (b.raw ? JSON.parse(b.raw).queue ?? [] : []);
  return b;
}
let current = null;

const read = (fp, at) => ({ t: 'read', fps: [fp], at });
const dismissA = (fp, at) => ({ t: 'dismiss', fps: [fp], at });
const unread = (fp) => ({ t: 'unread', fp });
const prune = (fp) => (s) => {
  const r = { ...s.read }; const d = { ...s.dismissed };
  delete r[fp]; delete d[fp];
  return { ...s, read: r, dismissed: d };
};
const V2 = (state, queue = []) => JSON.stringify({ v: 2, ...state, queue });
const LEGACY = JSON.stringify({ read: { a: 1 }, dismissed: { d: 2 }, seen: { k: 3 } });

console.log('── falls back to this browser when the route does not answer ─────');
for (const [label, set] of [
  ['offline (fetch rejects)', (s) => { s.down = true; }],
  ['the portal catch-all (200, HTML)', (s) => { s.mode = 'html'; }],
  ['an older box (404 from the edge)', (s) => { s.mode = 'status'; s.status = 404; }],
  ['service down (502)', (s) => { s.mode = 'status'; s.status = 502; }],
  ['signed out (401)', (s) => { s.mode = 'status'; s.status = 401; }],
]) {
  const srv = server();
  set(srv);
  const b = browser(srv, V2({ read: { a: 1 }, dismissed: {}, seen: {} }));
  const told = [];
  b.store.subscribe((_s, backend) => told.push(backend));
  await b.store.load();
  eq(`${label}: backend is local`, b.store.backend(), 'local');
  eq(`${label}: …and a subscriber is told (the page says so)`, told.at(-1), 'local');
  eq(`${label}: the local marks are kept`, b.store.state().read, { a: 1 });
  await b.store.act(read('b', 9));
  eq(`${label}: a click is kept locally`, b.local().read, { a: 1, b: 9 });
  eq(`${label}: …and queued for the server`, b.queued().map((q) => q.t), ['read']);
  eq(`${label}: no PUT was tried`, srv.calls.includes('PUT'), false);
}

console.log('\n── the one-time migration from the pre-server format ─────────────');
{
  const srv = server({ doc: { read: { s: 4 }, dismissed: {}, seen: {} }, version: 3 });
  const b = browser(srv, LEGACY);
  eq('the old value is rewritten as queued actions at once', [b.local().v, b.queued().map((q) => q.t)], [2, ['read', 'dismiss']]);
  await b.store.load();
  eq('backend is server', b.store.backend(), 'server');
  eq('its read and dismissed marks reach the server', [srv.doc.read, srv.doc.dismissed], [{ s: 4, a: 1, d: 2 }, { d: 2 }]);
  eq('…in one PUT, and the queue is empty after it', [srv.calls.filter((c) => c === 'PUT').length, b.queued()], [1, []]);

  // Another device prunes "a" on the server. Reloading here must NOT bring it back.
  srv.doc = { read: { s: 4, d: 2 }, dismissed: { d: 2 }, seen: {} };
  srv.version += 1;
  const again = browser(srv, b.raw);
  await again.store.load();
  eq('a second load takes the server\'s word', again.store.state().read, { s: 4, d: 2 });
  eq('…and writes nothing', srv.calls.filter((c) => c === 'PUT').length, 1);
}
{
  const srv = server({ doc: { read: { x: 1 }, dismissed: {}, seen: {} }, version: 2 });
  const b = browser(srv, V2({ read: { stale: 1 }, dismissed: { stale: 1 }, seen: {} }));
  await b.store.load();
  eq('a current-format value with an empty queue sends nothing', srv.calls, ['GET']);
  eq('…its old state is NOT merged in', b.store.state().read, { x: 1 });
}

console.log('\n── after a failure, only what the person did is replayed ─────────');
{
  // The reviewer's case: A dismisses fp1; B syncs; B's PUT fails once; A
  // un-dismisses fp1; B recovers. fp1 must end NOT dismissed.
  const srv = server();
  const A = browser(srv, null);
  await A.store.load();
  await A.store.act(dismissA('fp1', 1));
  const B = browser(srv, null);
  await B.store.load();
  eq('B sees fp1 dismissed', B.store.state().dismissed, { fp1: 1 });
  srv.down = true;
  await B.store.act(read('fp2', 2));
  eq('B\'s failed click stays queued', [B.store.backend(), B.queued().map((q) => q.t)], ['local', ['read']]);
  srv.down = false;
  await A.store.act(unread('fp1'));
  await B.store.load();
  eq('fp1 is NOT dismissed again', srv.doc.dismissed, {});
  eq('…and B\'s own click did arrive', Object.keys(srv.doc.read), ['fp2']);
  eq('…and B shows the same', [B.store.state().dismissed, B.queued()], [{}, []]);
}
{
  // A pruned mark stays pruned after a failure and recovery.
  const srv = server();
  const A = browser(srv, null);
  await A.store.load();
  await A.store.act(read('p1', 1));
  const B = browser(srv, null);
  await B.store.load();
  srv.down = true;
  await B.store.update(prune('nothing-here'));  // an automatic change that fails is simply dropped
  await B.store.act(read('x', 5));
  srv.down = false;
  await A.store.update(prune('p1'));            // the cause cleared: A prunes it
  eq('the server has pruned p1', srv.doc.read, {});
  await B.store.load();
  eq('p1 stays pruned after B recovers', Object.keys(srv.doc.read), ['x']);
}
{
  // Offline at load, then a click, then the server is back.
  const srv = server({ doc: { read: { x: 7 }, dismissed: {}, seen: {} }, version: 1 });
  srv.down = true;
  const b = browser(srv, null);
  await b.store.load();
  await b.store.act(read('offline', 8));
  srv.down = false;
  await b.store.load();
  eq('a click made offline reaches the server on the next load', srv.doc.read, { x: 7, offline: 8 });
  eq('…and the backend is the server again', b.store.backend(), 'server');
}

console.log('\n── writes once the server answers ──────────────────────────────');
{
  const srv = server();
  const b = browser(srv, null);
  await b.store.load();
  let queuedAtPut = null;
  srv.onPut = () => { queuedAtPut ??= b.queued().map((q) => q.t); };
  await b.store.act(read('n1', 10));
  eq('the click is queued BEFORE its PUT (a closed tab keeps it)', queuedAtPut, ['read']);
  eq('…and leaves the queue only after the PUT succeeds', b.queued(), []);
  srv.onPut = null;
  eq('a click is PUT', srv.doc.read, { n1: 10 });
  await Promise.all([b.store.act(read('n2', 11)), b.store.act(read('n3', 12))]);
  eq('two quick clicks both land', Object.keys(srv.doc.read).sort(), ['n1', 'n2', 'n3']);

  // Another device writes first: our PUT is stale.
  srv.doc = { ...srv.doc, read: { ...srv.doc.read, other: 20 } };
  srv.version += 1;
  await b.store.act(unread('n1'));
  eq('a 409 replays the click on the newer copy', Object.keys(srv.doc.read).sort(), ['n2', 'n3', 'other']);
  eq('…and the state shows both', Object.keys(b.store.state().read).sort(), ['n2', 'n3', 'other']);

  srv.down = true;
  await b.store.act(read('lost-net', 30));
  eq('a PUT that fails keeps the click here, queued', [b.store.state().read['lost-net'], b.queued().length], [30, 1]);
}
{
  // A click before the first load answers is replayed on what it finds.
  const srv = server({ doc: { read: { srv: 1 }, dismissed: {}, seen: {} }, version: 1 });
  const b = browser(srv, V2(EMPTY()));
  const loading = b.store.load();
  await b.store.act(read('early', 2));
  await loading;
  await b.store.load();
  eq('an early click is not lost', srv.doc.read, { srv: 1, early: 2 });
}
{
  // A refused PUT (413: over the size cap) is not retried forever.
  const srv = server();
  const b = browser(srv, null);
  await b.store.load();
  const put = srv.fetch;
  srv.fetch = async (u, i) => ((i?.method ?? 'GET') === 'PUT' ? json(413, { error: 'too large' }) : put(u, i));
  await b.store.act(read('big', 1));
  eq('a 413 falls back to local, not a retry loop', [b.store.backend(), b.queued().length], ['local', 1]);
}

console.log('');
if (fails) { console.log(`${fails} check(s) FAILED`); process.exit(1); }
console.log('inbox-store: all passed');
