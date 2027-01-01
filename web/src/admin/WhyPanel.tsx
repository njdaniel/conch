// Who can, and why (Permissions V2 B7a, issue #3255; 03-design.md §7 items 5
// and 8): the console's panel where an operator picks a person or an agent, an
// action and, for a channel act, a channel, and reads the server's yes or no
// with the chain behind it; and the "Why?" a person asks about one of their own
// denied items. Both read GET /v1/permissions/why, which audits every answer,
// so it is asked only when the person presses a button, never on render.
//
// The answer is the server's: nothing here decides who may do what. The page
// offers the person picker only to a holder of manage_members and
// manage_channels, the route's rule for asking about others; the server checks
// it again. Refusals are shown by code in the page's own words.
import { useContext, useEffect, useId, useRef, useState } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { SettingsOpen } from '../joiningSettings';
import type { ChannelV0 } from '../schema/channel';
import type { PermissionWhyAction, PermissionWhyResponseV1 } from '../schema/generated';
import type { Permission } from '../schema/permission';
import type { ServerMemberV1, WhoAmIResponseV1 } from '../schema/principal';
import { canDo } from './permissions';
import { actionName, channelActions, ownActionName, channelLabel, isChannelAct, linkLabel, linkWords, serverActions, whyRefusal, type WhySubject } from './why';

// An ask's state: nothing asked yet, waiting, the answer, or a refusal line.
type Asked = { readonly phase: 'idle' } | { readonly phase: 'asking' } | { readonly phase: 'answered'; readonly answer: PermissionWhyResponseV1 } | { readonly phase: 'refused'; readonly line: string };

// useAsk sends one ask at a time; an answer to an ask since replaced or reset
// is dropped.
function useAsk(onUnauthorized: () => void): { readonly asked: Asked; readonly ask: (action: PermissionWhyAction, principal?: number, channel?: number) => void; readonly reset: () => void } {
  const [asked, setAsked] = useState<Asked>({ phase: 'idle' });
  const n = useRef(0);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  useEffect(
    () => () => {
      n.current++;
    },
    [],
  );
  return {
    asked,
    ask: (action, principal, channel) => {
      const mine = ++n.current;
      setAsked({ phase: 'asking' });
      void api.permissionWhy(action, principal, channel).then((result) => {
        if (mine !== n.current) return;
        if (result.ok) setAsked({ phase: 'answered', answer: result.value });
        else if (result.failure === 'unauthorized') unauthorized.current();
        else setAsked({ phase: 'refused', line: whyRefusal(result) });
      });
    },
    reset: () => {
      n.current++;
      setAsked({ phase: 'idle' });
    },
  };
}

// WhyChain is an answer: Yes or No, then one line per link of the chain in
// the page's words, each with the server's own sentence under it as text.
export function WhyChain({ answer, subject, question }: { readonly answer: PermissionWhyResponseV1; readonly subject: WhySubject; readonly question: string }) {
  return (
    <div className="why-answer" role="group" aria-label="Answer">
      <p className={answer.allowed ? 'why-verdict yes' : 'why-verdict no'}>
        <strong>{answer.allowed ? 'Yes' : 'No'}</strong>
        {` · ${question}`}
      </p>
      <ol className="why-chain" aria-label="Why">
        {answer.chain.map((link, i) => {
          const words = linkWords(link, answer.action, subject);
          return (
            <li key={i} className={link.holds ? 'holds' : 'fails'}>
              <span className="why-mark">{link.holds ? 'Holds' : 'Fails'}</span>{' '}
              <span>
                {linkLabel(link.kind)}: {words ?? link.detail}
              </span>
              {words === null || link.detail === '' ? null : <span className="hint why-detail">{link.detail}</span>}
            </li>
          );
        })}
      </ol>
    </div>
  );
}

// Who is asked about: the caller, or someone from the directory.
const youValue = 'you';

