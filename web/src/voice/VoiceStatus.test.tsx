// The strip's one status phrase, "<mode>: <what others hear>" (issue #2198,
// UI-talk-3): each talk mode and state says one thing, "Sending" is the only
// highlighted state and is said in words, and the microphone is no chip.
import { cleanup, render } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import { initialVoice, type VoiceState } from './connection';
import { transmitLabel, VoiceStatus } from './VoiceStatus';

afterEach(cleanup);

const connected = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...initialVoice, phase: 'connected', channel: 'c', mode: 'ptt', ...patch });
const line = (state: VoiceState) => {
  const view = render(<VoiceStatus state={state} />);
  const text = view.container.querySelector('.voice-tx')?.textContent ?? '';
  const chips = [...view.container.querySelectorAll('.chip')].map((c) => c.textContent);
  view.unmount();
  return { text, chips };
};

describe('the status phrase', () => {
  it.each([
    ['push to talk, idle', {}, 'Push to talk: not sending'],
    ['push to talk, key held, not yet sending', { talking: true }, 'Waiting for the server'],
    ['push to talk, key held and sending', { talking: true, transmitting: true }, 'Sending'],
    ['open mic, sending', { mode: 'open', transmitting: true }, 'Open mic: sending'],
    ['open mic, below the level', { mode: 'open' }, 'Open mic: not sending'],
    ['muted, push to talk', { muted: true }, 'Muted: not sending'],
    ['muted, open mic', { mode: 'open', muted: true }, 'Muted: not sending'],
    ['muted with the key held', { muted: true, talking: true }, 'Muted: not sending'],
    ['deafened', { muted: true, deafened: true }, 'Deafened (you hear no one, and you are muted). Muted: not sending'],
    ['watch only', { watchOnly: true }, 'Watch only: your microphone is off.'],
    ['listen only', { listenOnly: true }, 'Listen only.'],
    // The line known to be down (issue #3825): neither sent nor not sent.
    ['open mic, sending, the line down', { mode: 'open', transmitting: true, lineDown: true }, 'Open mic: connection interrupted'],
    ['open mic, below the level, the line down', { mode: 'open', lineDown: true }, 'Open mic: connection interrupted'],
    ['push to talk, key held, the line down', { talking: true, transmitting: true, lineDown: true }, 'Push to talk: connection interrupted'],
    ['muted, the line down', { muted: true, lineDown: true }, 'Muted: not sending'],
    ['the gate shut by the reconnect', { mode: 'open', lineDown: true, phase: 'reconnecting' }, 'Open mic: not sending'],
    ['a viewer beside another device', { viewer: true }, 'Watching beside your voice on another device.'],
  ] as const)('%s', (_what, patch, said) => {
    const { text } = line(connected(patch));
    expect(text).toBe(said);
    expect(text).not.toMatch(/transmitting/i);
  });

  it('keeps Sending the only highlighted state, in words, not by a class alone', () => {
    expect(transmitLabel(connected({ talking: true, transmitting: true }))).toBe('Sending');
    for (const state of [{ talking: false, transmitting: false }, { talking: true, transmitting: false }]) {
      expect(transmitLabel(connected(state))).not.toMatch(/^(Open mic: )?sending$/i);
    }
  });

  it.each([
    ['in voice', {}, true],
    ['a short reconnect', { phase: 'reconnecting' }, true],
    ['the line known to be down', { lineDown: true }, false],
    ['the next connection not up yet', { phase: 'connecting' }, false],
    ['voice unavailable', { phase: 'unavailable' }, false],
  ] as const)('waits for a watched picture only while it can come: %s', (_what, patch, waits) => {
    const view = render(<VoiceStatus state={connected({ watched: new Set([8]), ...patch })} />);
    expect(view.container.textContent.includes('Waiting for the picture')).toBe(waits);
  });

  it('draws no Microphone in use chip while the microphone is held, in any state', () => {
    for (const patch of [{}, { mode: 'open' }, { muted: true }, { talking: true, transmitting: true }] as const) {
      const { chips } = line(connected(patch));
      expect(chips).not.toContain('Microphone in use');
    }
  });

  it('keeps the compact header\'s tooltip saying the microphone is in use', () => {
    const view = render(<VoiceStatus state={connected()} showPhase />);
    expect(view.container.querySelector('.voice-sub')?.getAttribute('title')).toBe('Microphone in use · Push to talk: not sending');
    expect(view.container.textContent).not.toContain('Microphone in use');
  });

  // Round 2: only the short send phrase is nowrap; the sentences before it wrap.
  it('keeps the long sentences apart from the short send phrase, which is its own span', () => {
    for (const [patch, note, phrase] of [
      [{ muted: true, deafened: true }, 'Deafened (you hear no one, and you are muted).', 'Muted: not sending'],
      [{}, '', 'Push to talk: not sending'],
      [{ watchOnly: true }, 'Watch only: your microphone is off.', ''],
      [{ listenOnly: true, muted: true }, 'Muted. Listen only.', ''],
      [{ viewer: true }, 'Watching beside your voice on another device.', ''],
    ] as const) {
      const view = render(<VoiceStatus state={connected(patch)} />);
      expect(view.container.querySelector('.voice-tx-note')?.textContent, JSON.stringify(patch)).toBe(note);
      expect(view.container.querySelector('.voice-tx-phrase')?.textContent, JSON.stringify(patch)).toBe(phrase);
      view.unmount();
    }
  });
});
