// What a row of the Members section, and of the member panel, does with a
// person (ADR-014 design §10.2, §10.3, issue #1020, #972): the ⋯ menu of
// memberActions.ts, and the in-place question or form each item opens.
//
// The menu is the message log's (MessageMenu.tsx): opened by its button, Enter
// or Space on it, a right-click on the row (the caller's useOpeners), a long
// press, and on a phone a sheet from the bottom. Choosing a destructive item
// asks first, in the row, with focus on Cancel. Nothing is sent until the
// server's question has been answered yes, nothing is shown as done until the
// server has said so, and nothing is sent once the viewer's grant for it has
// gone: the items are worked out afresh from whoami at the moment of sending.
//
// The words of every refusal are this page's own, chosen by the server's code
// and the permission it names; the server's message is never shown. A link, a
// credential or a hook acts as the person: each is worded so and its secret is
// shown once (SecretOnce.tsx).
//
// The two brakes (voice, member links) are sent first as a dry run
// (?dry_run=1, Permissions V2 B7a, #3250): the row asks the question with
// what the change would do in plain words, and Yes is offered only once that
// answer is on the page.
import { useContext, useEffect, useId, useRef, useState, type KeyboardEvent, type RefObject, type SyntheticEvent } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { memberActions, voiceOffLine, voiceRoleOff, type MemberAction, type MemberActionId } from '../memberActions';
import { OperatorJoinConfirm } from '../OperatorJoinConfirm';
import { ActionsMenu, type MenuItem } from '../MessageMenu';
import { deviceLink } from '../route';
import type { IssuedByOperatorV1, PermissionRowV1, PrincipalBrakeDryRunResponseV1 } from '../schema/permission';
import type { ServerMemberV1, WhoAmIResponseV1 } from '../schema/principal';
import type { SignInLinkPurpose } from '../schema/signin';
import { canDo, consequenceLines, lostAnswer, readRefusalLine, writeRefusalLine, type Refusal } from './permissions';
import { AIAdminCard } from './AIAdminCard';
import { SecretPanel } from './SecretOnce';
import { timeOf } from '../time';
import { PreviewEntry } from '../preview/entry';

type Words = { readonly nothing: string; readonly unsure: string; readonly after?: string };

type Line = { readonly text: string; readonly refused: boolean } | null;
type Role = 'member' | 'operator' | 'owner';

type Panel =
  | { readonly kind: 'ask'; readonly id: 'signout' | 'disable' | 'remove' }
  | { readonly kind: 'role' }
  | { readonly kind: 'link' }
  | { readonly kind: 'credential' }
  | { readonly kind: 'hook' }
  | { readonly kind: 'channel' }
  // A brake, and the value it would be set to, while its dry run is shown.
  | { readonly kind: 'brake'; readonly id: 'voice' | 'invites'; readonly to: boolean };

// A brake's dry run: in flight, refused (the page's line), or answered.
type BrakePreview = 'checking' | { readonly refused: string } | { readonly result: PrincipalBrakeDryRunResponseV1 };

// The panel an item opens, by the item that opens it.
const panelFor: Partial<Record<MemberActionId, Panel>> = {
  signout: { kind: 'ask', id: 'signout' },
  disable: { kind: 'ask', id: 'disable' },
  remove: { kind: 'ask', id: 'remove' },
  role: { kind: 'role' },
  link: { kind: 'link' },
  credential: { kind: 'credential' },
  hook: { kind: 'hook' },
  channel: { kind: 'channel' },
};

const panelAction = (panel: Panel): MemberActionId => (panel.kind === 'ask' || panel.kind === 'brake' ? panel.id : panel.kind);

// The words of a brake's question and its Yes.
function brakeWords(id: 'voice' | 'invites', to: boolean, name: string): { readonly text: string; readonly yes: string; readonly nothing: string } {
  if (id === 'voice') return to ? { text: `Turn voice on for ${name}?`, yes: 'Yes, turn voice on', nothing: 'Voice was not changed.' } : { text: `Turn voice off for ${name}?`, yes: 'Yes, turn voice off', nothing: 'Voice was not changed.' };
  return to
    ? { text: `Let ${name} make member links again?`, yes: 'Yes, allow member links', nothing: 'Member links were not changed.' }
    : { text: `Stop member links for ${name}?`, yes: 'Yes, stop member links', nothing: 'Member links were not changed.' };
}

