// lib/me.ts: which realm roles a token carries, as the interface reads them -
// run with ./checks/run.sh
//
// The interface never decides a permission (the edge does), but it decides what
// is DRAWN, and a wrong answer here is a silent one: a lock-policy switch drawn
// for an operator, or hidden from the one person allowed to use it. `admin`
// (2026-12) is the role these cases exist for. The realm is flat, so holding it
// implies nothing and nothing implies it - and that is asserted both ways.

import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { ROLES, ROLE_MEANING, rolesOf, hasRole, isAdmin } from './me-mod.mjs';

const SRC = process.argv[2];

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

// ── what the console may say about WHO holds a role (#529) ───────────────────
// `shell` is never granted by the INSTALLER; that is a seeding rule, not a fact
// about every box. An owner may grant it to their own account in Keycloak, and a
// page reading one token cannot know who else holds it. So no sentence and no
// page may say that nobody holds it.
const claimsNobody = (t) => /\b(granted to nobody|nobody (has|holds)|no one (has|holds)|held by nobody)\b/i.test(t);
check('the shell sentence does not claim nobody holds it', claimsNobody(ROLE_MEANING.shell), false);
check('the shell sentence says the installer never grants it',
  /never granted by the installer/i.test(ROLE_MEANING.shell), true);
check('and that who holds it is decided in Keycloak', /decided in Keycloak/i.test(ROLE_MEANING.shell), true);
const tsx = (dir) => readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
  e.isDirectory() ? tsx(join(dir, e.name)) : /\.tsx?$/.test(e.name) ? [join(dir, e.name)] : []);
// Rendered strings only: a comment may quote the old wording to explain why it is gone.
const strings = (f) => readFileSync(f, 'utf8').replace(/\/\*[\s\S]*?\*\/|\/\/.*$/gm, '');
const pages = tsx(join(SRC, 'pages')).filter((f) => claimsNobody(strings(f)));
check('no page renders "granted to nobody" (or says nobody holds a role)', pages.map((f) => f.slice(SRC.length + 1)), []);

console.log();
if (bad) { console.log(`${bad} role case(s) failed`); process.exit(1); }
console.log('ok - roles narrowed in ladder order; admin is exactly admin');
