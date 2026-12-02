// lib/me.ts: which realm roles a token carries, as the interface reads them -
// run with ./checks/run.sh
//
// The interface never decides a permission (the edge does), but it decides what
// is DRAWN, and a wrong answer here is a silent one: a lock-policy switch drawn
// for an operator, or hidden from the one person allowed to use it. `admin`
// (2026-12) is the role these cases exist for. The realm is flat, so holding it
// implies nothing and nothing implies it - and that is asserted both ways.

import { ROLES, ROLE_MEANING, rolesOf, hasRole, isAdmin } from './me-mod.mjs';

let bad = 0;
const check = (label, got, want) => {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (!ok) bad++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${label.padEnd(66)}${ok ? '' : ` want=${JSON.stringify(want)} got=${JSON.stringify(got)}`}`);
};
const me = (groups) => ({ user: 'u', email: 'e', preferredUsername: 'p', groups, roles: rolesOf(groups) });

check('the ladder: least privilege first, admin above operator, shell last',
  ROLES, ['viewer', 'editor', 'operator', 'admin', 'shell']);
check('every role has a sentence, and nothing else does',
  Object.keys(ROLE_MEANING).sort(), [...ROLES].sort());
check('rolesOf keeps ladder order whatever order the token lists',
  rolesOf(['admin', 'default-roles-devbox', 'viewer', 'operator']), ['viewer', 'operator', 'admin']);
check('rolesOf drops Keycloak bookkeeping and near-misses',
  rolesOf(['offline_access', 'uma_authorization', 'administrator', 'Admin', 'admins']), []);

check('signed out is not an admin', isAdmin(null), false);
check('the seeded owner (viewer editor operator admin) is an admin',
  isAdmin(me(['viewer', 'editor', 'operator', 'admin', 'default-roles-devbox'])), true);
check('operator alone is NOT an admin', isAdmin(me(['viewer', 'editor', 'operator'])), false);
check('admin alone is an admin', isAdmin(me(['admin'])), true);
check('admin alone is NOT an operator (the realm is flat)', hasRole(me(['admin']), 'operator'), false);
check('admin does not imply shell', hasRole(me(['admin']), 'shell'), false);
check('a group merely containing "admin" is not admin', isAdmin(me(['realm-admin', 'admin-ish'])), false);

console.log();
if (bad) { console.log(`${bad} role case(s) failed`); process.exit(1); }
console.log('ok - roles narrowed in ladder order; admin is exactly admin');
