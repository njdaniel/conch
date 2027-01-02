import { useRemovedFocus } from './pageModal';
import { useContext, useRef, useState } from 'react';
import { DesktopOS } from './platform/os';
import { soundNames, sounds, useSoundPreferences, setSoundPreferences, type Sound } from './sounds';
import { platform } from './platform';
import { peerName } from './dm/model';
import type { DMConversationV1 } from './schema/generated';
import type { ChannelV0 } from './schema/channel';
import type { BrowserPermission, ChannelSettingsFailure, NotificationPolicy } from './useNotifications';
import type { ChannelNotificationsV1 } from './schema/generated';
import { levelWords, muteLine } from './ChannelNotificationMenu';
import type { PushFailure, PushState } from './usePush';
import { busyButton } from './busyButton';

// What the chosen policy does, in words (F20).
const policyLine: Record<NotificationPolicy, string> = {
  off: 'Notifications are off.',
  mentions: 'You’re alerted when someone writes your name.',
  all: 'You’re alerted for every new message.',
};

// What each failed step of turning background push on says (issue #1826).
const pushFailureLine: Record<PushFailure, string> = {
  permission: 'Notifications were not allowed, so nothing was turned on.',
  subscribe: 'Your browser could not subscribe to push notifications, so nothing was turned on.',
  register: 'The server did not accept this browser, so nothing was turned on.',
  preferences: 'Your notification settings could not be saved to the server, so nothing was turned on.',
  save: 'This browser could not keep its push setting, so nothing was turned on.',
  end: 'It could not be turned off just now. Try again.',
  mirror: 'Your latest notification settings could not be saved to the server yet; it still uses the earlier ones.',
};

// "Notify me when Conch is closed": the section the push state allows, or
// nothing at all when the server offers it to this person never.
function BackgroundPush({ push, policy }: { readonly push: PushSettings; readonly policy: NotificationPolicy }) {
  const windows = useContext(DesktopOS) === 'win32';
  const { state, failure } = push;
  if (state.kind === 'hidden' || state.kind === 'checking') return null;
  return (
    <div className="background-push">
      <h4>When Conch is closed</h4>
      {state.kind === 'unsupported' ? <p className="hint">{windows ? 'Notifications when Conch is closed are not available in the desktop app.' : 'Notifications when Conch is closed are not available in this browser.'}</p> : null}
      {state.kind === 'session-only' ? <p className="hint">Notifications when Conch is closed need a sign-in that lasts. This sign-in ends {windows ? 'when the desktop app closes' : 'with the tab'}.</p> : null}
      {state.kind === 'not-configured' ? <p className="hint">Notifications when Conch is closed are not turned on at this server.</p> : null}
      {state.kind === 'denied' ? <p className="hint">Notifications are blocked for this site. Allow them in your browser settings to be told when Conch is closed.</p> : null}
      {state.kind === 'off' ? (
        <>
          <button type="button" onClick={push.onEnable}>Notify me when Conch is closed</button>
          <p className="hint">The notice only says there is new activity in Conch. It never shows a message, a channel or a name.</p>
        </>
      ) : null}
      {state.kind === 'working' ? <p className="hint" role="status">Working…</p> : null}
      {state.kind === 'on' ? (
        <>
          <p className="hint">You’ll get a notice that there is new activity when Conch is closed, for the messages the setting above allows.{policy === 'off' ? ' It is off above, so nothing will arrive until you choose Mentions only or All messages.' : ''} While a Conch tab is open you may see it as well as the alerts here.</p>
          {push.mutesCut === true ? <p className="hint">Only your newest 256 muted channels are copied to the server. Older mutes still apply here, but not when Conch is closed.</p> : null}
          <button type="button" onClick={push.onDisable}>Stop notifying me when Conch is closed</button>
        </>
      ) : null}
      {failure === null ? null : <p className="hint" role="alert">{pushFailureLine[failure]}</p>}
    </div>
  );
}

