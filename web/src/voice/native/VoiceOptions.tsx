// Microphone, speakers and talk mode in the desktop's Voice options (issue
// #1379, D3-8 of #771). The device list is the helper's (NativeVoice.devices);
// a choice is kept for the next session (`config set`) and can be applied
// now. Live talk-mode choices switch and save in one request. Rules (UX-11,
// tui-voice.md section 20.5): the page shows the helper's confirmed capture
// and playback, never what it asked for; a device that is gone is shown as
// gone, with no automatic alternative; and the open microphone is only ever
// the person's own, confirmed choice: no problem state changes the talk mode.
//
// The device list carries the names saved in voice.toml (issue #1421), so each
// picker starts at the saved device, or at its placeholder when none is saved,
// until a choice is made here. The document carries no talk mode: that is shown
// once it is chosen here or the helper confirms it.
//
// Device names and descriptions are other software's text and may carry bidi
// format characters: they are stripped of those, and each is set apart in its
// own isolate (an isolating mark pair inside an option, a bdi elsewhere), so
// one name cannot reorder the words around it.
//
// NativeVoicePanel supplies the shared Options wrapper. This component owns
// the helper settings and keeps their state while the disclosure is closed.
import { useCallback, useContext, useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from 'react';
import type { NativeVoiceDevicesResult, NativeVoiceView, VoiceDeviceKey, VoiceOneShotError, VoiceSaveResult } from '../../platform/desktop/bridge';
import { DesktopOS } from '../../platform/os';
import type { NativeVoice } from '../../platform/types';
import { lockMutedNote, pttWords, talkKeyProblem, talkKeyRefused, updatePendingWords } from './words';
import type { VoiceControlTalkMode, VoiceDevice } from '../../schema/generated';
import { focusOptionsControl } from '../VoicePanel';

export const systemDefault = 'default';
export const noPipeWire = 'PipeWire is not available';
export const micMissing = 'Microphone not found: nothing is sent';
export const speakersMissing = 'Speakers not found: you will hear nothing';
export const nextTime = 'takes effect next time you join';
export const openMeans = 'sends whenever you speak; no key needed';

const oneShotWords: Readonly<Record<VoiceOneShotError, string>> = {
  'not-signed-in': 'Sign in to use voice.',
  'not-installed': 'The voice helper is not installed.',
  untrusted: 'The voice helper is not trusted.',
  busy: 'Voice is busy; try again in a moment.',
  invalid: 'That choice was refused.',
  'spawn-failed': 'The voice helper could not start.',
  'timed-out': 'The voice helper did not answer in time.',
  'too-much-output': 'The voice helper gave too much output.',
  unsupported: 'Voice is not available here.',
  failed: 'The voice helper could not do that.',
  'bad-output': 'The voice helper gave an answer that could not be read.',
  cancelled: 'Cancelled.',
  'update-pending': updatePendingWords,
};

// Bidi format characters: marks, embeddings and overrides, isolates.
const bidi = /[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/gu;
const isolateStart = '\u2068';
const isolateEnd = '\u2069';

// shown is a device's text for people: its description, else its name, with no
// bidi control.
export function shown(d: Pick<VoiceDevice, 'name' | 'description'>): string {
  const text = (d.description === '' ? d.name : d.description).replace(bidi, '');
  return text === '' ? 'Unnamed device' : text;
}

type Side = 'input' | 'output';
const keyOf: Readonly<Record<Side, VoiceDeviceKey>> = { input: 'audio.input', output: 'audio.output' };

type Listing =
  | { readonly kind: 'loading' }
  | { readonly kind: 'failed'; readonly error: VoiceOneShotError }
  | { readonly kind: 'pipewire' }
  | {
      readonly kind: 'ok';
      readonly microphones: readonly VoiceDevice[];
      readonly speakers: readonly VoiceDevice[];
      readonly configuredInput: string | undefined;
      readonly configuredOutput: string | undefined;
    };

function listing(r: NativeVoiceDevicesResult): Listing {
  if (!r.ok) return { kind: 'failed', error: r.error };
  if (r.pipewire !== 'ok') return { kind: 'pipewire' };
  return { kind: 'ok', microphones: r.microphones, speakers: r.speakers, configuredInput: r.configuredInput, configuredOutput: r.configuredOutput };
}

// What the person chose in this window; absent until they choose.
interface Chosen {
  readonly input?: string;
  readonly output?: string;
  readonly talk?: VoiceControlTalkMode;
}

export function VoiceOptions({
  source,
  view,
  open,
  panel,
  onKeySetup,
  lockMuted = false,
  idle = null,
  volumes = null,
  diagnostics = null,
}: {
  readonly source: NativeVoice;
  readonly view: NativeVoiceView;
  readonly open: boolean;
  readonly panel: RefObject<HTMLDivElement | null>;
  readonly onKeySetup?: (binding: 'talk' | 'mute') => void;
  readonly lockMuted?: boolean;
  readonly idle?: string | null;
  // How loud each other person is played, where the helper can (issue #3576).
  readonly volumes?: ReactNode;
  readonly diagnostics?: ReactNode;
}) {
  const windows = useContext(DesktopOS) === 'win32';
  const [devices, setDevices] = useState<Listing>({ kind: 'loading' });
  const [chosen, setChosen] = useState<Chosen>({});
  const [busy, setBusy] = useState<Side | 'talk' | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const openMic = useRef<HTMLInputElement>(null);
  const confirmMic = useRef<HTMLButtonElement>(null);
  const restoreConfirmFocus = useRef(false);
  useLayoutEffect(() => {
    if (!open) {
      restoreConfirmFocus.current = false;
      setConfirmOpen(false);
    } else if (confirmOpen) {
      confirmMic.current?.focus();
    } else if (restoreConfirmFocus.current) {
      // The confirmation is gone and any pending talk-mode switch has
      // disabled its radios. Move focus once, before the helper answers.
      restoreConfirmFocus.current = false;
      if (panel.current !== null) focusOptionsControl(panel.current, openMic.current);
    }
  }, [open, confirmOpen, panel]);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const refresh = useCallback(() => {
    setDevices({ kind: 'loading' });
    source.devices().then(
      (r) => {
        if (alive.current) setDevices(listing(r));
      },
      () => {
        if (alive.current) setDevices({ kind: 'failed', error: 'failed' });
      },
    );
  }, [source]);
  useEffect(() => {
    if (open) refresh();
  }, [open, refresh]);

  const h = view.helper;
  const session = h !== undefined && view.status === 'running';
  // Live device and talk-mode changes are available from v2 onward.
  const live = session && h.version >= 2;
  const talkProblem = talkKeyProblem(h);
  const talkStatus = talkProblem?.text ?? (h?.talkMode === 'open' ? 'Open microphone needs no talk key.' : h?.ptt === 'ready' ? 'Talk key ready.' : pttWords[h?.ptt ?? 'unknown']);
  // The computer's talk key, and what is true of one without a name (issue #2767).
  const binding = view.talkKey?.saved;
  const keyState = view.talkKey?.state;
  const keyLine = binding !== undefined ? `Talk key: ${binding}.`
    : keyState === 'refused' ? talkKeyRefused
      : keyState === 'unnamed' ? 'A talk key is set. Its name isn’t known here.'
        : keyState === 'unknown' ? 'Your talk key isn’t known yet.' : 'No talk key chosen.';
  const saveNote = 'Could not keep that choice for next time.';

  const choose = async (side: Side, value: string) => {
    setNote(null);
    setBusy(side);
    try {
      if (live) {
        const out = await source.setDevices(side === 'input' ? { input: value } : { output: value });
        if (!out.ok) {
          setNote('Voice could not switch; try again.');
          return;
        }
      }
      const saved = await source.saveDevice({ key: keyOf[side], value });
      if (!alive.current) return;
      setChosen((c) => ({ ...c, [side]: value }));
      if (!saved.ok) setNote(saveNote);
    } finally {
      if (alive.current) setBusy(null);
    }
  };

  const dismissConfirm = () => {
    restoreConfirmFocus.current = confirmOpen;
    setConfirmOpen(false);
  };

  const chooseTalk = async (mode: VoiceControlTalkMode) => {
    setNote(null);
    dismissConfirm();
    setBusy('talk');
    try {
      let saved: VoiceSaveResult | undefined;
      if (live) {
        const out = await source.setTalkMode(mode, true);
        if (!out.ok) {
          setNote('Voice could not switch; try again.');
          return;
        }
        saved = out.saved;
      } else {
        saved = await source.saveDevice({ key: 'audio.talk_mode', value: mode });
      }
      if (!alive.current) return;
      setChosen((c) => ({ ...c, talk: mode }));
      if (!saved?.ok) setNote(saveNote);
    } finally {
      if (alive.current) setBusy(null);
    }
  };

  const mic = live && h.capture === 'unavailable';
  const speakers = live && h.playback === 'unavailable';
  const talk: VoiceControlTalkMode | undefined = live ? (h.talkMode ?? chosen.talk) : chosen.talk;
  const lists = devices.kind === 'ok' ? devices : null;

  return (
    <>
      {onKeySetup === undefined ? null : (
        <div>
          <button type="button" onClick={() => { onKeySetup('mute'); }}>Set up mute key</button>
        </div>
      )}
      {devices.kind === 'pipewire' ? <p role="status" className="hint">{windows ? 'Audio devices could not be listed on Windows.' : noPipeWire}</p> : null}
      {devices.kind === 'failed' ? (
        <p role="status" className="hint">
          Devices could not be listed: {oneShotWords[devices.error]}{' '}
          <button type="button" onClick={refresh}>Try again</button>
        </p>
      ) : null}
      {devices.kind === 'loading' ? <p className="hint">Listing devices…</p> : null}
      {lists === null ? null : (
        <>
          <DeviceChoice
            side="input"
            label="Microphone"
            list={lists.microphones}
            value={chosen.input ?? lists.configuredInput}
            busy={busy === 'input'}
            disabled={busy === 'input' || busy === 'output'}
            onChoose={(v) => { void choose('input', v); }}
            missing={mic}
            missingNote={micMissing}
            confirmed={live ? (h.capture === 'on' ? 'Microphone is on' : h.capture === 'off' ? 'Microphone is off' : null) : null}
          />
          <DeviceChoice
            side="output"
            label="Speakers"
            list={lists.speakers}
            value={chosen.output ?? lists.configuredOutput}
            busy={busy === 'output'}
            disabled={busy === 'input' || busy === 'output'}
            onChoose={(v) => { void choose('output', v); }}
            missing={speakers}
            missingNote={speakersMissing}
            confirmed={live ? (h.playback === 'on' ? 'Speakers are on' : h.playback === 'off' ? 'Speakers are off' : null) : null}
          />
          <p className="hint">
            <button type="button" onClick={refresh}>Refresh the list</button>
          </p>
        </>
      )}
      {session && !live && lists !== null ? <p className="hint">Your device selection {nextTime}.</p> : null}
      {volumes}
      <fieldset className="voice-mode" disabled={busy !== null}>
        <legend>Talk mode</legend>
        <label>
          <input
            type="radio"
            name="native-talk-mode"
            checked={talk === 'push_to_talk'}
            onChange={() => { void chooseTalk('push_to_talk'); }}
          />
          Push to talk
        </label>
        <label>
          <input
            ref={openMic}
            type="radio"
            name="native-talk-mode"
            checked={talk === 'open'}
            onChange={() => { if (talk !== 'open') setConfirmOpen(true); }}
          />
          Open microphone
        </label>
        {busy === 'talk' ? <span className="hint">switching…</span> : null}
        {confirmOpen ? (
          <p className="hint" role="alertdialog" aria-label="Use the open microphone">
            Open microphone {openMeans}.{' '}
            <button ref={confirmMic} type="button" className="primary" onClick={() => { void chooseTalk('open'); }}>Use open microphone</button>{' '}
            <button type="button" onClick={dismissConfirm}>Cancel</button>
          </p>
        ) : null}
        {talk === undefined ? <span className="hint">Choose a talk mode{live ? '' : `; it ${nextTime}`}.</span> : null}
        {session && !live ? <span className="hint">Talk mode {nextTime}.</span> : null}
      </fieldset>
      {note === null ? null : <p role="status" className="hint">{note}</p>}
      {onKeySetup === undefined ? null : (
        <section id="voice-talk-key-options" className="voice-option-section" aria-labelledby="voice-talk-key-title">
          <h3 id="voice-talk-key-title" tabIndex={-1}>Talk key</h3>
          <p className="hint">{keyLine}</p>
          <p role="status" className="hint talk-key-status">{talkStatus}</p>
          <button
            type="button"
            className={talkProblem === null ? 'more' : 'primary talk-key-fix'}
            aria-label={talkProblem?.label}
            onClick={() => { onKeySetup('talk'); }}
          >
            {talkProblem?.action ?? (binding === undefined && keyState !== 'unnamed' ? 'Set talk key' : 'Change talk key')}
          </button>
        </section>
      )}
      {diagnostics === null ? null : (
        <section id="voice-diagnostics-options" className="voice-option-section" aria-labelledby="voice-diagnostics-title">
          <h3 id="voice-diagnostics-title">Voice diagnostics</h3>
          {diagnostics}
        </section>
      )}
      <section id="voice-about-talking" className="voice-option-section" aria-labelledby="voice-about-talking-title">
        <h3 id="voice-about-talking-title">About talking</h3>
        <p className="hint">Push to talk sends only while you hold your talk key. Open microphone sends whenever you speak.</p>
        {lockMuted ? <p role="status" className="hint">{lockMutedNote}</p> : null}
        {idle === null ? null : <p role="status" className="hint">{idle}</p>}
      </section>
    </>
  );
}

function DeviceChoice({
  side,
  label,
  list,
  value,
  busy,
  disabled,
  onChoose,
  missing,
  missingNote,
  confirmed,
}: {
  readonly side: Side;
  readonly label: string;
  readonly list: readonly VoiceDevice[];
  readonly value: string | undefined;
  readonly busy: boolean;
  // While either device is being switched to or saved. The helper is run for
  // one save at a time, so a second choice made meanwhile would not be kept.
  readonly disabled: boolean;
  readonly onChoose: (value: string) => void;
  readonly missing: boolean;
  readonly missingNote: string;
  readonly confirmed: string | null;
}) {
  const id = `voice-native-${side}`;
  const listed = value === undefined || value === systemDefault || list.some((d) => d.name === value);
  // A chosen device the list lacks is shown as not found, never replaced.
  const gone = !listed || missing;
  const current = list.find((d) => d.name === value);
  const defaults = list.filter((d) => d.default);
  return (
    <div className="voice-device">
      <label htmlFor={id}>{label}</label>
      <select
        id={id}
        value={value ?? ''}
        disabled={disabled}
        onChange={(e) => {
          if (e.target.value !== '') onChoose(e.target.value);
        }}
      >
        {value === undefined ? (
          <option value="" disabled>
            Choose {label.toLowerCase()}
          </option>
        ) : null}
        {listed ? null : (
          <option value={value} disabled>
            {`${isolateStart}${shown({ name: value, description: '' })}${isolateEnd} (not found)`}
          </option>
        )}
        <option value={systemDefault}>System default</option>
        {list.map((d) => (
          <option key={d.name} value={d.name}>
            {`${isolateStart}${shown(d)}${isolateEnd}${d.default ? ' (default)' : ''}`}
          </option>
        ))}
      </select>
      {busy ? <p className="hint">switching…</p> : null}
      {current === undefined || value === undefined ? null : (
        <p className="hint">
          Chosen: <bdi>{shown(current)}</bdi>
        </p>
      )}
      {value === systemDefault ? (
        <p className="hint">
          System default{defaults.length === 0 ? '' : <>: <bdi>{shown(defaults[0] ?? { name: '', description: '' })}</bdi></>}
        </p>
      ) : null}
      {gone ? <p role="status" className="hint">{missingNote}</p> : null}
      {confirmed === null || busy ? null : <p className="hint">{confirmed}</p>}
    </div>
  );
}
