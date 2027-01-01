import { dismissOnEscape, focusWasLost, useRemovedFocus } from './pageModal';
import { messagePreview, useKnownFileNames } from './spoilerFiles';
import { createContext, useContext, useId, useLayoutEffect, useRef, useState } from 'react';
import { Glyph } from './Icons';
import type { NotificationAlert } from './useNotifications';
import { decisionsText } from './useOpenApprovals';

// An approval that waits for the viewer's decision (issue #2689): its id,
// title and the name of the channel it is in.
export interface WaitingDecision {
  readonly id: number;
  readonly title: string;
  readonly channel: string;
}

// What the page does after "Needs your decision" opens a channel: on a phone,
// show the conversation, where the approval's card is. Lobby provides it.
export const ShowConversation = createContext<() => void>(() => undefined);

const noDecisions: readonly WaitingDecision[] = [];

export function NotificationCenter({ alerts, onOpen, onClear, decisions = noDecisions, onOpenDecision }: {
  readonly alerts: readonly NotificationAlert[];
  readonly onOpen: (id: string) => void;
  readonly onClear: () => void;
  // The approvals that wait for the viewer's decision, from the server's list.
  readonly decisions?: readonly WaitingDecision[];
  readonly onOpenDecision?: (decision: WaitingDecision) => void;
}) {
  const id = useId();
  // A name recorded later redraws the previews.
  useKnownFileNames();
  const showConversation = useContext(ShowConversation);
  const [open, setOpen] = useState(false);
  const deciding = decisions.length;
  const bell = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const center = useRef<HTMLDivElement>(null);
  // When a decision goes away, try the closest surviving decision first.
  // For Clear all or a message alert, return to the bell.
  const before = useRef(decisions);
  const restore = useRemovedFocus((removed) => {
    if (!open) return;
    const id = removed.dataset.decision;
    if (id === undefined) {
      bell.current?.focus();
      return;
    }
    const was = before.current;
    // Where it was at the moment it went: the first entry after it that is
    // still listed, else the last before it that is.
    const index = was.findIndex((d) => String(d.id) === id);
    const still = new Set(decisions.map((d) => d.id));
    const after = was.slice(index + 1).find((d) => still.has(d.id));
    const prior = [...was.slice(0, Math.max(index, 0))].reverse().find((d) => still.has(d.id));
    const next = after ?? prior;
    const target = next === undefined ? bell.current : list.current?.querySelector<HTMLButtonElement>(`button[data-decision="${String(next.id)}"]`);
    target?.focus();
  });
  useLayoutEffect(() => { before.current = decisions; }, [decisions]);
  return (
    <div ref={center} className="notification-center" {...restore} onKeyDown={(event) => {
      if (!open) return;
      dismissOnEscape(event, () => {
        setOpen(false);
        if (focusWasLost(center.current)) bell.current?.focus();
      });
    }}>
      <button ref={bell} type="button" className="icon-button" aria-expanded={open} aria-controls={`${id}-panel`} onClick={() => {
        setOpen(!open);
      }}>
        <Glyph name="bell" />
        <span className="label">
          Notifications{alerts.length === 0 ? '' : ` (${String(alerts.length)})`}
          {deciding === 0 ? null : <span className="vh">, {decisionsText(deciding)}</span>}
        </span>
        {/* Seen on every size, the phone's bell too; the words are in the label. */}
        {deciding === 0 ? null : (
          <span className="decision-count" aria-hidden="true">
            {deciding}
          </span>
        )}
      </button>
      <section id={`${id}-panel`} aria-label="Notifications" hidden={!open} className="notification-panel">
        <div className="drawer-head">
          <h2>Notifications</h2>
          {alerts.length === 0 ? null : <button type="button" onClick={onClear}>Clear all</button>}
        </div>
        {deciding === 0 ? null : (
          <section aria-labelledby={`${id}-deciding`} className="needs-decision">
            <h3 id={`${id}-deciding`}>Needs your decision</h3>
            <ul ref={list} aria-label="Needs your decision">
              {decisions.map((decision) => (
                <li key={decision.id}>
                  <button type="button" data-decision={decision.id} aria-label={`${decision.title}, in #${decision.channel}`} onClick={() => {
                    setOpen(false);
                    onOpenDecision?.(decision);
                    showConversation();
                  }}>
                    <strong>{decision.title}</strong>
                    <span>#{decision.channel}</span>
                  </button>
                </li>
              ))}
            </ul>
          </section>
        )}
        <p role="status" className="hint">{alerts.length === 0 ? (deciding === 0 ? 'No new notifications.' : 'No new messages.') : `${String(alerts.length)} unread`}</p>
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