export interface PushSettings {
  readonly state: PushState;
  readonly failure: PushFailure | null;
  // More mutes than the server can hold: the oldest are not copied.
  readonly mutesCut?: boolean;
  readonly onEnable: () => void;
  readonly onDisable: () => void;
}

// Each channel's own settings (issue #1831), as Settings lists them: the
// channels whose level or mute is not the default, each with Clear.
export interface ChannelOverrides {
  readonly settings: ReadonlyMap<number, ChannelNotificationsV1>;
  readonly loaded: boolean;
  readonly onClear: (channel: number) => Promise<ChannelSettingsFailure | null>;
}

const levelName = new Map(levelWords);

// The same failures as in the channel's Notifications menu.
const clearFailureLine: Record<ChannelSettingsFailure, string> = {
  network: 'The server could not be reached. Nothing changed.',
  unauthorized: 'You are signed out. Nothing changed.',
  refused: 'The server did not accept that. Nothing changed.',
  limit: 'You have notification settings on too many channels. Clear some in Settings first.',
  rate_limited: 'Too many changes at once. Wait a moment and try again.',
};

function ChannelOverrideRow({ channel, settings, onClear }: {
  readonly channel: ChannelV0;
  readonly settings: ChannelNotificationsV1;
  readonly onClear: ChannelOverrides['onClear'];
}) {
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<ChannelSettingsFailure | null>(null);
  const clearing = useRef(false);
  const parts = [settings.level === 'default' ? null : levelName.get(settings.level) ?? settings.level, muteLine(settings, false)].filter((x) => x !== null);

  function clear() {
    if (clearing.current) return;
    clearing.current = true;
    setBusy(true);
    setFailure(null);
    void onClear(channel.id).then((result) => {
      clearing.current = false;
      setBusy(false);
      setFailure(result);
    });
  }

  return (
    <li>
      <span>#{channel.name}: {parts.join(', ')}</span>
      <button type="button" aria-label={`Clear the notification setting of #${channel.name}`} {...busyButton(busy)} onClick={clear}>
        Clear
      </button>
      {failure === null ? null : <p className="hint" role="alert">{clearFailureLine[failure]}</p>}
    </li>
  );
}

function ChannelOverrideList({ channels, overrides }: { readonly channels: readonly ChannelV0[]; readonly overrides: ChannelOverrides }) {
  const summary = useRef<HTMLElement>(null);
  const restore = useRemovedFocus(() => summary.current?.focus());
  const listed = channels.filter((channel) => overrides.settings.has(channel.id));
  return (
    <details {...restore}>
      <summary ref={summary}>Channel notification settings</summary>
      {!overrides.loaded ? <p className="hint">Saved channel settings haven’t been read yet.</p> : null}
      {overrides.loaded && listed.length === 0 ? (
        <p className="hint">No channel has its own setting. Choose Notifications… in a channel’s ⋯ menu to give it one.</p>
      ) : null}
      {listed.length > 0 ? (
        <ul className="channel-overrides" aria-label="Channels with their own notification setting">
          {listed.map((channel) => {
            const settings = overrides.settings.get(channel.id);
            return settings === undefined ? null : <ChannelOverrideRow key={channel.id} channel={channel} settings={settings} onClear={overrides.onClear} />;
          })}
        </ul>
      ) : null}
    </details>
  );
}

