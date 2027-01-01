import { pictureDue, type VoiceState } from './connection';
import { liftedLine, mutedLine, type ServerMute } from './serverMute';

// VoiceStatus is the one rendering of the connection, capture and transmit
// states shared by the voice strip and the compact call header (issue #1498).
// Every word comes from VoiceState, never from the stage's layout. In the
// compact header (showPhase) it also says Reconnecting, and carries all its
// words in its title: on a wide window that header is one line, which cuts
// them short.
//
// A moderator's mute (server, issue #3609) takes the place of everything said
// of the microphone: whatever the person does with it, nobody hears them. Its
// end is said there too, for a moment.
export function VoiceStatus({ state, showPhase = false, server = null }: { readonly state: VoiceState; readonly showPhase?: boolean; readonly server?: ServerMute['says'] }) {
  // The microphone is captured while connected with it, whether or not
  // anything is sent (UX-11): said apart from transmitting. A reconnect keeps
  // the capture it had. A microphone that went is not captured.
  const captured = microphoneCaptured(state) && server !== 'muted';
  const waiting = pictureDue(state) && [...state.watched].some((principal) => state.streamTracks.get(principal)?.video !== true);
  const reconnecting = showPhase && state.phase === 'reconnecting';
  // One phrase says what others hear (issue #2198, UI-talk-3). The short
  // send phrase never breaks mid-phrase (UI-talk-5); the sentences before it
  // (deafened, or the words for no microphone) are long and wrap as text.
  const noMic = state.listenOnly || state.watchOnly || state.viewer;
  const silenced = state.muted || state.deafened;
  const note = server === 'muted' ? mutedLine : server === 'lifted' && !noMic ? liftedLine : noMic
    ? [
        state.muted ? 'Muted.' : '',
        state.deafened ? 'Deafened (you hear no one, and you are muted).' : '',
        state.listenOnly ? 'Listen only.' : '',
        state.viewer ? 'Watching beside your voice on another device.' : state.watchOnly ? 'Watch only: your microphone is off.' : '',
      ].filter((w) => w !== '').join(' ')
    : state.deafened
      ? 'Deafened (you hear no one, and you are muted).'
      : '';
  const phrase = noMic || server === 'muted' || (server === 'lifted' && !silenced) ? '' : transmitLabel(state);
  const tx = [note, phrase].filter((w) => w !== '').join(' ');
  const words = showPhase
    ? [
        reconnecting ? 'Reconnecting' : '',
        captured ? 'Microphone in use' : '',
        state.cameraTrack === 'captured' ? 'Camera in use' : '',
        state.cameraTrack === 'published' ? 'Sending video' : '',
        waiting ? 'Waiting for the picture' : '',
        tx,
      ].filter((w) => w !== '').join(' · ')
    : undefined;
  return (
    <p className="voice-sub" title={words}>
      {reconnecting ? <><span className="chip">Reconnecting</span>{' '}</> : null}
      {/* That the page holds the microphone is said in Voice options, not
          here: an amber chip beside "not sending" read as a contradiction
          (issue #2198, UI-talk-3). The tooltip of the compact header keeps it. */}
      {/* From this page's own camera track, never from presence (S5). */}
      {state.cameraTrack === 'captured' ? (
        <>
          <span className="chip">Camera in use</span>{' '}
        </>
      ) : null}
      {state.cameraTrack === 'published' ? (
        <>
          <span className="chip video-sending">Sending video</span>{' '}
        </>
      ) : null}
      {waiting ? <><span className="share-waiting">Waiting for the picture</span>{' '}</> : null}
      <span className="voice-tx">
        {/* Both spans are always there, so a longer status changes only text. */}
        <span className="voice-tx-note">{note}</span>
        {note !== '' && phrase !== '' ? ' ' : null}
        <span className="voice-tx-phrase">{phrase}</span>
      </span>
    </p>
  );
}

// microphoneCaptured is whether this page holds the microphone: while
// connected with one, whether or not anything is sent (UX-11). The strip no
// longer draws it as a chip; Voice options says it in a plain line.
export function microphoneCaptured(state: Pick<VoiceState, 'phase' | 'watchOnly' | 'listenOnly' | 'missing'>): boolean {
  return (state.phase === 'connected' || state.phase === 'reconnecting') && !state.watchOnly && !state.listenOnly && !state.missing;
}

// transmitLabel says what others hear (issues #965, #2198): "<mode>: <what is
// sent>", or one word where the mode does not matter. Sending is said only
// while audio leaves the page, and it is the one highlighted state (the word
// itself, never colour alone). A press waits for conchd's answer before the
// track opens (at most a second), and the page says so rather than claim to
// send. Muted is muted in either mode. With the connection known to be
// interrupted (issue #3825) it says that, and neither that sound is sent nor
// that it is not: some may still get through. Once the SDK reconnects, the gate
// is shut and nothing is sent.
export function transmitLabel(state: Pick<VoiceState, 'talking' | 'transmitting' | 'mode' | 'muted' | 'deafened' | 'phase' | 'lineDown'>): string {
  if (state.muted || state.deafened) return 'Muted: not sending';
  if (state.lineDown && state.phase === 'connected') return state.mode === 'open' ? 'Open mic: connection interrupted' : 'Push to talk: connection interrupted';
  if (state.transmitting) return state.mode === 'open' ? 'Open mic: sending' : 'Sending';
  if (state.talking) return 'Waiting for the server';
  return state.mode === 'open' ? 'Open mic: not sending' : 'Push to talk: not sending';
}