// WhoCanPanel is the console's "Who can, and why".
export function WhoCanPanel({ who, channels, onUnauthorized }: { readonly who: WhoAmIResponseV1; readonly channels: readonly ChannelV0[]; readonly onUnauthorized: () => void }) {
  const shown = useContext(SettingsOpen);
  const id = useId();
  const others = canDo(who, 'manage_members') && canDo(who, 'manage_channels');
  const [serverName, setServerName] = useState<string | null>(null);
  const [people, setPeople] = useState<readonly ServerMemberV1[]>([]);
  const [target, setTarget] = useState<string>(youValue);
  const [action, setAction] = useState<PermissionWhyAction>('create_public_channels');
  const [channel, setChannel] = useState<string>('');
  const { asked, ask, reset } = useAsk(onUnauthorized);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;

  // The server's name for the heading, and the people to pick from, read
  // each time Settings opens. Neither read is audited.
  useEffect(() => {
    if (!shown) return;
    let current = true;
    void api.joinSettings().then((result) => {
      if (current && result.ok) setServerName(result.value.server_name);
    });
    if (others) {
      void api.directoryMembers().then((result) => {
        if (!current) return;
        if (result.ok) setPeople(result.value.members.filter((p) => p.id !== who.id && (p.owner !== true || who.owner === true)));
        else if (result.failure === 'unauthorized') unauthorized.current();
      });
    }
    return () => {
      current = false;
    };
  }, [shown, others, who.id, who.owner]);

  const known = new Map(channels.map((c) => [c.id, c.name] as const));
  const needsChannel = isChannelAct(action);
  const picked = target === youValue ? null : (people.find((p) => String(p.id) === target) ?? null);
  const channelId = needsChannel && channel !== '' ? Number(channel) : undefined;
  const ready = !needsChannel || channelId !== undefined;

  const subject: WhySubject = { self: picked === null, agent: picked?.kind === 'agent' };
  const whoWords = picked === null ? 'you' : picked.name;
  const question = (answer: PermissionWhyResponseV1) => {
    const where = answer.channel === undefined ? '' : ` in ${channelLabel(answer.channel, known)}`;
    return `Can ${whoWords} ${picked === null ? ownActionName(answer.action) : actionName(answer.action)}${where}?`;
  };

  return (
    <section className="roles-section why-panel" aria-labelledby={`${id}-title`}>
      <h4 id={`${id}-title`}>Who can do what in {serverName ?? 'this server'}</h4>
      <p className="hint">
        {others
          ? 'Pick a person or an agent and an action. The server answers yes or no and says why. Each answer is recorded in the audit log.'
          : 'You can ask about yourself. Asking about others needs the permissions to manage members and manage channels.'}
      </p>
      <form
        className="why-form"
        aria-label="Who can, and why"
        onSubmit={(e) => {
          e.preventDefault();
          if (!ready || asked.phase === 'asking') return;
          ask(action, picked?.id, channelId);
        }}
      >
        <label>
          Who
          <select
            value={target}
            onChange={(e) => {
              setTarget(e.target.value);
              reset();
            }}
          >
            <option value={youValue}>You</option>
            {others
              ? people.map((p) => (
                  <option key={p.id} value={String(p.id)}>
                    {p.kind === 'agent' ? `${p.name} (agent)` : p.name}
                  </option>
                ))
              : null}
          </select>
        </label>
        <label>
          Action
          <select
            value={action}
            onChange={(e) => {
              setAction(e.target.value);
              reset();
            }}
          >
            <optgroup label="On the server">
              {serverActions.map((a) => (
                <option key={a} value={a}>
                  {actionName(a)}
                </option>
              ))}
            </optgroup>
            <optgroup label="In a channel">
              {channelActions.map((a) => (
                <option key={a} value={a}>
                  {actionName(a)}
                </option>
              ))}
            </optgroup>
          </select>
        </label>
        {needsChannel ? (
          <label>
            Channel
            <select
              value={channel}
              onChange={(e) => {
                setChannel(e.target.value);
                reset();
              }}
            >
              <option value="">Choose a channel</option>
              {channels.map((c) => (
                <option key={c.id} value={String(c.id)}>
                  {`#${c.name}`}
                </option>
              ))}
            </select>
          </label>
        ) : null}
        <button type="submit" disabled={!ready} {...busyButton(asked.phase === 'asking')}>
          {asked.phase === 'asking' ? 'Asking…' : 'Ask'}
        </button>
      </form>
      {asked.phase === 'answered' ? <WhyChain answer={asked.answer} subject={subject} question={question(asked.answer)} /> : null}
      <p role="status" className={asked.phase === 'refused' ? 'notice' : 'hint'}>
        {asked.phase === 'refused' ? asked.line : ''}
      </p>
    </section>
  );
}

// WhyButton is the "Why?" of one of the caller's own denied items: it asks
// about the caller, who needs no permission for that, and shows the chain.
export function WhyButton({ action, label, onUnauthorized }: { readonly action: PermissionWhyAction; readonly label: string; readonly onUnauthorized: () => void }) {
  const { asked, ask, reset } = useAsk(onUnauthorized);
  const open = asked.phase === 'answered' || asked.phase === 'refused';
  return (
    <div className="why-own">
      <button
        type="button"
        className="quiet"
        aria-expanded={open}
        aria-label={`Why can't you ${label}?`}
        {...busyButton(asked.phase === 'asking')}
        onClick={() => {
          if (asked.phase === 'asking') return;
          if (open) reset();
          else ask(action);
        }}
      >
        {open ? 'Hide why' : 'Why?'}
      </button>
      {asked.phase === 'answered' ? <WhyChain answer={asked.answer} subject={{ self: true, agent: false }} question={`Can you ${ownActionName(asked.answer.action)}?`} /> : null}
      {asked.phase === 'refused' ? (
        <p role="status" className="notice">
          {asked.line}
        </p>
      ) : null}
    </div>
  );
}

// The items of a member's own list (ADR-014 O10) that a "Why?" is offered
// for: what the member line speaks of. A brake counts as denied.
const ownItems: readonly Permission[] = ['create_public_channels', 'create_private_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera', 'create_temporary_rooms'];

const voiceHeld: ReadonlySet<string> = new Set(['use_voice', 'share_screen', 'use_camera', 'create_temporary_rooms']);

// deniedOwn is the caller's own denied items, from whoami: a permission not
// held, or held under a brake. Empty where whoami carries no permissions.
export function deniedOwn(who: WhoAmIResponseV1): readonly Permission[] {
  if (who.permissions === undefined) return [];
  return ownItems.filter((p) => !canDo(who, p) || (voiceHeld.has(p) && who.voice_allowed === false) || (p === 'make_member_links' && who.may_invite === false));
}

// OwnWhy lists the caller's own denied items, each with its "Why?". The
// list above it (memberLine) is unchanged.
export function OwnWhy({ who, onUnauthorized }: { readonly who: WhoAmIResponseV1; readonly onUnauthorized: () => void }) {
  const denied = deniedOwn(who);
  if (denied.length === 0) return null;
  return (
    <ul className="why-own-list" aria-label="What you can't do">
      {denied.map((p) => (
        <li key={p}>
          <span>{`You can't ${ownActionName(p)}.`}</span> <WhyButton action={p} label={ownActionName(p)} onUnauthorized={onUnauthorized} />
        </li>
      ))}
    </ul>
  );
}
