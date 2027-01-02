// The first-owner setup card (Permissions V2 B1, issue #2676,
// docs/design/permissions-v2/03-design.md §4.1): while the server's setup
// choice is pending, the owner is asked once "What can members do?", with the
// two choices and what each turns off, before either is chosen. Restricted
// hides the member directory, and its description says so in full, never
// behind a "more" link (Q2).
//
// The card is shown to an owner only, and only while GET /v1/permissions
// reports setup_choice pending: never on an open, restricted or existing
// server, nor on one that predates the choice (no setup_choice at all). It
// writes only through PUT /v1/permissions/setup (rule 4): the server decides
// again, in its write transaction, that the caller is an owner and the choice
// still pending, and needs a recent proof (api.ts asks for it). The stored
// choice decides nothing; it only says whether to ask.
//
// An owner who doesn't answer runs open, today's defaults (Q1): Decide later
// puts the card away until the page is opened again, and the Joining panel's
// "Who can invite" line keeps warning meanwhile.
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import type { KnownSetupChoice, PermissionsResponseV1 } from '../schema/permission';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { lostAnswer, writeRefusalLine } from './permissions';

type Choosable = Extract<KnownSetupChoice, 'open' | 'restricted'>;

// The directory sentence: restricted's description carries it whole (Q2).
export const hiddenDirectorySentence = 'Members won’t see a list of everyone on the server, only the people they share a channel with.';

// setupChoices are the two choices in the order offered (open is preferred,
// D1), with the design's one-sentence descriptions (§4.1).
export const setupChoices: readonly { readonly choice: Choosable; readonly label: string; readonly description: string }[] = [
  {
    choice: 'open',
    label: 'Open',
    description: 'Anyone here can start channels and invite people. Good for trying Conch with friends who’ll bring others.',
  },
  {
    choice: 'restricted',
    label: 'Restricted',
    description: `Only you and your operators create channels and invite people. Members can still talk, share and join public channels. ${hiddenDirectorySentence}`,
  },
];

type Line = { readonly text: string; readonly refused: boolean; readonly lost?: boolean };

// isOwner is whoami's word that the caller is an owner: an operator marked
// owner. Anyone else is never asked (the server refuses them anyway).
function isOwner(who: Pick<WhoAmIResponseV1, 'kind' | 'role' | 'owner'>): boolean {
  return who.kind === 'human' && who.role === 'operator' && who.owner === true;
}

export function SetupChoiceCard({
  who,
  refresh,
  onUnauthorized,
}: {
  readonly who: WhoAmIResponseV1;
  // Counts the times the server said the permissions changed: the choice is
  // read again, so a choice made elsewhere puts the card away.
  readonly refresh: number;
  readonly onUnauthorized: () => void;
}) {
  const owner = isOwner(who);
  const id = useId();
  const [doc, setDoc] = useState<PermissionsResponseV1 | null>(null);
  const [later, setLater] = useState(false);
  const [busy, setBusy] = useState<Choosable | null>(null);
  const [line, setLine] = useState<Line | null>(null);
  // The choice this card made, said once in its place.
  const [made, setMade] = useState<Choosable | null>(null);
  // Counts the reads started, so an answer to an earlier one is ignored.
  const reads = useRef(0);

  const read = useCallback(() => {
    const mine = ++reads.current;
    void api.permissions().then((result) => {
      if (mine !== reads.current) return;
      if (result.ok) setDoc(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
  }, [onUnauthorized]);

  // Read once for the owner, and again on the server's word that the
  // permissions changed only while the choice is still pending: a choice once
  // made, or a server that reports none, never asks again.
  const settled = useRef(false);
  settled.current = doc !== null && doc.setup_choice !== 'pending';
  useEffect(() => {
    if (owner && !settled.current) read();
  }, [owner, refresh, read]);

  function choose(choice: Choosable) {
    if (doc === null || busy !== null) return;
    setBusy(choice);
    setLine(null);
    void api.putPermissionsSetup({ choice, revision: doc.revision }).then((result) => {
      setBusy(null);
      if (result.ok) {
        reads.current++;
        setDoc(result.value);
        setMade(choice);
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      setLine({ text: writeRefusalLine(result, 'Nothing was changed.', 'your choice was saved'), refused: true, lost: lostAnswer(result) });
      // No answer, chosen meanwhile, or the document moved: read again, and
      // the card goes if the choice is no longer pending.
      if (lostAnswer(result) || result.code === 'setup_already_chosen' || result.code === 'permissions_stale') read();
    });
  }

  if (!owner || later) return null;
  if (made !== null) {
    return (
      <div role="status" className="banner destination">
        <p>Members’ permissions are set: {made === 'open' ? 'Open' : 'Restricted'}. Change each one in Roles and permissions.</p>
        <button
          type="button"
          onClick={() => {
            setLater(true);
          }}
        >
          Dismiss
        </button>
      </div>
    );
  }
  // A card that goes after a lost answer leaves its line, and what is so now.
  if (doc === null || doc.setup_choice !== 'pending') {
    return line?.lost === true ? (
      <p role="status" className="notice">
        {line.text} A choice has now been made for this server: see Roles and permissions.
      </p>
    ) : null;
  }
  return (
    <section className="setup-card setup-choice" aria-labelledby={`${id}-heading`}>
      <h2 id={`${id}-heading`}>What can members do?</h2>
      <p className="hint">Choose once for this server. You can change each permission later in Roles and permissions.</p>
      {setupChoices.map((c) => (
        <div key={c.choice} role="group" aria-labelledby={`${id}-${c.choice}`} className="setup-choice-option">
          <h3 id={`${id}-${c.choice}`}>{c.label}</h3>
          <p>{c.description}</p>
          <div className="actions">
            <button
              type="button"
              disabled={busy !== null && busy !== c.choice}
              {...busyButton(busy === c.choice)}
              onClick={() => {
                choose(c.choice);
              }}
            >
              {busy === c.choice ? 'Choosing…' : `Choose ${c.label.toLowerCase()}`}
            </button>
          </div>
        </div>
      ))}
      <div className="actions">
        <button
          type="button"
          className="quiet"
          disabled={busy !== null}
          onClick={() => {
            setLater(true);
          }}
        >
          Decide later
        </button>
      </div>
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>
    </section>
  );
}
