// The DM inbox: a navigation of its own, beside Channels and apart from the
// member directory. Each row is one conversation: the other person, an unread
// count, and Hide (for the viewer only). Up and Down move between rows.
// The gear next to the heading opens the contact preference above the list.
import { useContext, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';
import type { DMAcceptPolicy, DMConversationV1 } from '../schema/generated';
import { Glyph } from '../Icons';
import { Face } from '../pictures';
import { timeOf } from '../time';
import type { DmApi } from './api';
import { DmContext, type DmUnavailable, type DmValue } from './DmContext';
import { peerName } from './model';
import type { InboxStatus } from './useDmInbox';

const policies: readonly { readonly value: DMAcceptPolicy; readonly label: string }[] = [
  { value: 'everyone', label: 'Everyone' },
  { value: 'shared_channel', label: 'People I share a channel with' },
  { value: 'nobody', label: 'Nobody' },
];

const unavailableReasons: Record<DmUnavailable, string> & Partial<Record<InboxStatus, string>> = {
  capability_missing: 'The server did not grant DM access to this sign-in.',
  forbidden: 'The server denied access to direct messages.',
  not_found: 'The server could not find the direct messages inbox.',
  unsupported: 'This server does not support direct messages.',
  own_sign_in_required: 'Use your own password or a device link you made to sign in.',
};

function moveFocus(event: KeyboardEvent<HTMLUListElement>) {
  if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
  const rows = [...event.currentTarget.querySelectorAll<HTMLButtonElement>('button.dm-open')];
  const at = rows.findIndex((row) => row === document.activeElement);
  if (at < 0) return;
  event.preventDefault();
  rows[(at + (event.key === 'ArrowDown' ? 1 : rows.length - 1)) % rows.length]?.focus();
}

function Row({ conversation, selected, onOpen, onHide }: {
  readonly conversation: DMConversationV1;
  readonly selected: boolean;
  readonly onOpen: (button: HTMLButtonElement) => void;
  readonly onHide: (button: HTMLButtonElement) => void;
}) {
  const name = peerName(conversation);
  return (
    <li className={selected ? 'dm-row selected' : 'dm-row'}>
      <Face id={conversation.peer_id} name={name} />
      <button type="button" className={conversation.unread > 0 ? 'dm-open has-unread' : 'dm-open'} aria-current={selected ? 'true' : undefined} onClick={(event) => { onOpen(event.currentTarget); }}>
        <span className="dm-name">{name}</span>
        {conversation.last_message_at === undefined ? null : <time className="hint" dateTime={conversation.last_message_at}>{timeOf(conversation.last_message_at)}</time>}
        {conversation.unread > 0 ? <span className="unread">{`${String(conversation.unread)} unread`}</span> : null}
      </button>
      <button type="button" className="dm-hide" aria-label={`Hide the conversation with ${name}`} onClick={(event) => { onHide(event.currentTarget); }}>
        Hide
      </button>
    </li>
  );
}

function ContactPreference({ read, save }: { readonly read: NonNullable<DmApi['preferences']>; readonly save: DmApi['setPreferences'] }) {
  const [accept, setAccept] = useState<DMAcceptPolicy | null>(null);
  const [problem, setProblem] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    let current = true;
    void read().then((result) => {
      if (!current) return;
      if (result.ok) setAccept(result.value.accept);
      else setProblem('Could not load the setting.');
    });
    return () => { current = false; };
  }, [read, attempt]);

  async function choose(value: string) {
    const policy = policies.find((p) => p.value === value);
    if (policy === undefined || saving) return;
    setSaving(true);
    setProblem('');
    const result = await save(policy.value);
    if (result.ok) setAccept(result.value.accept);
    else setProblem('Could not save the setting.');
    setSaving(false);
  }

  return (
    <>
      <label className="dm-preference">
        Who can message me
        <select value={accept ?? ''} disabled={accept === null || saving} onChange={(event) => void choose(event.target.value)}>
          {accept === null ? <option value="">{problem === '' ? 'Loading…' : 'Unavailable'}</option> : null}
          {policies.map((p) => <option key={p.value} value={p.value}>{p.label}</option>)}
        </select>
      </label>
      {problem === '' ? null : <p role="alert" className="hint">{problem}</p>}
      {accept === null && problem !== '' ? <button type="button" onClick={() => { setProblem(''); setAttempt(attempt + 1); }}>Retry contact preference</button> : null}
    </>
  );
}

