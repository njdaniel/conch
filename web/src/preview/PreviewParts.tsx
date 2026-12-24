// What the shell draws for a preview (issue #1517,
// docs/design/permission-preview.md §5, §7.2). Each part reads the preview
// store and nothing else: not the administrator's channels, chat, people or
// mention candidates. Avatar reads use only the hashes in the preview store
// and the signed-in credential. These parts open no sockets, join no voice
// and mark nothing read, and every control is shown, not wired.
import { Avatar } from '../Icons';
import { IdentityMarks } from '../Identity';
import { Composer } from '../Composer';
import { headingId } from '../Conversation';
import { memberName } from '../guestName';
import { memberActions } from '../memberActions';
import type { Target } from '../state/drafts';
import type { Person } from '../useLiveChannel';
import type { ChannelMemberV1 } from '../schema/generated';
import { previewWho, type PreviewStore } from './store';
import { permissionName } from '../admin/permissions';
import { hiddenChannel } from '../admin/why';
import type { PreviewAgentV1, SuspendedGrantV1 } from '../schema/generated';
import { capabilityName, channelPermissionName, controlLines, messagesPlaceholder, readOnlyLine, suspendedReason, voicePreviewNote } from './words';

const noNets: ReadonlyMap<number, string> = new Map();
const noneMonitored: ReadonlySet<number> = new Set();
const nothing = (): void => undefined;
const wholeChannel: Target = { net: null, whisper: null, refusal: null, note: null };

const nameOf = (member: ChannelMemberV1): string => memberName(member) ?? `#${String(member.principal_id)}`;

// The conversation pane: a placeholder for the messages, and the composer
// disabled. Its people are the preview's member list of this channel, for the
// whisper and mention candidates a composer offers.
export function PreviewConversation({ store, channel }: { readonly store: PreviewStore; readonly channel: string | null }) {
  const members = channel === null ? undefined : store.members.get(channel);
  const people = new Map<number, Person>();
  for (const m of members ?? []) people.set(m.principal_id, { name: nameOf(m), kind: m.kind ?? null });
  return (
    <div className="preview-conversation">
      <h2 id={headingId} tabIndex={-1}>
        {channel === null ? 'No channel' : `#${channel}`}
      </h2>
      <p className="preview-placeholder">{messagesPlaceholder}</p>
      {channel === null ? null : (
        <Composer
          channel={channel}
          target={wholeChannel}
          nets={noNets}
          monitored={noneMonitored}
          people={people}
          viewer={store.target.id}
          draft=""
          enabled={false}
          paused={false}
          onDraft={nothing}
          onTarget={nothing}
          onSend={nothing}
          atBottom={nothing}
        />
      )}
      <p role="status" className="hint">
        {readOnlyLine}
      </p>
    </div>
  );
}

// The strip in place of voice: what voice would allow the previewed person
// here, and no way to connect.
export function PreviewVoice({ store, channel }: { readonly store: PreviewStore; readonly channel: string | null }) {
  const voice = controlLines(previewWho(store.target)).find((line) => line.label === 'Voice');
  return (
    <section aria-label="Voice preview" className="preview-voice">
      <h3>Voice</h3>
      <p>{voice === undefined ? '' : channel === null ? voice.reason : `${voice.reason.replace(/ here\.$/, '')} in #${channel}.`}</p>
      <button type="button" disabled>
        Join voice
      </button>
      <p className="hint">{voicePreviewNote}</p>
    </section>
  );
}

// The member panel and the community list as the previewed person sees them:
// one group, no online state.
export function PreviewPanel({ store, channel }: { readonly store: PreviewStore; readonly channel: string | null }) {
  const who = previewWho(store.target);
  const members = channel === null ? undefined : store.members.get(channel);
  return (
    <>
      <section aria-label="Channel members" className="preview-people">
        <h3>{channel === null ? 'Members' : `Members of #${channel}`}</h3>
        {members === undefined || members.length === 0 ? (
          <p className="empty">Nobody to show</p>
        ) : (
          <ul aria-label="Members">
            {members.map((m) => (
              <li key={m.principal_id} className="community-member">
                <Avatar id={m.principal_id} name={nameOf(m)} avatar={m.avatar_sha256} agent={m.kind === 'agent'} />
                <span className="community-name">{nameOf(m)}</span>
                <IdentityMarks {...m} id={m.principal_id} viewer={store.target.id} />
              </li>
            ))}
          </ul>
        )}
      </section>
      <section aria-label="Community members" className="preview-people community-members">
        <h3>Community members</h3>
        {store.directory.scope === 'shared_channels' ? <p className="hint">You see the people you share a channel with</p> : null}
        {store.directory.members.length === 0 ? (
          <p className="empty">Nobody to show</p>
        ) : (
          <ul aria-label="People">
            {store.directory.members.map((person) => {
              const offered = memberActions(who, person);
              return (
                <li key={person.id} className="community-member">
                  <Avatar id={person.id} name={person.name} avatar={person.avatar_sha256} agent={person.kind === 'agent'} />
                  <span className="community-name">{person.name}</span>
                  <IdentityMarks {...person} id={person.id} viewer={store.target.id} />
                  {offered.length === 0 ? null : <span className="hint">{` · ${store.target.name} would be offered: ${offered.map((a) => a.label).join(', ')}`}</span>}
                </li>
              );
            })}
          </ul>
        )}
      </section>
    </>
  );
}

