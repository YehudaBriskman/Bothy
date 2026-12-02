// The inbox's rules (lib/inbox.ts). Each one fails SILENTLY in the UI if it breaks:
//
//   * a dismissal that outlives a change hides the problem getting worse;
//   * pruning on a partial poll brings every dismissed notice back when one
//     source is slow - the bell lights up for nothing, every few minutes;
//   * a notice that recurs after clearing must be new again, not pre-read.
//
// Run from checks/run.sh, which compiles inbox.ts next door.
import {
  EMPTY_STATE, dismiss, fingerprint, filterNotices, hashWhat, markRead, markUnread, mergeInbox, noticesOf, parseInbox,
  reconcile, sameInbox, unreadCounts, upgradeFingerprint, worstUnread,
} from './inbox-mod.mjs';

let fails = 0;
const eq = (label, got, want) => {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (!ok) fails++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${label.padEnd(64)} ${ok ? '' : `got ${JSON.stringify(got)} want ${JSON.stringify(want)}`}`);
};

const f = (key, severity, what) => ({ key, severity, subject: key, what, to: '/x', where: 'X' });
const down = f('down:a', 'critical', 'down · Shop');
const backup2 = f('backup:db', 'warning', 'newest backup is 2d old');
const backup9 = f('backup:db', 'warning', 'newest backup is 9d old');
const upd = f('updates:waiting', 'notice', 'waiting for approval: x');

console.log('── stored state never throws ────────────────────────────────────');
eq('null -> empty', parseInbox(null), EMPTY_STATE);
eq('garbage -> empty', parseInbox('{not json'), EMPTY_STATE);
eq('an array -> empty', parseInbox('[1,2]'), EMPTY_STATE);
eq('non-numbers are dropped', parseInbox('{"read":{"a":1,"b":"x"},"dismissed":null}'), { read: { a: 1 }, dismissed: {}, seen: {} });

console.log('\n── read and dismissed ───────────────────────────────────────────');
let s = reconcile(EMPTY_STATE, [down, backup2, upd], 1000, true);
let n = noticesOf([down, backup2, upd], s, 2000);
eq('everything starts unread', unreadCounts(n), { critical: 1, warning: 1, notice: 1, total: 3 });
eq('the bell takes the worst colour', worstUnread(n), 'critical');
s = markRead(s, [fingerprint(down)], 3000);
n = noticesOf([down, backup2, upd], s, 3000);
eq('read leaves the count', unreadCounts(n).total, 2);
eq('…and the bell drops to the next worst', worstUnread(n), 'warning');
eq('…but stays under All', filterNotices(n, { show: 'all', severity: 'any' }).length, 3);
s = dismiss(s, [fingerprint(backup2)], 4000);
n = noticesOf([down, backup2, upd], s, 4000);
eq('dismissed leaves All', filterNotices(n, { show: 'all', severity: 'any' }).map((x) => x.finding.key), ['down:a', 'updates:waiting']);
eq('…and is listed under Dismissed', filterNotices(n, { show: 'dismissed', severity: 'any' }).length, 1);
eq('severity filter', filterNotices(n, { show: 'all', severity: 'notice' }).length, 1);
s = markUnread(s, fingerprint(backup2));
n = noticesOf([down, backup2, upd], s, 4000);
eq('restore brings it back unread', n.find((x) => x.finding.key === 'backup:db').read, false);

console.log('\n── a dismissal is for one version of a notice ───────────────────');
s = dismiss(s, [fingerprint(backup2)], 5000);
s = reconcile(s, [down, backup9, upd], 6000, true);
n = noticesOf([down, backup9, upd], s, 6000);
eq('worse ("9d") is new again', n.find((x) => x.finding.key === 'backup:db').dismissed, false);
eq('…and unread', n.find((x) => x.finding.key === 'backup:db').read, false);
eq('…while its first sighting is kept', n.find((x) => x.finding.key === 'backup:db').firstSeen, 1000);

console.log('\n── pruning waits for a complete poll ────────────────────────────');
s = dismiss(s, [fingerprint(backup9)], 7000);
const partial = reconcile(s, [down], 8000, false);
eq('a partial poll keeps the dismissal', partial.dismissed[fingerprint(backup9)], 7000);
eq('…and returns the same object when nothing is new', partial === s, true);
const cleared = reconcile(s, [down], 9000, true);
eq('a complete poll without it prunes it', cleared.dismissed[fingerprint(backup9)], undefined);
eq('…and forgets when it was first seen', cleared.seen['backup:db'], undefined);
n = noticesOf([down, backup9], reconcile(cleared, [down, backup9], 10000, true), 10000);
eq('recurring after it cleared is new again', [n[1].read, n[1].dismissed, n[1].firstSeen], [false, false, 10000]);

console.log('\n── a fingerprint is the key, the severity and a HASH of the words ─');
eq('the words are not stored', fingerprint(backup2).includes('2d old'), false);
eq('the key still is', fingerprint(backup2).startsWith('backup:db\u0001warning\u0001#'), true);
eq('a hash is 14 hex digits', /^[0-9a-f]{14}$/.test(hashWhat('newest backup is 2d old')), true);
eq('one wording, one hash', hashWhat('x · y'), hashWhat('x · y'));
eq('a different wording, a different hash', hashWhat('newest backup is 2d old') === hashWhat('newest backup is 9d old'), false);
const legacy = (x) => `${x.key}\u0001${x.severity}\u0001${x.what}`;
eq('a pre-hash fingerprint is upgraded', upgradeFingerprint(legacy(backup2)), fingerprint(backup2));
eq('…and a current one is left alone', upgradeFingerprint(fingerprint(backup2)), fingerprint(backup2));
const old = JSON.stringify({ read: { [legacy(down)]: 5 }, dismissed: { [legacy(backup2)]: 6 }, seen: { 'down:a': 1 } });
n = noticesOf([down, backup2], parseInbox(old), 7);
eq('a dismissal stored before the hash still holds', [n[0].read, n[1].dismissed], [true, true]);
eq('a dismissal for OLD words does not hide new ones',
  noticesOf([backup9], parseInbox(old), 7)[0].dismissed, false);

console.log('\n── merging two copies ───────────────────────────────────────────');
const a = { read: { x: 5, y: 9 }, dismissed: {}, seen: { k: 3 } };
const b = { read: { x: 2 }, dismissed: { z: 4 }, seen: { k: 7, j: 1 } };
eq('union, the earlier time wins', mergeInbox(a, b), { read: { x: 2, y: 9 }, dismissed: { z: 4 }, seen: { k: 3, j: 1 } });
eq('merging is order-free', sameInbox(mergeInbox(a, b), mergeInbox(b, a)), true);
eq('merging into itself changes nothing', sameInbox(mergeInbox(a, a), a), true);
eq('sameInbox sees a difference', sameInbox(a, b), false);

console.log('');
if (fails) { console.log(`${fails} check(s) FAILED`); process.exit(1); }
console.log('inbox: all passed');
