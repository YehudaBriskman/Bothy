// Locks - the config lock policy, one switch per category of compose value and
// ConfigMap key (lib/locks.ts, apps/bothy-settings/bothy_settings/locks.py).
//
// Everyone signed in may read it; only an admin may turn a switch, and the edge
// enforces that (sso-admin) - the disabled button here only says so in advance.
// Unlocking takes a second click, because it widens what a browser may change.
// The socket allowlist and the way in are shown but never unlock from here.

import { useState } from 'react';
import { SettingBlock } from '../../components/settings/SettingBlock';
import { Loading, Refusal, When, useLoad } from '../../components/settings/bits';
import { Button } from '../../components/ui/Button';
import { fetchLocks, setLock, SCOPE_TITLE, type LockRow, type LockScope } from '../../lib/locks';
import { useIsAdmin } from '../../lib/session';

export function LocksSettings() {
  return (
    <SettingBlock id="lock-policy" badge="admin">
      <LocksBody />
    </SettingBlock>
  );
}

const rowId = (r: LockRow) => `${r.scope}:${r.category}`;

function LocksBody() {
  const { isAdmin, loading: roleLoading } = useIsAdmin();
  const { data, error, loading, reload } = useLoad((signal) => fetchLocks(signal), []);
  const [rows, setRows] = useState<LockRow[] | null>(null);
  const [arming, setArming] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [fault, setFault] = useState<{ id: string; message: string } | null>(null);
  const shown = rows ?? data;

  if (loading && !shown) return <Loading rows={6} />;
  if (error && !shown) {
    return (
      <>
        <Refusal error={error} needs="viewer" what="the lock policy" />
        <Button variant="ghost" size="sm" onClick={reload}>Retry</Button>
      </>
    );
  }
  if (!shown) return null;

  const flip = async (r: LockRow, locked: boolean) => {
    setBusy(rowId(r));
    setFault(null);
    try {
      setRows(await setLock(r, locked));
      setArming(null);
    } catch (e) {
      const status = (e as { status?: number }).status;
      setFault({
        id: rowId(r),
        message: status === 409
          ? 'Someone changed this switch while you were looking. The list has been read again.'
          : e instanceof Error ? e.message : String(e),
      });
      if (status === 409) { setRows(null); reload(); }
    } finally {
      setBusy(null);
    }
  };

  return (
    <>
      <p className="set-note">
        A locked category is never offered for editing, whatever role you hold. BothyBox's own
        configuration starts locked; unlocking a category lets an operator change those compose values
        from Settings › Updates, under a strict one-line pattern. Your projects' ConfigMap keys start
        open - any one line, from Control › Cluster › Config - and an admin may lock a category. Every switch is recorded in the settings
        audit trail. A compose change reaches the Updates page at the host's next check (Updates › Check
        now), and the host re-reads it before it writes anything; a ConfigMap change applies at once.
        {!roleLoading && !isAdmin && ' Your session does not hold admin, so the switches are read-only.'}
      </p>
      {(Object.keys(SCOPE_TITLE) as LockScope[]).map((scope) => (
        <section key={scope} aria-label={SCOPE_TITLE[scope]}>
        <h3 className="set-h3">{SCOPE_TITLE[scope]}</h3>
        <div className={`tbl-wrap scroll-shade set-tbl ${loading ? 'is-loading' : ''}`}>
          <table className="tbl as-cards set-locks">
            <colgroup><col style={{ width: '30%' }} /><col style={{ width: '12%' }} /><col style={{ width: '22%' }} /><col /></colgroup>
            <thead>
              <tr>
                <th scope="col">Category</th><th scope="col">State</th>
                <th scope="col">Last changed</th><th scope="col"><span className="sr-only">Action</span></th>
              </tr>
            </thead>
            <tbody>
              {shown.filter((r) => r.scope === scope).map((r) => {
                const id = rowId(r);
                const armed = arming === id;
                return (
                  <tr key={id}>
                    <th scope="row" className="set-wrap">
                      {r.label}<span className="set-cell-sub mono">{r.category}</span>
                    </th>
                    <td data-label="State">
                      <span className={`set-outcome ${r.locked ? '' : 'is-bad'}`}>{r.locked ? 'Locked' : 'Unlocked'}</span>
                    </td>
                    <td data-label="Last changed" className="set-wrap">
                      {r.updated_at ? <><When iso={r.updated_at} /><span className="set-cell-sub">{r.updated_by}</span></>
                        : <span className="dim">never changed</span>}
                    </td>
                    <td data-label="Action">
                      {r.host_only && r.locked ? (
                        <span className="set-cell-sub">Stays locked: changed only in the repository, never from a browser</span>
                      ) : r.locked ? (
                        armed ? (
                          <span className="set-actions">
                            <Button variant="danger" size="sm" disabled={busy === id} onClick={() => flip(r, false)}>
                              Confirm unlock
                            </Button>
                            <Button variant="ghost" size="sm" onClick={() => setArming(null)}>Cancel</Button>
                          </span>
                        ) : (
                          <Button variant="caution" size="sm" disabled={!isAdmin || busy !== null}
                            title={isAdmin ? undefined : 'Needs the admin role'}
                            onClick={() => setArming(id)}>Unlock</Button>
                        )
                      ) : (
                        <Button variant="secondary" size="sm" disabled={!isAdmin || busy !== null}
                          title={isAdmin ? undefined : 'Needs the admin role'}
                          onClick={() => flip(r, true)}>Lock</Button>
                      )}
                      {fault?.id === id && <span className="set-cell-sub is-bad" role="alert">{fault.message}</span>}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
        </section>
      ))}
    </>
  );
}