// personCodeLine is the page's own words for the codes of the routes that act
// on a person; null where the shared lines say it (permissions.ts).
function personCodeLine(result: Refusal, nothing: string): string | null {
  if (result.failure === 'network') return null;
  switch (result.code) {
    case 'principal_not_found':
      return `That person is gone, or you can no longer see them. ${nothing}`;
    case 'last_operator':
      return `The server keeps at least one operator. ${nothing}`;
    case 'principal_disabled':
      return `That person is disabled. Enable them first. ${nothing}`;
    case 'not_a_person':
      return `That does not apply to an agent. ${nothing}`;
    case 'guest_not_allowed':
      return `That does not apply to a guest. ${nothing}`;
    case 'channel_not_found':
      return `That channel is gone, or you can no longer see it. ${nothing}`;
    case 'rate_limited':
      return `Too many attempts; try again later. ${nothing}`;
    default:
      return null;
  }
}

// personReadRefusal is for a read of a person, or a dry run, that failed.
export function personReadRefusal(result: Refusal, nothing: string): string {
  return personCodeLine(result, nothing) ?? readRefusalLine(result, nothing);
}

// personWriteRefusal is for a write to a person; unsure is writeRefusalLine's.
export function personWriteRefusal(result: Refusal, nothing: string, unsure: string): string {
  return personCodeLine(result, nothing) ?? writeRefusalLine(result, nothing, unsure);
}

// personRefusal is for the approval cards alone (ApprovalRequestCard.tsx and
// AdminActionCard.tsx). A new write uses personWriteRefusal.
export function personRefusal(result: Refusal, nothing: 'Nothing was decided.'): string {
  return personReadRefusal(result, nothing);
}

const roleWords: Readonly<Record<Role, string>> = { member: 'a member', operator: 'an operator', owner: 'an owner' };

const roleOf = (person: ServerMemberV1): Role => (person.owner === true ? 'owner' : person.role === 'operator' ? 'operator' : 'member');

export const resetLinkNote = 'Opening it once lets this person choose a new password.';

const purposes: readonly { readonly value: SignInLinkPurpose; readonly label: string; readonly note: string }[] = [
  { value: 'sign_in', label: 'Sign in as them', note: 'Opening it once signs in as this person.' },
  { value: 'reset', label: 'Reset their password', note: resetLinkNote },
  { value: 'enrollment', label: 'Set up their account', note: 'Opening it once lets this person set a password and sign in.' },
];

const clock = (at: string) => timeOf(at);

// The channel choices of the two forms that name a channel, read when one opens.
type Channels = readonly { readonly id: number; readonly name: string }[] | 'failed' | null;

export interface PersonActionsProps {
  readonly who: WhoAmIResponseV1;
  readonly person: ServerMemberV1;
  readonly origin: string;
  // The permissions document's rows, for the voice line; null if not read.
  readonly rows: readonly PermissionRowV1[] | null;
  // Asks for the document again; called when the menu opens with a voice item.
  readonly readRows: () => void;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly button: RefObject<HTMLButtonElement | null>;
  // The community list is read again after a change, and told the line to
  // show (the row may be gone by then).
  readonly onChanged: (done?: string) => void;
  readonly onUnauthorized: () => void;
  // What a disable or a demotion listed as issued to others. The list is kept
  // by the caller, outside this row: a disabled person leaves the directory and
  // the row with it, and the owner's way to end what they issued must stay.
  // Called as a disable or a role change is sent; the function it returns takes
  // the answer's list, and drops it if the viewer's standing, identity or
  // server changed since (a late answer cannot refill a cleared list).
  readonly beginIssued: () => (items: readonly IssuedByOperatorV1[]) => void;
}

