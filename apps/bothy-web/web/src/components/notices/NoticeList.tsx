// One row per notice, shared by the bell's popover and the Inbox page, so a
// notice reads the same wherever it is met.
//
// Severity is said in a glyph AND a word (the word is visually hidden in the
// compact list, shown in the full one), never by colour alone. The subject is
// the link to the cause - following it marks the notice read, because going to
// look IS reading it. Dismiss is a separate button: a row that holds a button
// cannot also be an anchor.

import { Link } from 'react-router-dom';
import { CircleAlert, CircleX, Info, Eye, EyeOff, X, type LucideIcon } from 'lucide-react';
import type { AttentionItem } from '../../pages/control/home';
import { fmtAge } from '../../pages/control/home';
import type { Notice, Severity } from '../../lib/inbox';
import { useAttention } from '../../lib/attention';
import { Icon } from '../ui/Icon';
import './notices.css';

export const SEVERITY_WORD: Record<Severity, string> = { critical: 'Critical', warning: 'Warning', notice: 'Notice' };
const SEVERITY_GLYPH: Record<Severity, LucideIcon> = { critical: CircleX, warning: CircleAlert, notice: Info };

export function SeverityIcon({ severity }: { severity: Severity }) {
  return (
    <span className="nt-sev" data-sev={severity}>
      <Icon icon={SEVERITY_GLYPH[severity]} size="sm" />
      <span className="sr-only">{SEVERITY_WORD[severity]}</span>
    </span>
  );
}

export function NoticeList({
  notices, compact = false, onFollow,
}: {
  notices: Notice<AttentionItem>[];
  /** The bell's popover: no read toggle, no age column. */
  compact?: boolean;
  /** Called after a link is followed (the popover closes itself). */
  onFollow?: () => void;
}) {
  const { markRead, markUnread, dismiss } = useAttention();
  const now = Date.now();
  return (
    <ul className={`nt-list${compact ? ' nt-compact' : ''}`}>
      {notices.map((n) => {
        const f = n.finding;
        const unread = !n.read && !n.dismissed;
        return (
          <li key={f.key} className="nt-row" data-sev={f.severity} data-unread={unread || undefined}>
            <SeverityIcon severity={f.severity} />
            <span className="nt-text">
              <Link
                className="nt-subject"
                to={f.to}
                onClick={() => { markRead([n.fingerprint]); onFollow?.(); }}
              >
                {f.subject}
                {unread && <span className="nt-dot" aria-label="unread" />}
              </Link>
              <span className="nt-what">{f.what}</span>
              <span className="nt-where">
                {f.where}
                {!compact && <> · since {fmtAge(Math.max(0, (now - n.firstSeen) / 1000))} ago</>}
              </span>
            </span>
            <span className="nt-acts">
              {!compact && !n.dismissed && (
                <button
                  type="button" className="icon-btn nt-act"
                  onClick={() => (n.read ? markUnread(n.fingerprint) : markRead([n.fingerprint]))}
                  aria-label={n.read ? `Mark unread: ${f.subject}` : `Mark read: ${f.subject}`}
                  title={n.read ? 'Mark unread' : 'Mark read'}
                >
                  <Icon icon={n.read ? EyeOff : Eye} size="sm" />
                </button>
              )}
              {n.dismissed ? (
                <button
                  type="button" className="icon-btn nt-act"
                  onClick={() => markUnread(n.fingerprint)}
                  aria-label={`Restore: ${f.subject}`}
                  title="Restore"
                >
                  <Icon icon={Eye} size="sm" />
                </button>
              ) : (
                <button
                  type="button" className="icon-btn nt-act"
                  onClick={() => dismiss([n.fingerprint])}
                  aria-label={`Dismiss until it changes: ${f.subject}`}
                  title="Dismiss until it changes"
                >
                  <Icon icon={X} size="sm" />
                </button>
              )}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