type OnOpen = (button: HTMLElement) => void;

function UnavailableNotice({ reason }: { readonly reason: string }) {
  return <p role="status" className="empty">Direct messages are unavailable here. {reason}</p>;
}

export function DmInbox({ onOpen }: { readonly onOpen?: OnOpen }) {
  const dm = useContext(DmContext);
  if (dm === null) return null;
  if (typeof dm === 'string') {
    return (
      <nav aria-label="Direct messages" className="dm-inbox">
        <h2 tabIndex={-1} data-dm-inbox-heading>Direct messages</h2>
        <UnavailableNotice reason={unavailableReasons[dm]} />
      </nav>
    );
  }
  return <InboxPanel key={dm.scope} dm={dm} onOpen={onOpen} />;
}

function InboxPanel({ dm, onOpen }: { readonly dm: DmValue; readonly onOpen: OnOpen | undefined }) {
  const [problem, setProblem] = useState('');
  const [hiding, setHiding] = useState<number | null>(null);
  const [showPreference, setShowPreference] = useState(false);
  const preferenceId = useId();
  const heading = useRef<HTMLHeadingElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const restore = useRef<{ readonly button: HTMLButtonElement; readonly index: number } | null>(null);
  const { inbox, api } = dm;
  const { status, conversations, enabled, selected } = inbox.state;
  const readPreference = status === 'ready' ? api.preferences : undefined;
  useLayoutEffect(() => {
    const target = restore.current;
    if (target === null || target.button.isConnected) return;
    restore.current = null;
    if (document.activeElement !== document.body || heading.current?.closest('[inert]') !== null) return;
    const rows = list.current?.querySelectorAll<HTMLButtonElement>('.dm-open');
    const next = rows?.item(Math.min(target.index, rows.length - 1));
    (next ?? heading.current).focus();
  }, [conversations]);
  // Show why the inbox is unavailable even when the server serves no DMs.
  const unavailable = unavailableReasons[status];
  async function hide(conversation: DMConversationV1, button: HTMLButtonElement, index: number) {
    if (hiding !== null) return;
    setProblem('');
    setHiding(conversation.id);
    if (document.activeElement === button) restore.current = { button, index };
    const failure = await inbox.setState(conversation, 'hidden');
    setHiding(null);
    if (failure !== null) {
      restore.current = null;
      setProblem('Could not hide the conversation.');
    }
  }
  return (
    <nav aria-label="Direct messages" className="dm-inbox">
      <div className="dm-inbox-heading">
        <h2 ref={heading} tabIndex={-1} data-dm-inbox-heading>Direct messages</h2>
        {readPreference === undefined ? null : (
          <button type="button" className="icon-button" aria-label="DM contact preferences" title="DM contact preferences"
            aria-expanded={showPreference} aria-controls={preferenceId} onClick={() => { setShowPreference((open) => !open); }}>
            <Glyph name="settings" />
          </button>
        )}
      </div>
      {readPreference === undefined ? null : (
        <div id={preferenceId} className="dm-preference-panel" hidden={!showPreference}>
          <ContactPreference read={readPreference} save={api.setPreferences} />
        </div>
      )}
      {status === 'loading' ? <p role="status" className="empty">Loading messages…</p> : null}
      {status === 'failed' ? (
        <div className="problem">
          <p className="empty">Cannot load direct messages</p>
          <button type="button" onClick={() => void inbox.refresh()}>Try again</button>
        </div>
      ) : null}
      {unavailable === undefined ? null : <UnavailableNotice reason={unavailable} />}
      {status === 'revoked' ? <p role="alert" className="empty">Direct messages are no longer available to you.</p> : null}
      {status === 'ready' && !enabled ? <p className="empty">Direct messages are off.</p> : null}
      {status === 'ready' && conversations.length === 0 ? <p className="empty">No direct messages yet.{enabled ? ' Use Message on a person to start one.' : ''}</p> : null}
      {status === 'ready' && conversations.length > 0 ? (
        <ul ref={list} aria-label="Conversations" onKeyDown={moveFocus}>
          {conversations.map((c, index) => (
            <Row key={c.id} conversation={c} selected={selected === c.id} onOpen={(button) => {
              inbox.select(c.id);
              onOpen?.(button);
            }} onHide={(button) => void hide(c, button, index)} />
          ))}
        </ul>
      ) : null}
      {problem === '' ? null : <p role="alert" className="hint">{problem}</p>}
    </nav>
  );
}