export function PersonActions({ who, person, origin, rows, readRows, open, onOpenChange, button, onChanged, onUnauthorized, beginIssued }: PersonActionsProps) {
  // Preview as member is offered where the page can show one (not the desktop).
  const startPreview = useContext(PreviewEntry);
  const actions = memberActions(who, person).filter((a) => a.id !== 'preview' || startPreview !== null);
  // What the viewer may do now, for the moment a request is sent.
  const allowed = useRef<readonly MemberAction[]>(actions);
  allowed.current = actions;
  const name = person.name;
  const [panel, setPanel] = useState<Panel | null>(null);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line>(null);
  // The one secret just made, until Done.
  const [secret, setSecret] = useState<{ readonly id: MemberActionId; readonly label: string; readonly value: string; readonly note: string } | null>(null);
  const [channels, setChannels] = useState<Channels>(null);
  const sending = useRef(false);
  // The channel an add the server asked to have confirmed was for (issue
  // #3160: joining a private channel on operator standing), or null.
  const [joinAsk, setJoinAsk] = useState<string | null>(null);
  const joinTarget = useRef<string | null>(null);
  const refocusAdd = useRef(false);

  // A question belongs to the panel it was asked in: when the panel changes,
  // it goes.
  useEffect(() => {
    setJoinAsk(null);
  }, [panel?.kind]);

  // After Cancel, focus returns to the form that started the add.
  useEffect(() => {
    if (joinAsk !== null || !refocusAdd.current) return;
    refocusAdd.current = false;
    group.current?.querySelector<HTMLElement>('select, button[type="submit"]')?.focus();
  }, [joinAsk]);

  function addToChannel(channel: string, confirmed: boolean) {
    joinTarget.current = channel;
    setJoinAsk(null);
    send(
      'channel',
      () => (confirmed ? api.addChannelMemberById(channel, person.id, false, true) : api.addChannelMemberById(channel, person.id, false)),
      { nothing: 'Nothing was sent.', unsure: `${name} was added to ${channel}` },
      (result) => (result.added ? `${name} is in ${channel}.` : `${name} is already in that channel. Nothing changed.`),
    );
  }
  const live = useRef(true);
  const group = useRef<HTMLDivElement>(null);
  const channelReads = useRef(0);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const panelId = panel === null ? null : panelAction(panel);
  const stillAllowed = panelId === null || actions.some((a) => a.id === panelId);
  // A grant that goes while a form or a question is open takes it away, and a
  // secret already made with it.
  useEffect(() => {
    if (!stillAllowed) {
      setPanel(null);
      setSecret(null);
      setLine({ text: 'You can no longer do that. Nothing was sent.', refused: true });
    }
  }, [stillAllowed]);
  const secretAllowed = secret === null || actions.some((a) => a.id === secret.id);
  useEffect(() => {
    if (!secretAllowed) setSecret(null);
  }, [secretAllowed]);

  // The panel takes focus: Cancel on a question, the first field of a form.
  useEffect(() => {
    if (panel === null) return;
    group.current?.querySelector<HTMLElement>(panel.kind === 'ask' || panel.kind === 'brake' ? 'button.cancel' : 'input, select')?.focus();
  }, [panel?.kind, panel?.kind === 'ask' || panel?.kind === 'brake' ? panel.id : null]);

  // A brake's question shows its dry run; Yes waits for the answer. One
  // answer for an earlier question is dropped.
  const [brake, setBrake] = useState<BrakePreview | null>(null);
  const brakeKey = panel?.kind === 'brake' ? `${panel.id}:${String(panel.to)}` : null;
  useEffect(() => {
    if (panel?.kind !== 'brake') {
      setBrake(null);
      return;
    }
    const { id, to } = panel;
    let current = true;
    setBrake('checking');
    void (id === 'voice' ? api.dryRunVoicePermission(person.id, to) : api.dryRunInvitePermission(person.id, to)).then((result) => {
      if (!current) return;
      if (result.ok) setBrake({ result: result.value });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setBrake({ refused: personReadRefusal(result, brakeWords(id, to, person.name).nothing) });
    });
    return () => {
      current = false;
    };
  }, [brakeKey, person.id]);

  // The channels the forms choose from are read when one opens.
  const wantsChannels = panel?.kind === 'channel' || panel?.kind === 'hook';
  useEffect(() => {
    if (!wantsChannels) return;
    const mine = ++channelReads.current;
    setChannels(null);
    // Every channel for a holder of manage_channels, who may list them all;
    // otherwise the viewer's own, the only ones they can bind a hook in.
    const read = canDo(who, 'manage_channels') ? api.channelDirectoryAll() : api.listChannels();
    void read.then((result) => {
      if (mine !== channelReads.current || !live.current) return;
      if (!result.ok && result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      setChannels(result.ok ? result.value : 'failed');
    });
  }, [wantsChannels]);

  const hasVoice = actions.some((a) => a.id === 'voice');
  const latestRead = useRef(readRows);
  latestRead.current = readRows;
  useEffect(() => {
    if (open && hasVoice) latestRead.current();
  }, [open, hasVoice]);

  const close = () => {
    setPanel(null);
    button.current?.focus();
  };

  // send makes one write, once, and says how it went. `done` is the line for
  // success; `then` gets the value the server answered with. After a lost
  // answer the list is read again, and `words.after` says what may exist now.
  function send<T>(id: MemberActionId, write: () => Promise<api.InviteResult<T>>, words: Words, done: (value: T) => string, lost?: string, then?: (value: T) => void, deliver?: (value: T) => void) {
    if (sending.current) return;
    if (!allowed.current.some((a) => a.id === id)) {
      setPanel(null);
      setLine({ text: 'You can no longer do that. Nothing was sent.', refused: true });
      return;
    }
    sending.current = true;
    setBusy(true);
    setLine(null);
    void write().then((result) => {
      sending.current = false;
      if (!result.ok && result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      const unanswered = !result.ok && lostAnswer(result);
      const failed = result.ok ? '' : [personWriteRefusal(result, words.nothing, words.unsure), ...(unanswered && words.after !== undefined ? [words.after] : [])].join(' ');
      // A result for the caller is delivered whether or not this row is still
      // here: the directory can drop a disabled person before the answer lands.
      if (result.ok) deliver?.(result.value);
      // The row is gone (the grant went, or Settings closed): the answer
      // changes nothing here, and the list may follow.
      if (!live.current) {
        if (result.ok) onChanged(lost);
        else if (unanswered) onChanged(failed);
        return;
      }
      setBusy(false);
      if (result.ok) {
        setPanel(null);
        const text = done(result.value);
        setLine(null);
        then?.(result.value);
        // Focus goes back to the row's ⋯ button; if the row goes with the next
        // read, the list's status line takes it (Members.tsx).
        button.current?.focus();
        onChanged(text);
        return;
      }
      if (id === 'channel' && result.failure !== 'network' && result.code === api.operatorJoinNeedsConfirmation && joinTarget.current !== null) {
        setJoinAsk(joinTarget.current);
        return;
      }
      setLine({ text: failed, refused: true });
      // A removal that worked takes the row, and this line, with it: the
      // list's own line says it too.
      if (unanswered) onChanged(id === 'remove' ? failed : undefined);
      else if (result.code === 'principal_not_found' || result.code === 'last_operator') onChanged();
    });
  }

  // How a person ends a link or a credential whose answer was lost: signing
  // them out everywhere ends both.
  const signOut = actions.some((a) => a.id === 'signout');
  const closeBy = signOut ? 'To close it, use “Sign out everywhere…” in their ⋯ menu.' : 'To close it, ask someone who may manage members to sign them out everywhere.';
  const revokeBy = signOut ? 'To revoke it, use “Sign out everywhere…” in their ⋯ menu.' : 'To revoke it, ask someone who may manage members to sign them out everywhere.';

  const voiceOff = voiceRoleOff(person, rows);
  const items: MenuItem[] = actions.map((action) => {
    const item: MenuItem = { key: action.id, label: action.label, disabled: busy, onSelect: () => undefined };
    switch (action.id) {
      case 'preview':
        return {
          ...item,
          onSelect: () => {
            startPreview?.start(person);
          },
          ...(startPreview?.blocked == null ? {} : { disabled: true, reason: startPreview.blocked }),
        };
      case 'voice': {
        if (voiceOff) return { ...item, disabled: true, reason: voiceOffLine(person) };
        const to = person.voice_allowed === false;
        return {
          ...item,
          onSelect: () => {
            setLine(null);
            setSecret(null);
            setPanel({ kind: 'brake', id: 'voice', to });
          },
        };
      }
      case 'invites': {
        const to = person.may_invite === false;
        return {
          ...item,
          onSelect: () => {
            setLine(null);
            setSecret(null);
            setPanel({ kind: 'brake', id: 'invites', to });
          },
        };
      }
      case 'enable':
        return {
          ...item,
          onSelect: () => {
            send('enable', () => api.enablePrincipal(person.id), { nothing: 'Nothing was changed.', unsure: `${name} may sign in again` }, () => `${name} may sign in.`);
          },
        };
      default: {
        const next = panelFor[action.id];
        return {
          ...item,
          onSelect: () => {
            setLine(null);
            setSecret(null);
            if (next !== undefined) setPanel(next);
          },
        };
      }
    }
  });

  function leave(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
    event.preventDefault();
    event.stopPropagation();
    close();
  }

  return (
    <>
      {items.length === 0 ? null : <ActionsMenu label={`Actions for ${name}`} items={items} open={open} onOpenChange={onOpenChange} button={button} />}
      {panel === null ? null : (
        <div ref={group} className="person-panel" onKeyDown={leave}>
          {panel.kind === 'ask' ? (
            <Ask
              id={panel.id}
              name={name}
              busy={busy}
              onYes={() => {
                if (panel.id === 'signout') send('signout', () => api.signOutPrincipalEverywhere(person.id), { nothing: 'Nobody was signed out.', unsure: `${name} was signed out` }, () => `${name} is signed out everywhere.`);
                else if (panel.id === 'disable') {
                  const settle = beginIssued();
                  send('disable', () => api.disablePrincipal(person.id), { nothing: 'Nothing was changed.', unsure: `${name} was disabled` }, () => `${name} is disabled and signed out.`, undefined, undefined, (r) => {
                    settle(r.issued_to_others ?? []);
                  });
                }
                else send('remove', () => api.hidePrincipal(person.id), { nothing: 'Nobody was removed.', unsure: `${name} was removed` }, () => `${name} is removed from the server.`);
              }}
              onCancel={close}
            />
          ) : null}
          {panel.kind === 'brake' ? (
            <BrakeAsk
              words={brakeWords(panel.id, panel.to, name)}
              preview={brake}
              busy={busy}
              onYes={() => {
                const to = panel.to;
                if (panel.id === 'voice') {
                  send('voice', () => api.setVoicePermission(person.id, to), { nothing: 'Voice was not changed.', unsure: 'voice was changed' }, (v) => `Voice is ${v.voice_allowed ? 'on' : 'off'} for ${name}.`);
                } else {
                  send('invites', () => api.setInvitePermission(person.id, to), { nothing: 'Member links were not changed.', unsure: 'member links were changed' }, () => `${name} ${to ? 'may make' : 'may no longer make'} member links.`);
                }
              }}
              onCancel={close}
            />
          ) : null}
          {panel.kind === 'role' ? (
            <RoleForm
              name={name}
              current={roleOf(person)}
              busy={busy}
              onCancel={close}
              onSubmit={(to) => {
                const settle = beginIssued();
                send(
                  'role',
                  () => api.setRole(person.id, to === 'member' ? { role: 'member' } : { role: 'operator', owner: to === 'owner' }),
                  { nothing: 'The role was not changed.', unsure: 'the role was changed' },
                  (r) => {
                    const ended = r.credentials_revoked + r.hooks_revoked;
                    return `${name} is now ${roleWords[to]}.${ended > 0 ? ` ${String(r.credentials_revoked)} sign-ins and ${String(r.hooks_revoked)} hooks ended.` : ''}`;
                  },
                  undefined,
                  undefined,
                  (r) => {
                    settle(r.issued_to_others ?? []);
                  },
                );
              }}
            />
          ) : null}
          {panel.kind === 'link' ? (
            <LinkForm
              name={name}
              busy={busy}
              onCancel={close}
              onSubmit={(purpose) => {
                send(
                  'link',
                  () => api.makeLinkFor(person.id, purpose),
                  { nothing: 'No link was made.', unsure: 'a link was made', after: `A link that signs in as ${name} may exist now, and it cannot be shown again. ${closeBy}` },
                  (made) => `Link made. It works once, until ${clock(made.expiresAt)}.`,
                  `A link for ${name} was made but could not be shown. It works once and runs out on its own.`,
                  (made) => {
                    setSecret({
                      id: 'link',
                      label: `Link that signs in as ${name}`,
                      value: deviceLink(origin, made.secret),
                      note: purposes.find((p) => p.value === purpose)?.note ?? '',
                    });
                  },
                );
              }}
            />
          ) : null}
          {panel.kind === 'credential' ? (
            <LabelForm
              heading={`Make a credential that acts as ${name}`}
              note={`Anyone holding it acts as ${name} until it is revoked.`}
              submit="Make credential"
              required
              busy={busy}
              onCancel={close}
              onSubmit={(label) => {
                send(
                  'credential',
                  () => api.issueCredentialFor(person.id, label),
                  { nothing: 'No credential was made.', unsure: 'a credential was made', after: `A credential that acts as ${name} may exist now, and its secret cannot be shown again. ${revokeBy}` },
                  () => 'Credential made.',
                  `A credential for ${name} was made but could not be shown; revoke it under Sign-ins.`,
                  (made) => {
                    setSecret({ id: 'credential', label: `Credential that acts as ${name}`, value: made.secret, note: '' });
                  },
                );
              }}
            />
          ) : null}
          {panel.kind === 'hook' ? (
            <LabelForm
              heading={`Make a hook that posts as ${name}`}
              note={`Anything sent to it appears in the channel as ${name}.`}
              submit="Make hook"
              channels={channels}
              busy={busy}
              onCancel={close}
              onSubmit={(label, channel) => {
                send(
                  'hook',
                  () => api.bindHookFor(channel, person.id, label),
                  { nothing: 'No hook was made.', unsure: 'a hook was made', after: `A hook that posts as ${name} may exist now, and its token cannot be shown again.` },
                  () => 'Hook made.',
                  `A hook for ${name} was made but could not be shown; revoke it in the permissions list.`,
                  (made) => {
                    setSecret({ id: 'hook', label: `Hook that posts as ${name}`, value: made.secret, note: '' });
                  },
                );
              }}
            />
          ) : null}
          {panel.kind === 'channel' && joinAsk !== null ? (
            <OperatorJoinConfirm
              channel={joinAsk}
              busy={busy}
              onConfirm={() => {
                addToChannel(joinAsk, true);
              }}
              onCancel={() => {
                refocusAdd.current = true;
                setJoinAsk(null);
              }}
            />
          ) : null}
          {panel.kind === 'channel' && joinAsk === null ? (
            <ChannelForm
              name={name}
              channels={channels}
              busy={busy}
              onCancel={close}
              onSubmit={(channel) => {
                // The server's add-if-absent form: someone already in the channel is
                // left as they were, so their right to decide approvals is never
                // changed. A new member does not decide approvals.
                addToChannel(channel, false);
              }}
            />
          ) : null}
        </div>
      )}
      <AIAdminCard who={who} person={person} onChanged={onChanged} onUnauthorized={onUnauthorized} />
      {secret === null ? null : (
        <SecretPanel
          label={secret.label}
          value={secret.value}
          note={secret.note}
          onDone={() => {
            setSecret(null);
            button.current?.focus();
          }}
        />
      )}
      {items.length === 0 && line === null ? null : (
        <p role="status" className={`member-line${line?.refused === true ? ' notice' : ''}`}>
          {line?.text ?? ''}
        </p>
      )}
    </>
  );
}

// BrakeAsk is a brake's question with its dry run's answer in plain words;
// Yes is offered once that answer is on the page.
function BrakeAsk({ words, preview, busy, onYes, onCancel }: { readonly words: ReturnType<typeof brakeWords>; readonly preview: BrakePreview | null; readonly busy: boolean; readonly onYes: () => void; readonly onCancel: () => void }) {
  const answered = preview !== null && preview !== 'checking' && 'result' in preview ? preview.result : null;
  const lines = answered === null ? [] : consequenceLines(answered.consequences);
  return (
    <div role="group" aria-label={words.text} className="signout-confirm brake-confirm">
      <p>{words.text}</p>
      <section className="consequences" aria-label="What this changes" aria-live="polite">
        {preview === null || preview === 'checking' ? <p className="hint">Checking what this changes…</p> : null}
        {preview !== null && preview !== 'checking' && 'refused' in preview ? <p className="notice">{preview.refused}</p> : null}
        {answered === null ? null : (
          <ul>
            {!answered.changed ? <li>It is already so: nothing changes.</li> : null}
            {lines.map((l) => (
              <li key={l}>{l}</li>
            ))}
            {answered.changed && lines.length === 0 ? <li>Nothing else changes.</li> : null}
          </ul>
        )}
      </section>
      <div className="actions">
        <button type="button" className={words.yes.includes('off') || words.yes.includes('stop') ? 'danger' : undefined} disabled={answered === null} {...busyButton(busy)} onClick={onYes}>
          {words.yes}
        </button>
        <button type="button" className="cancel" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

const questions: Readonly<Record<'signout' | 'disable' | 'remove', (name: string) => { readonly text: string; readonly yes: string }>> = {
  signout: (name) => ({ text: `Sign ${name} out everywhere? Every browser and app they use is signed out.`, yes: 'Yes, sign out' }),
  disable: (name) => ({ text: `Disable ${name}? They are signed out and cannot sign in until you enable them.`, yes: 'Yes, disable' }),
  remove: (name) => ({ text: `Remove ${name} from the server? They are signed out, leave every list and cannot use the server.`, yes: 'Yes, remove' }),
};

function Ask({ id, name, busy, onYes, onCancel }: { readonly id: 'signout' | 'disable' | 'remove'; readonly name: string; readonly busy: boolean; readonly onYes: () => void; readonly onCancel: () => void }) {
  const question = useId();
  const words = questions[id](name);
  return (
    <div role="group" aria-labelledby={question} className="member-confirm">
      <p id={question}>{words.text}</p>
      <div className="actions">
        <button type="button" {...busyButton(busy)} onClick={onYes}>
          {words.yes}
        </button>
        <button type="button" className="cancel" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

function RoleForm({ name, current, busy, onCancel, onSubmit }: { readonly name: string; readonly current: Role; readonly busy: boolean; readonly onCancel: () => void; readonly onSubmit: (to: Role) => void }) {
  const id = useId();
  const [to, setTo] = useState<Role>(current);
  return (
    <form
      aria-label={`Change ${name}'s role`}
      className="person-form"
      onSubmit={(event: SyntheticEvent) => {
        event.preventDefault();
        if (to !== current) onSubmit(to);
      }}
    >
      <fieldset>
        <legend>{`${name}'s role`}</legend>
        {(['member', 'operator', 'owner'] as const).map((role) => (
          <label key={role} className="choice">
            <input
              type="radio"
              name={id}
              value={role}
              checked={to === role}
              onChange={() => {
                setTo(role);
              }}
            />
            {role === 'member' ? 'Member' : role === 'operator' ? 'Operator' : 'Owner'}
          </label>
        ))}
      </fieldset>
      {to === 'owner' ? <p className="notice">An owner holds every permission, is never braked, and only another owner can change or remove them.</p> : null}
      <p className="hint">A new role ends their sign-ins and hooks, and closes the links they made. They sign in again.</p>
      <div className="actions">
        <button type="submit" disabled={to === current} {...busyButton(busy)}>
          {to === 'owner' ? 'Make an owner, who holds every permission' : `Make ${roleWords[to]}`}
        </button>
        <button type="button" className="cancel" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

export function LinkForm({ name, busy, resetOnly = false, onCancel, onSubmit }: { readonly name: string; readonly busy: boolean; readonly resetOnly?: boolean; readonly onCancel: () => void; readonly onSubmit: (purpose: SignInLinkPurpose) => void }) {
  const id = useId();
  const [purpose, setPurpose] = useState<SignInLinkPurpose>('reset');
  return (
    <form
      aria-label={resetOnly ? `Issue a reset link for ${name}` : `Make a link that signs in as ${name}`}
      className="person-form"
      onSubmit={(event: SyntheticEvent) => {
        event.preventDefault();
        onSubmit(purpose);
      }}
    >
      {resetOnly ? (
        <p>Verify {name}’s identity outside Conch before issuing the link. Share it directly with them. It works once.</p>
      ) : (
        <>
          <p>{`Make a link that signs in as ${name}. It works once, and it is recorded in the audit log.`}</p>
          <label htmlFor={`${id}-purpose`}>What the link does</label>
          <select
            id={`${id}-purpose`}
            value={purpose}
            onChange={(event) => {
              setPurpose(event.target.value as SignInLinkPurpose);
            }}
          >
            {purposes.map((p) => (
              <option key={p.value} value={p.value}>
                {p.label}
              </option>
            ))}
          </select>
        </>
      )}
      <div className="actions">
        <button type="submit" {...busyButton(busy)}>
          Make link
        </button>
        <button type="button" className="cancel" disabled={resetOnly && busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

// LabelForm is the form of a credential (a label) and of a hook (a label and a
// channel, which it has when `channels` is given).
function LabelForm({
  heading,
  note,
  submit,
  required = false,
  channels,
  busy,
  onCancel,
  onSubmit,
}: {
  readonly heading: string;
  readonly note: string;
  readonly submit: string;
  readonly required?: boolean;
  readonly channels?: Channels;
  readonly busy: boolean;
  readonly onCancel: () => void;
  readonly onSubmit: (label: string, channel: string) => void;
}) {
  const id = useId();
  const [label, setLabel] = useState('');
  const [channel, setChannel] = useState('');
  const picking = channels !== undefined;
  const ready = (!required || label.trim() !== '') && (!picking || channel !== '');
  return (
    <form
      aria-label={heading}
      className="person-form"
      onSubmit={(event: SyntheticEvent) => {
        event.preventDefault();
        if (ready) onSubmit(label.trim(), channel);
      }}
    >
      <p>{heading}</p>
      <p className="hint">{note}</p>
      {picking ? <ChannelSelect id={`${id}-channel`} label="Channel" channels={channels} value={channel} onChange={setChannel} /> : null}
      <label htmlFor={`${id}-label`}>{required ? 'Name for it' : 'Name for it (optional)'}</label>
      <input
        id={`${id}-label`}
        type="text"
        value={label}
        maxLength={100}
        autoComplete="off"
        onChange={(event) => {
          setLabel(event.target.value);
        }}
      />
      <div className="actions">
        <button type="submit" disabled={!ready} {...busyButton(busy)}>
          {submit}
        </button>
        <button type="button" className="cancel" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

function ChannelForm({ name, channels, busy, onCancel, onSubmit }: { readonly name: string; readonly channels: Channels; readonly busy: boolean; readonly onCancel: () => void; readonly onSubmit: (channel: string) => void }) {
  const id = useId();
  const [channel, setChannel] = useState('');
  return (
    <form
      aria-label={`Add ${name} to a channel`}
      className="person-form"
      onSubmit={(event: SyntheticEvent) => {
        event.preventDefault();
        if (channel !== '') onSubmit(channel);
      }}
    >
      <ChannelSelect id={`${id}-channel`} label={`Add ${name} to`} channels={channels} value={channel} onChange={setChannel} />
      <div className="actions">
        <button type="submit" disabled={channel === ''} {...busyButton(busy)}>
          Add to channel
        </button>
        <button type="button" className="cancel" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

function ChannelSelect({ id, label, channels, value, onChange }: { readonly id: string; readonly label: string; readonly channels: Channels; readonly value: string; readonly onChange: (name: string) => void }) {
  return (
    <>
      <label htmlFor={id}>{label}</label>
      <select
        id={id}
        value={value}
        disabled={channels === null || channels === 'failed'}
        onChange={(event) => {
          onChange(event.target.value);
        }}
      >
        <option value="">{channels === null ? 'Reading the channels…' : 'Choose a channel'}</option>
        {channels === null || channels === 'failed'
          ? null
          : channels.map((c) => (
              <option key={c.id} value={c.name}>
                {c.name}
              </option>
            ))}
      </select>
      {channels === 'failed' ? <p className="notice">The channels could not be read.</p> : null}
    </>
  );
}
