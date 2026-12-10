import { useContext, useState } from 'react';
import { useBlocksContext } from '../blocks';
import type { IdentityInput } from '../identityMarks';
import { DmOpened, useDm } from './DmContext';
import { cannotMessage } from './model';

// A person can be messaged from a card or a row when they are a person, with a
// name of their own (not a guest, not an agent), and not the viewer. The
// server decides again, and answers one generic refusal for anyone who cannot
// be reached.
export function canMessage(person: IdentityInput | undefined, id: number, viewer: number | undefined): boolean {
  if (person === undefined || person.kind !== 'human') return false;
  if (person.guest !== undefined && person.guest !== null) return false;
  return id > 0 && id !== viewer;
}

// MessageAction opens or resumes a conversation while the inbox is ready,
// DMs are on, and the viewer hasn't blocked the peer.
//
// reserve keeps the button's place, unseen and out of reach, while the inbox
// loads: in a member list the button's arrival then moves nothing, neither
// the row's presence and badges nor the rows under it nor a profile card
// open beside it (issue #2702). An inbox that fails or finds DMs off gives
// the place up.
export function MessageAction({ id, name, person, viewer, onOpened, reserve = false }: {
  readonly id: number;
  readonly name: string;
  readonly person: IdentityInput | undefined;
  readonly viewer?: number | undefined;
  readonly onOpened?: () => HTMLElement | null;
  readonly reserve?: boolean;
}) {
  const dm = useDm();
  const { blocked } = useBlocksContext();
  const showConversation = useContext(DmOpened);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
  if (dm === null || blocked.has(id) || !canMessage(person, id, viewer ?? dm.me)) return null;
  const { state } = dm.inbox;
  if (state.status !== 'ready' || !state.enabled) {
    if (!reserve || state.status !== 'loading') return null;
    return (
      <span className="dm-message-action dm-message-held" aria-hidden="true" inert>
        <button type="button" tabIndex={-1}>
          Message
        </button>
      </span>
    );
  }
  const { open } = dm.inbox;
  async function start(button: HTMLButtonElement) {
    const focusAtStart = document.activeElement;
    setBusy(true);
    setProblem('');
    const result = await open(id, () => {
      // A slow open can finish after the person has moved on to another
      // control or opened a modal. The inbox still gets the row.
      if (!button.isConnected || button.closest('[hidden], [inert]') !== null) return false;
      const focusNow = document.activeElement;
      if (focusNow !== document.body && focusNow !== focusAtStart && focusNow !== button) return false;
      const opener = onOpened?.() ?? button;
      if (showConversation !== null) showConversation(opener);
      else if (opener.closest('[hidden], [inert]') === null) opener.focus();
      return true;
    });
    setBusy(false);
    if (result.ok) return;
    const failure = result.failure;
    setProblem(failure === 'unavailable' ? cannotMessage
      : failure === 'not_found' ? 'This person cannot be found.'
      : failure === 'dms_off' ? 'Direct messages are off.'
      : failure === 'own_sign_in_required' ? 'Direct messages need your own sign-in.'
      : failure === 'unauthorized' ? 'Direct messages are no longer available to you.'
      : 'Could not open the conversation. Try again.');
  }
  return (
    <span className="dm-message-action">
      <button type="button" aria-label={`Message ${name}`} aria-disabled={busy} onClick={(event) => {
        if (!busy) void start(event.currentTarget);
      }}>
        Message
      </button>
      {problem === '' ? null : <span role="alert" className="hint">{problem}</span>}
    </span>
  );
}
