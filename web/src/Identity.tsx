import { useId, type KeyboardEvent } from 'react';
import { agentVoiceTip, identityMarks, identityText, type IdentityInput, type IdentityKey } from './identityMarks';

// markIds gives a mark an element id, so another element can refer to it (a
// profile card's aria-describedby names the row's You badge, #2071).
export function IdentityMarks({ only, textForm = false, markIds, ...input }: IdentityInput & { readonly only?: readonly IdentityKey[]; readonly textForm?: boolean; readonly markIds?: Partial<Record<IdentityKey, string>> }) {
  return identityMarks(input)
    .filter((mark) => only === undefined || only.includes(mark.key))
    .map((mark) => (
      <span key={mark.key} id={markIds?.[mark.key]} className={`ag-badge identity-mark identity-${mark.key}`} data-identity={mark.key} data-text={identityText(mark)}>
        <span className="vh"> [</span>
        <span className="identity-label">{textForm ? mark.key : mark.label}</span>
        <span className="vh">]</span>
      </span>
    ));
}

// AgentVoiceMark is the agent mark on someone in voice: the same mark, on a
// button that says what an agent in the room receives (issue #3245). Hover
// shows the title; a click, a tap, Enter or Space opens the same words; a
// screen reader reads them as the button's description. Nothing is drawn for
// anyone but an agent.
export function AgentVoiceMark({ kind }: Pick<IdentityInput, 'kind'>) {
  const id = useId();
  if (kind !== 'agent') return null;
  // Pressing the mark is not talking: the talk key's window listener never
  // sees Enter or Space here. Escape closes the words and does nothing else.
  const keyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    const tip = document.getElementById(id);
    // jsdom has no popovers.
    const open = tip !== null && typeof tip.showPopover === 'function' && tip.matches(':popover-open');
    if (event.key === 'Enter' || event.key === ' ' || (event.key === 'Escape' && open)) event.stopPropagation();
  };
  return (
    <span className="agent-voice-mark">
      <button type="button" popoverTarget={id} title={agentVoiceTip} aria-describedby={id} onKeyDown={keyDown}>
        <IdentityMarks kind={kind} only={['agent']} />
      </button>
      <span id={id} popover="auto" className="agent-voice-tip">{agentVoiceTip}</span>
    </span>
  );
}
