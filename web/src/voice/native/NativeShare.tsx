// Share and watch in the desktop voice strip (issue #1582, D4-05 of #772):
// the screen companion's state (#1581) drives the Share and Stop control,
// the indicator and the notes. Room presence says who is live on the stream
// tiles. The companion publishes the screen, previews other streams and plays
// watched shares, without carrying the person's voice, so Stop leaves mute and
// deafen alone. UX-15 (share: explicit, limits shown first, an unmistakable
// indicator and Stop, a closed source says why), UX-16 (watch: volume and
// full screen are local; stopping keeps voice) and UX-23 (honest words).
//
// Nothing here opens a picker or asks for a device: the click calls the
// client, which asks main for the grant inside that click. The stream tiles
// share the browser's StreamPreview and ShareView, using the companion client.
import { useContext, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { DesktopOS } from '../../platform/os';
import type { VoiceControlShareAudioStreamReason } from '../../schema/generated';
import { Glyph } from '../../Icons';
import { usePhone } from '../../phone';
import type { Person } from '../../useLiveChannel';
import { companionDefaultQuality, companionQualityChoices, companionQuality, shareQualityRefusedNote } from '../connection';
import { cautionFor, estimateWords, resolutionWords, shareResolutionChoices } from '../ShareQualityMenu';
import { qualityLabel, sharers } from '../presence';
import { previewed, previewMode, useDataSaver } from '../previews';
import type { VoicePresence } from '../../schema/voice';
import { SelfShareView, ShareCaptureWarning, ShareReadout, ShareView } from '../ShareView';
import { StreamPreview } from '../StreamPreview';
import { provisionalQuality, qualityLaterNote } from '../share';
import { nameOf, VoiceIconLabel } from '../VoicePanel';
import type { Companion } from './useCompanion';
import type { ShareSoundUi } from './useShareSound';
import {
  indicatorWords,
  noSoundRoute,
  shareDisabledWords,
  shareElsewhereWords,
  shareNote,
  shareUnavailableWords,
  shareSoundMuteLabel,
  shareSoundSelectionWords,
  shareSoundChangeLabel,
  shareSoundSourceLabel,
  shareSoundWords,
  shareWithSoundLabel,
  shareWithoutSoundNote,
  silentShareBefore,
  silentShareWhile,
  soundIndicatorWords,
  allAppsLabel,
} from './words';

// Why Share is not offered now, in words, or null when it is. Share is for
// the channel joined, shown, with the helper connected (UX-15). Main's
// capture-unsupported integration is known before a press and keeps it off
// (#3807). A grant-reported inability still appears after the click, so the
// next click can ask main to check again.
export function shareDisabledReason({ joined, shown, live, captureUnsupported = false }: { readonly joined: string | null; readonly shown: string | null; readonly live: boolean; readonly captureUnsupported?: boolean }): string | null {
  if (joined === null) return shareDisabledWords.notJoined;
  if (shown !== null && shown !== joined) return shareElsewhereWords(joined);
  if (!live) return shareDisabledWords.connecting;
  if (captureUnsupported) return shareUnavailableWords['capture-unsupported'];
  return null;
}

const shareDescription = 'native-share-why';
const cautionId = 'native-share-caution';
const soundWhyId = 'native-share-sound-why';

// ShareSoundToggle is the standing choice for the share's sound, shown before
// the picker and during a share when main offers sound (issue #1854).
// Unchecked is "share without sound", one click. It always shows
// main's choice, the one the next share acts on: a box that read otherwise
// would let the person believe a share is silent that is not. With no route
// (the helper has none, or the server cannot record the consent) it is
// disabled with the reason, and the share goes on silent. Before the picker
// any reason is "no route at this moment" (the helper's last state said
// unavailable, or it has no v3, or the server refused the publisher), so the
// toggle is disabled with it. Once the share is live a failure of the sound
// that was asked for does not disable it: the person may try again, or turn
// it off to withdraw the consent.
export function ShareSoundToggle({ sound }: { readonly sound: ShareSoundUi }) {
  const reason = sound.view.unavailable;
  const blocked = reason !== undefined && (noSoundRoute.has(reason) || !sound.live);
  const on = sound.view.choice === 'system_excluding_call';
  return (
    <label className="share-sound">
      <input
        type="checkbox"
        checked={on}
        disabled={blocked || sound.busy}
        aria-describedby={reason === undefined ? undefined : soundWhyId}
        onChange={(e) => {
          if (blocked || sound.busy) return;
          sound.choose(e.target.checked ? 'system_excluding_call' : 'none');
        }}
      />
      <span className="label">{shareWithSoundLabel}</span>
    </label>
  );
}

// ShareSoundMute is the share-sound mute beside Stop: its own, labelled so, and
// showing what the helper confirmed. Offered only while the helper says the
// sound is on; the microphone's Mute and Deafen are the voice strip's.
export function ShareSoundMute({ sound }: { readonly sound: ShareSoundUi }) {
  const audio = sound.audio;
  if (!sound.live || audio?.state !== 'on') return null;
  const label = shareSoundMuteLabel(audio.muted);
  return (
    <button
      type="button"
      className="voice-icon"
      aria-label={label}
      aria-pressed={audio.muted}
      disabled={sound.busy}
      onClick={() => {
        sound.mute(!audio.muted);
      }}
    >
      <Glyph name={audio.muted ? 'speakerOff' : 'speaker'} />
      <VoiceIconLabel label={label} />
    </button>
  );
}

const streamReasons: Record<VoiceControlShareAudioStreamReason, string> = {
  captured: 'Captured · Eligible playback',
  call_playback: 'Excluded · Call playback',
  conch_client: 'Excluded · Conch process',
  conch_application: 'Excluded · Conch application process',
  conch_name: 'Excluded · Conch application name',
  unknown_owner: 'Excluded · Stream owner is unknown',
  missing_target: 'Excluded · Stream target is unavailable',
  awaiting_application: 'Excluded · Waiting for application metadata',
  wrong_format: 'Excluded · Unsupported audio format',
  stream_ended: 'Excluded · Stream ended',
  format_not_supported: 'Excluded · Audio format not supported',
};

function ShareSoundStreams({ sound }: { readonly sound: ShareSoundUi }) {
  const streams = sound.audio?.streams;
  if (!sound.live || sound.audio?.state !== 'on' || sound.view.choice === 'none' || !streams?.length) return null;
  return (
    <details className="share-stream-diagnostics">
      <summary>What’s being shared</summary>
      <ul>
        {streams.map(({ application, media, reason }, index) => (
          <li key={index}>{`${application || 'Unknown application'} · ${media || 'Unnamed stream'} · ${streamReasons[reason]}`}</li>
        ))}
      </ul>
    </details>
  );
}

// ShareSoundSource says what the live share's sound is (issue #2557;
// linux-share-audio.md §19), from the helper's confirmed word only: "Sound:
// <App>" (the one application the person chose, now or before), "Sound: all
// apps except the call" (the default, #3184), "Sound: none yet" while nothing
// eligible plays, or why nothing is shared. The chooser is open while nothing
// is decided (Nick, 2026-12-06); once something is, Change opens it, to narrow
// the share to one app or widen it again.
// Change itself sends nothing; the chooser closes after a choice, or with
// Escape. It lists all apps but the call, first, so that an app
// button vanishing as its app stops playing never moves it under the pointer
// (#2561), then the applications the helper says are playing. Nothing is ever
// chosen for the person here. Each choice is a button, so the click or the
// Enter or Space that presses it is itself the act main requires
// (gestures.ts): a select's popup or its arrow keys may arm none, and main
// refuses a choice without one.
export function ShareSoundSource({ sound }: { readonly sound: ShareSoundUi }) {
  const [changing, setChanging] = useState(false);
  const chooserId = useId();
  const change = useRef<HTMLButtonElement>(null);
  const audio = sound.audio;
  if (!sound.live || audio?.state !== 'on' || audio.selection === undefined) return null;
  const words = shareSoundSelectionWords(audio);
  const undecided = audio.selection === 'no_match' || audio.selection === 'ambiguous';
  const choose = sound.source;
  const open = choose !== undefined && (undecided || changing);
  const pick = (source: Parameters<NonNullable<ShareSoundUi['source']>>[0]): void => {
    setChanging(false);
    // The one in force again asks nothing.
    if (source.kind === 'system' ? audio.selection === 'system' : audio.selection === 'app' && audio.app === source.name) return;
    choose?.(source);
  };
  return (
    <>
      {words === null ? null : (
        <p role="status" className="hint share-sound-source">
          {words}
        </p>
      )}
      {choose === undefined || undecided ? null : (
        <button
          ref={change}
          type="button"
          className="share-sound-change"
          aria-expanded={changing}
          aria-controls={chooserId}
          disabled={sound.busy}
          onClick={() => {
            setChanging((was) => !was);
          }}
        >
          {shareSoundChangeLabel}
        </button>
      )}
      {!open ? null : (
        <div
          id={chooserId}
          role="group"
          aria-label={shareSoundSourceLabel}
          className="share-sound-choices"
          onKeyDown={(e) => {
            if (e.key !== 'Escape' || undecided) return;
            e.stopPropagation();
            setChanging(false);
            change.current?.focus();
          }}
        >
          <button
            type="button"
            className="share-sound-whole"
            aria-pressed={audio.selection === 'system'}
            disabled={sound.busy}
            onClick={() => {
              pick({ kind: 'system' });
            }}
          >
            {allAppsLabel}
          </button>
          {(audio.apps ?? []).map((name) => (
            <button
              key={name}
              type="button"
              aria-pressed={audio.selection === 'app' && audio.app === name}
              disabled={sound.busy}
              onClick={() => {
                pick({ kind: 'app', name });
              }}
            >
              {name}
            </button>
          ))}
        </div>
      )}
    </>
  );
}

// ShareButton is Share, or Stop sharing while a share is starting, live or
// resuming. ShareNotes supplies its disabled reason or the Source at 60 fps
// description shown at the quality controls.
export function ShareButton({ companion, joined, reason }: { readonly companion: Companion; readonly joined: string | null; readonly reason: string | null }) {
  const { client, state } = companion;
  const share = state.share;
  if (share.kind === 'stopping') {
    return (
      <button type="button" className="sharing voice-icon" aria-label="Stopping…" disabled>
        <Glyph name="screenStop" />
        <VoiceIconLabel label="Stopping…" />
      </button>
    );
  }
  if (share.kind !== 'idle') {
    return (
      <button type="button" className="sharing voice-icon" aria-label="Stop sharing" onClick={() => { client.stopShare(); }}>
        <Glyph name="screenStop" />
        <VoiceIconLabel label="Stop sharing" />
      </button>
    );
  }
  const caution = cautionFor(companionQuality(state.shareQuality, state.shareQualityV3));
  const description = reason === null ? (caution === null ? undefined : cautionId) : shareDescription;
  return (
    <button
      type="button"
      className="voice-icon"
      aria-label="Share screen"
      disabled={reason !== null || joined === null}
      aria-describedby={description}
      onClick={() => {
        if (joined !== null) client.startCompanionShare(joined);
      }}
    >
      <Glyph name="screen" />
      <VoiceIconLabel label="Share screen" />
    </button>
  );
}

function ShareQualityCaution({ children }: { readonly children: string }) {
  const tip = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const el = tip.current;
    const notes = el?.parentElement;
    const first = notes?.querySelector('.share-quality');
    const last = el?.previousElementSibling;
    if (!el || !notes || !first || !last) return;
    const voice = notes.closest('.voice');
    const controls = voice?.querySelector('.voice-controls');
    const dock = notes.closest('.dock');

    const place = () => {
      const { width, height } = el.getBoundingClientRect();
      if (height === 0) return;
      const viewport = document.documentElement;
      const gap = 8;
      const navTop = document.querySelector('.phone-nav')?.getBoundingClientRect().top ?? viewport.clientHeight;
      const bottom = navTop >= height + 2 * gap ? Math.min(viewport.clientHeight, navTop) : viewport.clientHeight;
      const clip = dock?.getBoundingClientRect();
      const start = first.getBoundingClientRect();
      const end = last.getBoundingClientRect();
      const maxTop = Math.max(gap, bottom - height - gap);
      // Prefer the space above Share screen, then just below the quality
      // controls. The rest of the notes can extend past the scrolled dock.
      const above = Math.min(controls?.getBoundingClientRect().top ?? start.top, clip?.bottom ?? bottom, bottom) - height - gap;
      const below = Math.max(end.bottom, clip?.top ?? 0) + gap;
      const top = above >= gap ? above : below <= maxTop ? below : start.top - height - gap;
      const left = (Math.min(start.left, end.left) + Math.max(start.right, end.right) - width) / 2;
      // Like Voice options, use CSSOM custom properties under the page's CSP.
      el.style.setProperty('--share-caution-top', `${String(Math.max(gap, Math.min(top, maxTop)))}px`);
      el.style.setProperty('--share-caution-left', `${String(Math.max(gap, Math.min(left, viewport.clientWidth - width - gap)))}px`);
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    // A CSS focus or hover change can reveal the caution without a React render.
    const watch = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(place);
    watch?.observe(el);
    watch?.observe(notes);
    if (voice !== null) watch?.observe(voice);
    if (dock !== null) watch?.observe(dock);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
      watch?.disconnect();
    };
  }, []);
  return <span ref={tip} id={cautionId} className="share-quality-caution" role="tooltip">{children}</span>;
}

