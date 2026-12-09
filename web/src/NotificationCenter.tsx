import { messagePreview, useKnownFileNames } from './spoilerFiles';
import { useId, useState } from 'react';
import { Glyph } from './Icons';
import type { NotificationAlert } from './useNotifications';

export function NotificationCenter({ alerts, onOpen, onClear }: {
  readonly alerts: readonly NotificationAlert[];
  readonly onOpen: (id: string) => void;
  readonly onClear: () => void;
}) {
  const id = useId();
  // A name recorded later redraws the previews.
  useKnownFileNames();
  const [open, setOpen] = useState(false);
  return (
    <div className="notification-center">
      <button type="button" className="icon-button" aria-expanded={open} aria-controls={`${id}-panel`} onClick={() => {
        setOpen(!open);
      }}>
        <Glyph name="bell" />
        <span className="label">Notifications{alerts.length === 0 ? '' : ` (${String(alerts.length)})`}</span>
      </button>
      <section id={`${id}-panel`} aria-label="Notifications" hidden={!open} className="notification-panel">
        <div className="drawer-head">
          <h2>Notifications</h2>
          {alerts.length === 0 ? null : <button type="button" onClick={onClear}>Clear all</button>}
        </div>
        <p role="status" className="hint">{alerts.length === 0 ? 'No new notifications.' : `${String(alerts.length)} unread`}</p>
        <ul aria-label="Recent notifications">
          {alerts.map((alert) => {
            const direct = 'conversation' in alert;
            const title = direct ? alert.title : `${alert.mention ? 'Mention' : 'New message'} in #${alert.channel}`;
            const body = direct ? alert.body : messagePreview(alert.message);
            return (
              <li key={alert.id}>
                <button type="button" aria-label={body === '' ? title : `${title} ${body}`} onClick={() => {
                  onOpen(alert.id);
                }}>
                  <strong>{title}</strong>
                  {body === '' ? null : <span>{body}</span>}
                </button>
              </li>
            );
          })}
        </ul>
      </section>
    </div>
  );
}