export function NotificationSettings({ policy, native, permission, supported, channels = [], muted = new Set<number>(), overrides, direct, push, onPolicy, onEnable, onToggleMute }: {
  readonly overrides?: ChannelOverrides;
  readonly push?: PushSettings;
  readonly direct?: {
    readonly conversations: readonly DMConversationV1[];
    readonly muted: ReadonlySet<number>;
    readonly onToggleMute: (conversation: number) => void;
  };
  readonly policy: NotificationPolicy;
  readonly native: boolean;
  readonly permission: BrowserPermission;
  readonly supported: boolean;
  readonly channels?: readonly ChannelV0[];
  readonly muted?: ReadonlySet<number>;
  readonly onPolicy: (policy: NotificationPolicy) => void;
  readonly onEnable: () => void;
  readonly onToggleMute?: (channel: number) => void;
}) {
  const soundPreferences = useSoundPreferences();
  const windows = useContext(DesktopOS) === 'win32';
  const notificationKind = platform.name === 'desktop' ? 'Desktop' : 'Browser';
  return (
    <div className="notification-settings">
      <h3>Notifications</h3>
      <label>
        Message notifications
        <select value={policy} onChange={(event) => {
          onPolicy(event.target.value as NotificationPolicy);
        }}>
          <option value="off">Off</option>
          <option value="mentions">{direct === undefined ? 'Mentions only' : 'Mentions and direct messages'}</option>
          <option value="all">All messages</option>
        </select>
      </label>
      <p className="hint">{policyLine[policy]} Channel mutes hide alerts, not unread badges.</p>
      {channels.length === 0 || onToggleMute === undefined ? null : (
        <details>
          <summary>Channel mutes</summary>
          <fieldset>
            <legend className="hint">Muted channels</legend>
            {channels.map((channel) => (
              <label key={channel.id}>
                <input
                  type="checkbox"
                  checked={muted.has(channel.id)}
                  onChange={() => {
                    onToggleMute(channel.id);
                  }}
                />
                Mute notifications for #{channel.name}
              </label>
            ))}
          </fieldset>
        </details>
      )}
      {overrides === undefined || channels.length === 0 ? null : <ChannelOverrideList channels={channels} overrides={overrides} />}
      {direct === undefined || direct.conversations.length === 0 ? null : (
        <details>
          <summary>Direct message mutes</summary>
          <fieldset>
            <legend className="hint">Mute alerts on this device</legend>
            {direct.conversations.map((conversation) => (
              <label key={conversation.id}>
                <input
                  type="checkbox"
                  checked={direct.muted.has(conversation.id)}
                  onChange={() => { direct.onToggleMute(conversation.id); }}
                />
                Mute notifications from {peerName(conversation)}
              </label>
            ))}
          </fieldset>
        </details>
      )}
      {!supported || permission === 'unsupported' ? <p className="hint">{notificationKind} notifications are not supported. Alerts stay here.</p> : null}
      {permission === 'denied' ? <p className="hint">{notificationKind} permission is denied. Alerts stay here; you can allow it in your browser settings.</p> : null}
      {!native && supported && (permission === 'default' || permission === 'granted') ? <button type="button" onClick={onEnable}>Enable {notificationKind.toLowerCase()} notifications</button> : null}
      {native && permission === 'granted' ? <p className="hint">{notificationKind} notifications are on when {windows ? 'the Conch window is hidden' : 'this tab is in the background'}. Alerts always remain available here.</p> : null}
      {platform.services.sounds === undefined ? null : <fieldset className="sound-settings">
        <legend>Sounds</legend>
        <p className="hint">Optional sounds on the default speakers, after you interact with Conch. Notification policy and channel mutes apply to all sounds.</p>
        {(Object.keys(soundNames) as Sound[]).map((sound) => (
          <label key={sound}>
            <input type="checkbox" checked={soundPreferences[sound]} onChange={(event) => {
              setSoundPreferences({ ...soundPreferences, [sound]: event.target.checked });
              sounds.unlock();
            }} />
            {soundNames[sound]}
          </label>
        ))}
        <div>
          <label>Sound volume
            <input type="range" min="0" max="100" value={Math.round(soundPreferences.volume * 100)} onChange={(event) => {
              setSoundPreferences({ ...soundPreferences, volume: Number(event.target.value) / 100 });
              sounds.unlock();
            }} />
          </label>
        </div>
      </fieldset>}
      {push === undefined ? null : <BackgroundPush push={push} policy={policy} />}
    </div>
  );
}
