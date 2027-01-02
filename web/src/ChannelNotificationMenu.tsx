// A channel's notifications, from its ⋯ menu in the channel list (issue
// #1831): its own level (All, Mentions, None, or Default, which follows the
// global setting) and a mute for 15 minutes, 1, 3, 8 or 24 hours, or until it
// is turned back on. It opens in place under the row, as "Move to group…"
// does, and hands focus back to the ⋯ when it closes. Every choice is sent to
// the server at once; the server decides when a mute ends, by its clock.
//
// Keyboard: the level is a radio group (the arrow keys move and choose); the
// mute lengths are buttons; Escape closes.
import { useEffect, useRef, useState, type KeyboardEvent } from 'react';
import type { ChannelNotificationsV1, NotificationLevel, NotificationMute, NotificationPolicy } from './schema/generated';
import type { ChannelSettingsFailure } from './useNotifications';
import { dateTimeOf, sameLocalDay, timeOf } from './time';

// What each level is called, in the order offered.
export const levelWords: readonly (readonly [NotificationLevel, string])[] = [
  ['default', 'Default'],
  ['all', 'All messages'],
  ['mentions', 'Mentions only'],
  ['off', 'None'],
];

// The mute lengths, in the order offered.
export const muteWords: readonly (readonly [NotificationMute, string])[] = [
  ['15m', 'For 15 minutes'],
  ['1h', 'For 1 hour'],
  ['3h', 'For 3 hours'],
  ['8h', 'For 8 hours'],
  ['24h', 'For 24 hours'],
  ['indefinite', 'Until I turn it back on'],
];

const policyWords: Record<NotificationPolicy, string> = {
  off: 'off',
  mentions: 'mentions only',
  all: 'all messages',
};

const failureWords: Record<ChannelSettingsFailure, string> = {
  network: 'The server could not be reached. Nothing changed.',
  unauthorized: 'You are signed out. Nothing changed.',
  refused: 'The server did not accept that. Nothing changed.',
  limit: 'You have notification settings on too many channels. Clear some in Settings first.',
  rate_limited: 'Too many changes at once. Wait a moment and try again.',
};

// muteEnd says when a mute ends, as a reader would: a time today, or a day
// and a time.
export function muteEnd(until: string, now: Date = new Date()): string {
  return sameLocalDay(now, until) ? timeOf(until) : dateTimeOf(until);
}

// muteLine is the one line that describes a channel's mute, or null when it
// is not muted. legacy is the old "Mute notifications" switch of Settings,
// which has no end.
export function muteLine(settings: ChannelNotificationsV1 | null, legacy: boolean): string | null {
  if (legacy) return 'Muted in Settings';
  if (settings?.muted !== true) return null;
  return settings.muted_until === undefined ? 'Muted until you turn it back on' : `Muted until ${muteEnd(settings.muted_until)}`;
}

export function ChannelNotificationMenu({
  channel,
  settings,
  policy,
  legacyMuted,
  onLevel,
  onMute,
  onClose,
}: {
  readonly channel: string;
  readonly settings: ChannelNotificationsV1 | null;
  // The global policy, which Default follows.
  readonly policy: NotificationPolicy;
  readonly legacyMuted: boolean;
  readonly onLevel: (level: NotificationLevel) => Promise<ChannelSettingsFailure | null>;
  readonly onMute: (mute: NotificationMute) => Promise<ChannelSettingsFailure | null>;
  readonly onClose: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<ChannelSettingsFailure | null>(null);
  // The level chosen and not yet answered: shown checked meanwhile, and
  // dropped for what the server answers (or what was, on a failure).
  const [choice, setChoice] = useState<NotificationLevel | null>(null);
  const first = useRef<HTMLInputElement>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    first.current?.focus();
    return () => {
      live.current = false;
    };
  }, []);

  function send(write: () => Promise<ChannelSettingsFailure | null>) {
    if (busy) return;
    setBusy(true);
    setFailure(null);
    void write().then((result) => {
      if (!live.current) return;
      setBusy(false);
      setChoice(null);
      setFailure(result);
    });
  }

  function escape(event: KeyboardEvent) {
    if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
    event.preventDefault();
    event.stopPropagation();
    onClose();
  }

  const muted = muteLine(settings, legacyMuted);
  return (
    <div className="channel-notifications" role="group" aria-label={`Notifications for ${channel}`} onKeyDown={escape}>
      {settings === null ? <p className="hint">Saved channel settings haven’t been read yet.</p> : null}
      <fieldset disabled={busy}>
        <legend>Notify me about</legend>
        {levelWords.map(([level, words], i) => (
          <label key={level}>
            <input
              ref={i === 0 ? first : undefined}
              type="radio"
              name={`channel-level-${channel}`}
              value={level}
              checked={(choice ?? settings?.level) === level}
              onChange={() => {
                if (busy) return;
                setChoice(level);
                send(() => onLevel(level));
              }}
            />
            {level === 'default' ? `${words} (${policyWords[policy]})` : words}
          </label>
        ))}
      </fieldset>
      <fieldset disabled={busy}>
        <legend>Mute</legend>
        {muted === null ? null : <p className="hint channel-muted-line">{muted}</p>}
        {settings?.muted ? (
          <button
            type="button"
            onClick={() => {
              send(() => onMute('off'));
            }}
          >
            Unmute
          </button>
        ) : null}
        {muteWords.map(([mute, words]) => (
          <button
            key={mute}
            type="button"
            onClick={() => {
              send(() => onMute(mute));
            }}
          >
            {words}
          </button>
        ))}
        {legacyMuted ? <p className="hint">It is muted in Settings too: unmute it there to hear it.</p> : null}
      </fieldset>
      {failure === null ? null : (
        <p className="hint" role="alert">
          {failureWords[failure]}
        </p>
      )}
      {busy ? <p className="hint" role="status">Saving…</p> : null}
      <div className="channel-settings-buttons">
        <button type="button" onClick={onClose}>
          Done
        </button>
      </div>
    </div>
  );
}
