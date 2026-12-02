// The Inbox: every notice on the box, in one place, with what you did about it.
//
// The filters live in the URL (?show=, ?sev=) so a link to "the critical ones"
// is a link anybody can send. Unread is the default view because it is the one
// that answers "what is waiting on me"; All shows everything still true, read
// or not; Dismissed is where a dismissed notice can be brought back.

import { useSearchParams } from 'react-router-dom';
import { AlertTriangle } from 'lucide-react';
import { useAttention } from '../lib/attention';
import { filterNotices, SEVERITIES, unreadCounts, type InboxFilter, type Severity } from '../lib/inbox';
import { NoticeList, SeverityIcon, SEVERITY_WORD } from '../components/notices/NoticeList';
import { Tabs } from '../components/Tabs';
import { Button } from '../components/ui/Button';
import { Icon } from '../components/ui/Icon';
import '../components/notices/notices.css';

const SHOWS: { id: InboxFilter['show']; label: string }[] = [
  { id: 'unread', label: 'Unread' },
  { id: 'all', label: 'All' },
  { id: 'dismissed', label: 'Dismissed' },
];

export function Inbox() {
  const { notices, markRead, dismiss, degraded, pending, inboxBackend } = useAttention();
  const [params, setParams] = useSearchParams();
  const show = (SHOWS.find((s) => s.id === params.get('show'))?.id ?? 'unread') as InboxFilter['show'];
  const sevParam = params.get('sev');
  const severity: InboxFilter['severity'] = SEVERITIES.includes(sevParam as Severity) ? (sevParam as Severity) : 'any';
  const set = (k: string, v: string | null) => {
    const next = new URLSearchParams(params);
    if (v == null) next.delete(k); else next.set(k, v);
    setParams(next, { replace: true });
  };

  const shown = filterNotices(notices, { show, severity });
  const counts = unreadCounts(notices);
  const inView = filterNotices(notices, { show: show === 'dismissed' ? 'dismissed' : 'all', severity: 'any' });
  const sevCount = (s: Severity) => inView.filter((n) => n.finding.severity === s).length;
  const allCount = filterNotices(notices, { show: 'all', severity: 'any' }).length;
  const dismissedCount = filterNotices(notices, { show: 'dismissed', severity: 'any' }).length;

  const empty = show === 'unread'
    ? (pending ? 'Still asking every source…' : 'Nothing unread. Everything that needs you has been read or dismissed.')
    : show === 'dismissed'
      ? 'Nothing dismissed. A dismissed notice comes back by itself if it changes.'
      : (pending ? 'Still asking every source…' : 'All clear: nothing on the box needs attention.');

  return (
    <div className="page inbox-page">
      <div className="page-head">
        <div>
          <h1>Notifications</h1>
          <p className="page-sub">
            Everything on the box that needs a look, most urgent first. Each one links to where it is fixed, and
            disappears by itself when its cause is gone.
          </p>
        </div>
      </div>

      {degraded.length > 0 && (
        <p className="nt-degraded">
          <Icon icon={AlertTriangle} size="sm" />
          <span>{degraded.join(', ')} did not answer - this list covers only what is still visible.</span>
        </p>
      )}

      <div className="nt-toolbar">
        <Tabs
          label="Show"
          value={show}
          onChange={(k) => set('show', k === 'unread' ? null : k)}
          tabs={SHOWS.map((x) => ({
            key: x.id, label: x.label,
            count: x.id === 'unread' ? counts.total : x.id === 'all' ? allCount : dismissedCount,
          }))}
        />
        <div className="nt-sev-filter" role="group" aria-label="Severity">
          <Button size="sm" variant={severity === 'any' ? 'secondary' : 'ghost'} aria-pressed={severity === 'any'} onClick={() => set('sev', null)}>
            Any
          </Button>
          {SEVERITIES.map((x) => (
            <Button
              key={x} size="sm" variant={severity === x ? 'secondary' : 'ghost'} aria-pressed={severity === x}
              onClick={() => set('sev', severity === x ? null : x)}
            >
              <SeverityIcon severity={x} />
              {SEVERITY_WORD[x]} <span className="nt-chip-n">{sevCount(x)}</span>
            </Button>
          ))}
        </div>
        <span className="nt-toolbar-gap" />
        {show !== 'dismissed' && shown.some((n) => !n.read) && (
          <Button variant="ghost" size="sm" onClick={() => markRead(shown.filter((n) => !n.read).map((n) => n.fingerprint))}>
            Mark shown read
          </Button>
        )}
        {show !== 'dismissed' && shown.length > 0 && (
          <Button variant="ghost" size="sm" onClick={() => dismiss(shown.map((n) => n.fingerprint))}>
            Dismiss shown
          </Button>
        )}
      </div>

      {shown.length === 0 ? (
        <p className="nt-empty nt-empty-page" role="status">{empty}</p>
      ) : (
        <NoticeList notices={shown} />
      )}
      <p className="nt-foot dim">
        {inboxBackend === 'server'
          ? 'Read and dismissed marks follow your sign-in, on any device.'
          : inboxBackend === 'local'
            ? 'Read and dismissed marks are kept in this browser: the settings service did not answer.'
            : 'Read and dismissed marks follow your sign-in where the box can keep them.'}
        {' '}A dismissed notice comes back if it gets worse or changes.
      </p>
    </div>
  );
}
