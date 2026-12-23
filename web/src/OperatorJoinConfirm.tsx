import { useEffect, useId, useRef, type SyntheticEvent } from 'react';

// OperatorJoinConfirm asks before a person joins a private channel on operator
// standing (issue #3160). Cancel sends nothing; the question names what
// follows: the channel's managers are told and the join is audited.
export function OperatorJoinConfirm({ channel, busy, onConfirm, onCancel }: { readonly channel: string; readonly busy: boolean; readonly onConfirm: (event: SyntheticEvent) => void; readonly onCancel: () => void }) {
  const question = useId();
  const cancel = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    cancel.current?.focus();
  }, []);
  return (
    <div
      role="group"
      aria-labelledby={question}
      className="member-confirm"
      onKeyDown={(event) => {
        if (event.key === 'Escape' && !busy) {
          event.preventDefault();
          event.stopPropagation();
          onCancel();
        }
      }}
    >
      <p id={question}>{`#${channel} is a private channel. You would be joining it using operator standing. The channel's managers will be told, and the join is audited.`}</p>
      <div className="actions">
        <button type="button" disabled={busy} onClick={onConfirm}>
          Join anyway
        </button>
        <button ref={cancel} type="button" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}