// ShareNotes is what the share control says: why it is off, what sound the
// share will carry (none, from the Linux app, said before the picker opens
// and in short while sharing), the indicator naming the channel, the
// quality choice before a share, and why the last share did not start or ended.
// soundRoute is the client reporting a way to share sound, which none does on
// Linux unless main's switch is on (the default since issue #2554;
// CONCH_LINUX_SHARE_AUDIO=0 turns it off); with it the silent-share notes are
// not said. sound (issue #1854) is main's share sound: with it the toggle, the
// failure words and the indicator's "with sound" (the helper's confirmed state
// only) take the silent notes' place; without it everything is as it was.
export function ShareNotes({
  companion,
  joined,
  reason,
  soundRoute = false,
  sound,
}: {
  readonly companion: Companion;
  readonly joined: string | null;
  readonly reason: string | null;
  readonly soundRoute?: boolean;
  readonly sound?: ShareSoundUi | undefined;
}): ReactNode {
  const { client, state } = companion;
  const share = state.share;
  const live = share.kind === 'sharing' || share.kind === 'resuming' || share.kind === 'publishing';
  const starting = share.kind === 'claiming' || share.kind === 'picking';
  const windows = useContext(DesktopOS) === 'win32';
  const offered = soundRoute || sound !== undefined;
  const soundReason = sound?.view.unavailable;
  const soundNote = sound?.note ?? null;
  const note = share.kind === 'idle' ? shareNote(share, state.companionRefusal, state.phase === 'stopped' ? state.why : null, state.companionShareUnavailable) : null;
  const quality = companionQuality(state.shareQuality, state.shareQualityV3);
  const choices = companionQualityChoices(state.shareQualityV3);
  const resolutions = shareResolutionChoices(state.shareQualityV3).filter((resolution) => resolution !== 'auto');
  const rates = choices.filter((q) => q.resolution === quality.resolution);
  const chooseResolution = (resolution: string) => {
    const rates = choices.filter((q) => q.resolution === resolution);
    const next = rates.find((q) => q.frameRate === quality.frameRate)
      ?? rates.find((q) => q.frameRate === companionDefaultQuality.frameRate);
    if (next !== undefined) void client.setShareQuality(next);
  };
  const caution = cautionFor(quality);
  // The picker is open before a share and while one is sharing: never while
  // it is claiming, picking, publishing (the capture and its sender are not
  // settled yet), resuming or stopping. A live change reaches the capture and
  // the sender without ending the share; if the capture cannot take it, or
  // conchd defers the label, setShareQuality's note says so, and the choice
  // is kept for the next share. Only those two notes are shown here: any
  // other `why` is not this picker's.
  const pickerOpen = share.kind === 'idle' ? reason === null : share.kind === 'sharing';
  const liveWhy = share.kind === 'sharing' && (state.why === shareQualityRefusedNote || state.why === qualityLaterNote) ? state.why : null;
  // The toggle: before the picker, and during a share only when the hook
  // counts it live (sharing or resuming, not publishing), so a choice is never
  // made for a share the hook does not hold yet.
  const showToggle = sound !== undefined && (share.kind === 'idle' ? reason === null : sound.live);
  return (
    <>
      {reason === null ? null : <p id={shareDescription} role="status" className="hint">{reason}</p>}
      {live || starting || share.kind === 'stopping' ? (
        <p role="status" className="hint sharing-note">
          {share.kind === 'stopping'
            ? 'Stopping your screen share…'
            : live
              ? sound === undefined
                ? indicatorWords(state.channel ?? joined ?? '')
                : soundIndicatorWords(state.channel ?? joined ?? '', sound.audio)
              : 'Starting your screen share…'}
        </p>
      ) : null}
      {!windows && !offered && (share.kind === 'idle' ? reason === null : starting) ? <p className="hint">{silentShareBefore}</p> : null}
      {share.kind === 'sharing' ? (
        <ShareReadout client={client} direction="sent" prefix="Sending: " asked={provisionalQuality(quality)} />
      ) : null}
      {share.kind === 'sharing' ? <ShareCaptureWarning stalled={state.shareCaptureStalled} client={client} /> : null}
      {!windows && !offered && live ? <p className="hint">{silentShareWhile}</p> : null}
      {showToggle ? <ShareSoundToggle sound={sound} /> : null}
      {showToggle && live ? <ShareSoundSource sound={sound} /> : null}
      {showToggle && live ? <ShareSoundStreams sound={sound} /> : null}
      {sound !== undefined && soundReason !== undefined && (share.kind === 'idle' ? reason === null : live || starting) ? (
        <p id={soundWhyId} role="status" className="hint">
          {shareSoundWords[soundReason]}
        </p>
      ) : null}
      {sound !== undefined && sound.view.choice === 'none' && soundReason === undefined && share.kind === 'idle' && reason === null ? (
        <p className="hint">{shareWithoutSoundNote}</p>
      ) : null}
      {soundNote === null ? null : (
        <p role="status" className="hint">
          {soundNote}
        </p>
      )}
      {pickerOpen ? (
        <>
          <label className="share-quality">
            <span className="label">Resolution</span>
            <select
              aria-describedby={caution === null ? undefined : cautionId}
              value={quality.resolution}
              onChange={(e) => { chooseResolution(e.target.value); }}
            >
              {resolutions.map((resolution) => (
                <option key={resolution} value={resolution}>
                  {resolutionWords[resolution]} · {estimateWords({ resolution, frameRate: quality.frameRate })}
                </option>
              ))}
            </select>
          </label>
          <label className="share-quality">
            <span className="label">Frame rate</span>
            <select
              aria-describedby={caution === null ? undefined : cautionId}
              value={quality.frameRate}
              onChange={(e) => {
                const next = rates.find((q) => q.frameRate === Number(e.target.value));
                if (next !== undefined) void client.setShareQuality(next);
              }}
            >
              {rates.map(({ frameRate }) => (
                <option key={frameRate} value={frameRate}>{String(frameRate)} fps</option>
              ))}
            </select>
          </label>
          {/* The caution describes the quality controls and Share screen.
              It opens on keyboard focus or hover without adding a row (#2604). */}
          {caution === null ? null : <ShareQualityCaution>{caution}</ShareQualityCaution>}
        </>
      ) : null}
      {liveWhy === null ? null : <p role="status" className="hint">{liveWhy}</p>}
      {note === null || note === reason ? null : <p role="status" className="hint">{note}</p>}
    </>
  );
}

