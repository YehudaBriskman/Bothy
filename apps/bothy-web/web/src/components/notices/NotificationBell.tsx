// The bell in the top bar: how many unread notices there are and how bad the
// worst one is, on every page. Opens to the newest few, with the way to the
// full Inbox.
//
// The count is UNREAD AND UNDISMISSED only. A box with a known, accepted
// problem should be able to show a quiet bell; the problem is still listed
// under All in the Inbox, and comes back on its own if it changes.

import { useState } from 'react';
import { Link } from 'react-router-dom';
import { Bell, BellRing } from 'lucide-react';
import { useAttention } from '../../lib/attention';
import { filterNotices, unreadCounts, worstUnread } from '../../lib/inbox';
import { Popover } from '../ui/Popover';
import { Icon } from '../ui/Icon';
import { Button, buttonClass } from '../ui/Button';
import { NoticeList, SEVERITY_WORD } from './NoticeList';
import './notices.css';

const SHOWN = 6;

export function NotificationBell() {
  const { notices, markRead, pending } = useAttention();
  const [open, setOpen] = useState(false);
  const counts = unreadCounts(notices);
  const worst = worstUnread(notices);
  const unread = filterNotices(notices, { show: 'unread', severity: 'any' });

  const label = counts.total === 0
    ? 'Notifications: nothing unread'
    : `Notifications: ${counts.total} unread${worst ? `, worst ${SEVERITY_WORD[worst].toLowerCase()}` : ''}`;

  return (
    <Popover
      open={open}
      onOpenChange={setOpen}
      align="end"
      label="Notifications"
      className="nt-pop"
      trigger={
        <button type="button" className="icon-btn nt-bell" aria-label={label} title={label}>
          <Icon icon={counts.total ? BellRing : Bell} size="md" />
          {counts.total > 0 && (
            <span className="nt-badge" data-sev={worst ?? undefined} aria-hidden="true">
              {counts.total > 99 ? '99+' : counts.total}
            </span>
          )}
        </button>
      }
    >
      <div className="nt-pop-head">
        <h2 className="nt-pop-title">Notifications</h2>
        {counts.total > 0 && (
          <Button variant="ghost" size="sm" onClick={() => markRead(unread.map((n) => n.fingerprint))}>
            Mark all read
          </Button>
        )}
      </div>
      {unread.length === 0 ? (
        <p className="nt-empty" role="status">
          {pending ? 'Still asking every source…' : 'Nothing new. Everything that needs you has been read or dismissed.'}
        </p>
      ) : (
        <NoticeList notices={unread.slice(0, SHOWN)} compact onFollow={() => setOpen(false)} />
      )}
      <div className="nt-pop-foot">
        <Link to="/inbox" className={buttonClass({ variant: 'ghost', size: 'sm' })} onClick={() => setOpen(false)}>
          {unread.length > SHOWN ? `All notifications (${unread.length - SHOWN} more unread)` : 'All notifications'}
        </Link>
      </div>
    </Popover>
  );
}