// The controls the previewed person holds, under the channel list: what they
// could do, and a line for each they could not. The channel directory is what
// they would browse.
export function PreviewControls({ store }: { readonly store: PreviewStore }) {
  const who = previewWho(store.target);
  const managed = store.channels.filter((c) => c.manages === true);
  return (
    <>
      {/* An agent's grants come first: they are what decides its view (issue #3255). */}
      {store.target.agent === undefined ? null : <PreviewAgentBlock store={store} agent={store.target.agent} />}
      <section aria-label="Controls" className="preview-controls">
        <h3>What {store.target.name} can do</h3>
        <ul>
          {controlLines(who).map((line) => (
            <li key={line.label}>
              <button type="button" disabled>
                {line.label}
              </button>{' '}
              <span className="hint">{line.available ? line.reason : `Not available: ${line.reason}`}</span>
            </li>
          ))}
          {managed.length === 0 ? null : (
            <li>
              <span className="hint">{`${store.target.name} manages ${managed.map((c) => `#${c.name}`).join(', ')}.`}</span>
            </li>
          )}
        </ul>
      </section>
      <section aria-label="Channel directory" className="preview-controls">
        <h3>Browse channels</h3>
        {store.channelDirectory.length === 0 ? (
          <p className="empty">Nothing to join</p>
        ) : (
          <ul>
            {store.channelDirectory.map((c) => (
              <li key={c.id}>
                {`#${c.name}`} <span className="hint">{`· ${c.visibility}${c.joined ? ' · joined' : ''}`}</span>
              </li>
            ))}
          </ul>
        )}
      </section>
    </>
  );
}

// The agent block of an agent's preview (issue #3255, 03-design.md §5.6,
// D-B7-5): its capabilities, its channel grants, its brakes, its sponsor and
// the grants its sponsor's ceiling suspends, with the reasons in words. Every
// value is the server's answer; a channel is named from the preview store
// alone, and a grant in a channel the administrator can't see is only counted.
export function PreviewAgentBlock({ store, agent }: { readonly store: PreviewStore; readonly agent: PreviewAgentV1 }) {
  const names = new Map<number, string>();
  for (const c of store.channelDirectory) names.set(c.id, c.name);
  for (const c of store.channels) names.set(c.id, c.name);
  const channelOf = (id: number): string => {
    const name = names.get(id);
    return name === undefined ? "a channel it isn't in" : `#${name}`;
  };
  const suspendedWhat = (g: SuspendedGrantV1): string => {
    const parts: string[] = [];
    if (g.capability !== undefined) parts.push(capabilityName(g.capability));
    if (g.permission !== undefined) parts.push(permissionName(g.permission));
    if (g.channel_permission !== undefined) parts.push(channelPermissionName(g.channel_permission));
    const what = parts.length === 0 ? 'a grant' : parts.join(', ');
    return g.channel_id === undefined ? what : `${what} in ${channelOf(g.channel_id)}`;
  };
  const suspended = agent.suspended ?? [];
  return (
    <section aria-label="Agent grants" className="preview-controls preview-agent">
      <h3>What {store.target.name} is granted</h3>
      {agent.manifest ? null : <p className="hint">It has no manifest, so its manifest grants nothing.</p>}
      <dl>
        <dt>Capabilities</dt>
        <dd>{agent.capabilities.length === 0 ? 'None' : agent.capabilities.map(capabilityName).join(', ')}</dd>
        <dt>Channel grants</dt>
        <dd>
          {agent.channel_grants.length === 0 && agent.hidden_channel_grants === 0 ? (
            'None'
          ) : (
            <ul aria-label="Channel grants">
              {agent.channel_grants.map((g) => (
                <li key={g.channel_id}>{`${channelOf(g.channel_id)}: ${g.permissions.length === 0 ? 'nothing' : g.permissions.map(channelPermissionName).join(', ')}`}</li>
              ))}
              {agent.hidden_channel_grants === 0 ? null : <li>{`${String(agent.hidden_channel_grants)} in ${agent.hidden_channel_grants === 1 ? hiddenChannel : "channels you can't see"}`}</li>}
            </ul>
          )}
        </dd>
        {agent.permissions.length === 0 ? null : (
          <>
            <dt>Administrator permissions</dt>
            <dd>{agent.permissions.map(permissionName).join(', ')}</dd>
          </>
        )}
        <dt>Brakes</dt>
        <dd>{agent.brakes.voice_allowed ? 'Voice is on' : 'Voice was turned off for this agent'}</dd>
        <dt>Sponsor</dt>
        <dd>{agent.sponsor === undefined ? 'No sponsor' : agent.sponsor.name}</dd>
        <dt>Suspended grants</dt>
        <dd>
          {suspended.length === 0 ? (
            'None'
          ) : (
            <ul aria-label="Suspended grants">
              {suspended.map((g, i) => (
                <li key={i}>{`${suspendedWhat(g)}: suspended, because ${suspendedReason(g.reason)}`}</li>
              ))}
            </ul>
          )}
        </dd>
      </dl>
    </section>
  );
}