// NativeStreams is a tile for each live stream of someone else in the room:
// a silent preview where the browser's policy allows one, with Watch stream
// (it starts the companion if needed), or the watch view with its sound,
// volume, full screen, focus and Stop watching. The person's own live share
// is the indicator's, and the first tile is its preview (#2864): the
// companion's capture, which is this page's own track, played muted into a
// thumbnail with no upload or subscription of its own (SelfShareView). Its
// Stop is the strip's Share button, beside it, so the tile carries none.
export function NativeStreams({
  companion,
  presence,
  viewer,
  people,
  joined,
  live,
}: {
  readonly companion: Companion;
  readonly presence: VoicePresence | null;
  readonly viewer: number;
  readonly people: ReadonlyMap<number, Person>;
  // The channel voice is joined in, and whether the helper is connected.
  readonly joined: string | null;
  readonly live: boolean;
}) {
  const { client, state } = companion;
  // A stream's volume survives its tile being watched again.
  const volumes = useRef(new Map<number, number>());
  const narrow = usePhone();
  const saveData = useDataSaver();
  if (joined === null) return null;
  const streams = sharers(presence);
  const theirs = streams.filter((s) => s.principal !== viewer);
  const mine = state.share.kind === 'sharing' && state.channel === joined;
  // The declared quality as presence says it, as in the browser's own tile.
  const own = streams.find((s) => s.principal === viewer);
  if (theirs.length === 0 && !mine) return null;
  // Main grants the companion on a Share or Watch click. Until it connects
  // in this room, the tiles offer Watch stream without starting any media.
  // Once both sharing and watching end, the companion drains its leave while
  // the snapshot can still say connected.
  const inUse = state.share.kind !== 'idle' || state.watched.size > 0;
  const canPreview = live && state.phase === 'connected' && state.channel === joined && inUse;
  const mode = previewMode(narrow, !canPreview || saveData || (narrow && state.watched.size > 0));
  const previewing = previewed(theirs.map((s) => s.principal), state.watched, viewer, mode, state.previewUnavailable);
  return (
    <div className="voice-streams">
      {mine ? <SelfShareView client={client} quality={own === undefined ? null : qualityLabel(own.quality)} stop={false} /> : null}
      {theirs.map((stream) => {
        const name = nameOf(people, stream.principal, viewer);
        if (!state.watched.has(stream.principal)) {
          return (
            <StreamPreview
              key={stream.principal}
              client={client}
              principal={stream.principal}
              name={name}
              kind={people.get(stream.principal)?.kind ?? null}
              quality={qualityLabel(stream.quality)}
              audio={stream.sharingAudio}
              preview={previewing.has(stream.principal)}
              still={mode === 'still'}
              picture={state.previewPictures.has(stream.principal)}
              disabled={!live}
              onWatch={() => { client.watchCompanionStream(joined, stream.principal); }}
            />
          );
        }
        return (
          <ShareView
            key={stream.principal}
            client={client}
            state={state}
            principal={stream.principal}
            name={name}
            kind={people.get(stream.principal)?.kind ?? null}
            audio={stream.sharingAudio}
            volume={volumes.current.get(stream.principal) ?? 1}
            onVolumeChange={(volume) => {
              volumes.current.set(stream.principal, volume);
            }}
            onFocus={() => {
              client.focusShare(state.focusedShare === stream.principal ? null : stream.principal);
            }}
          />
        );
      })}
    </div>
  );
}
