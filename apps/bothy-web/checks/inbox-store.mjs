// Where the inbox's marks live (lib/inbox-store.ts). Each rule here fails
// SILENTLY in the UI:
//
//   * a box without the settings route (older box, service down, offline, or the
//     portal catch-all answering HTML) must keep the inbox working per browser -
//     otherwise every click is lost on reload and nothing says so;
//   * the local marks must reach the server ONCE - merging on every load would
//     bring back marks another device pruned, so a recurring notice is pre-read;
//   * a 409 must replay the click on the newer copy, not drop it or clobber it.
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

/** A settings service in memory: one document, a version, and a log of calls. */
function server(start = { doc: {}, version: 0 }) {
  const srv = { doc: start.doc, version: start.version, calls: [], down: false, mode: 'json' };
  srv.fetch = async (url, init = {}) => {
    const method = init.method ?? 'GET';
    srv.calls.push(method);
    if (srv.down) throw new TypeError('Failed to fetch');
    if (srv.mode === 'html') return html();
    if (srv.mode === 'status') return json(srv.status, { error: 'no' });
    if (url !== INBOX_URL) return json(404, { error: 'no such endpoint' });
    if (method === 'GET') return json(200, { doc: srv.doc, version: srv.version, updated_at: null });
    const body = JSON.parse(init.body);
    if (body.if_version !== srv.version) return json(409, { error: 'version conflict', conflict: true });
    srv.doc = body.doc;
    srv.version += 1;
    return json(200, { doc: srv.doc, version: srv.version, updated_at: 'now' });
  };
  return srv;
}

/** A browser: one localStorage value, and the store wired as attention.tsx wires it. */
function browser(srv, raw = null) {
  const b = { raw };
  globalThis.fetch = (u, i) => srv.fetch(u, i);
  b.store = createInboxStore({
    readLocal: () => b.raw,
    writeLocal: (v) => { b.raw = JSON.stringify(v); },
    get: () => apiFetch(INBOX_URL),
    put: (doc, ifVersion) => apiFetch(INBOX_URL, { method: 'PUT', body: { doc, if_version: ifVersion } }),
  });
  b.local = () => JSON.parse(b.raw);
  return b;
}

const markRead = (fp, t) => (s) => (s.read[fp] != null ? s : { ...s, read: { ...s.read, [fp]: t } });
const unread = (fp) => (s) => { const read = { ...s.read }; delete read[fp]; return { ...s, read }; };
const LOCAL = JSON.stringify({ read: { a: 1 }, dismissed: { d: 2 }, seen: { k: 3 } });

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
  const b = browser(srv, LOCAL);
  const told = [];
  b.store.subscribe((_s, backend) => told.push(backend));
  await b.store.load();
  eq(`${label}: backend is local`, b.store.backend(), 'local');
  eq(`${label}: …and a subscriber is told (the page says so)`, told.at(-1), 'local');
  eq(`${label}: the local marks are kept`, b.store.state().read, { a: 1 });
  await b.store.update(markRead('b', 9));
  eq(`${label}: a click is kept locally`, b.local().read, { a: 1, b: 9 });
  eq(`${label}: …and marked not synced`, b.local().synced, false);
  eq(`${label}: no PUT was tried`, srv.calls.includes('PUT'), false);
}

console.log('\n── the one-time merge ──────────────────────────────────────────');
{
  const srv = server({ doc: { read: { a: 5, s: 4 }, dismissed: {}, seen: {} }, version: 3 });
  const b = browser(srv, LOCAL);
  await b.store.load();
  eq('backend is server', b.store.backend(), 'server');
  eq('the server holds the union, the earlier time winning', srv.doc,
    { read: { a: 1, s: 4 }, dismissed: { d: 2 }, seen: { k: 3 } });
  eq('…put once, at the version it read', [srv.calls.filter((c) => c === 'PUT').length, srv.version], [1, 4]);
  eq('the local copy is now a synced mirror', [b.local().synced, b.local().read], [true, { a: 1, s: 4 }]);

  // Another device prunes "s" on the server. Reloading here must NOT bring it back.
  srv.doc = { read: { a: 1 }, dismissed: { d: 2 }, seen: { k: 3 } };
  srv.version = 5;
  const again = browser(srv, b.raw);
  await again.store.load();
  eq('a second load takes the server\'s word', again.store.state().read, { a: 1 });
  eq('…and writes nothing', srv.calls.filter((c) => c === 'PUT').length, 1);
}
{
  const srv = server({ doc: { read: { a: 1 }, dismissed: { d: 2 }, seen: { k: 3 } }, version: 2 });
  const b = browser(srv, LOCAL);
  await b.store.load();
  eq('nothing new locally: no PUT at all', srv.calls, ['GET']);
  eq('…and the mirror is synced', b.local().synced, true);
}
{
  // Offline first, then the server is back: the offline click is merged in then.
  const srv = server({ doc: { read: { x: 7 }, dismissed: {}, seen: {} }, version: 1 });
  srv.down = true;
  const b = browser(srv, null);
  await b.store.load();
  await b.store.update(markRead('offline', 8));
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
  await b.store.update(markRead('n1', 10));
  eq('a click is PUT', srv.doc.read, { n1: 10 });
  eq('…the local mirror follows', [b.local().read, b.local().synced], [{ n1: 10 }, true]);
  await Promise.all([b.store.update(markRead('n2', 11)), b.store.update(markRead('n3', 12))]);
  eq('two quick clicks both land', Object.keys(srv.doc.read).sort(), ['n1', 'n2', 'n3']);

  // Another device writes first: our PUT is stale.
  srv.doc = { ...srv.doc, read: { ...srv.doc.read, other: 20 } };
  srv.version += 1;
  await b.store.update(unread('n1'));
  eq('a 409 replays the click on the newer copy', Object.keys(srv.doc.read).sort(), ['n2', 'n3', 'other']);
  eq('…and the state shows both', Object.keys(b.store.state().read).sort(), ['n2', 'n3', 'other']);

  srv.down = true;
  await b.store.update(markRead('lost-net', 30));
  eq('a PUT that fails keeps the click here', b.store.state().read['lost-net'], 30);
  eq('…unsynced, so the next load merges it', [b.store.backend(), b.local().synced], ['local', false]);
}
{
  // A click before the first load answers is replayed on what it finds.
  const srv = server({ doc: { read: { srv: 1 }, dismissed: {}, seen: {} }, version: 1 });
  const b = browser(srv, JSON.stringify({ read: {}, dismissed: {}, seen: {}, synced: true }));
  const loading = b.store.load();
  await b.store.update(markRead('early', 2));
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
  await b.store.update(markRead('big', 1));
  eq('a 413 falls back to local, not a retry loop', [b.store.backend(), b.local().synced], ['local', false]);
}

console.log('');
if (fails) { console.log(`${fails} check(s) FAILED`); process.exit(1); }
console.log('inbox-store: all passed');
