// The voice strip says where it goes and where it is (issue #584): Join voice
// and Watch only name the channel they join, Watch only explains its
// action, and the channel voice is in is a way back to it while another is on
// screen. Driven by a fake VoiceControl: no SDK, no network, no device.
import { act, cleanup, createEvent, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ChannelList } from '../ChannelList';
import * as api from '../api';
import { BlocksProvider, type Blocks } from '../blocks';
import type { ChannelV0 } from '../schema/channel';
import type { VoicePresenceV2 } from '../schema/voice';
import type { Person } from '../useLiveChannel';
import { departureBound } from './departure';
import { hiddenMuteNote, hiddenMuteStripNote } from './phoneHide';
import type { Occupant } from './presence';
import type { InVoice } from './useOccupancy';
import { initialVoice, VoiceClient, type Departure, type Phase, type Processing, type VoiceState } from './connection';
import { FakeClock } from './fakes';
import { ownPageNote, soundNote, type ShareFeatures, type ShareQuality } from './share';
import { ShareQualityMenu, autoNote, sourceSixtyNote } from './ShareQualityMenu';
import { useTalkKeys } from './talkKeys';
import { reloadSharePreview, resetSharePreview, SelfShareView } from './ShareView';
import { useState } from 'react';
import { privateNote } from './MicTest';
import { MicTestShown, RosterInList, VoicePhase, VoiceSheet, VoiceStrip } from '../phone';
import { StageHost } from '../stage';
import { listenOnlyCamera } from './camera';
import type { Snapshot, VoiceControl } from './useVoice';
import { followsNote, hearLabel, meterNote, meterStripNote, missingNote, noOtherOutputs, noOutputChoice, processingLabel, processingOffNote, processingUseNote, reportedNote, stoppedFor, thresholdHint, Roster, VoicePanel } from './VoicePanel';

const chrome: ShareFeatures = { canShare: true, chromium: true, platform: 'linux' };
const presence: VoicePresenceV2 = { schema: 'conch.voice_presence.v2', channel_id: 1, configured: true, available: true, rooms: [] };
const watchHint = 'Watch only: hear the room and see shares with your microphone off.';

// A client that is never asked to connect: the panel reads the state it is
// given, and join and leave are recorded instead.
function control(state: VoiceState, calls: string[], snapshot: Snapshot): VoiceControl {
  const client = new VoiceClient({
    clock: new FakeClock(),
    random: () => 0.5,
    createSession: () => new Promise(() => undefined),
    report: () => Promise.resolve('ok'),
    newRoom: () => {
      throw new Error('no room in this test');
    },
    claimShare: () => new Promise(() => undefined),
    stopShare: () => Promise.resolve(),
  });
  return {
    state,
    snapshot,
    shown: state.channel,
    talkKey: 'Backquote',
    capturing: false,
    secure: true,
    features: chrome,
    client,
    setVolume: () => undefined,
    setMuted: () => undefined,
    volumesNote: null,
    setTalkKey: () => undefined,
    setReleaseDelay: (ms: number) => {
      calls.push(`release ${String(ms)}`);
    },
    capture: () => undefined,
    join: () => {
      calls.push('join');
    },
    watchOnly: (beside?: boolean) => {
      calls.push(beside === true ? 'watch only beside' : 'watch only');
    },
    leave: () => {
      calls.push('leave');
    },
  };
}

function panel(state: VoiceState, viewed: string | null, snapshot: Snapshot = { kind: 'presence', presence }, people: ReadonlyMap<number, Person> = new Map(), viewerName = '', over: Partial<VoiceControl> = {}) {
  const calls: string[] = [];
  const opened: string[] = [];
  const voice = { ...control(state, calls, snapshot), ...over };
  const { rerender, unmount } = render(
    <VoicePanel
      voice={voice}
      viewer={7}
      viewerName={viewerName}
      people={people}
      viewed={viewed}
      onOpen={(name) => {
        opened.push(name);
      }}
    />,
  );
  // Draws the same panel again with another state, as a phase change does,
  // and with another snapshot, as a presence frame does.
  let shown = snapshot;
  const redraw = (next: VoiceState, nextSnapshot: Snapshot = shown) => {
    shown = nextSnapshot;
    rerender(<VoicePanel voice={{ ...voice, state: next, snapshot: nextSnapshot }} viewer={7} viewerName={viewerName} people={people} viewed={viewed} onOpen={() => undefined} />);
  };
  return { calls, opened, client: voice.client, redraw, unmount, voice: screen.getByRole('region', { name: 'Voice' }) };
}

// In push to talk, which most of these are of: the open microphone is the default (issue #1244).
const inVoice = (phase: Phase, channel: string): VoiceState => ({ ...initialVoice, mode: 'ptt', phase, channel });

afterEach(() => {
  cleanup();
});

it('reads browser call quality from Voice options only while diagnostics is open', async () => {
  const id = 3;
  const people = new Map<number, Person>([[id, { name: 'Ada', kind: null }]]);
  const state = inVoice('connected', 'general');
  const { client, redraw } = panel(state, 'general', {
    kind: 'presence',
    presence: {
      ...presence,
      rooms: [{ participants: [{ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' }] }],
    },
  }, people);
  const getRTCStatsReport = vi.fn(() => Promise.resolve(new Map([
    ['private-track-id', { type: 'inbound-rtp', kind: 'audio', jitter: 0.017 }],
  ])));
  const sources = vi.spyOn(client, 'diagnosticsSources').mockReturnValue([{ kind: 'audio', principal: id, track: { getRTCStatsReport } }]);
  expect(screen.queryByRole('button', { name: 'Voice diagnostics' })).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
  const button = screen.getByRole('button', { name: 'Voice diagnostics' });
  expect(sources).not.toHaveBeenCalled();
  fireEvent.click(button);
  expect(await screen.findByText(/Ada · Packet loss — · Jitter 17 ms/)).toBeTruthy();
  expect(screen.queryByText(/private-track-id/)).toBeNull();
  expect(getRTCStatsReport).toHaveBeenCalledTimes(1);
  // The options closed around the open diagnostics: they stay, hidden, and
  // nothing is read (issue #3776).
  vi.useFakeTimers();
  try {
    const options = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(options);
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(getRTCStatsReport).toHaveBeenCalledTimes(1);
    fireEvent.click(options);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(getRTCStatsReport).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
  }
  fireEvent.click(button);
  expect(screen.queryByRole('region', { name: 'Call quality' })).toBeNull();
  expect(getRTCStatsReport).toHaveBeenCalledTimes(2);
  redraw(initialVoice);
  expect(screen.queryByRole('button', { name: 'Voice diagnostics' })).toBeNull();
});

describe('an archived channel (issue #844)', () => {
  it('has no voice to join: the strip says so, and Join voice, Watch only and the test are gone', () => {
    const calls: string[] = [];
    render(<VoicePanel voice={control(initialVoice, calls, { kind: 'presence', presence })} viewer={7} people={new Map()} viewed="old" archived onOpen={() => undefined} />);
    const voice = screen.getByRole('region', { name: 'Voice' });
    expect(within(voice).getByText('Voice is off. This channel is archived.')).toBeTruthy();
    expect(within(voice).queryByRole('button', { name: /join voice|watch only|test microphone/i })).toBeNull();
  });

  it('is the same panel as ever for a live channel', () => {
    const { voice } = panel(initialVoice, 'general');
    expect(within(voice).getByRole('button', { name: /join voice/i })).toBeTruthy();
    expect(within(voice).queryByText(/archived/)).toBeNull();
  });
});

// The test is in Voice options (issue #3366), not in the strip.
describe('the private microphone test (issue #846)', () => {
  const options = (voice: HTMLElement) => within(voice).queryByRole('button', { name: 'Voice options' });
  const test = (voice: HTMLElement) => within(voice).queryByRole('button', { name: /test microphone|stop test/i });

  it('is in Voice options before joining, not in the strip, and joining voice takes it away', () => {
    const { voice, redraw } = panel(initialVoice, 'general');
    expect(test(voice)).toBeNull();
    expect(voice.querySelector('.mic-test')).toBeNull();
    const toggle = options(voice);
    if (toggle === null) throw new Error('Voice options is offered while not in voice');
    fireEvent.click(toggle);
    expect(within(voice).getByRole('button', { name: 'Test microphone' })).toBeTruthy();
    expect(within(voice).getByText(privateNote)).toBeTruthy();
    redraw(inVoice('connecting', 'general'));
    expect(test(voice)).toBeNull();
  });

  it('ends with Voice options: closing it takes the test away', () => {
    const { voice } = panel(initialVoice, 'general');
    const toggle = options(voice);
    if (toggle === null) throw new Error('Voice options is offered while not in voice');
    fireEvent.click(toggle);
    expect(test(voice)).not.toBeNull();
    fireEvent.click(within(voice).getByRole('button', { name: 'Close' }));
    expect(test(voice)).toBeNull();
  });

  it('is offered only when Join is: not while voice is down or the server is gone', () => {
    const { voice, redraw } = panel(initialVoice, 'general');
    expect(options(voice)).not.toBeNull();
    redraw(initialVoice, { kind: 'presence', presence: { ...presence, available: false } });
    expect(options(voice)).toBeNull();
    redraw(initialVoice, { kind: 'gone' });
    expect(options(voice)).toBeNull();
    redraw(initialVoice, { kind: 'presence', presence });
    expect(options(voice)).not.toBeNull();
  });
});

describe('Join voice and Watch only', () => {
  it('name the channel on screen, which is the room they join', () => {
    const { voice, calls } = panel(initialVoice, 'general');
    const join = within(voice).getByRole('button', { name: 'Join voice in #general' });
    const watch = within(voice).getByRole('button', { name: 'Watch only in #general' });
    // The channel is its own span, hidden on a phone and still read out
    // there, so the verbs stay what is seen and the names stay whole.
    for (const button of [join, watch]) expect(button.querySelector('.dest')?.textContent).toBe('in #general');
    fireEvent.click(join);
    fireEvent.click(watch);
    expect(calls).toEqual(['join', 'watch only']);
  });

  // Issue #1794: the click is the gesture iOS needs the meter's audio context
  // made in, so the button calls the join itself, in the click: nothing is
  // deferred, and nothing is passed that could make it wait.
  it('Join voice calls the join in the click itself, synchronously', () => {
    const { voice, calls } = panel(initialVoice, 'general');
    const before = calls.length;
    fireEvent.click(within(voice).getByRole('button', { name: 'Join voice in #general' }));
    // Not after a microtask or a timer: the very next statement sees it.
    expect(calls.slice(before)).toEqual(['join']);
  });

  // Issue #1794: Use microphone, after Watch only, makes the meter's audio
  // context first in its click, before the capture's awaits.
  it('Use microphone makes the meter\'s audio context in the click', () => {
    const made: string[] = [];
    vi.stubGlobal(
      'AudioContext',
      class {
        constructor() {
          made.push('create');
        }
        resume() {
          made.push('resume');
          return Promise.resolve();
        }
        close() {
          made.push('close');
          return Promise.resolve();
        }
      },
    );
    try {
      const { voice } = panel({ ...inVoice('connected', 'general'), watchOnly: true }, 'general');
      fireEvent.click(within(voice).getByRole('button', { name: 'Use microphone' }));
      // The client here has no room, so it takes nothing and lets it go: all
      // of it ran in the click.
      expect(made).toEqual(['create', 'resume', 'close']);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  // N08: one space between the verb and the channel, in the text itself; the
  // stylesheet adds no margin to the span.
  it('have one space between the verb and the channel', () => {
    const { voice } = panel(initialVoice, 'general');
    expect(within(voice).getByRole('button', { name: 'Join voice in #general' }).textContent).toBe('Join voice in #general');
    expect(within(voice).getByRole('button', { name: 'Watch only in #general' }).textContent).toBe('Watch only in #general');
  });

  // F17: the verb and the channel are in one flex item, so the button's text is
  // one run and cannot lay out as two columns.
  it('keep the verb and the channel in one text item of the button', () => {
    const { voice } = panel(initialVoice, 'general');
    for (const name of ['Join voice in #general', 'Watch only in #general']) {
      const text = within(voice).getByRole('button', { name }).querySelector('.btn-text');
      expect(text?.querySelector('.dest')).not.toBeNull();
      expect(text?.textContent).toBe(name);
    }
  });

  it('name no room while no channel is on screen', () => {
    const { voice } = panel(initialVoice, null);
    expect(voice.querySelector('.dest')).toBeNull();
    expect(voice.textContent).not.toContain('in #');
  });

  it('follow the channel on screen', () => {
    const { voice } = panel(initialVoice, 'book-club');
    expect(within(voice).getByRole('button', { name: 'Join voice in #book-club' })).toBeTruthy();
    expect(within(voice).getByRole('button', { name: 'Watch only in #book-club' })).toBeTruthy();
  });

  it('says microphone off once, in the hint, and has no standalone line for it (issue #2198, UI-talk-7)', () => {
    const { voice } = panel(initialVoice, 'general');
    expect((voice.textContent.match(/microphone off/gi) ?? [])).toHaveLength(1);
    expect(voice.querySelector('.voice-sub')).toBeNull();
  });

  it.each([
    ['in the lobby', initialVoice],
    ['after leaving voice', inVoice('connected', 'general')],
  ] as const)('describes hearing the room as the Watch only action %s (issue #2682)', (_where, start) => {
    const { voice, redraw } = panel(start, 'general');
    if (start.phase === 'connected') redraw(initialVoice);
    expect(voice.querySelector('.voice-state')?.textContent).toBe('Not in voice');
    expect(voice.textContent).not.toContain('You hear the room');
    const watch = within(voice).getByRole('button', { name: 'Watch only in #general', description: watchHint });
    const hint = document.getElementById(watch.getAttribute('aria-describedby') ?? '');
    expect(hint?.textContent).toBe(watchHint);
    // One row (issue #3366): the words are the button's tooltip and its
    // description, not a line beside it, on a desktop layout.
    expect(hint?.classList.contains('vh')).toBe(true);
    expect(watch.getAttribute('title')).toBe(watchHint);
    expect(watch.nextElementSibling).toBe(hint);
    const join = within(voice).getByRole('button', { name: 'Join voice in #general' });
    expect(watch.parentElement).not.toBe(join.parentElement);
    expect(join.hasAttribute('aria-describedby')).toBe(false);
  });
});

// Issue #643 (N07, N09): a control that cannot act says why, and a hint that
// promises what it cannot give is not shown.
describe('controls that cannot act', () => {
  const snapshots: readonly (readonly [string, Snapshot, string | null])[] = [
    ['loading', { kind: 'loading' }, 'Checking whether voice is available.'],
    ['unreachable', { kind: 'unreachable' }, 'Voice status unavailable: the server cannot be reached.'],
    ['gone', { kind: 'gone' }, 'Voice status could not be read.'],
    ['down', { kind: 'presence', presence: { ...presence, available: false } }, 'Voice is unavailable right now; chat still works.'],
  ];

  it.each(snapshots)('hides the Watch only hint while joins are disabled (%s), and says why', (_what, snapshot, reason) => {
    const { voice } = panel(initialVoice, 'c', snapshot);
    expect(voice.querySelector('#voice-watch-hint')).toBeNull();
    expect(voice.textContent).toContain(reason);
    const watch = within(voice).getByRole('button', { name: 'Watch only in #c' });
    expect(watch.hasAttribute('disabled')).toBe(true);
    expect(watch.hasAttribute('aria-describedby')).toBe(false);
  });

  it('shows the hint again once joins are open', () => {
    const { voice, redraw } = panel(initialVoice, 'c', { kind: 'loading' });
    expect(voice.textContent).not.toContain(watchHint);
    redraw(initialVoice, { kind: 'presence', presence });
    expect(within(voice).getByRole('button', { name: 'Watch only in #c', description: watchHint })).toBeTruthy();
  });

  // The default talk key's label in the fake control, and its note.
  const talkKeyDescription = 'Talk key: ` (backtick). It works only while this tab has focus, and not while you are typing.';
  const silenced = (patch: Partial<VoiceState>): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });
  it.each([
    ['muted', { muted: true }, 'Hold to talk sends nothing while you are muted. Unmute to talk.'],
    ['deafened', { muted: true, deafened: true }, 'Hold to talk sends nothing while you are deafened. Undeafen to talk.'],
  ])('Hold to talk says why it will not send while %s, and a press sends nothing', (_what, patch, said) => {
    const { voice, client } = panel(silenced(patch), 'c');
    // The talk key is in the description after the reason (issue #2198).
    const talk = within(voice).getByRole('button', { name: 'Hold to talk', description: `${said} ${talkKeyDescription}` });
    expect(talk.getAttribute('aria-disabled')).toBe('true');
    expect(document.getElementById('voice-talk-why')?.textContent).toBe(said);
    // The press still reaches the client, whose gate is shut while muted or
    // deafened (gate.test.ts; the browser test holds it against a live room).
    const press = vi.spyOn(client, 'press');
    fireEvent.keyDown(talk, { key: ' ', code: 'Space' });
    expect(press).toHaveBeenCalledTimes(1);
    expect(client.snapshot().transmitting).toBe(false);
  });

  it('Hold to talk is not marked off, or described but by its talk key, while it can send', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
    expect(talk.hasAttribute('aria-disabled')).toBe(false);
    expect(talk.getAttribute('aria-describedby')).toBe('voice-talk-key');
    expect(talk.querySelector('.voice-tooltip')?.textContent).toBe('Hold to talk (`)');
    expect(talk.getAttribute('aria-describedby')).not.toContain('voice-talk-why');
    expect(voice.querySelector('#voice-talk-why')).toBeNull();
  });
});

describe('the push-to-talk control (#2691)', () => {
  const warning = 'Focus this tab to use the talk key.';

  it('keeps the button name and changes the visible label and fill only while sending', () => {
    const idle = inVoice('connected', 'c');
    const { voice, redraw } = panel(idle, 'c');
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });

    redraw({ ...idle, talking: true });
    expect(talk.getAttribute('aria-pressed')).toBe('true');
    expect(talk.classList.contains('transmitting')).toBe(false);
    expect(voice.querySelector('.voice-tx')?.textContent).toBe('Waiting for the server');

    redraw({ ...idle, talking: true, transmitting: true });
    expect(within(voice).getByRole('button', { name: 'Hold to talk' })).toBe(talk);
    expect(within(talk).getByText('Talking').hasAttribute('hidden')).toBe(false);
    expect(within(talk).getByText('Hold to talk').hasAttribute('hidden')).toBe(true);
    expect(talk.classList.contains('transmitting')).toBe(true);
    expect(voice.querySelector('.voice-tx')?.textContent).toBe('Sending');
    expect(voice.classList.contains('sending')).toBe(true);

    // The connection known to be interrupted (issue #3825): held as before,
    // and not said to be heard.
    redraw({ ...idle, talking: true, transmitting: true, lineDown: true });
    expect(talk.getAttribute('aria-pressed')).toBe('true');
    expect(talk.classList.contains('transmitting')).toBe(false);
    expect(within(talk).getByText('Talking').hasAttribute('hidden')).toBe(true);
    expect(voice.classList.contains('sending')).toBe(false);
    expect(voice.querySelector('.voice-tx')?.textContent).toBe('Push to talk: connection interrupted');

    redraw(idle);
    expect(talk.getAttribute('aria-pressed')).toBe('false');
    expect(within(talk).getByText('Hold to talk').hasAttribute('hidden')).toBe(false);
    expect(within(talk).getByText('Talking').hasAttribute('hidden')).toBe(true);
    expect(talk.classList.contains('transmitting')).toBe(false);
  });

  it.each([['fine', '`'], ['coarse', undefined]] as const)('shows the expected binding for a %s pointer', (pointer, binding) => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === `(pointer: ${pointer})`, addEventListener: () => undefined, removeEventListener: () => undefined }));
    try {
      const { voice } = panel(inVoice('connected', 'c'), 'c');
      const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
      expect(talk.querySelector('kbd')?.textContent).toBe(binding);
      expect(voice.querySelector('.voice-phase')?.textContent).toBe('Connected · #c');
      expect(within(voice).queryByText(warning) !== null).toBe(pointer === 'fine');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('shows the browser focus warning until dismissed and remembers dismissal across mounts', () => {
    const state = inVoice('connected', 'c');
    try {
      const first = panel(state, 'c');
      expect(within(first.voice).getByText(warning)).toBeTruthy();
      const dismiss = within(first.voice).getByRole('button', { name: 'Dismiss talk key warning' });
      dismiss.focus();
      fireEvent.click(dismiss);
      expect(within(first.voice).queryByText(warning)).toBeNull();
      expect(document.activeElement).toBe(within(first.voice).getByRole('button', { name: 'Hold to talk' }));
      first.unmount();

      const next = panel(state, 'c');
      expect(within(next.voice).queryByText(warning)).toBeNull();
      expect(within(next.voice).getByRole('button', { name: 'Hold to talk', description: /only while this tab has focus/ })).toBeTruthy();
    } finally {
      window.localStorage.removeItem('conch.web.voice.talk-focus-warning.v1');
    }
  });
});

describe('the channel voice is in', () => {
  for (const [phase, label] of [
    ['connected', 'Connected'],
    ['reconnecting', 'Reconnecting'],
    ['unavailable', 'Voice unavailable'],
  ] as const) {
    it(`is a button back to it while another channel is on screen (${phase})`, () => {
      const { voice, opened, calls } = panel(inVoice(phase, 'a'), 'b');
      expect(voice.querySelector('.voice-phase')?.textContent).toBe(`${label} · #a`);
      fireEvent.click(within(voice).getByRole('button', { name: '#a' }));
      expect(opened).toEqual(['a']);
      // Opening the channel is all it does: no join, no leave.
      expect(calls).toEqual([]);
    });

    it(`is plain text while it is the channel on screen (${phase})`, () => {
      const { voice } = panel(inVoice(phase, 'a'), 'a');
      expect(voice.querySelector('.voice-phase')?.textContent).toBe(`${label} · #a`);
      expect(within(voice).queryByRole('button', { name: '#a' })).toBeNull();
      expect(voice.querySelector('.voice-phase button')).toBeNull();
    });
  }

  it('is a way back when no channel is on screen', () => {
    const { voice, opened } = panel(inVoice('connected', 'a'), null);
    fireEvent.click(within(voice).getByRole('button', { name: '#a' }));
    expect(opened).toEqual(['a']);
  });
});

// Issue #585: what the strip says about a channel's voice while not in it, row
// by row: nothing before the first frame, the live roster, the server out of
// reach (no roster, which may be stale), a person without voice, and a socket
// the server closed for another reason.
describe('the strip while not in voice', () => {
  const unreachable = 'Voice status unavailable: the server cannot be reached.';
  const notAllowed = 'Your account does not include voice. Ask whoever invited you.';
  const unread = 'Voice status could not be read.';
  const someone: VoicePresenceV2 = {
    ...presence,
    rooms: [{ participants: [{ principal_id: 3, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' }] }],
  };
  const lines = (voice: HTMLElement) => [unreachable, notAllowed, unread].filter((l) => voice.textContent.includes(l));
  const roster = (voice: HTMLElement) => within(voice).queryByRole('list', { name: / in voice$/ });
  // Enabled, disabled, or not there.
  const offered = (voice: HTMLElement) =>
    ['Join voice in #c', 'Watch only in #c'].map((name) => {
      const b = within(voice).queryByRole('button', { name });
      return b === null ? 'absent' : b.hasAttribute('disabled') ? 'disabled' : 'enabled';
    });

  it('says nothing yet before the first frame, and cannot be joined', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'loading' });
    expect(lines(voice)).toEqual([]);
    expect(roster(voice)).toBeNull();
    expect(offered(voice)).toEqual(['disabled', 'disabled']);
  });

  it('shows the roster of a live snapshot, and can be joined', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'presence', presence: someone });
    expect(lines(voice)).toEqual([]);
    expect(roster(voice)?.textContent).toContain('Member 3');
    expect(offered(voice)).toEqual(['enabled', 'enabled']);
  });

  it('cannot be joined on a snapshot that says voice is down', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'presence', presence: { ...presence, available: false } });
    expect(voice.textContent).toContain('Voice is unavailable right now; chat still works.');
    expect(offered(voice)).toEqual(['disabled', 'disabled']);
  });

  it('says the server cannot be reached, shows no roster, and cannot be joined', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'unreachable' });
    expect(lines(voice)).toEqual([unreachable]);
    expect(roster(voice)).toBeNull();
    expect(offered(voice)).toEqual(['disabled', 'disabled']);
  });

  it('tells a person without voice who to ask, and offers no join', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'not_allowed' });
    expect(lines(voice)).toEqual([notAllowed]);
    expect(voice.textContent).toMatch(/^Not in voice/);
    expect(roster(voice)).toBeNull();
    expect(offered(voice)).toEqual(['absent', 'absent']);
    expect(within(voice).queryAllByRole('button')).toEqual([]);
  });

  it('says the status could not be read after the server closed the socket, and cannot be joined', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'gone' });
    expect(lines(voice)).toEqual([unread]);
    expect(roster(voice)).toBeNull();
    expect(offered(voice)).toEqual(['disabled', 'disabled']);
  });

  it('says voice is not set up on a server without LiveKit, and offers no join', () => {
    const { voice } = panel(initialVoice, 'c', { kind: 'presence', presence: { ...presence, configured: false, available: false } });
    expect(voice.textContent).toContain('Voice is not set up on this server');
    expect(within(voice).queryAllByRole('button')).toEqual([]);
  });
});

// Issue #587: the roster never hides people. How many are in voice is its
// heading, which names the list; on a phone a CSS rule on the class set here
// shows three chips, and "+N more" the rest.
describe('the roster', () => {
  const inRoom = (n: number): VoicePresenceV2 => ({
    ...presence,
    rooms: [
      {
        participants: Array.from({ length: n }, (_, i) => ({
          principal_id: 10 + i,
          can_publish: true,
          transmitting: false,
          joined_at: '2026-10-18T00:00:00Z',
        })),
      },
    ],
  });
  const shown = (n: number) => panel(initialVoice, 'c', { kind: 'presence', presence: inRoom(n) }).voice;

  it('is absent, with no count, while nobody is in voice', () => {
    const voice = shown(0);
    expect(within(voice).queryByRole('list')).toBeNull();
    expect(within(voice).queryByRole('heading')).toBeNull();
    expect(voice.textContent).not.toMatch(/\d in voice/);
  });

  for (const n of [1, 8]) {
    it(`says ${String(n)} in voice, as its heading and as the list's name`, () => {
      const voice = shown(n);
      const heading = within(voice).getByRole('heading', { name: `${String(n)} in voice` });
      const list = within(voice).getByRole('list', { name: `${String(n)} in voice` });
      expect(list.getAttribute('aria-labelledby')).toBe(heading.id);
      expect(within(list).getAllByRole('listitem')).toHaveLength(n);
    });
  }

  for (const n of [1, 3]) {
    it(`offers no "more" button with ${String(n)} in voice, and caps nothing`, () => {
      const voice = shown(n);
      expect(within(voice).queryByRole('button', { name: /more$/ })).toBeNull();
      expect(within(voice).getByRole('list').classList.contains('capped')).toBe(false);
    });
  }

  it('with more than three, offers "+N more", which shows the rest and says so', () => {
    const voice = shown(8);
    const list = within(voice).getByRole('list', { name: '8 in voice' });
    const more = within(voice).getByRole('button', { name: '+5 more' });
    expect(more.getAttribute('aria-expanded')).toBe('false');
    expect(more.getAttribute('aria-controls')).toBe(list.id);
    expect(list.classList.contains('capped')).toBe(true);
    // Every name is still in the list: the cap only hides chips on a phone.
    expect(within(list).getAllByRole('listitem')).toHaveLength(8);

    fireEvent.click(more);
    const fewer = within(voice).getByRole('button', { name: 'Show fewer' });
    expect(fewer.getAttribute('aria-expanded')).toBe('true');
    expect(list.classList.contains('capped')).toBe(false);

    fireEvent.click(fewer);
    expect(within(voice).getByRole('button', { name: '+5 more' }).getAttribute('aria-expanded')).toBe('false');
    expect(list.classList.contains('capped')).toBe(true);
  });

  it('shows only Agent on an agent roster row at phone width', () => {
    const width = vi.spyOn(window, 'innerWidth', 'get').mockReturnValue(390);
    try {
      const room: Snapshot = {
        kind: 'presence',
        presence: {
          ...presence,
          rooms: [{ participants: [3, 4].map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' })) }],
        },
      };
      const people: ReadonlyMap<number, Person> = new Map([
        [3, { name: 'agent-in-voice', kind: 'agent', role: 'operator', manages: true }],
        [4, { name: 'human-in-voice', kind: 'human', role: 'operator', manages: true }],
      ]);
      const { voice } = panel(initialVoice, 'c', room, people);
      const agent = within(voice).getByText('agent-in-voice').closest('li') as HTMLElement;
      const human = within(voice).getByText('human-in-voice').closest('li') as HTMLElement;
      expect(within(agent).getByText('Agent').classList.contains('identity-label')).toBe(true);
      expect(agent.querySelectorAll('.identity-mark')).toHaveLength(1);
      expect(human.querySelectorAll('.identity-mark')).toHaveLength(0);
      expect(window.innerWidth).toBe(390);
    } finally {
      width.mockRestore();
    }
  });
});

// Issue #641: a capped roster keeps the viewer's own chip, wherever the
// roster has it, and hides the others after it; the list's order is the
// roster's.
describe('the capped roster keeps the viewer', () => {
  const room = (ids: readonly number[]): VoicePresenceV2 => ({
    ...presence,
    rooms: [{ participants: ids.map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' })) }],
  });
  const chips = (ids: readonly number[]) => {
    const { voice } = panel(initialVoice, 'c', { kind: 'presence', presence: room(ids) });
    return within(within(voice).getByRole('list')).getAllByRole('listitem');
  };
  const hidden = (items: readonly HTMLElement[]) => items.map((li) => li.classList.contains('beyond'));

  // The roster is in principal order, and the viewer is 7.
  it('shows the viewer, seventh of eight, with the first two others', () => {
    const items = chips([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(items[6]?.querySelector('.who')?.textContent).toContain('You');
    expect(hidden(items)).toEqual([false, false, true, true, true, true, false, true]);
  });

  it('keeps the first three when the viewer is already among them', () => {
    const items = chips([7, 8, 9, 10, 11, 12, 13, 14]);
    expect(hidden(items)).toEqual([false, false, false, true, true, true, true, true]);
  });

  it('keeps the first three when the viewer is not in voice', () => {
    const items = chips([1, 2, 3, 4, 5]);
    expect(hidden(items)).toEqual([false, false, false, true, true]);
  });

  it('hides nobody with three or fewer', () => {
    expect(hidden(chips([1, 2, 7]))).toEqual([false, false, false]);
  });
});

// Issue #587 (F12): the roster sits above the state and controls. The
// browser's talk-key warning, until dismissed, is beside the state line, so
// it adds no line to the dock (#2691). A longer
// status line keeps the layout elements, their order and their classes. The
// mute and deafen badges sit out of flow on the avatar.
describe('the strip in voice', () => {
  const joined = (deafened: boolean): VoiceState => ({ ...inVoice('connected', 'c'), muted: deafened, deafened });
  const someone: VoicePresenceV2 = {
    ...presence,
    rooms: [{ participants: [{ principal_id: 7, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' }] }],
  };
  // The strip's elements, in order, excluding the out-of-flow silence icon,
  // the flag word and the state glyphs' internal SVG shapes.
  const shape = (voice: HTMLElement) =>
    Array.from(voice.querySelectorAll('.voice-bar, .voice-bar *'))
      // The flag line's word comes and goes with a mute, in the slot that stays.
      .filter((el) => el.closest('.voice-silence, .flag, .voice-controls .icon') === null)
      .map((el) => `${el.tagName}.${el.getAttribute('class') ?? ''}`);

  // Issue #2202: the page's own chip arrives with a presence snapshot a moment
  // after the join; the room for it, in the real chip's markup, is there before.
  it('holds the height of the roster, unseen, before the first chip arrives', () => {
    const { voice } = panel(joined(false), 'c', { kind: 'presence', presence });
    const bar = voice.querySelector('.voice-bar');
    expect(Array.from(bar?.children ?? []).map((el) => el.className)).toEqual(['voice-who reserved', 'voice-row']);
    expect(bar?.querySelector('.voice-who')?.getAttribute('aria-hidden')).toBe('true');
    expect(within(voice).queryByRole('heading', { name: /in voice$/ })).toBeNull();
  });

  describe('the own chip held before presence lists the viewer', () => {
    const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'Ana' } as Person], [7, { name: 'Bartholomew' } as Person]]);
    const drawn = (roster: readonly Occupant[], mayModerate: boolean) => {
      const r = render(<Roster channel="c" mayModerate={mayModerate} reserve roster={roster} people={people} viewer={3} viewerName="Ana" elsewhere={false} speaking={new Set()} volumes={new Map()} />);
      return r.container;
    };
    const other: Occupant = { principal: 7, transmitting: false, camera: false, sharing: false, sharingAudio: false, joinedAt: '2026-10-18T00:00:00Z' };
    const own: Occupant = { ...other, principal: 3 };

    // The same for a moderator (#2832): what they may do is in a menu, so
    // their standing arriving after the join changes no chip.
    it.each([[true], [false]])('is the name alone, hidden and inert, for a moderator: %s', (mayModerate) => {
      const chip = drawn([], mayModerate).querySelector('li.reserved');
      expect(chip?.getAttribute('aria-hidden')).toBe('true');
      expect(chip?.hasAttribute('inert')).toBe(true);
      expect(chip?.textContent).toBe('Ana');
      expect(chip?.querySelector('button, [role="button"]')).toBeNull();
    });

    // The held chip takes the slot the real one will sort into (by principal).
    it.each([
      ['last, after lower ids', [1, 2], 2],
      ['first, before higher ids', [7, 9], 0],
      ['between lower and higher ids', [1, 7], 1],
    ])('sits %s', (_, ids, at) => {
      const chips = Array.from(drawn(ids.map((principal) => ({ ...other, principal })), true).querySelectorAll('li'));
      expect(chips).toHaveLength(ids.length + 1);
      expect(chips.findIndex((c) => c.classList.contains('reserved'))).toBe(at);
    });

    it('is replaced by the real chip when presence lists the viewer', () => {
      const container = drawn([other, own], true);
      expect(container.querySelectorAll('li.reserved')).toHaveLength(0);
      expect(container.querySelectorAll('li')).toHaveLength(2);
      expect(screen.getByRole('button', { name: 'Ana' })).toBeTruthy();
    });
  });

  // Issue #2512: on a phone's Voice view a chip is half the row and a long
  // name ends in an ellipsis. That name is a control that shows the whole
  // name, and it stays the same element as LIVE comes and goes, so an open
  // popover and the keyboard focus survive a share starting or stopping.
  describe('a clipped name in the roster', () => {
    const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'Ana' } as Person], [7, { name: 'Bartholomew' } as Person]]);
    const occupant = (principal: number): Occupant => ({ principal, transmitting: false, camera: false, sharing: false, sharingAudio: false, joinedAt: '2026-10-18T00:00:00Z' });
    const roster = (liveStreams: ReadonlySet<number>, mayModerate = false, who = people) => (
      <Roster channel="c" mayModerate={mayModerate} roster={[occupant(3), occupant(7)]} people={who} viewer={3} viewerName="Ana" elsewhere={false} speaking={new Set()} liveStreams={liveStreams} volumes={new Map()} />
    );
    // jsdom has no layout: Ana fits and Bartholomew is clipped.
    const clip = () => {
      const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(60);
      const textWidth = vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(function (this: HTMLElement) {
        return this.textContent === 'Bartholomew' ? 90 : 35;
      });
      return () => { width.mockRestore(); textWidth.mockRestore(); };
    };

    it('is a control named by the whole name, and a name that fits is not', () => {
      const restore = clip();
      try {
        render(roster(new Set()));
        const name = screen.getByRole('button', { name: 'Bartholomew' });
        expect(name.tagName).toBe('SPAN');
        expect(name.tabIndex).toBe(0);
        expect(name.textContent).toBe('Bartholomew');
        // The popover draws the name from an attribute: the chip's text and
        // what is read out hold the name once.
        const popover = name.parentElement?.querySelector('.voice-full-name');
        expect(popover?.getAttribute('popover')).toBe('auto');
        expect(popover?.getAttribute('data-name')).toBe('Bartholomew');
        expect(popover?.getAttribute('aria-hidden')).toBe('true');
        expect(popover?.textContent).toBe('');
        expect(screen.queryByRole('button', { name: 'Ana' })).toBeNull();
        expect(document.querySelectorAll('.voice-full-name')).toHaveLength(1);
      } finally {
        restore();
      }
    });

    it('opens from the name, Enter or a tap anywhere on the chip', () => {
      const restore = clip();
      try {
        render(roster(new Set()));
        const name = screen.getByRole('button', { name: 'Bartholomew' });
        const chip = name.closest('li');
        if (chip === null) throw new Error('no chip');
        const show = vi.fn();
        const popover = chip.querySelector<HTMLElement>('.voice-full-name');
        if (popover === null) throw new Error('no popover');
        popover.showPopover = show;
        Object.defineProperty(popover, 'matches', { value: () => false });
        fireEvent.click(name);
        fireEvent.keyDown(name, { key: 'Enter' });
        const avatar = chip.querySelector('.avatar');
        if (avatar === null) throw new Error('no avatar');
        fireEvent.click(avatar);
        expect(show).toHaveBeenCalledTimes(3);
        expect(show).toHaveBeenCalledWith({ source: name });
      } finally {
        restore();
      }
    });

    it('keeps the same name, its focus and its popover as LIVE comes and goes', () => {
      const restore = clip();
      try {
        const { rerender } = render(roster(new Set()));
        const name = screen.getByRole('button', { name: 'Bartholomew' });
        const popover = name.parentElement?.querySelector('.voice-full-name');
        name.focus();
        expect(document.activeElement).toBe(name);
        rerender(roster(new Set([7])));
        expect(screen.getByRole('listitem', { name: 'Bartholomew, sharing their screen' }).querySelector('.who')).toBe(name);
        expect(name.parentElement?.querySelector('.voice-full-name')).toBe(popover);
        expect(document.activeElement).toBe(name);
        rerender(roster(new Set()));
        expect(screen.getByRole('button', { name: 'Bartholomew' })).toBe(name);
        expect(name.parentElement?.querySelector('.voice-full-name')).toBe(popover);
        expect(document.activeElement).toBe(name);
      } finally {
        restore();
      }
    });

    // Activating the name is never talking, even with Space or Enter bound
    // as the talk key: the window's talk-key listener does not see it.
    it.each([['Space', ' '], ['Enter', 'Enter']])('does not reach the talk key bound to %s', (code, key) => {
      const restore = clip();
      try {
        const press = vi.fn();
        const release = vi.fn();
        const Talk = () => { useTalkKeys({ keyboard: true, mouse: false, talkKey: code, press, release }); return null; };
        render(<>{roster(new Set())}<Talk /></>);
        const name = screen.getByRole('button', { name: 'Bartholomew' });
        const popover = name.parentElement?.querySelector<HTMLElement>('.voice-full-name');
        if (popover == null) throw new Error('no popover');
        const show = vi.fn();
        popover.showPopover = show;
        Object.defineProperty(popover, 'matches', { value: () => false });
        name.focus();
        show.mockClear();
        fireEvent.keyDown(name, { key, code });
        expect(show).toHaveBeenCalledTimes(1);
        expect(press).not.toHaveBeenCalled();
        // The same key elsewhere on the page still talks.
        fireEvent.keyDown(document.body, { key, code });
        expect(press).toHaveBeenCalledTimes(1);
      } finally {
        restore();
      }
    });

    it('stays a tab stop while focused, even once the whole name fits', () => {
      const restore = clip();
      const { rerender } = render(roster(new Set()));
      const name = screen.getByRole('button', { name: 'Bartholomew' });
      name.focus();
      restore();
      // A name that changes is measured again, and this one fits.
      rerender(roster(new Set(), false, new Map([[3, { name: 'Ana' } as Person], [7, { name: 'Bart' } as Person]])));
      expect(screen.getByText('Bart')).toBe(name);
      expect(name.tabIndex).toBe(0);
      expect(document.activeElement).toBe(name);
      fireEvent.blur(name);
      expect(name.hasAttribute('tabindex')).toBe(false);
      expect(name.hasAttribute('role')).toBe(false);
    });
  });

  // Issue #2832: a moderator's roster is the list everyone sees, so nothing
  // moves when it or their standing changes. A person's name is a button that
  // opens their menu, which has Remove from voice.
  describe('a person\'s menu in a moderator\'s roster', () => {
    const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'Ana' } as Person], [7, { name: 'Bartholomew' } as Person], [9, { name: 'Cleo' } as Person]]);
    const occupant = (principal: number): Occupant => ({ principal, transmitting: false, camera: false, sharing: false, sharingAudio: false, joinedAt: '2026-10-18T00:00:00Z' });
    const onVolume = vi.fn();
    const onMute = vi.fn();
    const roster = ({ ids = [3, 7, 9], mayModerate = true, inVoice: joinedHere = true, channel = 'c' } = {}) => (
      <Roster channel={channel} mayModerate={mayModerate} roster={ids.map(occupant)} people={people} viewer={3} viewerName="Ana" elsewhere={false} speaking={new Set()} volumes={new Map()} onVolume={joinedHere ? onVolume : undefined} onMute={joinedHere ? onMute : undefined} />
    );
    const nameOfPerson = (name: string) => screen.getByRole('button', { name });
    const menuFor = (name: string) => screen.getByRole('group', { name: `${name} in voice` });
    beforeEach(() => { onVolume.mockClear(); onMute.mockClear(); });

    it('has the list everyone sees, and says a person has options', () => {
      const shape = (mayModerate: boolean) => {
        const { container } = render(roster({ mayModerate }));
        const list = Array.from(container.querySelectorAll('ul, ul *')).map((el) => `${el.tagName}.${el.className}`);
        const hint = container.querySelector('.voice-who-hint')?.textContent;
        cleanup();
        return { list, hint };
      };
      const moderator = shape(true);
      const member = shape(false);
      expect(moderator.list).toEqual(member.list);
      expect(moderator.hint).toBe('Tap a person for options');
      expect(member.hint).toBeUndefined();
    });

    it('opens from the name, a tap on the chip, Enter or Space, and closes from it, Escape, Close or a press outside', () => {
      render(roster());
      const name = nameOfPerson('Bartholomew');
      const avatar = name.closest('li')?.querySelector('.avatar');
      if (avatar == null) throw new Error('no avatar');
      const closed = () => {
        expect(screen.queryByRole('group')).toBeNull();
        expect(name.getAttribute('aria-expanded')).toBe('false');
      };
      closed();
      const ways: (readonly [() => void, () => void])[] = [
        [() => { fireEvent.click(name); }, () => { fireEvent.click(name); }],
        [() => { fireEvent.click(avatar); }, () => { fireEvent.pointerDown(avatar); fireEvent.click(avatar); }],
        [() => { fireEvent.keyDown(name, { key: 'Enter' }); }, () => { fireEvent.keyDown(document.activeElement ?? name, { key: 'Escape' }); }],
        [() => { fireEvent.keyDown(name, { key: ' ' }); }, () => { fireEvent.click(within(menuFor('Bartholomew')).getByRole('button', { name: 'Close' })); }],
      ];
      for (const [open, close] of ways) {
        open();
        expect(name.getAttribute('aria-expanded')).toBe('true');
        expect(document.activeElement).toBe(within(menuFor('Bartholomew')).getByRole('button', { name: 'Close' }));
        close();
        closed();
        expect(document.activeElement).toBe(name);
      }
      fireEvent.click(name);
      fireEvent.pointerDown(document.body);
      closed();
      // A held key opens it once.
      fireEvent.keyDown(name, { key: 'Enter' });
      fireEvent.keyDown(name, { key: 'Enter', repeat: true });
      expect(menuFor('Bartholomew')).toBeTruthy();
    });

    it('holds the volume and Mute for me, then Remove from voice, named for its person', () => {
      render(roster());
      fireEvent.click(nameOfPerson('Bartholomew'));
      const menu = menuFor('Bartholomew');
      expect(within(menu).getAllByRole('button').map((b) => b.getAttribute('aria-label') ?? b.textContent)).toEqual(['Close', 'Mute Bartholomew for you', 'Remove Bartholomew from voice']);
      fireEvent.change(within(menu).getByRole('slider', { name: 'Volume of Bartholomew' }), { target: { value: '40' } });
      expect(onVolume).toHaveBeenCalledWith(7, 0.4);
      fireEvent.click(within(menu).getByRole('button', { name: 'Mute Bartholomew for you' }));
      expect(onMute).toHaveBeenCalledWith(7, true);
    });

    it.each([
      ['the viewer\'s own', 'Ana', true],
      ['anyone\'s, while this page is not in voice', 'Cleo', false],
    ])('holds Remove from voice alone: %s', (_what, name, joinedHere) => {
      render(roster({ inVoice: joinedHere }));
      fireEvent.click(nameOfPerson(name));
      expect(within(menuFor(name)).queryByRole('slider')).toBeNull();
      expect(within(menuFor(name)).getByRole('button', { name: `Remove ${name} from voice` })).toBeTruthy();
    });

    it('asks before it removes, with focus on Cancel, which goes back to the name; a press outside leaves the question', () => {
      render(roster());
      fireEvent.click(nameOfPerson('Bartholomew'));
      fireEvent.click(screen.getByRole('button', { name: 'Remove Bartholomew from voice' }));
      const question = screen.getByRole('group', { name: 'Confirm moderation' });
      expect(question.textContent).toContain('Remove Bartholomew from voice in #c now.');
      expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Cancel' }));
      fireEvent.pointerDown(document.body);
      expect(screen.getByRole('group', { name: 'Confirm moderation' })).toBe(question);
      fireEvent.click(within(question).getByRole('button', { name: 'Cancel' }));
      expect(screen.queryByRole('group')).toBeNull();
      expect(document.activeElement).toBe(nameOfPerson('Bartholomew'));
    });

    it('closes when its person leaves, giving its focus to a name still there', () => {
      const { rerender } = render(roster());
      fireEvent.click(nameOfPerson('Bartholomew'));
      rerender(roster({ ids: [3, 9] }));
      expect(screen.queryByRole('group')).toBeNull();
      expect(document.activeElement).toBe(nameOfPerson('Ana'));
    });

    it('drops the question when the roster becomes another channel\'s', () => {
      const { rerender } = render(roster());
      fireEvent.click(nameOfPerson('Bartholomew'));
      fireEvent.click(screen.getByRole('button', { name: 'Remove Bartholomew from voice' }));
      rerender(roster({ channel: 'd' }));
      expect(screen.queryByRole('group')).toBeNull();
      expect(document.activeElement).toBe(nameOfPerson('Bartholomew'));
    });

    it('keeps the name and its focus when the standing arrives late, and closes when it goes', () => {
      const { rerender, container } = render(roster({ mayModerate: false }));
      const chips = container.querySelector('ul');
      const name = within(container).getByText('Bartholomew');
      expect(screen.queryByRole('button')).toBeNull();
      rerender(roster());
      expect(container.querySelector('ul')).toBe(chips);
      expect(nameOfPerson('Bartholomew')).toBe(name);
      fireEvent.click(name);
      rerender(roster({ mayModerate: false }));
      expect(screen.queryByRole('group')).toBeNull();
      rerender(roster());
      expect(screen.queryByRole('group')).toBeNull();
    });

    describe('voice removal keeps its channel id (issue #3780)', () => {
      const identified = (channel = 'c', channelId = 42) => (
        <Roster channel={channel} channelId={channelId} mayModerate roster={[occupant(7)]} people={people} viewer={3} viewerName="Ana" elsewhere={false} speaking={new Set()} volumes={new Map()} />
      );
      const askToRemove = () => {
        fireEvent.click(nameOfPerson('Bartholomew'));
        fireEvent.click(screen.getByRole('button', { name: 'Remove Bartholomew from voice' }));
        return within(screen.getByRole('group', { name: 'Confirm moderation' }));
      };

      it('sends the channel id with its name from the phone roster', async () => {
        const moderate = vi.spyOn(api, 'moderate').mockResolvedValue({ ok: true, value: null });
        try {
          render(identified());
          const confirm = askToRemove();
          fireEvent.click(confirm.getByRole('button', { name: 'Remove from voice' }));
          await act(() => Promise.resolve());
          expect(moderate).toHaveBeenCalledExactlyOnceWith({ name: 'c', id: 42 }, 'kickVoice', 7);
        } finally {
          moderate.mockRestore();
        }
      });

      it.each([
        { what: 'is renamed', channel: 'renamed', channelId: 42 },
        { what: 'gives way to another channel with its name', channel: 'c', channelId: 99 },
      ])('takes the question back when the channel $what', async ({ channel, channelId }) => {
        const moderate = vi.spyOn(api, 'moderate').mockResolvedValue({ ok: true, value: null });
        try {
          const { rerender } = render(identified());
          askToRemove();
          rerender(identified(channel, channelId));
          await act(() => Promise.resolve());
          expect(screen.queryByRole('group', { name: 'Confirm moderation' })).toBeNull();
          expect(moderate).not.toHaveBeenCalled();
        } finally {
          moderate.mockRestore();
        }
      });

      it('says a channel_mismatch removed nobody and keeps the person listed', async () => {
        const moderate = vi.spyOn(api, 'moderate').mockResolvedValue({ ok: false, failure: 'invalid', code: 'channel_mismatch', message: 'the channel name now resolves to another channel' });
        try {
          render(identified());
          const confirm = askToRemove();
          fireEvent.click(confirm.getByRole('button', { name: 'Remove from voice' }));
          expect(await screen.findByText("This channel's name changed. Nothing was removed or changed.")).toBeTruthy();
          expect(moderate).toHaveBeenCalledExactlyOnceWith({ name: 'c', id: 42 }, 'kickVoice', 7);
          expect(within(screen.getByRole('list', { name: '1 in voice' })).getByRole('button', { name: 'Bartholomew' })).toBeTruthy();
        } finally {
          moderate.mockRestore();
        }
      });
    });
  });

  it('keeps the roster above the state and controls, the focus warning beside the state line, with Leave voice last', () => {
    const { voice } = panel(joined(false), 'c', { kind: 'presence', presence: someone });
    const bar = voice.querySelector('.voice-bar');
    expect(Array.from(bar?.children ?? []).map((el) => el.className)).toEqual(['voice-who', 'voice-row']);
    const row = voice.querySelector('.voice-row');
    expect(Array.from(row?.children ?? []).map((el) => el.className)).toEqual(['voice-state', 'voice-controls']);
    const line = voice.querySelector('.voice-state > .voice-phase-line');
    expect(Array.from(line?.children ?? []).map((el) => el.className)).toEqual(['voice-phase', 'hint talk-focus-warning']);
    const leave = within(voice).getByRole('button', { name: 'Leave voice' });
    expect(leave.parentElement?.lastElementChild).toBe(leave);
    expect(leave.parentElement?.className).toBe('voice-end-controls');
    expect(leave.closest('.voice-controls')).not.toBeNull();
  });

  it('keeps the same layout elements when deafened, the longest status line', () => {
    const before = shape(panel(joined(false), 'c', { kind: 'presence', presence: someone }).voice);
    cleanup();
    const { voice } = panel(joined(true), 'c', { kind: 'presence', presence: someone });
    expect(voice.querySelector('.voice-state')?.textContent).toContain('Deafened (you hear no one, and you are muted).');
    expect(shape(voice)).toEqual(before);
  });
});

// Issue #965: the strip says Sending only while audio is sent (#2198); a press
// that waits for conchd's answer says so, and Hold to talk shows pressed.
// The release delay is set in Voice options.
describe('what is sent, as the strip says it', () => {
  // Issue #2198 (UI-talk-3, UI-talk-4, UI-talk-6, UI-talk-7).
  it('says Open mic: sending, and Muted: not sending, in the strip, with no chip for the microphone', () => {
    const { voice, redraw } = panel({ ...inVoice('connected', 'c'), mode: 'open', talking: true, transmitting: true }, 'c');
    expect(voice.querySelector('.voice-tx')?.textContent).toBe('Open mic: sending');
    expect(within(voice).queryByText('Microphone in use')).toBeNull();
    redraw({ ...inVoice('connected', 'c'), mode: 'open', muted: true });
    expect(voice.querySelector('.voice-tx')?.textContent).toBe('Muted: not sending');
    expect(voice.querySelector('.voice-state .chip')).toBeNull();
  });

  it('says in Voice options, while the page holds the microphone, that it does', () => {
    const { voice, redraw } = panel(inVoice('connected', 'c'), 'c');
    const options = () => voice.querySelector('#voice-options')?.textContent ?? '';
    expect(options()).toContain('This page is using your microphone.');
    redraw({ ...inVoice('connected', 'c'), watchOnly: true });
    expect(options()).not.toContain('This page is using your microphone.');
    redraw({ ...inVoice('connected', 'c'), missing: true });
    expect(options()).not.toContain('This page is using your microphone.');
  });

  it('keeps Talk key, Voice diagnostics and About talking in Voice options, in that order', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    expect(within(voice).queryByRole('button', { name: 'About talking and sharing' })).toBeNull();
    expect(voice.querySelector('.voice-notes .talk-key-note')).toBeNull();
    expect(voice.querySelector('.voice-notes .share-line')).toBeNull();
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    expect(voice.querySelector('#voice-options .talk-key-note')).not.toBeNull();
    expect(voice.querySelector('#voice-options .share-line')).not.toBeNull();
    const talk = voice.querySelector('#voice-talk-key-options');
    const diagnostics = voice.querySelector('#voice-diagnostics-options');
    const about = voice.querySelector('#voice-about-talking');
    expect(talk).not.toBeNull();
    expect(diagnostics).not.toBeNull();
    expect(about).not.toBeNull();
    expect(talk?.compareDocumentPosition(diagnostics as Element)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(diagnostics?.compareDocumentPosition(about as Element)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  it('names the icon buttons and shows their state by glyph, shape hook and aria-pressed', () => {
    const { voice, redraw } = panel(inVoice('connected', 'c'), 'c');
    for (const name of ['Open mic', 'Mute', 'Deafen', 'Share screen', 'Voice options', 'Leave voice']) {
      const button = within(voice).getByRole('button', { name });
      expect(button.classList.contains('voice-icon')).toBe(true);
      expect(button.getAttribute('aria-label')).toBe(name);
      expect(button.querySelector('.voice-tooltip')?.textContent).toBe(name);
    }
    expect(within(voice).getByRole('button', { name: 'Open mic' }).getAttribute('aria-pressed')).toBe('false');
    expect(within(voice).getByRole('button', { name: 'Mute' }).getAttribute('aria-pressed')).toBe('false');
    expect(within(voice).getByRole('button', { name: 'Deafen' }).getAttribute('aria-pressed')).toBe('false');

    redraw({ ...inVoice('connected', 'c'), muted: true });
    const mute = within(voice).getByRole('button', { name: 'Unmute' });
    expect(mute.getAttribute('aria-pressed')).toBe('true');
    expect(mute.querySelector('svg rect')).toBeNull();
    redraw({ ...inVoice('connected', 'c'), muted: true, deafened: true });
    expect(within(voice).getByRole('button', { name: 'Muted by deafen' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(voice).getByRole('button', { name: 'Undeafen' }).getAttribute('aria-pressed')).toBe('true');
  });

  it('puts the talk key in the tooltip and the description of Hold to talk, with the notes closed', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    const talk = within(voice).getByRole('button', { name: 'Hold to talk', description: 'Talk key: ` (backtick). It works only while this tab has focus, and not while you are typing.' });
    expect(talk.querySelector('.voice-tooltip')?.textContent).toBe('Hold to talk (`)');
  });

  // Round 2 (codex review of #2201), updated for the permanent options section.
  it('keeps About talking in Voice options through mode, grant and sharing changes', () => {
    const { voice, redraw } = panel(inVoice('connected', 'c'), 'c');
    const about = () => voice.querySelector('#voice-options #voice-about-talking');
    expect(about()).not.toBeNull();
    // Open microphone: the sharing line is still in Voice options.
    redraw({ ...inVoice('connected', 'c'), mode: 'open' });
    expect(about()).not.toBeNull();
    // Listen only: the section stays, with no talk-key or sharing line.
    redraw({ ...inVoice('connected', 'c'), listenOnly: true });
    expect(about()).not.toBeNull();
    expect(about()?.querySelector('.share-line')).toBeNull();
    // Sharing now: the talk-key line is all there is, in push to talk.
    redraw({ ...inVoice('connected', 'c'), share: { kind: 'stopping' } });
    expect(about()).not.toBeNull();
    redraw({ ...inVoice('connected', 'c'), mode: 'open', share: { kind: 'stopping' } });
    expect(about()).not.toBeNull();
  });

  // Issue #2877: one line says why, while the mute is the page's.
  it('says why the microphone was muted when the page was hidden, until the person mutes or unmutes', () => {
    const muted = { ...inVoice('connected', 'c'), mode: 'open' as const, muted: true };
    const { voice, redraw } = panel({ ...muted, mutedOnHide: true }, 'c');
    const line = within(voice).getAllByRole('status').filter((n) => n.textContent === hiddenMuteNote);
    expect(line).toHaveLength(1);
    redraw(muted);
    expect(voice.textContent).not.toContain(hiddenMuteNote);
    for (const patch of [{ listenOnly: true }, { watchOnly: true }]) {
      redraw({ ...muted, mutedOnHide: true, ...patch });
      expect(voice.textContent, JSON.stringify(patch)).not.toContain(hiddenMuteNote);
    }
  });

  it('opens Voice options notes that the compact call keeps: they are not the supplemental ones it hides', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    for (const selector of ['#voice-options .talk-key-note', '#voice-options .share-line']) {
      const note = voice.querySelector(selector);
      expect(note, selector).not.toBeNull();
      expect(note?.classList.contains('voice-supplemental'), selector).toBe(false);
    }
  });

  it.each([
    ['plain', {}, 'Talk key: ` (backtick). It works only while this tab has focus, and not while you are typing.'],
    ['muted', { muted: true }, 'Hold to talk sends nothing while you are muted. Unmute to talk. Talk key: ` (backtick). It works only while this tab has focus, and not while you are typing.'],
    ['listen only', { listenOnly: true }, 'Hold to talk is off: this session is listen only.'],
    ['watch only', { watchOnly: true }, 'Hold to talk is off: you are in Watch only. Use microphone to talk.'],
    ['watch only and muted', { watchOnly: true, muted: true }, 'Hold to talk is off: you are in Watch only. Use microphone to talk.'],
  ] as const)('Hold to talk, %s: its description is %j, and points only at what is drawn', (_what, patch, said) => {
    const { voice } = panel({ ...inVoice('connected', 'c'), ...patch }, 'c');
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
    const ids = (talk.getAttribute('aria-describedby') ?? '').split(' ').filter((id) => id !== '');
    expect(ids.length).toBeGreaterThan(0);
    for (const id of ids) expect(document.getElementById(id), `#${id} is drawn`).not.toBeNull();
    expect(ids.map((id) => document.getElementById(id)?.textContent).join(' ')).toBe(said);
    // Where nothing can be sent the key is not advertised, in the tooltip
    // either: it says why instead.
    if (_what.includes('only')) expect(talk.querySelector('.voice-tooltip')?.textContent).toBe(said);
  });

  // Round 3 (independent review of #2201), with About moved out of the strip.
  it('draws no stray About control on a touch screen that cannot share, and names no key', () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query.includes('pointer: coarse'), media: query, addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined }));
    try {
      const noShare = { ...chrome, canShare: false };
      render(<VoicePanel voice={{ ...control(inVoice('connected', 'c'), [], { kind: 'presence', presence }), features: noShare }} viewer={7} viewerName="" people={new Map()} viewed="c" onOpen={() => undefined} />);
      const voice = screen.getByRole('region', { name: 'Voice' });
      expect(within(voice).queryByRole('button', { name: 'About talking and sharing' })).toBeNull();
      // No keyboard key is named for Hold to talk either (F18).
      const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
      expect(talk.querySelector('.voice-tooltip')).toBeNull();
      expect(talk.hasAttribute('title')).toBe(false);
      expect(talk.hasAttribute('aria-describedby')).toBe(false);
      expect(document.getElementById('voice-talk-key')).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('shows About talking in Voice options, which closes on Leave voice and a rejoin', () => {
    const { voice, redraw } = panel(inVoice('connected', 'c'), 'c');
    const toggle = () => within(voice).getByRole('button', { name: 'Voice options' });
    expect(toggle().getAttribute('aria-controls')).toBe('voice-options');
    fireEvent.click(toggle());
    expect(toggle().getAttribute('aria-expanded')).toBe('true');
    expect(voice.querySelector('#voice-options #voice-about-talking')).not.toBeNull();
    redraw(initialVoice);
    redraw(inVoice('connected', 'c'));
    expect(toggle().getAttribute('aria-expanded')).toBe('false');
    expect(voice.querySelector('.voice-notes .talk-key-note')).toBeNull();
  });

  it('says for a viewer beside their voice on another device what is true, not Use microphone', () => {
    const { voice } = panel({ ...inVoice('connected', 'c'), watchOnly: true, viewer: true }, 'c');
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
    const said = 'Hold to talk is off: you are watching beside your voice on another device.';
    expect(talk.querySelector('.voice-tooltip')?.textContent).toBe(said);
    expect(document.getElementById('voice-talk-key')?.textContent).toBe(said);
    expect(within(voice).queryByRole('button', { name: 'Use microphone' })).toBeNull();
  });

  it('shows "x stopped sharing." in the strip, and nothing in the stage, when no stage content is left', () => {
    const stage = document.createElement('div');
    document.body.append(stage);
    const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
    const sharing = (on: boolean): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ principal_id: 3, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', sharing: on, ...(on ? { share_started_at: '2026-10-18T00:00:00Z' } : {}) }] }] } });
    const mount = (state: VoiceState, snapshot: Snapshot) => (
      <StageHost.Provider value={stage}>
        <VoiceStrip.Provider value={() => undefined}>
          <VoicePanel voice={control(state, [], snapshot)} viewer={7} viewerName="" people={bob} viewed="c" onOpen={() => undefined} />
        </VoiceStrip.Provider>
      </StageHost.Provider>
    );
    const view = render(mount({ ...inVoice('connected', 'c'), watched: new Set([3]) }, sharing(true)));
    view.rerender(mount({ ...inVoice('connected', 'c'), watched: new Set() }, sharing(false)));
    const voice = screen.getByRole('region', { name: 'Voice' });
    expect(within(voice).getByText('bob stopped sharing.').getAttribute('role')).toBe('status');
    // The stage stays empty, so the share layout does not claim the page.
    expect(stage.childElementCount).toBe(0);
    view.unmount();
    stage.remove();
  });

  it('highlights the roster chip while sending or speaking and clears it on release', () => {
    const sending = { principal_id: 3, can_publish: true, transmitting: true, joined_at: '2026-10-18T00:00:00Z' };
    const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
    const snapshot = (transmitting: boolean): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ ...sending, transmitting }] }] } });
    const state = inVoice('connected', 'c');
    const { voice, redraw } = panel(state, 'c', snapshot(true), bob);
    const chip = within(voice).getByRole('listitem');
    expect(chip.classList.contains('sending')).toBe(true);
    expect(chip.querySelectorAll('.state')).toHaveLength(1);
    expect(chip.querySelector('.state.sending')).not.toBeNull();
    expect(chip.textContent).toContain('(sending)');

    redraw({ ...state, speaking: new Set([3]) });
    expect(chip.classList.contains('speaking')).toBe(true);
    expect(chip.querySelectorAll('.state')).toHaveLength(1);
    expect(chip.querySelector('.state.speaking')).not.toBeNull();
    expect(chip.textContent).toContain('(speaking)');

    redraw(state, snapshot(false));
    expect(chip.matches('.sending, .speaking')).toBe(false);
    expect(chip.querySelector('.state, .said')).toBeNull();
  });

  // Issue #2692 (UI-talk-6): others saw a mute only as a red mic-slash badge
  // over the initial. The word is on the chip, for the eye, under the name,
  // and is the image by name; the badge stays, unnamed, for a capped roster
  // (the stylesheet shows it only there). The viewer's own chip keeps its
  // named badge, as their own controls say it too.
  it.each([
    ['muted', { muted: true }],
    ['deafened', { muted: true, deafened: true }],
  ] as const)('shows another person %s as a word, not as an icon over the initial', (word, controls) => {
    const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }], [7, { name: 'Ana', kind: null }]]);
    const participants = [3, 7].map((principal_id) => ({ principal_id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', ...controls }));
    const snapshot: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants }] } };
    const { voice } = panel({ ...inVoice('connected', 'c'), muted: true, deafened: word === 'deafened' }, 'c', snapshot, people, 'Ana');
    const chip = within(voice).getByRole('listitem', { name: `bob, ${word}` });
    const flag = within(chip).getByText(word, { exact: true });
    expect(flag.closest('.vh, [hidden]')).toBeNull();
    expect(flag.classList.contains('flag')).toBe(true);
    expect(within(chip).getByRole('img', { name: word === 'muted' ? 'Muted' : 'Deafened' })).toBe(flag);
    expect(flag.parentElement?.classList.contains('flag-slot')).toBe(true);
    expect(flag.parentElement?.previousElementSibling?.classList.contains('who')).toBe(true);
    expect(chip.querySelector('.face .voice-silence')?.getAttribute('aria-hidden')).toBe('true');
    const own = within(voice).getByRole('listitem', { name: `Ana, ${word}` });
    // Their own line says it too, for the eye ("you · muted"); the named
    // image is the badge beside the avatar, so the word is not a second one.
    expect(own.querySelector('.flag-slot .flag')?.textContent).toBe(`you · ${word}`);
    expect(own.querySelector('.flag-slot .flag')?.getAttribute('aria-hidden')).toBe('true');
    expect(within(own).getByRole('img', { name: word === 'muted' ? 'Muted' : 'Deafened' }).closest('.face')).not.toBeNull();
  });

  it.each([
    ['Muted', { muted: true }],
    ['Deafened', { muted: true, deafened: true }],
  ] as const)('shows remote %s alongside activity confirmed by presence', (label, controls) => {
    const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
    const participant = { principal_id: 3, can_publish: true, transmitting: true, joined_at: '2026-10-18T00:00:00Z' };
    const snapshot = (transmitting: boolean, silenced = true): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ ...participant, transmitting, ...(silenced ? controls : {}) }] }] } });
    const state = { ...inVoice('connected', 'c'), speaking: new Set([3]) };
    const { voice, redraw } = panel(state, 'c', snapshot(false), bob);
    const list = within(voice).getByRole('list', { name: '1 in voice' });
    const chip = within(list).getByRole('listitem', { name: `bob, ${label.toLowerCase()}` });
    expect(within(chip).getByRole('img', { name: label })).toBeTruthy();
    expect(chip.classList.contains('speaking')).toBe(false);
    expect(chip.querySelector('.state, .said')).toBeNull();
    redraw(state, snapshot(true));
    expect(within(chip).getByRole('img', { name: label })).toBeTruthy();
    expect(chip.classList.contains('speaking')).toBe(true);
    redraw(state, snapshot(true, false));
    expect(within(chip).queryByRole('img', { name: label })).toBeNull();
    expect(chip.classList.contains('speaking')).toBe(true);
  });

  it.each([
    ['speaking', false, false, false, null],
    ['muted', true, false, false, 'Muted'],
    ['deafened with explicit mute off', false, true, false, 'Deafened'],
    ['deafened with explicit mute on', true, true, false, 'Deafened'],
    ['watching beside a connection on another device', true, true, true, null],
  ])('draws the right chip for %s', (_, muted, deafened, viewer, label) => {
    // Both activity signals can still be present when the local control changes.
    const participants = [7, 8].map((principal_id) => ({ principal_id, can_publish: true, transmitting: true, joined_at: '2026-10-18T00:00:00Z' }));
    const snap: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants }] } };
    const { voice } = panel({ ...inVoice('connected', 'c'), muted, deafened, viewer, speaking: new Set([7, 8]) }, 'c', snap, new Map(), 'Alice');
    const list = within(voice).getByRole('list', { name: '2 in voice' });
    const [own, other] = within(list).getAllByRole('listitem');
    if (own === undefined || other === undefined) throw new Error('expected both chips');
    expect(other.classList.contains('speaking')).toBe(true);
    if (label === null) {
      expect(own.classList.contains('speaking')).toBe(true);
      expect(own.querySelector('.state.speaking')).not.toBeNull();
      expect(within(own).getByText('(speaking)')).toBeTruthy();
      expect(within(own).queryByRole('img')).toBeNull();
    } else {
      expect(own).toBe(within(list).getByRole('listitem', { name: `Alice, ${label.toLowerCase()}` }));
      expect(within(own).getByRole('img', { name: label }).querySelector('svg')).not.toBeNull();
      expect(own.classList.contains('speaking')).toBe(false);
      expect(own.querySelector('.state')).toBeNull();
      expect(own.querySelector('.said')).toBeNull();
    }
  });

  // Issue #2211: the badge was a pill after the name, and on a phone a manager's
  // chip (with Remove from voice) wrapped onto a second line when it showed. The
  // mark is out of the chip's flow: the chip's children are the same with it and
  // without it, and its word stays in the text read out.
  describe('the sending and speaking mark on a chip', () => {
    const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'Ana' } as Person], [7, { name: 'Bartholomew' } as Person]]);
    const occupant = (principal: number, transmitting: boolean): Occupant => ({ principal, transmitting, camera: false, sharing: false, sharingAudio: false, joinedAt: '2026-10-18T00:00:00Z' });
    const chipOf = (transmitting: boolean, speaking: ReadonlySet<number>, mayModerate: boolean) => {
      const r = render(<Roster channel="c" mayModerate={mayModerate} roster={[occupant(3, false), occupant(7, transmitting)]} people={people} viewer={3} viewerName="Ana" elsewhere={false} speaking={speaking} volumes={new Map()} />);
      const chip = Array.from(r.container.querySelectorAll('li')).find((li) => li.textContent.includes('Bartholomew'));
      if (chip === undefined) throw new Error('no chip');
      return chip;
    };
    // The chip's own children, and those of its wrappers (#2512) and avatar.
    const shape = (chip: Element) => Array.from(chip.querySelectorAll(':scope > *:not(.said), :scope > :is(.occupant, .live-occupant) > *, :scope :is(.occupant-name, .live-name) > *, :scope .face > *')).filter((el) => !el.classList.contains('state')).map((el) => `${el.tagName}.${el.className}`);

    it.each([[true], [false]])('does not change what is in the chip\'s flow, for a manager: %s', (mayModerate) => {
      const quiet = chipOf(false, new Set(), mayModerate);
      cleanup();
      const sending = chipOf(true, new Set(), mayModerate);
      cleanup();
      const speaking = chipOf(true, new Set([7]), mayModerate);
      expect(shape(sending)).toEqual(shape(quiet));
      expect(shape(speaking)).toEqual(shape(quiet));
      expect(quiet.querySelector('.state')).toBeNull();
    });

    it('is one dot in the chip, with the word read out, and no pill while sending', () => {
      const sending = chipOf(true, new Set(), true);
      expect(sending.querySelectorAll('.state')).toHaveLength(1);
      expect(sending.querySelector('.state.sending')).not.toBeNull();
      expect(sending.querySelector('.said')?.textContent).toBe(' (sending)');
      expect(sending.querySelector('.tag')).toBeNull();
      cleanup();
      const speaking = chipOf(true, new Set([7]), true);
      expect(speaking.querySelectorAll('.state')).toHaveLength(1);
      expect(speaking.querySelector('.state.speaking')).not.toBeNull();
      expect(speaking.querySelector('.said')?.textContent).toBe(' (speaking)');
    });

    // Issue #2692 (UI-talk-4): a listener saw speech only as a green ring. The
    // word is on the chip, for the eye, on the line under the name that every
    // remote chip holds, empty while they are quiet; Said still reads it out.
    it('shows another person speaking as a word on the line under the name', () => {
      const speaking = chipOf(true, new Set([7]), true);
      const flags = speaking.querySelectorAll('.flag');
      expect(flags).toHaveLength(1);
      expect(flags[0]?.textContent).toBe('speaking');
      expect(flags[0]?.closest('.vh, [hidden]')).toBeNull();
      expect(flags[0]?.parentElement?.classList.contains('flag-slot')).toBe(true);
      expect(flags[0]?.parentElement?.previousElementSibling?.classList.contains('who')).toBe(true);
      expect(speaking.querySelector('.said')?.textContent).toBe(' (speaking)');
      cleanup();
      const quiet = chipOf(true, new Set(), true);
      expect(quiet.querySelector('.flag')).toBeNull();
      expect(quiet.querySelector(':scope > .occupant > .occupant-name > .named > .who + .flag-slot')).not.toBeNull();
    });

    // Issue #3124 (UI-talk-1): the viewer's own talking was a ring alone.
    it.each([
      ['speaking', new Set([3]), 'you · talking'],
      ['quiet', new Set<number>(), null],
    ] as const)('says the viewer\'s own chip, %s, as the word on the line under the name, none while quiet', (_what, speaking, word) => {
      render(<Roster channel="c" roster={[occupant(3, false)]} people={people} viewer={3} viewerName="Ana" elsewhere={false} speaking={speaking} volumes={new Map()} />);
      const flags = document.querySelectorAll('.flag');
      expect(flags).toHaveLength(word === null ? 0 : 1);
      expect(document.querySelector('.who + .flag-slot')).not.toBeNull();
      expect(document.querySelector('.state.speaking') !== null).toBe(word !== null);
      if (word === null) return;
      expect(flags[0]?.textContent).toBe(word);
      expect(flags[0]?.getAttribute('aria-hidden')).toBe('true');
    });

    it('says the viewer\'s own muted and deafened as "you · muted" and "you · deafened", the glyph on the corner badge', () => {
      for (const silence of ['muted', 'deafened'] as const) {
        const { container } = render(<Roster channel="c" roster={[occupant(3, false)]} people={people} viewer={3} viewerName="Ana" elsewhere={false} ownSilence={silence} speaking={new Set()} volumes={new Map()} />);
        expect(container.querySelector('.flag-slot .flag')?.textContent).toBe(`you · ${silence}`);
        expect(container.querySelector('.face > .voice-silence')).not.toBeNull();
        cleanup();
      }
    });

    it('reads out "(sending)" after the name, as the pill did', () => {
      expect(chipOf(true, new Set(), true).textContent).toBe('Bartholomew (sending)');
    });
  });

  it.each([
    ['nothing held', { talking: false, transmitting: false }, 'Push to talk: not sending', 'false'],
    ['a press waiting for its answer', { talking: true, transmitting: false }, 'Waiting for the server', 'true'],
    ['a press sending', { talking: true, transmitting: true }, 'Sending', 'true'],
  ] as const)('%s', (_what, patch, said, pressed) => {
    const { voice } = panel({ ...inVoice('connected', 'c'), ...patch }, 'c');
    const line = voice.querySelector('.voice-tx')?.textContent ?? '';
    expect(line).toBe(said);
    expect(line.includes('Transmitting') || line.includes('Not transmitting')).toBe(false);
    expect(within(voice).getByRole('button', { name: 'Hold to talk' }).getAttribute('aria-pressed')).toBe(pressed);
    expect(voice.classList.contains('sending')).toBe(patch.transmitting);
  });

  it('the release delay is under Voice options in push to talk, says its value, and is set by its slider', () => {
    const { voice, calls, redraw } = panel({ ...inVoice('connected', 'c'), releaseDelay: 200 }, 'c');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    const slider = within(voice).getByRole('slider', { name: /Release delay/ });
    expect(slider.getAttribute('aria-valuetext')).toBe('200 ms');
    fireEvent.change(slider, { target: { value: '450' } });
    expect(calls).toContain('release 450');
    redraw({ ...inVoice('connected', 'c'), releaseDelay: 450, mode: 'open' });
    expect(within(voice).queryByRole('slider', { name: /Release delay/ })).toBeNull();
  });

  // F22: the slider steps 50 ms, PageUp and PageDown move 250 ms, within 0 to 2000.
  it.each([
    ['PageUp', 200, 'release 450'],
    ['PageDown', 700, 'release 450'],
    ['PageDown', 100, 'release 0'],
    ['PageUp', 1900, 'release 2000'],
  ])('%s from %d ms', (key, from, said) => {
    const { voice, calls } = panel({ ...inVoice('connected', 'c'), releaseDelay: from }, 'c');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    const slider = within(voice).getByRole('slider', { name: /Release delay/ });
    expect(slider.getAttribute('step')).toBe('50');
    fireEvent.keyDown(slider, { key });
    expect(calls).toContain(said);
  });
});

// Issue #2189: Voice options is a panel over the page. Escape closes it and
// puts focus back on its button.
describe('Voice options as a panel', () => {
  const open = () => {
    const made = panel(inVoice('connected', 'c'), 'c');
    const button = within(made.voice).getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    expect(button.getAttribute('aria-expanded')).toBe('true');
    return { ...made, button };
  };

  it('Escape closes it and returns focus to the Voice options button', () => {
    const { voice, button } = open();
    const slider = within(voice).getByRole('slider', { name: /Release delay/ });
    slider.focus();
    fireEvent.keyDown(slider, { key: 'Escape' });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(voice.querySelector('#voice-options')?.hasAttribute('hidden')).toBe(true);
    expect(document.activeElement).toBe(button);
  });

  it('a press inside does not close it', () => {
    const { voice, button } = open();
    const slider = within(voice).getByRole('slider', { name: /Release delay/ });
    slider.focus();
    fireEvent.mouseDown(slider);
    expect(button.getAttribute('aria-expanded')).toBe('true');
  });

  it('the button still toggles it', () => {
    const { button } = open();
    fireEvent.mouseDown(button);
    fireEvent.click(button);
    expect(button.getAttribute('aria-expanded')).toBe('false');
    fireEvent.mouseDown(button);
    fireEvent.click(button);
    expect(button.getAttribute('aria-expanded')).toBe('true');
  });
});

// Issue #2189: re-authentication outranks the sheet; the lobby says so
// (blocked), and Voice options closes and stays closed.
it('Voice options closes when re-authentication blocks it', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const drawn = (blocked: boolean) => (
    <VoiceSheet.Provider value={{ report: () => undefined, blocked, behind: blocked }}>
      <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
    </VoiceSheet.Provider>
  );
  const { rerender } = render(drawn(false));
  const button = screen.getByRole('button', { name: 'Voice options' });
  fireEvent.click(button);
  expect(button.getAttribute('aria-expanded')).toBe('true');
  rerender(drawn(true));
  expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('false');
  // Re-authentication done: it stays closed until it is opened again.
  rerender(drawn(false));
  expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('false');
  expect(document.querySelector('#voice-options')?.hasAttribute('hidden')).toBe(true);
});

it('P2693 the Voice options popover has a heading and Close returns focus to its toggle', () => {
  const { voice } = panel(inVoice('connected', 'c'), 'c');
  const toggle = within(voice).getByRole('button', { name: 'Voice options' });
  fireEvent.click(toggle);

  const options = voice.querySelector<HTMLElement>('.voice-options.popover:not(.sheet)');
  if (options === null) throw new Error('Voice options did not open as a popover');
  const close = within(options).getByRole('button', { name: 'Close' });
  expect(within(options).getByRole('heading', { name: 'Voice options' })).toBeTruthy();
  close.focus();
  fireEvent.click(close);

  expect(options.hasAttribute('hidden')).toBe(true);
  expect(toggle.getAttribute('aria-expanded')).toBe('false');
  expect(document.activeElement).toBe(toggle);
});

// Issue #2189: Settings opened over the sheet makes the dock inert and the
// sheet loses focus; when Settings closes (behind goes) focus is given back to
// the sheet's Close, not left on the body.
it('Voice options takes focus back when what was over it goes', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const drawn = (behind: boolean) => (
    <VoiceSheet.Provider value={{ report: () => undefined, blocked: false, behind }}>
      <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
    </VoiceSheet.Provider>
  );
  // jsdom has no layout: the panel is a sheet where the section's top is above 40% of the window.
  const top = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) });
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  try {
    const { rerender } = render(drawn(false));
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    const close = document.querySelector<HTMLElement>('.voice-options-close');
    expect(document.activeElement).toBe(close);
    rerender(drawn(true));
    // The dock went inert and took the focus with it.
    close?.blur();
    expect(document.activeElement).toBe(document.body);
    rerender(drawn(false));
    expect(document.activeElement).toBe(close);
  } finally {
    top.mockRestore();
    height.mockRestore();
  }
});

// Issue #2189: Settings over the open sheet. A press on its Close or its
// backdrop is Settings' own: the outside-press handler leaves the sheet open,
// and focus goes back into it once Settings is gone.
it('Voice options stays open under a press, and under Escape, while Settings is over it', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const drawn = (behind: boolean) => (
    <VoiceSheet.Provider value={{ report: () => undefined, blocked: false, behind }}>
      <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
      <div className="backdrop" data-testid="backdrop" />
      <button type="button">Settings Close</button>
    </VoiceSheet.Provider>
  );
  const top = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) });
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  try {
    const { rerender } = render(drawn(false));
    const button = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    const close = document.querySelector<HTMLElement>('.voice-options-close');
    rerender(drawn(true));
    close?.blur();
    fireEvent.mouseDown(screen.getByRole('button', { name: 'Settings Close' }));
    fireEvent.mouseDown(screen.getByTestId('backdrop'));
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('true');
    // Focus fell to the body (a click on content that takes none): Escape is
    // still Settings' and does not close the panel beneath it.
    fireEvent.keyDown(document.body, { key: 'Escape' });
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('true');
    rerender(drawn(false));
    expect(document.activeElement).toBe(close);
    // With nothing over it, a press outside closes it as before.
    fireEvent.mouseDown(screen.getByTestId('backdrop'));
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('false');
  } finally {
    top.mockRestore();
    height.mockRestore();
  }
});

// Issue #2189: whatever modal has focus, the sheet does not take it. A foreign
// aria-modal dialog (one the lobby was never told of) holds it against the
// sheet opening.
it('Voice options does not take focus from another open modal dialog', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const top = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) });
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  try {
    render(
      <>
        <div role="dialog" aria-modal="true" aria-label="Elsewhere"><input aria-label="Field" /></div>
        <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
      </>,
    );
    const field = screen.getByLabelText('Field');
    field.focus();
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(true);
    expect(document.activeElement).toBe(field);
  } finally {
    top.mockRestore();
    height.mockRestore();
  }
});

// Issue #2189: an anchored panel the window narrows under closes, rather than
// becoming a sheet over what else is open; a sheet is only opened by a press.
it('an open anchored panel closes when it would become a sheet, with focus on its button if it was in it', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  let top = 700;
  const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(() => ({ top, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: top, toJSON: () => ({}) }));
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  try {
    render(<VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />);
    const button = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(false);
    const slider = screen.getByRole('slider', { name: /Release delay/ });
    slider.focus();
    top = 100;
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(button);
    // Focus outside the panel is left alone.
    fireEvent.click(button);
    top = 700;
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    const other = document.createElement('input');
    document.body.append(other);
    other.focus();
    top = 100;
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(other);
    other.remove();
  } finally {
    rect.mockRestore();
    height.mockRestore();
  }
});

// Issue #2203: the resize event can precede the phone re-render, so the old
// desktop geometry must not keep a browser panel open until a ResizeObserver
// callback arrives. Unlike the native panel, the browser has no controls row.
it('an anchored browser panel closes at the narrow breakpoint before its section moves', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 700, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 700, toJSON: () => ({}) });
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  const width = vi.spyOn(window, 'innerWidth', 'get').mockReturnValue(1050);
  try {
    render(<VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />);
    const button = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(false);
    const slider = screen.getByRole('slider', { name: /Release delay/ });
    slider.focus();
    width.mockReturnValue(390);
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(button);
  } finally {
    rect.mockRestore();
    height.mockRestore();
    width.mockRestore();
  }
});

// Issue #2203: an open browser sheet was never anchored, so narrowing into the
// Voice view must leave it open and keep its modal focus.
it('an open browser sheet stays open at the narrow breakpoint with focus on Close', () => {
  const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
  const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 100, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 100, toJSON: () => ({}) });
  const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
  const width = vi.spyOn(window, 'innerWidth', 'get').mockReturnValue(1050);
  try {
    render(<VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />);
    const button = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    const close = screen.getByRole('button', { name: 'Close' });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(true);
    expect(document.activeElement).toBe(close);
    width.mockReturnValue(390);
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(true);
    expect(document.activeElement).toBe(close);
  } finally {
    rect.mockRestore();
    height.mockRestore();
    width.mockRestore();
  }
});

// Issue #2189: every way Voice options goes out of sight closes it, so that
// coming back never reopens it: the phone's Chat and Channels views (the
// strip), and leaving voice.
describe('Voice options closes when it goes out of sight', () => {
  afterEach(() => { vi.restoreAllMocks(); });

  const drawn = (state: VoiceState, strip: boolean) => (
    <VoiceStrip.Provider value={strip ? () => undefined : null}>
      <VoicePanel voice={control(state, [], { kind: 'presence', presence })} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
    </VoiceStrip.Provider>
  );
  const expanded = () => screen.queryByRole('button', { name: 'Voice options' })?.getAttribute('aria-expanded');

  it.each(['Chat', 'Channels'])('keeps focus on %s and stays closed on return to Voice', (view) => {
    const state = inVoice('connected', 'c');
    vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(520);
    const { rerender } = render(drawn(state, false));
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close' }));
    render(<nav className="phone-nav">
      <button type="button" aria-current="page">Voice</button>
      <button type="button" onClick={() => { rerender(drawn(state, true)); }}><span>{view}</span></button>
    </nav>);
    const destination = screen.getByRole('button', { name: view });
    const label = within(destination).getByText(view);
    // jsdom needs the browser's default mousedown focus action simulated.
    if (fireEvent.mouseDown(label)) act(() => { destination.focus(); });
    fireEvent.click(label, { detail: 1 });
    expect(document.activeElement).toBe(destination);
    expect(document.querySelector('#voice-options')?.hasAttribute('hidden')).toBe(true);
    rerender(drawn(state, false));
    expect(expanded()).toBe('false');
    expect(document.activeElement).toBe(destination);
  });

  it('does not come back after leaving voice and joining again', () => {
    const { rerender } = render(drawn(inVoice('connected', 'c'), false));
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    rerender(drawn(initialVoice, false));
    rerender(drawn(inVoice('connected', 'c'), false));
    expect(expanded()).toBe('false');
  });
});

// Issue #2189: the anchored panel is a popover: focus gained by anything but
// the panel or its button closes it, wherever focus went; losing the window's
// focus (Alt-Tab, a native picker) does not.
describe('the anchored Voice options panel and focus leaving it', () => {
  const setup = () => {
    const voice = control(inVoice('connected', 'c'), [], { kind: 'presence', presence });
    const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 700, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 700, toJSON: () => ({}) });
    const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
    render(
      <>
        <p>Selectable chat text</p>
        <input aria-label="Message" />
        <div data-testid="blank-space" />
        <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
      </>,
    );
    const other = screen.getByRole('textbox', { name: 'Message' });
    const button = screen.getByRole('button', { name: 'Voice options' });
    fireEvent.click(button);
    expect(document.querySelector('#voice-options')?.classList.contains('sheet')).toBe(false);
    return { button, other, done: () => { rect.mockRestore(); height.mockRestore(); } };
  };

  it('dismisses on an outside press and preserves a delayed drag selection', async () => {
    const { button, done } = setup();
    const selection = window.getSelection();
    try {
      const text = screen.getByText('Selectable chat text');
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      const press = createEvent.mouseDown(text);
      // jsdom needs the browser's focus and selection defaults simulated.
      act(() => {
        if (fireEvent(text, press)) slider.blur();
      });
      expect(press.defaultPrevented).toBe(false);
      expect(button.getAttribute('aria-expanded')).toBe('false');
      await act(async () => { await new Promise((resolve) => window.setTimeout(resolve, 10)); });
      fireEvent.mouseMove(text, { buttons: 1 });
      selection?.selectAllChildren(text);
      fireEvent.mouseUp(text);
      expect(document.activeElement).not.toBe(button);
      expect(selection?.toString()).toBe('Selectable chat text');
    } finally {
      selection?.removeAllRanges();
      done();
    }
  });

  it('dismisses on a press that focuses an outside input and keeps focus there', () => {
    const { button, other, done } = setup();
    try {
      screen.getByRole('slider', { name: /Release delay/ }).focus();
      // jsdom needs the default mousedown focus action simulated.
      if (fireEvent.mouseDown(other)) other.focus();
      expect(button.getAttribute('aria-expanded')).toBe('false');
      expect(document.activeElement).toBe(other);
      fireEvent.mouseUp(other);
      expect(document.activeElement).toBe(other);
    } finally {
      done();
    }
  });

  it('restores focus on release after a press on blank space with a collapsed selection', async () => {
    const { button, done } = setup();
    try {
      const blank = screen.getByTestId('blank-space');
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      // A blank press blurs the focused control without focusing a new one.
      act(() => {
        if (fireEvent.mouseDown(blank)) slider.blur();
      });
      expect(button.getAttribute('aria-expanded')).toBe('false');
      expect(window.getSelection()?.isCollapsed).toBe(true);
      await act(async () => { await new Promise((resolve) => window.setTimeout(resolve, 10)); });
      expect(document.activeElement === document.body).toBe(true);
      fireEvent.mouseUp(blank);
      expect(document.activeElement).toBe(button);
    } finally {
      done();
    }
  });

  it('leaves focus alone when an outside press is cancelled', async () => {
    const { button, done } = setup();
    try {
      const blank = screen.getByTestId('blank-space');
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      fireEvent.pointerDown(blank, { pointerId: 1, pointerType: 'mouse', isPrimary: true });
      act(() => {
        if (fireEvent.mouseDown(blank)) slider.blur();
      });
      expect(button.getAttribute('aria-expanded')).toBe('false');
      fireEvent.pointerCancel(blank, { pointerId: 1, pointerType: 'mouse', isPrimary: true });
      fireEvent.mouseUp(blank);
      await act(async () => { await new Promise((resolve) => window.setTimeout(resolve, 10)); });
      expect(document.activeElement === document.body).toBe(true);
    } finally {
      done();
    }
  });

  it('closes when focus goes to something else, and leaves focus there', () => {
    const { button, other, done } = setup();
    try {
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      fireEvent.focusIn(slider);
      expect(button.getAttribute('aria-expanded')).toBe('true');
      button.focus();
      fireEvent.focusIn(button);
      expect(button.getAttribute('aria-expanded')).toBe('true');
      other.focus();
      fireEvent.focusIn(other);
      expect(button.getAttribute('aria-expanded')).toBe('false');
      expect(document.activeElement).toBe(other);
    } finally {
      done();
    }
  });

  it('stays open when focus goes into another modal dialog (the quick switcher)', () => {
    const { button, done } = setup();
    const dialog = document.createElement('div');
    dialog.setAttribute('role', 'dialog');
    dialog.setAttribute('aria-modal', 'true');
    const field = document.createElement('input');
    dialog.append(field);
    document.body.append(dialog);
    try {
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      field.focus();
      fireEvent.focusIn(field);
      expect(button.getAttribute('aria-expanded')).toBe('true');
    } finally {
      dialog.remove();
      done();
    }
  });

  it('stays open when the window loses focus, and when it comes back to the panel', () => {
    const { button, done } = setup();
    try {
      const slider = screen.getByRole('slider', { name: /Release delay/ });
      slider.focus();
      // Alt-Tab: a focusout with no related target, and the window's blur.
      fireEvent.focusOut(slider, { relatedTarget: null });
      fireEvent.blur(window);
      expect(button.getAttribute('aria-expanded')).toBe('true');
      fireEvent.focus(window);
      fireEvent.focusIn(slider);
      expect(button.getAttribute('aria-expanded')).toBe('true');
    } finally {
      done();
    }
  });
});

// Issue #590 (F09, F20): Hold to talk works from the keyboard while it has
// focus, the hint says where the talk key does not work, and Leave voice
// hands focus to Join voice instead of dropping it.
describe('the keyboard', () => {
  const talking = () => {
    const { voice, client, redraw, calls } = panel(inVoice('connected', 'c'), 'c');
    const press = vi.spyOn(client, 'press').mockImplementation(() => undefined);
    const release = vi.spyOn(client, 'release').mockImplementation(() => undefined);
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
    talk.focus();
    return { voice, talk, press, release, redraw, calls };
  };

  for (const [key, code] of [
    [' ', 'Space'],
    ['Enter', 'Enter'],
  ] as const) {
    it(`holds Hold to talk down with ${code}, and lets go on its keyup`, () => {
      const { talk, press, release } = talking();
      const down = fireEvent.keyDown(talk, { key, code });
      // The key is the button's: its default (a click, a scroll) is not done.
      expect(down).toBe(false);
      expect(press).toHaveBeenCalledTimes(1);
      expect(release).not.toHaveBeenCalled();
      fireEvent.keyUp(talk, { key, code });
      expect(release).toHaveBeenCalledTimes(1);
      expect(press).toHaveBeenCalledTimes(1);
    });
  }

  it('does nothing on a held key repeating', () => {
    const { talk, press, release } = talking();
    fireEvent.keyDown(talk, { key: ' ', code: 'Space' });
    fireEvent.keyDown(talk, { key: ' ', code: 'Space', repeat: true });
    fireEvent.keyDown(talk, { key: 'Enter', code: 'Enter', repeat: true });
    expect(press).toHaveBeenCalledTimes(1);
    expect(release).not.toHaveBeenCalled();
  });

  it('ignores other keys', () => {
    const { talk, press, release } = talking();
    fireEvent.keyDown(talk, { key: 'a', code: 'KeyA' });
    fireEvent.keyUp(talk, { key: 'a', code: 'KeyA' });
    expect(press).not.toHaveBeenCalled();
    expect(release).not.toHaveBeenCalled();
  });

  it('lets go when focus leaves Hold to talk', () => {
    const { voice, talk, press, release } = talking();
    fireEvent.keyDown(talk, { key: ' ', code: 'Space' });
    within(voice).getByRole('button', { name: 'Mute' }).focus();
    expect(press).toHaveBeenCalledTimes(1);
    expect(release).toHaveBeenCalledTimes(1);
  });

  it('says, in Hold to talk and in Voice options, that the talk key does not work while typing', () => {
    const { voice } = talking();
    const said = 'It works only while this tab has focus, and not while you are typing.';
    // Behind Voice options, closed to begin with (issue #3185).
    expect(voice.querySelector('.voice-notes .talk-key-note')).toBeNull();
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    expect(voice.querySelector('#voice-about-talking .talk-key-note')?.textContent).toBe(`Talk key: \` (backtick). ${said}`);
    const options = voice.querySelector('#voice-options');
    expect(options?.textContent).toContain('Talk key: ` (backtick).');
    expect(options?.textContent).toContain('The talk key works only while this tab has focus, and not while you are typing.');
  });

  it('gives focus to Join voice after Leave voice, pressed with focus on it, has left', () => {
    const { voice, redraw, calls } = talking();
    const leave = within(voice).getByRole('button', { name: 'Leave voice' });
    leave.focus();
    fireEvent.click(leave);
    expect(calls).toEqual(['leave']);
    // Still leaving: the strip is as it was.
    redraw(inVoice('connected', 'c'));
    expect(document.activeElement).toBe(leave);
    redraw(initialVoice);
    expect(document.activeElement).toBe(within(voice).getByRole('button', { name: 'Join voice in #c' }));
  });

  it('leaves focus alone after Leave voice pressed without focus on it', () => {
    const { voice, talk, redraw } = talking();
    talk.blur();
    fireEvent.click(within(voice).getByRole('button', { name: 'Leave voice' }));
    redraw(initialVoice);
    expect(document.activeElement).toBe(document.body);
  });

  it('does not take focus to Join voice from where it went while leaving', () => {
    const { voice, redraw } = talking();
    const leave = within(voice).getByRole('button', { name: 'Leave voice' });
    leave.focus();
    fireEvent.click(leave);
    const outside = document.createElement('button');
    document.body.append(outside);
    outside.focus();
    redraw(initialVoice);
    expect(document.activeElement).toBe(outside);
    outside.remove();
  });
});

describe('talk-key capture', () => {
  const capturing = (talkKey = 'Backquote') => {
    const calls: string[] = [];
    const setTalkKey = vi.fn();
    const capture = vi.fn();
    const voice = control(inVoice('connected', 'c'), calls, { kind: 'presence', presence });
    render(<VoicePanel voice={{ ...voice, talkKey, capturing: true, setTalkKey, capture }} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />);
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    return { setTalkKey, capture };
  };

  // Issue #2189: while the talk key is chosen the capture has Tab and Shift+Tab
  // too: the panel's Tab routing leaves them alone and focus stays put.
  it('leaves Shift+Tab to the capture: no focus move to the button, the panel stays open', () => {
    const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top: 700, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 700, toJSON: () => ({}) });
    const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(800);
    // jsdom draws nothing: every element counts as drawn for the Tab routing.
    const drawn = vi.spyOn(HTMLElement.prototype, 'getClientRects').mockReturnValue([{}] as unknown as DOMRectList);
    try {
      capturing();
      const panel = document.querySelector<HTMLElement>('#voice-options');
      const first = panel?.querySelector<HTMLElement>('button:not(:disabled), select:not(:disabled), input:not(:disabled)');
      if (first === null || first === undefined) throw new Error('no control in the panel');
      first.focus();
      const button = screen.getByRole('button', { name: 'Voice options' });
      // (The capture itself takes the key and prevents its default.)
      fireEvent.keyDown(first, { key: 'Tab', shiftKey: true });
      expect(document.activeElement).toBe(first);
      expect(document.activeElement).not.toBe(button);
      expect(button.getAttribute('aria-expanded')).toBe('true');
    } finally {
      rect.mockRestore();
      height.mockRestore();
      drawn.mockRestore();
    }
  });

  // Issue #2189: the capture ends with the panel, by whatever route it closes,
  // and Escape during a capture cancels only the capture.
  it('ends the capture when the panel closes by a press outside, or by its button', () => {
    const { capture } = capturing();
    fireEvent.mouseDown(document.body);
    expect(capture).toHaveBeenCalledWith(false);
    capture.mockClear();
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    expect(capture).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    expect(capture).toHaveBeenCalledWith(false);
  });

  it('Escape during a capture cancels the capture and leaves the panel open', () => {
    const { capture } = capturing();
    fireEvent.keyDown(screen.getByRole('button', { name: 'Press a key or Mouse 4/5 (Escape cancels)' }), { code: 'Escape', key: 'Escape' });
    expect(capture).toHaveBeenCalledWith(false);
    expect(screen.getByRole('button', { name: 'Voice options' }).getAttribute('aria-expanded')).toBe('true');
  });

  it.each([
    [3, 'Mouse4'],
    [4, 'Mouse5'],
  ])('accepts mouse button %d', (button, key) => {
    const { setTalkKey } = capturing();
    expect(fireEvent.mouseDown(window, { button, cancelable: true })).toBe(false);
    expect(setTalkKey).toHaveBeenCalledWith(key);
  });

  it.each([0, 1, 2])('leaves mouse button %d as an ordinary click', (button) => {
    const { setTalkKey, capture } = capturing();
    expect(fireEvent.mouseDown(window, { button, cancelable: true })).toBe(true);
    expect(setTalkKey).not.toHaveBeenCalled();
    expect(capture).not.toHaveBeenCalled();
  });

  it('keeps Escape as cancel and prompts for a key or Mouse 4/5', () => {
    const { setTalkKey, capture } = capturing();
    expect(screen.getByRole('button', { name: 'Press a key or Mouse 4/5 (Escape cancels)' })).toBeTruthy();
    fireEvent.keyDown(window, { code: 'Escape' });
    expect(capture).toHaveBeenCalledWith(false);
    expect(setTalkKey).not.toHaveBeenCalled();
  });

  // Issue #2721: the key being chosen is not also a page shortcut. The page's
  // shortcuts (F6, Ctrl+/, Ctrl+K) listen on the document: they never see it.
  it.each([
    ['F6', { key: 'F6', code: 'F6' }],
    ['Ctrl+/', { key: '/', code: 'Slash', ctrlKey: true }],
    ['Ctrl+K', { key: 'k', code: 'KeyK', ctrlKey: true }],
  ])('keeps %s from the page shortcuts', (_name, init) => {
    const page = vi.fn();
    document.addEventListener('keydown', page);
    try {
      const { setTalkKey } = capturing();
      fireEvent.keyDown(screen.getByRole('button', { name: 'Press a key or Mouse 4/5 (Escape cancels)' }), init);
      expect(setTalkKey).toHaveBeenCalledWith(init.code);
      expect(page).not.toHaveBeenCalled();
    } finally {
      document.removeEventListener('keydown', page);
    }
  });

  it.each([
    ['Mouse4', 'Mouse 4'],
    ['Mouse5', 'Mouse 5'],
  ])('labels %s as %s', (talkKey, label) => {
    capturing(talkKey);
    const voice = screen.getByRole('region', { name: 'Voice' });
    expect(voice.querySelector('.talk-key-note')?.textContent).toContain(`Talk key: ${label}.`);
    expect(within(voice).getByRole('button', { name: 'Hold to talk' }).querySelector('.voice-tooltip')?.textContent).toBe(`Hold to talk (${label})`);
  });
});

// Issue #591 (F13, F14, F15, F24): the strip's controls and notes say what is
// true. Bob (3) is someone else; the viewer is 7.
describe('what the strip says is true', () => {
  const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
  const one = (principal: number, sharing = false) => ({ principal_id: principal, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', sharing, ...(sharing ? { share_started_at: '2026-10-18T00:00:00Z' } : {}) });
  const room = (...participants: ReturnType<typeof one>[]): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants }] } });
  const bobShares = room(one(7), one(3, true));
  const nobodyShares = room(one(7), one(3));
  const joined = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });

  describe('Mute, deafened (F13)', () => {
    for (const muted of [false, true]) {
      it(`is pressed, off and named Muted by deafen while deafened, and ${muted ? 'muted' : 'not muted'} again on Undeafen`, () => {
        const name = muted ? 'Unmute' : 'Mute';
        const { voice, redraw } = panel(joined({ muted }), 'c');
        expect(within(voice).getByRole('button', { name, pressed: muted }).hasAttribute('disabled')).toBe(false);

        redraw(joined({ muted, deafened: true }));
        expect(within(voice).queryByRole('button', { name })).toBeNull();
        expect(within(voice).getByRole('button', { name: 'Muted by deafen', pressed: true }).hasAttribute('disabled')).toBe(true);

        redraw(joined({ muted }));
        expect(within(voice).getByRole('button', { name, pressed: muted }).hasAttribute('disabled')).toBe(false);
      });
    }
  });

  // Issue #3124 (UI-talk-1): a muted Mute is pressed and says "Unmute", and is
  // not the accent fill that means on or sending. The stylesheet gives the
  // mute class its neutral pressed look; the class is on it in both layouts.
  it('marks Mute with its own class, unmuted, muted and in the strip, so its pressed look is not the accent fill', () => {
    const { voice, redraw } = panel(joined({ muted: true }), 'c');
    expect(within(voice).getByRole('button', { name: 'Unmute', pressed: true }).classList.contains('mute')).toBe(true);
    redraw(joined());
    expect(within(voice).getByRole('button', { name: 'Mute', pressed: false }).classList.contains('mute')).toBe(true);
  });

  describe('Share screen beside other streams', () => {
    it('marks only live sharers in the roster and on their person and stream tiles (#2555)', () => {
      const people = new Map([...bob, [4, { name: 'Ada', kind: null }]]);
      const state = joined({ viewing: true });
      const roster = room(one(7), one(3), one(4));
      const { voice, redraw } = panel(state, 'c', roster, people);
      const list = within(within(voice).getByRole('list', { name: '3 in voice' }));
      expect(list.queryByText('LIVE')).toBeNull();
      expect(screen.queryByText('LIVE')).toBeNull();

      redraw(state, room(one(7), one(3, true), one(4, true)));
      expect(list.getAllByText('LIVE')).toHaveLength(2);
      for (const name of ['bob', 'Ada']) {
        const label = `${name}, sharing their screen`;
        expect(within(list.getByRole('listitem', { name: label })).getByText('LIVE')).toBeTruthy();
        expect(within(screen.getByRole('figure', { name: label })).getByText('LIVE')).toBeTruthy();
        const stream = within(screen.getByRole('region', { name: `${name}'s stream` }));
        expect(stream.getByRole('img', { name: 'sharing their screen' }).textContent).toBe('LIVE');
      }
      expect(screen.getAllByText('LIVE')).toHaveLength(6);

      redraw(state, room(one(7), one(3), one(4, true)));
      expect(list.getAllByText('LIVE')).toHaveLength(1);
      expect(list.queryByRole('listitem', { name: /bob, sharing/ })).toBeNull();
      expect(screen.queryByRole('figure', { name: /bob, sharing/ })).toBeNull();
      expect(screen.queryByRole('region', { name: "bob's stream" })).toBeNull();
      expect(screen.getAllByText('LIVE')).toHaveLength(3);
      redraw(state, roster);
      expect(screen.queryByText('LIVE')).toBeNull();
    });

    it('keeps one accessible LIVE badge in every compact stream tile', () => {
      const people = new Map([...bob, [4, { name: 'Ada', kind: null }]]);
      panel(joined({ watched: new Set([3]), share: { kind: 'sharing', audio: false } }), 'c',
        room(one(7, true), one(3, true), one(4, true)), people);
      fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
      const call = within(screen.getByRole('region', { name: 'Video call' }));
      expect(call.getByRole('button', { name: 'Expand', pressed: true })).toBeTruthy();
      const checkBadge = (stream: HTMLElement, parent: HTMLElement | null = stream) => {
        const badge = within(stream).getByRole('img', { name: 'sharing their screen' });
        expect(badge.textContent).toBe('LIVE');
        // Compact keeps the badge in the thumbnail row. A watched tile
        // groups it with Stop watching in the header.
        expect(badge.parentElement).toBe(parent);
      };
      const watched = call.getByRole('region', { name: 'Shared screen' });
      checkBadge(watched, watched.querySelector('header'));
      checkBadge(call.getByRole('region', { name: "Ada's stream" }));
      const own = call.getByRole('region', { name: 'Your stream' });
      checkBadge(own);
      try {
        fireEvent.click(within(own).getByRole('button', { name: 'Hide preview of your screen' }));
        checkBadge(own);
      } finally {
        resetSharePreview();
      }
    });

    it('stays enabled while bob shares, with Watch on bob\'s tile and no busy description', () => {
      const { voice, redraw } = panel(joined(), 'c', bobShares, bob);
      const button = within(voice).getByRole('button', { name: 'Share screen', description: /^$/ });
      expect(button.hasAttribute('disabled')).toBe(false);
      expect(within(screen.getByRole('region', { name: "bob's stream" })).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
      expect(voice.textContent).not.toContain('One person shares at a time.');
      redraw(joined(), nobodyShares);
      expect(screen.queryByRole('region', { name: "bob's stream" })).toBeNull();
    });

    it('stays enabled while watching too, with no busy note', () => {
      const { voice } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      const watched = screen.getByRole('region', { name: 'Shared screen' });
      expect(watched.textContent).toContain('bob · LIVE');
      expect(within(watched).getByRole('img', { name: 'sharing their screen' }).textContent).toBe('LIVE');
      expect(within(voice).getByRole('button', { name: 'Share screen' }).hasAttribute('disabled')).toBe(false);
      expect(voice.textContent).not.toContain('One person shares at a time.');
    });

    it('says when the six-stream cap refused a claim, without a busy note', () => {
      const refused = joined({ share: { kind: 'idle', ended: 'full' } });
      const { voice } = panel(refused, 'c', bobShares, bob);
      expect(voice.textContent).toContain('This call already has 6 streams live.');
      expect(voice.textContent).not.toContain('One person shares at a time.');
      expect(within(voice).getByRole('button', { name: 'Share screen' }).hasAttribute('disabled')).toBe(false);
    });

    it('still says why a share of ours ended beside the other live tile', () => {
      const { voice } = panel(joined({ share: { kind: 'idle', ended: 'operator' } }), 'c', bobShares, bob);
      expect(voice.textContent).toContain('An operator stopped your share.');
      expect(screen.getByRole('region', { name: "bob's stream" }).textContent).toContain('LIVE');
    });
  });

  describe('"You stopped sharing." (issue #642, N03)', () => {
    afterEach(() => {
      vi.useRealTimers();
    });
    const said = 'You stopped sharing.';
    const stoppedState = joined({ share: { kind: 'idle', ended: 'self' } });

    it(`is gone after ${String(stoppedFor / 1000)} s, within 8 s, and does not come back`, () => {
      vi.useFakeTimers();
      const { voice, redraw } = panel(stoppedState, 'c', nobodyShares);
      expect(within(voice).getByText(said).getAttribute('role')).toBe('status');
      act(() => {
        vi.advanceTimersByTime(stoppedFor - 1);
      });
      expect(within(voice).queryByText(said)).not.toBeNull();
      act(() => {
        vi.advanceTimersByTime(1);
      });
      expect(voice.textContent).not.toContain(said);
      expect(stoppedFor).toBeLessThanOrEqual(8000);
      redraw(stoppedState, nobodyShares);
      expect(voice.textContent).not.toContain(said);
    });

    it("is gone at once when another's share starts, and not back when it ends", () => {
      vi.useFakeTimers();
      const { voice, redraw } = panel(stoppedState, 'c', nobodyShares);
      expect(within(voice).queryByText(said)).not.toBeNull();
      redraw(stoppedState, bobShares);
      expect(voice.textContent).not.toContain(said);
      redraw(stoppedState, nobodyShares);
      expect(voice.textContent).not.toContain(said);
    });

    it('is gone at once when ours starts, and a later stop says it afresh', () => {
      vi.useFakeTimers();
      const { voice, redraw } = panel(stoppedState, 'c', nobodyShares);
      redraw(joined({ share: { kind: 'sharing', audio: false } }), nobodyShares);
      expect(voice.textContent).not.toContain(said);
      redraw(stoppedState, nobodyShares);
      expect(within(voice).queryByText(said)).not.toBeNull();
    });

    it('is not shown at all when it arrives beside another share', () => {
      const { voice } = panel(stoppedState, 'c', bobShares, bob);
      expect(voice.textContent).not.toContain(said);
    });

    it('leaves the other ended notes as they were, whatever the time', () => {
      vi.useFakeTimers();
      const { voice } = panel(joined({ share: { kind: 'idle', ended: 'browser' } }), 'c', nobodyShares);
      act(() => {
        vi.advanceTimersByTime(60_000);
      });
      expect(within(voice).queryByText('Sharing stopped from the browser.')).not.toBeNull();
    });

    it('clears its timer on unmount', () => {
      vi.useFakeTimers();
      panel(stoppedState, 'c', nobodyShares);
      expect(vi.getTimerCount()).toBeGreaterThan(0);
      cleanup();
      expect(vi.getTimerCount()).toBe(0);
    });
  });

  describe('a watched share that ends (F15)', () => {
    afterEach(() => {
      vi.useRealTimers();
    });
    const said = 'bob stopped sharing.';
    const shown = (voice: HTMLElement) => within(voice).queryByText(said);

    it(`says the holder stopped, read out, for ${String(stoppedFor / 1000)} s`, () => {
      vi.useFakeTimers();
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      expect(shown(voice)).toBeNull();
      // Bob's share ends: presence says nobody shares, then the client stops
      // watching.
      redraw(joined({ watched: new Set([3]) }), nobodyShares);
      expect(shown(voice)).toBeNull();
      redraw(joined({ watched: new Set() }), nobodyShares);
      expect(shown(voice)?.getAttribute('role')).toBe('status');
      act(() => {
        vi.advanceTimersByTime(stoppedFor - 1);
      });
      expect(shown(voice)).not.toBeNull();
      act(() => {
        vi.advanceTimersByTime(1);
      });
      expect(shown(voice)).toBeNull();
    });

    // Issue #2198 (UI-stream-5): where the stage was, not after the help line.
    it('shows the notice in the stage, as a status, and takes it away after the same time', () => {
      vi.useFakeTimers();
      const stage = document.createElement('div');
      document.body.append(stage);
      const mount = (state: VoiceState, snapshot: Snapshot) => (
        <StageHost.Provider value={stage}>
          <VoicePanel voice={control(state, [], snapshot)} viewer={7} viewerName="" people={bob} viewed="c" onOpen={() => undefined} />
        </StageHost.Provider>
      );
      const view = render(mount(joined({ watched: new Set([3]) }), bobShares));
      view.rerender(mount(joined({ watched: new Set() }), nobodyShares));
      const voice = screen.getByRole('region', { name: 'Voice' });
      const notice = within(stage).getByText(said);
      expect(notice.getAttribute('role')).toBe('status');
      expect(voice.textContent).not.toContain(said);
      act(() => { vi.advanceTimersByTime(stoppedFor); });
      expect(within(stage).queryByText(said)).toBeNull();
      view.unmount();
      stage.remove();
    });

    it('says the holder stopped when the share and the watching end in one frame', () => {
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined({ watched: new Set() }), nobodyShares);
      expect(shown(voice)).not.toBeNull();
    });

    it('clears the notice when the sharer leaves voice and keeps it cleared if they rejoin', () => {
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined(), nobodyShares);
      expect(shown(voice)).not.toBeNull();
      redraw(joined(), room(one(7)));
      expect(within(voice).getByRole('list', { name: '1 in voice' }).textContent).not.toContain('bob');
      expect(shown(voice)).toBeNull();
      redraw(joined(), nobodyShares);
      expect(shown(voice)).toBeNull();
    });

    it('ends in the same layout whether the notice times out or its sharer leaves voice (#2681)', () => {
      vi.useFakeTimers();
      try {
        const timedOut = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
        timedOut.redraw(joined(), nobodyShares);
        expect(shown(timedOut.voice)).not.toBeNull();
        act(() => { vi.advanceTimersByTime(stoppedFor); });
        expect(shown(timedOut.voice)).toBeNull();
        const afterTimeout = timedOut.voice.querySelector('.stage-notice');
        cleanup();
        const sharerLeft = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
        sharerLeft.redraw(joined(), nobodyShares);
        sharerLeft.redraw(joined(), room(one(7)));
        expect(shown(sharerLeft.voice)).toBeNull();
        // No placeholder either way: nothing holds the notice's space.
        expect(afterTimeout).toBeNull();
        expect(sharerLeft.voice.querySelector('.stage-notice')).toBeNull();
      } finally {
        vi.useRealTimers();
      }
    });

    it('says nothing when the sharer leaves and the watch ends in the same frame', () => {
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined(), room(one(7)));
      expect(shown(voice)).toBeNull();
    });

    it('says nothing when the viewer stops watching, nor when that share ends later', () => {
      vi.useFakeTimers();
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined({ watched: new Set() }), bobShares);
      expect(shown(voice)).toBeNull();
      redraw(joined({ watched: new Set() }), nobodyShares);
      act(() => {
        vi.advanceTimersByTime(stoppedFor);
      });
      expect(voice.textContent).not.toContain('stopped sharing');
    });

    it('says nothing while a share that went with a renewed room is waited for, nor when it is back', () => {
      // The client keeps watching through the wait (connection.ts
      // awaitShare): the room is renewed, and everyone left it.
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined({ phase: 'connecting', watched: new Set([3]) }), room());
      redraw(joined({ watched: new Set([3]) }), room(one(7)));
      expect(shown(voice)).toBeNull();
      redraw(joined({ watched: new Set([3]) }), bobShares);
      expect(voice.textContent).not.toContain('stopped sharing');
    });

    it('says the holder stopped when the wait for a renewed share runs out and the holder is still in voice', () => {
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(joined({ watched: new Set([3]) }), room(one(7)));
      redraw(joined({ watched: new Set() }), nobodyShares);
      expect(shown(voice)).not.toBeNull();
    });

    it('says nothing on leaving voice while watching', () => {
      const { voice, redraw } = panel(joined({ watched: new Set([3]) }), 'c', bobShares, bob);
      redraw(initialVoice, nobodyShares);
      expect(voice.textContent).not.toContain('stopped sharing');
    });
  });

  describe('the viewer in voice on another device (F24)', () => {
    const elsewhere = 'You are in voice on another device. Joining here moves your voice to this device.';
    const names = (voice: HTMLElement) => Array.from(voice.querySelectorAll('.voice-roster .who')).map((el) => el.textContent);

    const channels = ['c', 'other'].map((name, index) => ({ id: index + 1, name, created_at: '2026-10-18T00:00:00Z' }));
    const remaining = [3, 4];
    const all = [...remaining, 7];
    const stale = room(one(3), one(4), one(7));
    const fresh = room(one(3), one(4));

    function withSidebar(state: VoiceState, inList = false, over: Partial<VoiceControl> = {}) {
      const people = new Map([...bob, [4, { name: 'carol', kind: null }]]);
      const voiceNames = new Map([[3, 'bob'], [4, 'carol'], [7, 'alice']]);
      const voice = { ...control(state, [], stale), ...over };
      // As useOccupancy keeps them: a frame that changes nothing is the same
      // document, and any change is a new one.
      let previous: { readonly key: string; readonly occupancy: InVoice } | undefined;
      const draw = (state: VoiceState, snapshot: Snapshot, ids: readonly number[], viewed: string) => {
        const key = ids.join(',');
        if (previous?.key !== key) previous = { key, occupancy: new Map([[1, { count: ids.length, people: ids }]]) };
        const { occupancy } = previous;
        return <RosterInList.Provider value={inList}>
          <ChannelList channels={channels} selected={viewed} unread={new Map()} occupancy={occupancy} voiceNames={voiceNames} viewer={7} onOpen={() => undefined} />
          <VoicePanel voice={{ ...voice, state, snapshot }} viewer={7} viewerName="alice" people={people} viewed={viewed} channels={channels} occupancy={occupancy} onOpen={() => undefined} />
        </RosterInList.Provider>;
      };
      const view = render(draw(state, stale, all, 'c'));
      const strip = within(screen.getByRole('region', { name: 'Voice' }));
      const sidebar = within(screen.getByRole('list', { name: 'In voice in #c' }));
      const redraw = (next: VoiceState, snapshot: Snapshot, ids: readonly number[] = all, viewed = 'c') => {
        view.rerender(draw(next, snapshot, ids, viewed));
      };
      return { strip, sidebar, redraw, voice };
    }

    // The connection this page left, as the client names it: one(7)'s
    // listing, exactly as presence showed it while this page was in voice.
    // leftAt is when it left, so each test has its own.
    const leftNow = (over: Partial<Departure> = {}): VoiceState => ({ ...initialVoice, departed: { channel: 1, joinedAt: '2026-10-18T00:00:00Z', leftAt: Date.now(), ...over } });
    let left: VoiceState;
    beforeEach(() => { left = leftNow(); });

    // Issue #3365: where the channel list is beside the section, the section
    // has no roster, only how many are in voice, and the list's rows say who
    // speaks or sends, the viewer included, and set each person's volume.
    it('leaves who is in voice to the channel list where the list is beside it', () => {
      const state = joined({ speaking: new Set([3]) });
      const setVolume = vi.fn();
      const setMuted = vi.fn();
      const { strip, sidebar, redraw } = withSidebar(state, true, { setVolume, setMuted });
      expect(strip.queryByRole('list', { name: / in voice$/ })).toBeNull();
      expect(strip.queryByRole('heading', { name: / in voice$/ })).toBeNull();
      expect(strip.getByText('3 in voice')).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'bob, speaking' })).toBeTruthy();
      redraw({ ...state, speaking: new Set([7]) }, stale);
      expect(sidebar.getByRole('button', { name: 'alice, speaking' })).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'bob' })).toBeTruthy();
      fireEvent.click(sidebar.getByRole('button', { name: 'bob' }));
      const volume = screen.getByRole('slider', { name: 'Volume of bob' });
      fireEvent.change(volume, { target: { value: '25' } });
      expect(setVolume).toHaveBeenCalledWith(3, 0.25);
      fireEvent.click(screen.getByRole('button', { name: 'Mute bob for you' }));
      expect(setMuted).toHaveBeenCalledWith(3, true);
    });

    // Issue #2692 (UI-talk-4): the sidebar's list of who is in the joined
    // room says who is speaking too, as the roster chip does.
    it('shows the joined room’s speaking text on the roster chip and sidebar row while browsing another channel', () => {
      const state = joined();
      const { strip, sidebar, redraw } = withSidebar(state);
      const chip = within(strip.getByRole('list', { name: '3 in voice' })).getAllByRole('listitem').find((item) => item.textContent.includes('bob'));
      if (chip === undefined) throw new Error('no roster chip for bob');
      const row = sidebar.getByRole('button', { name: 'bob' });
      expect(row.closest('li')?.classList.contains('speaking')).toBe(false);
      redraw({ ...state, speaking: new Set([3]) }, stale, all, 'other');
      expect(within(chip).getByText('speaking', { exact: true }).closest('.vh, [hidden]')).toBeNull();
      expect(sidebar.getByRole('button', { name: 'bob, speaking' })).toBe(row);
      expect(row.closest('li')?.classList.contains('speaking')).toBe(true);
      expect(sidebar.getByRole('button', { name: 'carol' })).toBeTruthy();
      redraw(state, stale, all, 'other');
      expect(within(chip).queryByText('speaking', { exact: true })).toBeNull();
      expect(sidebar.getByRole('button', { name: 'bob' })).toBe(row);
    });

    // Issue #2692: while the room's presence is not live, as through a
    // reconnect, the sidebar says nobody speaks; someone the room reports
    // muted is not said to speak: their row says muted, as their chip does (#3365).
    it('says nobody speaks through a reconnect, nor someone muted', () => {
      const speaking = joined({ speaking: new Set([3]) });
      const { sidebar, redraw } = withSidebar(speaking);
      const row = sidebar.getByRole('button', { name: 'bob, speaking' });
      redraw({ ...speaking, phase: 'reconnecting' }, stale);
      expect(sidebar.getByRole('button', { name: 'bob' })).toBe(row);
      redraw(speaking, stale);
      expect(sidebar.getByRole('button', { name: 'bob, speaking' })).toBe(row);
      const muted: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ ...one(3), muted: true, transmitting: true }, one(4), one(7)] }] } };
      redraw(speaking, muted);
      expect(sidebar.getByRole('button', { name: 'bob, muted' })).toBe(row);
      expect(row.closest('li')?.classList.contains('speaking')).toBe(false);
      expect(row.closest('li')?.classList.contains('muted')).toBe(true);
    });

    // Issue #3365: with no roster beside the list, someone else's row says
    // their camera, as their chip's tag did; the viewer's own is the strip's.
    it('says someone else\'s camera on their row, and not the viewer\'s own', () => {
      const state = joined();
      const { sidebar, redraw } = withSidebar(state, true);
      const cameras: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ ...one(3), camera: true }, one(4), { ...one(7), camera: true }] }] } };
      redraw(state, cameras);
      expect(sidebar.getByRole('button', { name: 'bob, camera' }).querySelector('.voice-person-camera')).not.toBeNull();
      expect(sidebar.getByRole('button', { name: 'carol' }).querySelector('.voice-person-camera')).toBeNull();
      expect(sidebar.getByRole('button', { name: 'alice' }).querySelector('.voice-person-camera')).toBeNull();
      redraw(state, stale);
      expect(sidebar.getByRole('button', { name: 'bob' }).querySelector('.voice-person-camera')).toBeNull();
    });

    it.each(['presence', 'occupancy'] as const)('drops the local leaver before either feed catches up, with %s updating first', (first) => {
      const { strip, sidebar, redraw } = withSidebar(joined());
      expect(strip.getByRole('list', { name: '3 in voice' }).textContent).toContain('alice');
      expect(sidebar.getByRole('button', { name: 'alice' })).toBeTruthy();
      fireEvent.click(strip.getByRole('button', { name: 'Leave voice' }));
      redraw(left, stale);
      expect(strip.getByText('Not in voice')).toBeTruthy();
      expect(strip.getByRole('list', { name: '2 in voice' }).textContent).toBe('bobcarol');
      expect(strip.queryByText(elsewhere)).toBeNull();
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      expect(sidebar.getAllByRole('button').map((button) => button.textContent)).toEqual(['bob', 'carol']);

      // Either feed can update first. If presence updates first, the old
      // occupancy must not put alice back in the channel list.
      redraw(left, first === 'presence' ? fresh : stale, first === 'occupancy' ? remaining : all);
      expect(strip.getByRole('list', { name: '2 in voice' }).textContent).toBe('bobcarol');
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      expect(sidebar.getAllByRole('button').map((button) => button.textContent)).toEqual(['bob', 'carol']);
      redraw(left, fresh, remaining);
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      // A join on another device that occupancy reports before presence is
      // counted at once.
      redraw(left, fresh, all);
      expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'alice' })).toBeTruthy();
      const later = room(one(3), one(4), { ...one(7), joined_at: '2026-10-18T00:00:05Z' });
      redraw(left, later, all);
      expect(strip.getByText('alice (on another device)')).toBeTruthy();
    });

    it('lists a rejoin elsewhere in the same second at once: the listing is matched to the millisecond', () => {
      const { strip, sidebar, redraw } = withSidebar(joined());
      redraw(left, stale);
      expect(sidebar.queryByRole('button', { name: 'alice' })).toBeNull();
      redraw(left, room(one(3), one(4), { ...one(7), joined_at: '2026-10-18T00:00:00.900Z' }));
      expect(strip.getByText('alice (on another device)')).toBeTruthy();
      expect(strip.getByText(elsewhere)).toBeTruthy();
      expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'alice (on another device)' })).toBeTruthy();
    });

    it('hides nothing when the room held another connection of the person as this page left', () => {
      // The client names no departure then: presence's one listing for alice
      // may be this page's old connection or the one that stays.
      const beside: VoiceState = { ...initialVoice, besideOnLeave: true };
      for (const state of [joined(), joined({ watchOnly: true, viewer: true })]) {
        const { strip, sidebar, redraw } = withSidebar(state);
        redraw(beside, stale);
        expect(strip.getByText('alice (on another device)')).toBeTruthy();
        expect(strip.getByText(elsewhere)).toBeTruthy();
        expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
        expect(sidebar.getByRole('button', { name: 'alice (on another device)' })).toBeTruthy();
        cleanup();
      }
    });

    it('drops a Watch only viewer that was the person’s only connection', () => {
      const { strip, sidebar, redraw } = withSidebar(joined({ watchOnly: true, viewer: true }));
      redraw(left, stale);
      expect(strip.getByText('Not in voice')).toBeTruthy();
      expect(strip.getByRole('list', { name: '2 in voice' }).textContent).toBe('bobcarol');
      expect(strip.queryByText(elsewhere)).toBeNull();
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      expect(sidebar.queryByRole('button', { name: 'alice' })).toBeNull();
    });

    it(`brings everything back ${String(departureBound)} ms after the leave, whatever the feeds still say`, () => {
      vi.useFakeTimers();
      try {
        left = leftNow();
        const { strip, sidebar, redraw } = withSidebar(joined());
        redraw(left, stale);
        expect(strip.getByRole('list', { name: '2 in voice' })).toBeTruthy();
        expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
        act(() => { vi.advanceTimersByTime(departureBound - 1); });
        expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
        // Neither feed has moved: a live connection misread as this page's
        // would be hidden no longer than this.
        act(() => { vi.advanceTimersByTime(1); });
        expect(strip.getByText('alice (on another device)')).toBeTruthy();
        expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
        expect(sidebar.getByRole('button', { name: 'alice (on another device)' })).toBeTruthy();
        redraw(left, stale);
        expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
      } finally {
        vi.useRealTimers();
      }
    });

    // Issue #2762: the bound runs from the leave, whenever the page gets to
    // it and however late the browser runs its timers.
    describe('the bound is measured from the leave', () => {
      beforeEach(() => { vi.useFakeTimers(); });
      afterEach(() => { vi.useRealTimers(); });
      const hidden = () => { expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy(); };
      const back = () => { expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy(); };

      it('not from when the page drew it', () => {
        const { redraw } = withSidebar(joined());
        redraw(leftNow({ leftAt: Date.now() - 1000 }), stale);
        act(() => { vi.advanceTimersByTime(departureBound - 1001); });
        hidden();
        act(() => { vi.advanceTimersByTime(1); });
        back();
      });

      it('corrects nothing for a section drawn afresh after it', () => {
        withSidebar(leftNow({ leftAt: Date.now() - departureBound }));
        back();
      });

      // The clock moves on and no timer runs, as in a throttled tab.
      it.each([
        ['presence', (redraw: ReturnType<typeof withSidebar>['redraw'], state: VoiceState) => { redraw(state, room(one(3), one(4), one(7))); }],
        ['the page is shown again', () => { fireEvent(document, new Event('visibilitychange')); }],
      ] as const)('and ends as %s comes after it, with the timer still to run', (_what, comes) => {
        const { redraw } = withSidebar(joined());
        const state = leftNow();
        const start = Date.now();
        redraw(state, stale);
        vi.setSystemTime(start + departureBound - 1);
        comes(redraw, state);
        hidden();
        vi.setSystemTime(start + departureBound);
        comes(redraw, state);
        back();
      });

      it('and no later when the clock is set back meanwhile', () => {
        const { redraw } = withSidebar(joined());
        const state = leftNow();
        redraw(state, stale);
        vi.setSystemTime(Date.now() - 3_600_000);
        act(() => { vi.advanceTimersByTime(departureBound - 1); });
        redraw(state, room(one(3), one(4), one(7)));
        hidden();
        act(() => { vi.advanceTimersByTime(1); });
        back();
      });
    });

    // Issue #2762: with nobody of theirs beside this page as it left, every
    // connection up to its own join has ended: one it reconnected from, or a
    // tab it displaced. A later one is another device.
    it.each([
      ['a connection from before this one, which has ended', '2026-10-18T00:00:00.400Z', 2],
      ['this connection', '2026-10-18T00:00:00.900Z', 2],
      ['a later connection in the same second', '2026-10-18T00:00:00.901Z', 3],
    ] as const)('in the second of its join, tells %s by the millisecond', (_what, joinedAt, count) => {
      const { strip, redraw } = withSidebar(joined());
      redraw(leftNow({ joinedAt: '2026-10-18T00:00:00.900Z' }), room(one(3), one(4), { ...one(7), joined_at: joinedAt }));
      expect(screen.getByRole('img', { name: `${String(count)} in voice` })).toBeTruthy();
      expect(strip.queryByText('alice (on another device)') !== null).toBe(count === 3);
      expect(strip.queryByText(elsewhere) !== null).toBe(count === 3);
    });

    it('trusts the first occupancy document after the leave: a rejoin and another leave in one pass', () => {
      // The review's case: alice rejoins elsewhere and bob leaves in the same
      // pass. Occupancy says carol and alice before presence drops alice's
      // old listing, and is right as it stands.
      const { strip, sidebar, redraw } = withSidebar(joined());
      redraw(left, stale);
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      redraw(left, stale, [4, 7]);
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
      expect(sidebar.getAllByRole('button').map((button) => button.textContent)).toEqual(['carol', 'alice']);
      // Presence still shows the old listing: the strip leaves it out until
      // it moves on, or for departureBound at most.
      expect(strip.getByText('Not in voice')).toBeTruthy();
    });

    it('shows the server’s count where the departed channel’s presence is not on screen', () => {
      const { strip, sidebar, redraw } = withSidebar(joined());
      redraw(joined(), stale, all, 'other');
      fireEvent.click(strip.getByRole('button', { name: 'Leave voice' }));
      redraw(left, { kind: 'presence', presence: { ...presence, channel_id: 2 } }, all, 'other');
      expect(strip.getByText('Not in voice')).toBeTruthy();
      // Nothing on screen can tell this page's old connection from another
      // device's: #c's count is the server's, stale until its next pass.
      expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'alice' })).toBeTruthy();
      redraw(left, { kind: 'presence', presence: { ...presence, channel_id: 2 } }, remaining, 'other');
      expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
    });

    it('ends the correction when the page joins again', () => {
      const { sidebar, redraw } = withSidebar(joined());
      redraw(left, fresh);
      expect(sidebar.queryByRole('button', { name: 'alice' })).toBeNull();
      redraw(joined(), stale);
      expect(screen.getByRole('img', { name: '3 in voice' })).toBeTruthy();
      expect(sidebar.getByRole('button', { name: 'alice' })).toBeTruthy();
    });

    it('names the viewer "You (on another device)", and says a join here moves voice, while this page is not in voice', () => {
      const { voice } = panel(initialVoice, 'c', room(one(3), one(7)), bob);
      expect(names(voice)).toEqual(['bob', 'You (on another device)']);
      expect(voice.textContent).toContain(elsewhere);
      // Nothing stops the join.
      expect(within(voice).getByRole('button', { name: 'Join voice in #c' }).hasAttribute('disabled')).toBe(false);
    });

    for (const phase of ['connecting', 'connected', 'reconnecting', 'unavailable'] as const) {
      it(`names the viewer "You" while this page is in voice (${phase})`, () => {
        const { voice } = panel(inVoice(phase, 'c'), 'c', room(one(3), one(7)), bob);
        expect(names(voice)).toEqual(['bob', 'You']);
        expect(voice.textContent).not.toContain('another device');
      });
    }

    it('names the viewer by their own name, with the note as a suffix, while this page is not in voice (#1481)', () => {
      const { voice } = panel(initialVoice, 'c', room(one(3), one(7)), bob, 'nick');
      expect(names(voice)).toEqual(['bob', 'nick (on another device)']);
    });

    it('names the viewer by their own name while this page is in voice, others unchanged (#1481)', () => {
      const { voice } = panel(inVoice('connected', 'c'), 'c', room(one(3), one(7)), bob, 'nick');
      expect(names(voice)).toEqual(['bob', 'nick']);
    });

    it('renders a hostile name as text (#1481)', () => {
      const hostile = '<img src=x onerror=alert(1)><b>x</b>';
      const { voice } = panel(inVoice('connected', 'c'), 'c', room(one(7)), bob, hostile);
      expect(names(voice)).toEqual([hostile]);
      expect(voice.querySelector('.voice-roster img, .voice-roster b')).toBeNull();
    });

    it('Watch only asks to watch beside the voice elsewhere; with no voice elsewhere it does not', () => {
      const there = panel(initialVoice, 'c', room(one(3), one(7)), bob);
      fireEvent.click(within(there.voice).getByRole('button', { name: 'Watch only in #c' }));
      expect(there.calls).toEqual(['watch only beside']);
      cleanup();
      const alone = panel(initialVoice, 'c', room(one(3)), bob);
      fireEvent.click(within(alone.voice).getByRole('button', { name: 'Watch only in #c' }));
      expect(alone.calls).toEqual(['watch only']);
    });

    it('keeps the voice row buttons in the same order from connecting to connected as a viewer (#2210)', () => {
      const { voice, redraw } = panel(initialVoice, 'c', room(one(7)));
      const buttons = () => Array.from(voice.querySelectorAll('.voice-controls button'), (button) =>
        button.getAttribute('aria-label') ?? button.textContent.trim());
      // The join sets viewer before the grant confirms the session is listen only.
      const connecting = { ...inVoice('connecting', 'c'), watchOnly: true, viewer: true };
      redraw(connecting);
      const first = buttons();
      const firstStatus = voice.querySelector('.voice-sub')?.textContent;
      redraw({ ...connecting, phase: 'connected', listenOnly: true });
      expect(buttons()).toEqual(first);
      expect(first).toEqual(['Hold to talk', 'Open mic', 'Mute', 'Deafen', 'Voice options', 'Leave voice']);
      expect(voice.querySelector('.voice-sub')?.textContent).toBe(firstStatus);
    });

    it('says so on a page another device took over', () => {
      const why = 'Another device took over your place in this voice room';
      const { voice } = panel({ ...initialVoice, phase: 'stopped', why }, 'c', room(one(7)));
      expect(names(voice)).toEqual(['You (on another device)']);
      expect(voice.textContent).toContain(elsewhere);
    });

    it("does not say so of this page's own place while presence catches up with a Leave voice", () => {
      const { voice, redraw } = panel(inVoice('connected', 'c'), 'c', room(one(7)));
      redraw(initialVoice);
      expect(names(voice)).toEqual(['You']);
      expect(voice.textContent).not.toContain('another device');
      redraw(initialVoice, room());
      expect(names(voice)).toEqual([]);
      // In voice on another device later: said again.
      redraw(initialVoice, room(one(7)));
      expect(names(voice)).toEqual(['You (on another device)']);
      expect(voice.textContent).toContain(elsewhere);
    });
  });
});

// Issue #600 (F08, F12): before a share the notes are one line, and More
// about sharing opens Voice options at the full notes. While someone else
// shares, one line says who, with what sound, and why Share screen is off.
describe('the notes about sharing', () => {
  const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
  const one = (principal: number, sharing = false) => ({
    principal_id: principal,
    can_publish: true,
    transmitting: false,
    joined_at: '2026-10-18T00:00:00Z',
    ...(sharing ? { sharing: true, share_started_at: '2026-10-16T00:00:00.000Z', sharing_audio: true } : {}),
  });
  const room = (...participants: ReturnType<typeof one>[]): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants }] } });
  const nobodyShares = room(one(7), one(3), one(4));
  const bobShares = room(one(7), one(3, true), one(4));
  const joined = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });
  // The full notes for Chrome on Linux, the fake control's browser.
  const full = [soundNote(chrome), ownPageNote];
  const line = 'Sharing: only a tab carries sound; a whole screen also shows this page.';

  it('are one line before a share, with More about sharing; the full notes wait in Voice options', () => {
    const { voice } = panel(joined(), 'c', nobodyShares, bob);
    // The line is behind About talking in Voice options (issue #3185).
    expect(voice.querySelector('.voice-notes')?.textContent).not.toContain(line);
    const options = voice.querySelector('#voice-options');
    expect(options?.hasAttribute('hidden')).toBe(true);
    expect(options?.textContent).toContain(line);
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    const short = within(voice).getByText(line);
    expect(short.classList.contains('hint')).toBe(true);
    expect(within(short).getByRole('button', { name: 'More about sharing' })).toBeTruthy();
    // Nothing else of sharing is in the strip's notes: the full text is only
    // under Voice options.
    const notes = voice.querySelector('.voice-notes');
    for (const text of full) expect(notes?.textContent).not.toContain(text);
    expect(options?.hasAttribute('hidden')).toBe(false);
    for (const text of full) expect(options?.textContent).toContain(text);
  });

  it('More about sharing moves from About talking to the full notes, in one press', () => {
    const { voice } = panel(joined(), 'c', nobodyShares, bob);
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    fireEvent.click(within(voice).getByRole('button', { name: 'More about sharing' }));
    expect(within(voice).getByRole('button', { name: 'Voice options', expanded: true })).toBeTruthy();
    expect(voice.querySelector('#voice-options')?.hasAttribute('hidden')).toBe(false);
    const about = within(voice).getByRole('region', { name: 'Sharing your screen' });
    expect(document.activeElement).toBe(about);
    for (const text of full) expect(within(about).getByText(text)).toBeTruthy();
  });

  it('stay in Voice options beside another stream, with Watch on its tile and the full notes', () => {
    const { voice, redraw } = panel(joined(), 'c', bobShares, bob);
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    expect(within(voice).getByText(line)).toBeTruthy();
    expect(within(voice).getByRole('button', { name: 'More about sharing' })).toBeTruthy();
    expect(voice.querySelector('#voice-options')?.hasAttribute('hidden')).toBe(false);
    expect(within(screen.getByRole('region', { name: "bob's stream" })).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
    redraw(joined({ watched: new Set([3]) }), bobShares);
    expect(within(voice).getByText(line)).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Shared screen' }).textContent).toContain('bob · LIVE');
    redraw(joined(), nobodyShares);
    expect(within(voice).getByText(line)).toBeTruthy();
  });

  // Issue #3565: the microphone's permission went during the call, and the
  // share and the camera, which go on, must still be the person's to stop.
  it('listen only during a share keeps Stop sharing and its line, and offers no new share', () => {
    const { voice, redraw } = panel(joined({ listenOnly: true, share: { kind: 'sharing', audio: false } }), 'c');
    expect(within(voice).getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
    expect(voice.querySelector('.sharing-note')).not.toBeNull();
    redraw(joined({ listenOnly: true }));
    expect(within(voice).queryByRole('button', { name: 'Stop sharing' })).toBeNull();
    expect(within(voice).queryByRole('button', { name: 'Share screen' })).toBeNull();
  });

  it('listen only with the camera on keeps the camera button and its choice, and loses them once it is off', () => {
    const { voice, redraw } = panel(joined({ listenOnly: true, camera: { kind: 'sending' }, cameraTrack: 'published' }), 'c');
    expect(within(voice).getByRole('button', { name: 'Camera' }).getAttribute('aria-pressed')).toBe('true');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    expect(voice.textContent).not.toContain(listenOnlyCamera);
    redraw(joined({ listenOnly: true }));
    expect(within(voice).queryByRole('button', { name: 'Camera' })).toBeNull();
    expect(voice.textContent).toContain(listenOnlyCamera);
  });

  it('a listen-only viewer gets the LIVE tile but no sharing options', () => {
    const { voice } = panel(joined({ listenOnly: true }), 'c', bobShares, bob);
    expect(screen.getByRole('region', { name: "bob's stream" }).textContent).toContain('bob · LIVE');
    expect(within(voice).queryByRole('button', { name: 'More about sharing' })).toBeNull();
  });
});

// Issue #596: while not in voice, the strip says where else people are in
// voice, and its button opens that channel and nothing more. The channel on
// screen is the roster's, not this line's.
describe('where else people are in voice', () => {
  const at = '2026-10-18T00:00:00Z';
  const channels: ChannelV0[] = [
    { id: 1, name: 'general', created_at: at },
    { id: 2, name: 'game-night', created_at: at },
    { id: 3, name: 'book-club', created_at: at },
    { id: 4, name: 'quiet', created_at: at },
  ];

  function strip(state: VoiceState, viewed: string | null, occupancy: [number, number][]) {
    const calls: string[] = [];
    const opened: string[] = [];
    render(
      <VoicePanel
        voice={control(state, calls, { kind: 'presence', presence })}
        viewer={7}
        people={new Map()}
        viewed={viewed}
        channels={channels}
        occupancy={new Map(occupancy.map(([id, count]) => [id, { count, people: null }]))}
        onOpen={(name) => {
          opened.push(name);
        }}
      />,
    );
    const voice = screen.getByRole('region', { name: 'Voice' });
    return { voice, calls, opened, line: () => voice.querySelector('.voice-elsewhere') };
  }

  it('names the channel and how many, and its button opens that channel without joining', () => {
    const { voice, calls, opened, line } = strip(initialVoice, 'general', [[2, 3]]);
    expect(line()?.textContent).toBe('3 in voice in #game-night Open #game-night');
    fireEvent.click(within(voice).getByRole('button', { name: 'Open #game-night' }));
    expect(opened).toEqual(['game-night']);
    expect(calls).toEqual([]);
    // A button of its own, not the borderless quiet kind that reads as text (N08).
    expect(within(voice).getByRole('button', { name: 'Open #game-night' }).classList.contains('quiet')).toBe(false);
    // Join voice still goes where it went: the channel on screen.
    expect(within(voice).getByRole('button', { name: 'Join voice in #general' })).toBeTruthy();
  });

  it('names the busiest, ties to the lower id, and says how many more channels', () => {
    expect(strip(initialVoice, 'general', [[3, 2], [2, 2], [4, 1]]).line()?.textContent).toBe('2 in voice in #game-night and 2 more channels Open #game-night');
    cleanup();
    expect(strip(initialVoice, 'general', [[3, 1], [4, 5]]).line()?.textContent).toBe('5 in voice in #quiet and 1 more channel Open #quiet');
  });

  it('leaves out the channel on screen: its people are the roster', () => {
    expect(strip(initialVoice, 'game-night', [[2, 3]]).line()).toBeNull();
    cleanup();
    expect(strip(initialVoice, 'game-night', [[2, 3], [3, 1]]).line()?.textContent).toBe('1 in voice in #book-club Open #book-club');
  });

  it('says nothing while nobody is in voice anywhere', () => {
    const { voice, line } = strip(initialVoice, 'general', []);
    expect(line()).toBeNull();
    expect(within(voice).queryByRole('button', { name: /^Open/ })).toBeNull();
  });

  it("is not shown while in voice: the strip then describes the viewer's own connection", () => {
    expect(strip(inVoice('connected', 'general'), 'general', [[2, 3]]).line()).toBeNull();
    cleanup();
    expect(strip(inVoice('connected', 'general'), 'book-club', [[2, 3]]).line()).toBeNull();
  });

  it('is shown while no channel is on screen', () => {
    const { voice, opened, line } = strip(initialVoice, null, [[3, 2]]);
    expect(line()?.textContent).toBe('2 in voice in #book-club Open #book-club');
    fireEvent.click(within(voice).getByRole('button', { name: 'Open #book-club' }));
    expect(opened).toEqual(['book-club']);
  });
});

// Issue #658: the choice of microphone in Voice options, the device in use,
// and the note while the microphone is missing.
describe('the microphone chosen', () => {
  // Voice options says it while the page holds the microphone (issue #2198).
  const inUseLine = 'This page is using your microphone.';
  const list = [
    { id: 'default', label: 'Default - Headset' },
    { id: 'mic-1', label: 'Headset' },
    { id: 'mic-2', label: 'Webcam' },
  ];
  const headset = { id: 'mic-1', label: 'Headset' };
  const using = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), microphones: list, inUse: 'default', ...patch });
  const options = (voice: HTMLElement) => {
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    return voice.querySelector<HTMLElement>('#voice-options') ?? voice;
  };
  const choice = (opts: HTMLElement) => within(opts).getByRole<HTMLSelectElement>('combobox', { name: 'Microphone' });
  const names = (select: HTMLSelectElement) => Array.from(select.options).map((o) => o.textContent);

  it('lists System default first, then every microphone by name, and says which device is in use', () => {
    const { voice } = panel(using(), 'c');
    const opts = options(voice);
    const select = choice(opts);
    expect(names(select)).toEqual(['System default', 'Default - Headset', 'Headset', 'Webcam']);
    expect(select.selectedOptions[0]?.textContent).toBe('System default');
    expect(opts.textContent).toContain('In use: Default - Headset');
    expect(opts.textContent).toContain(followsNote);
  });

  it('shows a device chosen as chosen, and the device the capture is on', () => {
    const { voice } = panel(using({ microphone: headset, inUse: 'mic-1' }), 'c');
    const opts = options(voice);
    expect(choice(opts).selectedOptions[0]?.textContent).toBe('Headset');
    expect(opts.textContent).toContain('In use: Headset');
    expect(opts.textContent).not.toContain(followsNote);
  });

  it('choosing calls the client: a device listed, and System default as none', () => {
    const { voice, client } = panel(using({ microphone: headset, inUse: 'mic-1' }), 'c');
    const chosen = vi.spyOn(client, 'chooseMicrophone').mockResolvedValue();
    const select = choice(options(voice));
    fireEvent.change(select, { target: { value: select.options[3]?.value } });
    fireEvent.change(select, { target: { value: select.options[0]?.value } });
    expect(chosen.mock.calls).toEqual([[{ id: 'mic-2', label: 'Webcam' }], [null]]);
  });

  it.each<[string, Partial<VoiceState>]>([
    ['in watch only', { watchOnly: true, microphones: null, inUse: null }],
    ['when the browser does not name its microphones', { microphones: null }],
  ])('lists nothing %s, and says when it will', (_what, patch) => {
    const { voice } = panel(using(patch), 'c');
    const opts = options(voice);
    expect(within(opts).queryByRole('combobox', { name: 'Microphone' })).toBeNull();
    expect(opts.textContent).toContain('Microphones are listed once you use your microphone.');
  });

  it('says nothing of microphones in listen only', () => {
    const { voice } = panel(using({ listenOnly: true, microphones: null, inUse: null }), 'c');
    const opts = options(voice);
    expect(within(opts).queryByRole('combobox', { name: 'Microphone' })).toBeNull();
    expect(opts.textContent).not.toContain('Microphones are listed');
  });

  it('while missing: the note, no line that the microphone is in use, and the list asks for a choice', () => {
    const { voice, redraw } = panel(using({ microphone: headset, inUse: 'mic-1' }), 'c');
    // In Voice options, not a chip in the strip (issue #2198, UI-talk-3).
    expect(voice.querySelector('#voice-options')?.textContent).toContain(inUseLine);
    expect(within(voice).queryByText('Microphone in use')).toBeNull();
    expect(within(voice).queryByText(missingNote)).toBeNull();
    redraw(using({ microphone: headset, inUse: null, missing: true }));
    expect(within(voice).getByText(missingNote).getAttribute('role')).toBe('status');
    expect(voice.querySelector('#voice-options')?.textContent).not.toContain(inUseLine);
    const opts = options(voice);
    const select = choice(opts);
    expect(select.selectedOptions[0]?.textContent).toBe('Choose a microphone');
    // The same device, or System default, is a change from there.
    expect(names(select)).toEqual(['Choose a microphone', 'System default', 'Default - Headset', 'Headset', 'Webcam']);
    expect(opts.textContent).not.toContain('In use:');
  });

  it('a switch that failed says why instead of the note', () => {
    const why = 'The microphone is in use by another program, or could not be opened. Close it and join again, or use Watch only.';
    const { voice } = panel(using({ inUse: null, missing: true, why }), 'c');
    expect(within(voice).getByText(why)).toBeTruthy();
    expect(within(voice).queryByText(missingNote)).toBeNull();
  });
});

// Issue #659: the voice processing switch in Voice options' Microphone
// section, what the capture says of it, the note while it is off, and the
// open microphone's hint.
describe('voice processing', () => {
  const on = { echoCancellation: true, noiseSuppression: true, autoGainControl: true };
  const off = { echoCancellation: false, noiseSuppression: false, autoGainControl: false };
  const using = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), microphones: [], inUse: 'default', reported: on, ...patch });
  const options = (voice: HTMLElement) => {
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    return voice.querySelector<HTMLElement>('#voice-options') ?? voice;
  };
  const box = (opts: HTMLElement) => within(opts).getByRole<HTMLInputElement>('checkbox', { name: processingLabel });

  it('is one checkbox in the Microphone section, on for a device that has it on, and says nothing more', () => {
    const { voice } = panel(using(), 'c');
    const opts = options(voice);
    const section = within(opts).getByRole('group', { name: 'Microphone' });
    expect(within(section).getAllByRole('checkbox')).toEqual([box(opts)]);
    expect(box(opts).checked).toBe(true);
    expect(box(opts).matches(':disabled')).toBe(false);
    expect(opts.textContent).not.toContain(processingOffNote);
    expect(opts.textContent).not.toContain(processingUseNote);
    expect(opts.textContent).not.toContain('Your browser kept');
  });

  it("follows the chosen device's setting", () => {
    const { voice, redraw } = panel(using({ microphone: { id: 'mic-1', label: 'Headset' }, processing: false, reported: off }), 'c');
    const opts = options(voice);
    expect(box(opts).checked).toBe(false);
    redraw(using({ microphone: { id: 'mic-2', label: 'Webcam' }, processing: true, reported: on }));
    expect(box(opts).checked).toBe(true);
  });

  it('turning it off or on calls the client', () => {
    const { voice, client, redraw } = panel(using(), 'c');
    const set = vi.spyOn(client, 'setProcessing').mockResolvedValue();
    const opts = options(voice);
    fireEvent.click(box(opts));
    redraw(using({ processing: false, reported: off }));
    fireEvent.click(box(opts));
    expect(set.mock.calls).toEqual([[false], [true]]);
  });

  it('off: says the microphone is sent as it is, and when to use it', () => {
    const { voice } = panel(using({ processing: false, reported: off }), 'c');
    const opts = options(voice);
    expect(opts.textContent).toContain(processingOffNote);
    expect(opts.textContent).toContain(processingUseNote);
  });

  it.each<[string, Processing, string]>([
    ['one', { ...off, noiseSuppression: true }, 'Your browser kept noise suppression on.'],
    ['two', { ...off, echoCancellation: true, autoGainControl: true }, 'Your browser kept echo cancellation and automatic gain on.'],
    ['all three', on, 'Your browser kept echo cancellation, noise suppression and automatic gain on.'],
  ])('off, with %s kept on by the browser: says which, and not that it is off', (_what, reported, said) => {
    const { voice } = panel(using({ processing: false, reported }), 'c');
    const opts = options(voice);
    expect(opts.textContent).toContain(said);
    expect(opts.textContent).not.toContain(processingOffNote);
    expect(opts.textContent).toContain(processingUseNote);
  });

  it('says nothing of the capture while there is none, or while the browser does not say', () => {
    expect(reportedNote(null)).toBeNull();
    expect(reportedNote({ echoCancellation: false, noiseSuppression: null, autoGainControl: false })).toBeNull();
    const { voice } = panel(using({ processing: false, reported: null, inUse: null }), 'c');
    const opts = options(voice);
    expect(opts.textContent).not.toContain(processingOffNote);
    expect(opts.textContent).toContain(processingUseNote);
  });

  it.each<[string, Partial<VoiceState>]>([
    ['watch only', { watchOnly: true, microphones: null, inUse: null, reported: null }],
    ['listen only', { listenOnly: true, microphones: null, inUse: null, reported: null }],
  ])('is shown but disabled in %s, as the section is', (_what, patch) => {
    const { voice } = panel(using(patch), 'c');
    expect(box(options(voice)).matches(':disabled')).toBe(true);
  });

  it('in open microphone, hints by the level only while processing is off', () => {
    const { voice, redraw } = panel(using({ mode: 'open' }), 'c');
    const opts = options(voice);
    const level = within(opts).getByRole('slider', { name: 'Level that opens the microphone' });
    expect(opts.textContent).not.toContain(thresholdHint);
    expect(level.getAttribute('aria-describedby')).toBeNull();
    redraw(using({ mode: 'open', processing: false, reported: off }));
    expect(opts.textContent).toContain(thresholdHint);
    expect(document.getElementById(level.getAttribute('aria-describedby') ?? '')?.textContent).toBe(thresholdHint);
    // Push to talk has no level, and so no hint.
    redraw(using({ mode: 'ptt', processing: false, reported: off }));
    expect(opts.textContent).not.toContain(thresholdHint);
  });

  it('says the open microphone needs the level meter when there is none, and only then', () => {
    const { voice, redraw } = panel(using({ mode: 'open' }), 'c');
    expect(voice.textContent).not.toContain('needs the level meter');
    redraw(using({ mode: 'open', meter: false }));
    expect(voice.textContent).toContain('Open microphone needs the level meter');
    redraw(using({ mode: 'ptt', meter: false }));
    expect(voice.textContent).not.toContain('needs the level meter');
  });

  // The note is about a microphone this page holds: not a listen-only or
  // watch-only one, not one that went, and not while no connection is up
  // (a retry's note would be the last room's).
  it.each([
    ['listen only', { listenOnly: true }],
    ['watch only', { watchOnly: true }],
    ['a missing microphone', { missing: true }],
    ['connecting', { phase: 'connecting' as const }],
    ['unavailable', { phase: 'unavailable' as const }],
  ])('does not say it %s', (_name, patch) => {
    const { voice } = panel(using({ mode: 'open', meter: false, ...patch }), 'c');
    expect(within(voice).queryByText(meterNote)).toBeNull();
  });

  it('says it while connected and while reconnecting', () => {
    const { voice, redraw } = panel(using({ mode: 'open', meter: false }), 'c');
    expect(within(voice).getByText(meterNote).getAttribute('role')).toBe('status');
    redraw(using({ mode: 'open', meter: false, phase: 'reconnecting' }));
    expect(within(voice).getByText(meterNote)).toBeTruthy();
  });
});

// The browser holds playback back until a tap (iOS Safari): the button that
// asks for it, with the tap going to the client at once.
describe('Tap to hear the channel', () => {
  const using = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), playback: false, ...patch });

  it('is in the notes while connected and while reconnecting, and calls the client\'s startAudio on a click', () => {
    const { voice, client, redraw } = panel(using(), 'c');
    const start = vi.spyOn(client, 'startAudio').mockImplementation(() => undefined);
    const button = within(voice).getByRole('button', { name: hearLabel });
    expect(button.closest('.voice-notes')).not.toBeNull();
    fireEvent.click(button);
    expect(start).toHaveBeenCalledTimes(1);
    redraw(using({ phase: 'reconnecting' }));
    expect(within(voice).getByRole('button', { name: hearLabel })).toBeTruthy();
  });

  it('is gone once playback is allowed', () => {
    const { voice, redraw } = panel(using(), 'c');
    redraw(using({ playback: true }));
    expect(within(voice).queryByRole('button', { name: hearLabel })).toBeNull();
  });

  it.each([['connecting' as const], ['unavailable' as const], ['idle' as const]])('is not there while %s', (phase) => {
    const { voice } = panel(using({ phase }), 'c');
    expect(within(voice).queryByRole('button', { name: hearLabel })).toBeNull();
  });
});

// Issue #660: the speakers in Voice options, where the browser lets a page
// choose them: System default first, then each output listed, the one in use
// selected; a line where it cannot choose, and where it lists none; and
// what the notes say of a refusal and of speakers that went.
describe('the speakers chosen', () => {
  const outputs = [
    { id: 'default', label: 'Default - Headset' },
    { id: 'out-1', label: 'Desk speakers' },
  ];
  const desk = { id: 'out-1', label: 'Desk speakers' };
  const playing = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), outputSelection: true, outputs, ...patch });
  const options = (voice: HTMLElement) => {
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    return voice.querySelector<HTMLElement>('#voice-options') ?? voice;
  };
  const choice = (opts: HTMLElement) => within(opts).getByRole<HTMLSelectElement>('combobox', { name: 'Speakers' });
  const names = (select: HTMLSelectElement) => Array.from(select.options).map((o) => o.textContent);
  const said = (voice: HTMLElement, text: string) => within(voice).queryAllByRole('status').some((el) => el.textContent === text);

  it('lists System default first, then every output by name, with the one in use selected', () => {
    const { voice, redraw } = panel(playing(), 'c');
    const select = choice(options(voice));
    expect(names(select)).toEqual(['System default', 'Default - Headset', 'Desk speakers']);
    expect(select.selectedOptions[0]?.textContent).toBe('System default');
    redraw(playing({ output: desk }));
    expect(choice(voice).selectedOptions[0]?.textContent).toBe('Desk speakers');
    expect(voice.textContent).not.toContain(noOtherOutputs);
  });

  it('choosing calls the client: an output listed, and System default as none', () => {
    const { voice, client } = panel(playing({ output: desk }), 'c');
    const chosen = vi.spyOn(client, 'chooseOutput').mockResolvedValue();
    const select = choice(options(voice));
    fireEvent.change(select, { target: { value: select.options[1]?.value } });
    fireEvent.change(select, { target: { value: select.options[0]?.value } });
    expect(chosen.mock.calls).toEqual([[{ id: 'default', label: 'Default - Headset' }], [null]]);
  });

  it.each<[string, Partial<VoiceState>]>([
    ['in voice', {}],
    ['in watch only', { watchOnly: true }],
    ['in listen only', { listenOnly: true }],
  ])('where the browser cannot choose, says so %s and shows no control', (_what, patch) => {
    const { voice } = panel(playing({ outputSelection: false, outputs: null, ...patch }), 'c');
    const opts = options(voice);
    expect(within(opts).queryByRole('combobox', { name: 'Speakers' })).toBeNull();
    expect(opts.textContent).toContain('This browser plays sound on its default output.');
    expect(noOutputChoice).toBe('This browser plays sound on its default output.');
  });

  it.each<[string, Partial<VoiceState>]>([
    ['lists no output', { outputs: [] }],
    ['has not been read yet', { outputs: null }],
  ])('offers only System default where the browser %s, and says so', (_what, patch) => {
    const { voice } = panel(playing(patch), 'c');
    const opts = options(voice);
    expect(names(choice(opts))).toEqual(['System default']);
    expect(opts.textContent).toContain('This browser lists no other speakers yet.');
  });

  it('says a refusal in the notes, with the output in use selected', () => {
    const refused = 'Could not play sound on Headset; it stays on Desk speakers.';
    const { voice } = panel(playing({ output: desk, outputNote: refused }), 'c');
    expect(said(voice, refused)).toBe(true);
    expect(choice(options(voice)).selectedOptions[0]?.textContent).toBe('Desk speakers');
  });

  it('says that the speakers were disconnected, with the output now in use selected', () => {
    const moved = 'Your speakers were disconnected; sound now plays on Desk speakers.';
    const { voice, redraw } = panel(playing({ output: { id: 'out-2', label: 'Headset' }, outputs: [...outputs, { id: 'out-2', label: 'Headset' }] }), 'c');
    expect(said(voice, moved)).toBe(false);
    redraw(playing({ output: desk, outputNote: moved }));
    expect(said(voice, moved)).toBe(true);
    expect(choice(options(voice)).selectedOptions[0]?.textContent).toBe('Desk speakers');
  });
});

// Issue #661: a volume for each other person, on this page only. A slider
// each under Voice options, labelled by name, 0 to 100% in steps of 5%, and
// none for the viewer; on a chip, the volume while it is not 100%.
describe('the volume of each person', () => {
  const people: ReadonlyMap<number, Person> = new Map([
    [3, { name: 'bob', kind: null }],
    [5, { name: 'carol', kind: null }],
  ]);
  const one = (principal: number) => ({ principal_id: principal, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' });
  const room: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [one(7), one(3), one(5)] }] } };
  const joined = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });
  const options = (voice: HTMLElement) => {
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    return voice.querySelector<HTMLElement>('#voice-options') ?? voice;
  };
  const chip = (voice: HTMLElement, name: string) => within(voice).getByText(name, { selector: '.who' }).closest('li');

  it.each<[string, Partial<VoiceState>]>([
    ['in voice', {}],
    ['in listen only', { listenOnly: true }],
    ['in watch only', { watchOnly: true }],
  ])('lists a slider for each other person by name, and none for You, %s', (_what, patch) => {
    const { voice } = panel(joined(patch), 'c', room, people);
    const opts = options(voice);
    const group = within(opts).getByRole('group', { name: 'Volume of each person' });
    // Each slider's label, in the roster's order.
    expect(within(group).getAllByRole('slider').map((s) => group.querySelector(`label[for="${s.id}"]`)?.textContent)).toEqual(['Volume of bob', 'Volume of carol']);
    expect(within(opts).queryByRole('slider', { name: /You/ })).toBeNull();
    const bob = within(opts).getByRole<HTMLInputElement>('slider', { name: 'Volume of bob' });
    expect([bob.min, bob.max, bob.step, bob.value]).toEqual(['0', '100', '5', '100']);
    expect(bob.getAttribute('aria-valuetext')).toBe('100%');
  });

  it('shows each value as a percentage', () => {
    const { voice } = panel(joined({ volumes: new Map([[3, 0.4]]) }), 'c', room, people);
    const bob = within(options(voice)).getByRole<HTMLInputElement>('slider', { name: 'Volume of bob' });
    expect(bob.value).toBe('40');
    expect(bob.getAttribute('aria-valuetext')).toBe('40%');
    expect(bob.closest('.voice-volume')?.textContent).toBe('Volume of bob40%Mute for me');
  });

  // Issue #3575.
  it('has Mute for me beside each slider, and Unmute for someone muted, saying who', () => {
    const setMuted = vi.fn();
    const { voice } = panel(joined({ volumes: new Map([[5, 0]]) }), 'c', room, people, '', { setMuted });
    const opts = within(options(voice));
    const mute = opts.getByRole('button', { name: 'Mute bob for you' });
    const unmute = opts.getByRole('button', { name: 'Unmute carol' });
    expect([mute.textContent, unmute.textContent]).toEqual(['Mute for me', 'Unmute']);
    fireEvent.click(mute);
    fireEvent.click(unmute);
    expect(setMuted.mock.calls).toEqual([[3, true], [5, false]]);
  });

  it('says that someone is muted because they are blocked, and offers Unmute', () => {
    const blocks: Blocks = { blocked: new Set([5]), list: [], loaded: true, block: () => Promise.resolve(true), unblock: () => Promise.resolve(true), signal: () => undefined };
    render(
      <BlocksProvider value={blocks}>
        <VoicePanel voice={control(joined({ volumes: new Map([[3, 0], [5, 0]]) }), [], room)} viewer={7} people={people} viewed="c" onOpen={() => undefined} />
      </BlocksProvider>,
    );
    const opts = within(options(screen.getByRole('region', { name: 'Voice' })));
    const said = (name: string) => opts.getByRole('button', { name: `Unmute ${name}` }).closest('.voice-volume')?.textContent;
    expect(said('carol')).toContain('You blocked them, so they are muted here.');
    expect(said('bob')).not.toContain('blocked');
  });

  it('says in the notes and beside the volumes that they are not saved', () => {
    const volumesNote = 'Not saved: for this test.';
    const { voice } = panel(joined(), 'c', room, people, '', { volumesNote });
    expect(within(voice).getAllByRole('status').map((s) => s.textContent)).toContain(volumesNote);
    expect(within(options(voice)).getByRole('group', { name: 'Volume of each person' }).textContent).toContain(volumesNote);
  });

  it('moving a slider sets the volume of that person alone', () => {
    const set = vi.fn();
    const { voice } = panel(joined(), 'c', room, people, '', { setVolume: set });
    const opts = options(voice);
    fireEvent.change(within(opts).getByRole('slider', { name: 'Volume of carol' }), { target: { value: '0' } });
    fireEvent.change(within(opts).getByRole('slider', { name: 'Volume of bob' }), { target: { value: '45' } });
    expect(set.mock.calls).toEqual([[5, 0], [3, 0.45]]);
  });

  it('lists nobody while the viewer is alone', () => {
    const alone: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [one(7)] }] } };
    const { voice } = panel(joined(), 'c', alone, people);
    expect(within(options(voice)).queryByRole('group', { name: 'Volume of each person' })).toBeNull();
  });

  it('tags a chip with the volume while it is not 100%, read as " (volume 40%)"', () => {
    const { voice, redraw } = panel(joined({ volumes: new Map([[3, 0.4], [5, 0]]) }), 'c', room, people);
    expect(chip(voice, 'bob')?.textContent).toBe('bob (volume 40%)');
    expect(chip(voice, 'carol')?.textContent).toBe('carol (muted by you)');
    expect(within(chip(voice, 'bob') ?? voice).getByText('volume 40%', { selector: '.tag' })).toBeTruthy();
    expect(chip(voice, 'You')?.querySelector('.tag')).toBeNull();
    redraw(joined());
    expect(chip(voice, 'bob')?.querySelector('.tag')).toBeNull();
  });
});

// Issue #644: joined while the server says voice is down, the strip says the
// call may drop and lists nobody; when it is back the note goes and the
// roster returns. The connection itself is not touched.
describe('the strip while joined and voice is unreachable', () => {
  const one = (principal: number) => ({ principal_id: principal, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z' });
  const rooms = [{ participants: [one(7), one(3)] }];
  const up: Snapshot = { kind: 'presence', presence: { ...presence, rooms } };
  const down: Snapshot = { kind: 'presence', presence: { ...presence, available: false, rooms } };
  const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
  const note = 'Voice server unreachable. You may be cut off.';
  const roster = (voice: HTMLElement) => within(voice).queryByRole('list', { name: / in voice$/ });

  it('shows the note and no roster, then the roster and no note when it is back', () => {
    const state = inVoice('connected', 'c');
    const { voice, redraw, calls } = panel(state, 'c', up, people);
    expect(roster(voice)).not.toBeNull();
    expect(voice.textContent).not.toContain(note);
    redraw(state, down);
    expect(within(voice).getByRole('status').textContent).toBe(note);
    expect(roster(voice)).toBeNull();
    expect(voice.textContent).toContain('Connected');
    redraw(state, up);
    expect(voice.textContent).not.toContain(note);
    expect(roster(voice)).not.toBeNull();
    expect(calls).toEqual([]);
  });

  it('says nothing of it when not joined, where the old line stands', () => {
    const { voice } = panel(initialVoice, 'c', down);
    expect(voice.textContent).not.toContain(note);
    expect(voice.textContent).toContain('Voice is unavailable right now; chat still works.');
  });
});

describe('what the strip reports to the phone layout (issue #929)', () => {
  const mount = (phase: Phase, shown = true) => {
    const report = vi.fn<(phase: Phase) => void>();
    const tree = (current: Phase) => (
      <VoicePhase.Provider value={report}>
        <MicTestShown.Provider value={shown}>
          <VoicePanel voice={control(inVoice(current, 'general'), [], { kind: 'presence', presence })} viewer={7} people={new Map()} viewed="general" onOpen={() => undefined} />
        </MicTestShown.Provider>
      </VoicePhase.Provider>
    );
    const view = render(tree(phase));
    return { report, redraw: (current: Phase) => { view.rerender(tree(current)); }, unmount: view.unmount };
  };

  it('reports each phase through a retry and clears the report on unmount (issue #2704)', () => {
    const { report, redraw, unmount } = mount('connecting');
    for (const phase of ['connected', 'reconnecting', 'unavailable', 'connected', 'stopped'] as const) {
      redraw(phase);
    }
    unmount();
    expect(report.mock.calls.flat()).toEqual(['connecting', 'connected', 'reconnecting', 'unavailable', 'connected', 'stopped', 'idle']);
  });

  it('draws the microphone test only where the layout shows it: the phone layout hides it outside the Voice view, which ends a running test', () => {
    mount('idle', false);
    expect(screen.queryByRole('button', { name: 'Voice options' })).toBeNull();
    expect(screen.queryByRole('button', { name: /test microphone|stop test/i })).toBeNull();
    cleanup();
    mount('idle', true);
    fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
    expect(screen.getByRole('button', { name: 'Test microphone' })).toBeTruthy();
  });
});

// Issue #1028: on a phone under Chat and Channels, in voice, the section is
// one row of four controls: where voice is (a button to the Voice view), Hold
// to talk (or the open microphone's level), Mute and Leave voice. The browser
// can show its focus warning above them. The rest is in the Voice view,
// where the lobby gives no VoiceStrip.
describe('the phone strip under Chat and Channels (issue #1028)', () => {
  // Three in the room, the viewer (7) among them, and member-1 (3) sharing.
  const crowd: Snapshot = {
    kind: 'presence',
    presence: {
      ...presence,
      rooms: [
        {
          participants: [3, 5, 7].map((id) => ({
            principal_id: id,
            can_publish: true,
            transmitting: false,
            joined_at: '2026-10-18T00:00:00Z',
            ...(id === 3 ? { sharing: true, share_started_at: '2026-10-16T00:00:00.000Z', sharing_audio: true } : {}),
          })),
        },
      ],
    },
  };
  const people: ReadonlyMap<number, Person> = new Map([
    [3, { name: 'member-1', kind: null }],
    [5, { name: 'member-2', kind: null }],
  ]);
  const mount = (state: VoiceState, opens: (() => void) | null) => {
    const calls: string[] = [];
    const voice = control(state, calls, crowd);
    const draw = (next: VoiceState) => (
      <VoiceStrip.Provider value={opens}>
        <VoicePanel voice={{ ...voice, state: next }} viewer={7} people={people} viewed="channel-a" onOpen={() => undefined} />
      </VoiceStrip.Provider>
    );
    const { rerender } = render(draw(state));
    const redraw = (next: VoiceState) => {
      rerender(draw(next));
    };
    return { calls, redraw, voice: screen.getByRole('region', { name: 'Voice' }) };
  };
  // What each button is read out as: its aria-label, or its words without
  // the ones hidden from a screen reader (the state button's "Sending", #2691).
  const buttons = (voice: HTMLElement) => Array.from(voice.querySelectorAll('.voice-row button'), (b) => {
    const read = b.cloneNode(true) as HTMLElement;
    read.querySelectorAll('[aria-hidden="true"]').forEach((hidden) => { hidden.remove(); });
    return b.getAttribute('aria-label') ?? read.textContent;
  });
  const stateName: Record<'connecting' | 'connected' | 'reconnecting', string> = {
    connecting: 'Connecting to #channel-a',
    connected: 'In voice in #channel-a',
    reconnecting: 'Reconnecting to #channel-a',
  };

  it.each(['connecting', 'connected', 'reconnecting'] as const)('keeps five controls in one row while %s', (phase) => {
    const { voice } = mount(inVoice(phase, 'channel-a'), () => undefined);
    expect(within(voice).getByRole('button', { name: stateName[phase] })).toBeTruthy();
    expect(buttons(voice)).toEqual([stateName[phase], 'Hold to talk', 'Open mic', 'Mute', 'Leave voice']);
    // No roster, full voice status or share note is drawn; the notes and
    // Voice options are kept, hidden, for the Voice view.
    expect(within(voice).queryByRole('list')).toBeNull();
    expect(within(voice).queryByText('Microphone in use')).toBeNull();
    expect(voice.querySelector('.voice-phase')).toBeNull();
    expect(voice.querySelector('.voice-notes')?.hasAttribute('hidden')).toBe(true);
    expect(voice.querySelector('.voice-options')?.hasAttribute('hidden')).toBe(true);
  });

  // The strip leaves the key off the button even for a mouse (#2691): at
  // 320 px the words are the one visible sign of sending, and need its room.
  it('leaves the talk key off the strip\'s button for a mouse, idle and while sending', () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(pointer: fine)', addEventListener: () => undefined, removeEventListener: () => undefined }));
    try {
      const idle = inVoice('connected', 'channel-a');
      const { voice, redraw } = mount(idle, () => undefined);
      const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
      expect(talk.querySelector('kbd')).toBeNull();
      // The strip says "Talk" under the glyph, as Open mic and Mute say their
      // words (#3124); the name stays "Hold to talk".
      expect(talk.querySelector('.talk-label > span:not([hidden])')?.textContent).toBe('Talk');
      // The strip has no state line: its focus warning is a line above the controls.
      expect(Array.from(voice.querySelector('.voice-bar')?.children ?? [], (el) => el.className).slice(0, 2)).toEqual(['hint talk-focus-warning', 'voice-row']);
      redraw({ ...idle, talking: true, transmitting: true });
      expect(talk.querySelector('kbd')).toBeNull();
      expect(talk.querySelector('.talk-label > span:not([hidden])')?.textContent).toBe('Talking');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('announces waiting and sending in the same live region while the talk button stays pressed', () => {
    const idle = inVoice('connected', 'channel-a');
    const { voice, redraw } = mount(idle, () => undefined);
    const talk = within(voice).getByRole('button', { name: 'Hold to talk' });
    const status = within(voice).getByRole('status');
    expect(status.textContent).toBe('Push to talk: not sending');

    redraw({ ...idle, talking: true });
    expect(within(voice).getByRole('status')).toBe(status);
    expect(status.textContent).toBe('Waiting for the server');
    expect(talk.getAttribute('aria-pressed')).toBe('true');

    redraw({ ...idle, talking: true, transmitting: true });
    expect(within(voice).getByRole('status')).toBe(status);
    expect(status.textContent).toBe('Sending');
    expect(within(voice).getByRole('button', { name: 'Hold to talk', pressed: true })).toBe(talk);

    redraw(idle);
    expect(status.textContent).toBe('Push to talk: not sending');
  });

  // #2691: at 320 px Hold to talk can be only its glyph, so the state button
  // draws "Sending" in the channel's place while it sends, and only then; its
  // name, and so the button a screen reader finds, stays the same.
  it('says Sending on the state button only while Hold to talk sends, under the same name', () => {
    const idle = inVoice('connected', 'channel-a');
    const { voice, redraw } = mount(idle, () => undefined);
    const state = within(voice).getByRole('button', { name: stateName.connected });
    const word = state.querySelector('.voice-open-sending');
    expect(word?.textContent).toBe('Sending');
    expect(word?.getAttribute('aria-hidden')).toBe('true');
    expect(state.classList.contains('talk-sending')).toBe(false);

    redraw({ ...idle, talking: true });
    expect(state.classList.contains('talk-sending')).toBe(false);

    redraw({ ...idle, talking: true, transmitting: true });
    expect(state.classList.contains('talk-sending')).toBe(true);
    expect(within(voice).getByRole('button', { name: stateName.connected })).toBe(state);

    // Muted, a held press sends nothing, and the open microphone has no Hold to talk.
    redraw({ ...idle, talking: true, transmitting: true, muted: true });
    expect(state.classList.contains('talk-sending')).toBe(false);
    redraw({ ...idle, mode: 'open', transmitting: true });
    expect(state.classList.contains('talk-sending')).toBe(false);

    redraw(idle);
    expect(state.classList.contains('talk-sending')).toBe(false);
  });

  it('is the five controls with the open microphone, its level in place of Hold to talk', () => {
    const { voice } = mount({ ...inVoice('connected', 'channel-a'), mode: 'open' }, () => undefined);
    expect(buttons(voice)).toEqual([stateName.connected, 'Open mic', 'Mute', 'Leave voice']);
    const meter = within(voice).getByRole('meter', { name: 'Microphone level' });
    // The words stay, for a screen reader, in their own span, which the strip
    // hides on screen so the meter has the room.
    expect(meter.parentElement?.querySelector('.open-mic-label')?.textContent).toBe('Open microphone');
  });

  // The notes are hidden in the strip, and the open microphone is the default
  // mode: without its own line the strip shows a flat meter and no reason.
  it('says in the strip, in short, that the open microphone has no level meter, and only then', () => {
    const { voice } = mount({ ...inVoice('connected', 'channel-a'), mode: 'open' }, () => undefined);
    expect(voice.querySelector('.strip-note')).toBeNull();
    cleanup();
    const gone = mount({ ...inVoice('connected', 'channel-a'), mode: 'open', meter: false }, () => undefined);
    const note = gone.voice.querySelector('.strip-note');
    expect(note?.textContent).toBe(meterStripNote);
    expect(note?.getAttribute('role')).toBe('status');
    // Not inside the hidden notes.
    expect(note?.closest('.voice-notes')).toBeNull();
    cleanup();
    const ptt = mount({ ...inVoice('connected', 'channel-a'), mode: 'ptt', meter: false }, () => undefined);
    expect(ptt.voice.querySelector('.strip-note')).toBeNull();
  });

  // Issue #2877: the strip hides the notes, so the mute a hidden phone page
  // made says why on a line of its own.
  it('says in the strip why the microphone was muted when the page was hidden, and only then', () => {
    const shown = mount({ ...inVoice('connected', 'channel-a'), mode: 'open', muted: true, mutedOnHide: true }, () => undefined);
    const note = shown.voice.querySelector('.strip-note');
    expect(note?.textContent).toBe(hiddenMuteStripNote);
    expect(note?.getAttribute('role')).toBe('status');
    expect(note?.closest('.voice-notes')).toBeNull();
    cleanup();
    const own = mount({ ...inVoice('connected', 'channel-a'), mode: 'open', muted: true }, () => undefined);
    expect(own.voice.textContent).not.toContain(hiddenMuteStripNote);
    cleanup();
    // Rejoined with no microphone: Unmute to talk would be wrong advice.
    for (const patch of [{ listenOnly: true }, { watchOnly: true }, { viewer: true, watchOnly: true, listenOnly: true }]) {
      const none = mount({ ...inVoice('connected', 'channel-a'), mode: 'open', muted: true, mutedOnHide: true, ...patch }, () => undefined);
      expect(none.voice.textContent, JSON.stringify(patch)).not.toContain(hiddenMuteStripNote);
      cleanup();
    }
  });

  // The strip hides the notes: the button to hear the channel is its own.
  it('shows Tap to hear the channel in the strip while connected or reconnecting with no playback, and only then', () => {
    for (const phase of ['connected', 'reconnecting'] as const) {
      const shown = mount({ ...inVoice(phase, 'channel-a'), playback: false }, () => undefined);
      const button = within(shown.voice).getByRole('button', { name: hearLabel });
      expect(button.closest('.voice-notes')).toBeNull();
      cleanup();
    }
    for (const phase of ['connecting', 'unavailable', 'idle'] as const) {
      const hidden = mount({ ...inVoice(phase, 'channel-a'), playback: false }, () => undefined);
      expect(within(hidden.voice).queryByRole('button', { name: hearLabel })).toBeNull();
      cleanup();
    }
    const playing = mount(inVoice('connected', 'channel-a'), () => undefined);
    expect(within(playing.voice).queryByRole('button', { name: hearLabel })).toBeNull();
  });

  it('opens the Voice view from the state button, and its Leave voice leaves', () => {
    let opened = 0;
    const { voice, calls } = mount(inVoice('connected', 'channel-a'), () => {
      opened++;
    });
    fireEvent.click(within(voice).getByRole('button', { name: stateName.connected }));
    expect(opened).toBe(1);
    fireEvent.click(within(voice).getByRole('button', { name: 'Leave voice' }));
    expect(calls).toEqual(['leave']);
  });

  it('is the whole section in the Voice view: who is in voice, the status, and every control', () => {
    const { voice } = mount(inVoice('connected', 'channel-a'), null);
    expect(within(voice).queryByRole('button', { name: stateName.connected })).toBeNull();
    expect(within(voice).getByRole('list', { name: '3 in voice' })).toBeTruthy();
    expect(voice.querySelector('.voice-phase')?.textContent).toBe('Connected · #channel-a');
    for (const name of ['Hold to talk', 'Open mic', 'Mute', 'Deafen', 'Share screen', 'Watch stream', 'Voice options', 'Leave voice']) {
      expect(within(voice).getByRole('button', { name })).toBeTruthy();
    }
    expect(voice.querySelector('.voice-notes')?.hasAttribute('hidden')).toBe(false);
  });

  it('closes Voice options when the strip hides them, and leaves them closed in the Voice view (issue #2189)', () => {
    const voiceControl = control(inVoice('connected', 'channel-a'), [], crowd);
    const page = (opens: (() => void) | null) => (
      <VoiceStrip.Provider value={opens}>
        <VoicePanel voice={voiceControl} viewer={7} people={people} viewed="channel-a" onOpen={() => undefined} />
      </VoiceStrip.Provider>
    );
    const { rerender } = render(page(null));
    const voice = screen.getByRole('region', { name: 'Voice' });
    const options = () => voice.querySelector('.voice-options')?.hasAttribute('hidden');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    expect(options()).toBe(false);
    rerender(page(() => undefined));
    expect(options()).toBe(true);
    rerender(page(null));
    expect(options()).toBe(true);
  });

  it('is not the strip out of voice: Join voice is the Voice view\'s, and the lobby hides the dock', () => {
    const { voice } = mount(initialVoice, () => undefined);
    expect(within(voice).getByRole('button', { name: 'Join voice in #channel-a' })).toBeTruthy();
    expect(voice.classList.contains('strip')).toBe(false);
  });
});

// Issue #1244: a one-tap switch between the open microphone and push to talk,
// in the desktop voice bar and in the phone strip; Voice options follows it.
describe('the microphone mode toggle (issue #1244)', () => {
  const toggle = (voice: HTMLElement) => within(voice).getByRole('button', { name: 'Open mic' });

  it('is pressed in the open microphone, and one tap goes to push to talk', () => {
    const { voice, client } = panel({ ...inVoice('connected', 'c'), mode: 'open' }, 'c');
    const set = vi.spyOn(client, 'setMode');
    expect(toggle(voice).getAttribute('aria-pressed')).toBe('true');
    fireEvent.click(toggle(voice));
    expect(set).toHaveBeenCalledWith('ptt');
  });

  it('is not pressed in push to talk, and one tap goes to the open microphone', () => {
    const { voice, client } = panel(inVoice('connected', 'c'), 'c');
    const set = vi.spyOn(client, 'setMode');
    expect(toggle(voice).getAttribute('aria-pressed')).toBe('false');
    fireEvent.click(toggle(voice));
    expect(set).toHaveBeenCalledWith('open');
  });

  it('is not offered before joining', () => {
    const { voice } = panel(initialVoice, 'c');
    expect(within(voice).queryByRole('button', { name: 'Open mic' })).toBeNull();
  });

  it.each([
    ['listen only', { listenOnly: true }],
    ['watch only', { watchOnly: true }],
  ])('is disabled while %s, as the radios are', (_what, only) => {
    const { voice } = panel({ ...inVoice('connected', 'c'), ...only }, 'c');
    expect(toggle(voice).hasAttribute('disabled')).toBe(true);
    expect(within(voice).getByRole('radio', { name: 'Push to talk', hidden: true }).closest('fieldset')?.hasAttribute('disabled')).toBe(true);
  });

  it('is enabled otherwise', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    expect(toggle(voice).hasAttribute('disabled')).toBe(false);
  });

  it('is in the phone strip too, and Voice options follows the same state', () => {
    const calls: string[] = [];
    const voice = control({ ...inVoice('connected', 'c'), mode: 'open' }, calls, { kind: 'presence', presence });
    const set = vi.spyOn(voice.client, 'setMode');
    render(
      <VoiceStrip.Provider value={() => undefined}>
        <VoicePanel voice={voice} viewer={7} people={new Map()} viewed="c" onOpen={() => undefined} />
      </VoiceStrip.Provider>,
    );
    const region = screen.getByRole('region', { name: 'Voice' });
    expect(toggle(region).getAttribute('aria-pressed')).toBe('true');
    expect(within(region).getByRole<HTMLInputElement>('radio', { name: 'Open microphone', hidden: true }).checked).toBe(true);
    fireEvent.click(toggle(region));
    expect(set).toHaveBeenCalledWith('ptt');
  });

  it('is followed by the radios: push to talk checks Push to talk', () => {
    const { voice } = panel(inVoice('connected', 'c'), 'c');
    expect(within(voice).getByRole<HTMLInputElement>('radio', { name: 'Push to talk', hidden: true }).checked).toBe(true);
    expect(toggle(voice).getAttribute('aria-pressed')).toBe('false');
  });
});

describe('the compact call workspace (issue #1498)', () => {
  const bob: ReadonlyMap<number, Person> = new Map([[3, { name: 'bob', kind: null }]]);
  const participant = (sharing: boolean) => ({ principal_id: 3, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', sharing, ...(sharing ? { share_started_at: '2026-10-18T00:00:00Z' } : {}) });
  const sharing: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [participant(true)] }] } };
  const notSharing: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [participant(false)] }] } };
  const watching = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), watched: new Set([3]), ...patch });
  const compactPanel = (patch: Partial<VoiceState> = {}) => {
    const mounted = panel(watching(patch), 'elsewhere', sharing, bob);
    fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
    return { ...mounted, call: screen.getByRole('region', { name: 'Video call' }) };
  };

  it('shows every VoiceState status in both the compact header and the strip', () => {
    const t = compactPanel({ cameraTrack: 'captured' });
    const both = (text: string) => {
      expect(t.call.textContent).toContain(text);
      expect(t.voice.querySelector('.voice-bar')?.textContent).toContain(text);
    };
    // The microphone is a tooltip's word, not a chip (issue #2198).
    expect(t.call.textContent).not.toContain('Microphone in use');
    expect(t.voice.querySelector('.voice-bar')?.textContent).not.toContain('Microphone in use');
    both('Camera in use');
    both('Push to talk: not sending');
    both('Waiting for the picture');
    t.redraw(watching({ muted: true, cameraTrack: 'captured' }));
    both('Muted: not sending');
    t.redraw(watching({ muted: true, deafened: true, cameraTrack: 'captured' }));
    both('Deafened (you hear no one, and you are muted).');
    t.redraw(watching({ cameraTrack: 'published' }));
    both('Sending video');
    t.redraw(watching({ phase: 'reconnecting' }));
    both('Reconnecting');
  });

  it('keeps lifecycle and actionable notes while another stream holds the compact stage open', () => {
    const carol = { principal_id: 4, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', sharing: true, share_started_at: '2026-10-18T00:01:00Z' };
    const both: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [participant(true), carol] }] } };
    const carolOnlyShares: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [participant(false), carol] }] } };
    const people: ReadonlyMap<number, Person> = new Map([...bob, [4, { name: 'carol', kind: null }]]);
    const t = panel(watching(), 'elsewhere', both, people);
    fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
    t.redraw(watching({ watched: new Set([4]), focusedShare: 4 }), carolOnlyShares);
    expect(screen.getByRole('region', { name: 'Video call' }).classList.contains('compact')).toBe(true);
    const stopped = within(t.voice).getByText('bob stopped sharing.');
    expect(stopped.getAttribute('role')).toBe('status');
    expect(stopped.classList.contains('voice-supplemental')).toBe(false);
    t.redraw(watching({ watched: new Set([4]), focusedShare: 4, missing: true, camera: { kind: 'off', ended: 'operator' } }), carolOnlyShares);
    expect(within(t.voice).getByText('An operator turned off your camera.').getAttribute('role')).toBe('status');
    expect(within(t.voice).getByText(missingNote).getAttribute('role')).toBe('status');
  });

  it('closes a compact watched share with the same stopped-sharing note', () => {
    const t = compactPanel();
    t.redraw(watching({ watched: new Set() }), notSharing);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(t.voice.textContent).toContain('bob stopped sharing.');
  });

  it.each([
    ['leaving voice', initialVoice, 'Not in voice'],
    ['being kicked', { ...initialVoice, phase: 'stopped', why: 'You were removed from voice' }, 'You were removed from voice'],
  ] as const)('closes the compact stage on %s with the existing strip state', (_what, next, note) => {
    const t = compactPanel();
    t.redraw(next, notSharing);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(t.voice.textContent).toContain(note);
    expect(t.voice.textContent).not.toContain('bob stopped sharing.');
  });

  it('writes no storage on toggling, and a remounted panel starts expanded', () => {
    const first = panel(watching(), 'elsewhere', sharing, bob);
    const set = vi.spyOn(Storage.prototype, 'setItem');
    try {
      fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
      expect(screen.getByRole('region', { name: 'Video call' }).classList.contains('compact')).toBe(true);
      expect(set).not.toHaveBeenCalled();
      first.unmount();
      panel(watching(), 'elsewhere', sharing, bob);
      const remounted = screen.getByRole('region', { name: 'Video call' });
      expect(remounted.classList.contains('compact')).toBe(false);
      expect(within(remounted).getByRole('button', { name: 'Compact', pressed: false })).toBeTruthy();
      expect(set).not.toHaveBeenCalled();
    } finally {
      set.mockRestore();
    }
  });
});

// The share quality chooser beside Share screen (issue #1659).
describe('the share quality menu', () => {
  const joined = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });

  // The menu with a state of its own, as the strip keeps one in the client.
  function Harness({ start }: { readonly start: ShareQuality }) {
    const [quality, setQuality] = useState(start);
    return (
      <>
        <ShareQualityMenu quality={quality} onChoose={setQuality} />
        <output aria-label="chosen">{`${quality.resolution}/${String(quality.frameRate)}`}</output>
      </>
    );
  }
  const chosen = () => screen.getByLabelText('chosen').textContent;
  const opener = () => screen.getByRole('button', { name: 'Share quality' });
  const key = (el: HTMLElement, k: string) => { fireEvent.keyDown(el, { key: k }); };

  it('sits beside Share screen as a menu button, and Share screen alone still shares at once', () => {
    const { voice } = panel(joined(), 'c');
    const split = voice.querySelector('.share-split');
    expect(split).not.toBeNull();
    expect(within(voice).getByRole('button', { name: 'Share screen' })).toBeTruthy();
    const button = within(voice).getByRole('button', { name: 'Share quality' });
    expect(button.getAttribute('aria-haspopup')).toBe('menu');
    expect(button.getAttribute('aria-expanded')).toBe('false');
  });

  it('describes Share screen at Source 60 and shows the caution only in the menu', () => {
    const { voice } = panel(joined({ shareQuality: { resolution: 'source', frameRate: 60 } }), 'c');
    const strip = within(voice);
    expect(opener().getAttribute('aria-expanded')).toBe('false');
    expect(strip.queryByRole('note')).toBeNull();
    const share = strip.getByRole('button', { name: 'Share screen', description: sourceSixtyNote });
    const description = document.getElementById(share.getAttribute('aria-describedby') ?? '');
    expect(description?.hidden).toBe(true);

    fireEvent.click(opener());
    const menu = strip.getByRole('menu', { name: 'Share quality' });
    const note = strip.getByRole('note');
    expect(note.textContent).toBe(sourceSixtyNote);
    expect(menu.contains(note)).toBe(true);
    expect(strip.getByRole('button', { name: 'Share screen', description: sourceSixtyNote })).toBe(share);
  });

  it.each([
    { resolution: '1080p', frameRate: 30 },
    { resolution: 'source', frameRate: 30 },
    { resolution: '720p', frameRate: 60 },
    { resolution: 'auto', frameRate: 30 },
  ] as const)('omits the direct-share caution at $resolution and $frameRate fps', (shareQuality) => {
    const { voice } = panel(joined({ shareQuality }), 'c');
    const strip = within(voice);
    expect(strip.queryByRole('note')).toBeNull();
    expect(strip.getByRole('button', { name: 'Share screen', description: /^$/ })).toBeTruthy();
  });

  it('opens on a click with the current choice checked, and shows each choice with an estimate', () => {
    render(<Harness start={{ resolution: '1080p', frameRate: 30 }} />);
    fireEvent.click(opener());
    expect(opener().getAttribute('aria-expanded')).toBe('true');
    const checked = screen.getAllByRole('menuitemradio', { checked: true }).map((el) => el.textContent);
    expect(checked).toHaveLength(2);
    expect(checked[0]).toContain('1080p');
    expect(checked[1]).toBe('30 fps');
    const names = screen.getAllByRole('menuitemradio').map((el) => el.textContent);
    expect(names.slice(0, 4).map((n) => n.split('about')[0])).toEqual(['Auto', '720p', '1080p', 'Source (up to 4K)']);
    for (const name of names.slice(0, 4)) expect(name).toMatch(/about \d+ Mbps up \(estimate\)/);
  });

  it('puts a visible label above each group of quality choices', () => {
    render(<Harness start={{ resolution: '1080p', frameRate: 30 }} />);
    fireEvent.click(opener());
    const menu = within(screen.getByRole('menu', { name: 'Share quality' }));
    for (const name of ['Resolution', 'Frame rate']) {
      const group = within(menu.getByRole('group', { name }));
      expect(group.getByText(name)).toBeTruthy();
    }
  });

  it('chooses by a click and stays open for a frame rate; the choice is the one checked', () => {
    render(<Harness start={{ resolution: '1080p', frameRate: 30 }} />);
    fireEvent.click(opener());
    fireEvent.click(screen.getByRole('menuitemradio', { name: /^Source/ }));
    fireEvent.click(screen.getByRole('menuitemradio', { name: '60 fps' }));
    expect(chosen()).toBe('source/60');
    expect(screen.getByRole('menuitemradio', { name: /^Source/ }).getAttribute('aria-checked')).toBe('true');
    expect(screen.getByText(sourceSixtyNote).getAttribute('aria-hidden')).toBeNull();
  });

  it.each([
    { what: 'Source at 30 fps', start: { resolution: 'source', frameRate: 30 }, shown: false },
    { what: 'Source at 60 fps', start: { resolution: 'source', frameRate: 60 }, shown: true },
    { what: '1080p at 60 fps', start: { resolution: '1080p', frameRate: 60 }, shown: false },
  ] as const)('says the 4K60 caution only for $what', ({ start, shown }) => {
    render(<Harness start={start} />);
    fireEvent.click(opener());
    expect(screen.getByText(sourceSixtyNote).hasAttribute('aria-hidden')).toBe(!shown);
  });

  // #2194: the menu never changes size on a choice, so the note slot is always
  // laid out, holds both texts, and announces only the one that applies.
  it.each([
    { what: 'Auto', start: { resolution: 'auto', frameRate: 30 }, live: autoNote, inactive: sourceSixtyNote },
    { what: 'Source at 60 fps', start: { resolution: 'source', frameRate: 60 }, live: sourceSixtyNote, inactive: autoNote },
    { what: '1080p', start: { resolution: '1080p', frameRate: 30 }, live: null, inactive: null },
  ] as const)('in $what the note slot is a status region and only the live paragraph is left out of aria-hidden', ({ start, live, inactive }) => {
    render(<Harness start={start} />);
    fireEvent.click(opener());
    const slot = screen.getByRole('menu', { name: 'Share quality' }).querySelector('.share-chooser-notes');
    if (slot === null) throw new Error('the note slot must be present');
    expect(slot.getAttribute('role')).toBe('status');
    const hidden = Array.from(slot.querySelectorAll('p')).filter((p) => p.getAttribute('aria-hidden') === 'true').map((p) => p.textContent);
    const shown = Array.from(slot.querySelectorAll('p')).filter((p) => !p.hasAttribute('aria-hidden')).map((p) => p.textContent);
    expect(shown).toEqual(live === null ? [] : [live]);
    expect(hidden).toEqual(live === null ? [autoNote, sourceSixtyNote] : [inactive]);
  });

  it('Auto is 30 fps: the frame rates are off and the choice says what Auto does', () => {
    render(<Harness start={{ resolution: '1080p', frameRate: 60 }} />);
    fireEvent.click(opener());
    fireEvent.click(screen.getByRole('menuitemradio', { name: /^Auto/ }));
    expect(chosen()).toBe('auto/30');
    for (const name of ['15 fps', '30 fps', '60 fps']) expect(screen.getByRole('menuitemradio', { name }).hasAttribute('disabled')).toBe(true);
    expect(screen.getByText(/1920 px across/)).toBeTruthy();
  });

  it('works by keyboard: Down opens it at the checked choice, arrows move, Enter chooses, Escape returns focus to the button', async () => {
    render(<Harness start={{ resolution: '1080p', frameRate: 30 }} />);
    opener().focus();
    key(opener(), 'ArrowDown');
    await act(async () => { await Promise.resolve(); });
    expect(opener().getAttribute('aria-expanded')).toBe('true');
    const items = () => screen.getAllByRole('menuitemradio');
    expect(document.activeElement).toBe(items()[2]);
    key(document.activeElement as HTMLElement, 'ArrowDown');
    expect(document.activeElement).toBe(items()[3]);
    // Enter or Space on a focused button is a click, which is what chooses.
    fireEvent.click(document.activeElement as HTMLElement);
    expect(chosen()).toBe('source/30');
    key(document.activeElement as HTMLElement, 'ArrowUp');
    expect(document.activeElement).toBe(items()[2]);
    key(document.activeElement as HTMLElement, 'Home');
    expect(document.activeElement).toBe(items()[0]);
    key(document.activeElement as HTMLElement, 'End');
    expect(document.activeElement).toBe(items()[items().length - 1]);
    key(document.activeElement as HTMLElement, 'Escape');
    expect(opener().getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(opener());
  });

  it('wraps at the ends and skips the frame rates while Auto is chosen', async () => {
    render(<Harness start={{ resolution: 'auto', frameRate: 30 }} />);
    key(opener(), 'ArrowUp');
    await act(async () => { await Promise.resolve(); });
    const items = () => screen.getAllByRole('menuitemradio').filter((el) => !el.hasAttribute('disabled'));
    expect(document.activeElement).toBe(items()[0]);
    key(document.activeElement as HTMLElement, 'ArrowUp');
    expect(document.activeElement).toBe(items()[items().length - 1]);
    expect(items()).toHaveLength(4);
  });

  it('closes on a click outside, without taking focus', () => {
    render(<><Harness start={{ resolution: '1080p', frameRate: 30 }} /><button type="button">elsewhere</button></>);
    fireEvent.click(opener());
    fireEvent.mouseDown(screen.getByRole('button', { name: 'elsewhere' }));
    expect(opener().getAttribute('aria-expanded')).toBe('false');
  });

  it('the Voice options selects offer Auto and the relabelled Source, bound to the same choice', () => {
    const { voice } = panel(joined({ shareQuality: { resolution: 'auto', frameRate: 30 } }), 'c');
    fireEvent.click(within(voice).getByRole('button', { name: 'Voice options' }));
    const resolution = within(voice).getByLabelText<HTMLSelectElement>('Share resolution');
    expect(Array.from(resolution.options).map((o) => [o.value, o.textContent])).toEqual([['auto', 'Auto'], ['720p', '720p'], ['1080p', '1080p'], ['source', 'Source (up to 4K)']]);
    expect(resolution.value).toBe('auto');
    const rate = within(voice).getByLabelText<HTMLSelectElement>('Share frame rate');
    expect(rate.disabled).toBe(true);
    expect(rate.value).toBe('30');
  });

  it('names the notes it shows on the choices they are about', () => {
    render(<Harness start={{ resolution: 'source', frameRate: 30 }} />);
    fireEvent.click(opener());
    const describes = () => screen.getAllByRole('menuitemradio').filter((el) => el.hasAttribute('aria-describedby')).map((el) => `${el.textContent.split('about')[0] ?? ''}>${el.getAttribute('aria-describedby') ?? ''}`);
    expect(describes()).toEqual([]);
    fireEvent.click(screen.getByRole('menuitemradio', { name: '60 fps' }));
    expect(describes()).toEqual(['Source (up to 4K)>share-chooser-caution', '60 fps>share-chooser-caution']);
    expect(document.getElementById('share-chooser-caution')?.textContent).toBe(sourceSixtyNote);
    fireEvent.click(screen.getByRole('menuitemradio', { name: /^Auto/ }));
    expect(describes()).toEqual(['Auto>share-chooser-auto-note']);
    expect(document.getElementById('share-chooser-auto-note')?.textContent).toMatch(/1920 px across/);
  });

  // The sharer's readout of an Auto share is held to what Auto settled to, which
  // the state says: the Asked line and the shortfall reason both stand.
  it.each([
    { name: 'Source', settled: { resolution: 'source', frameRate: 30 }, sample: { width: 1280, height: 720, fps: 10, limitation: 'cpu', captured: { width: 1920, height: 1080 } }, asked: 'Asked source size · 30 fps', reason: 'Limited by CPU' },
    { name: '1080p', settled: { resolution: '1080p', frameRate: 30 }, sample: { width: 1280, height: 720, fps: 30, limitation: 'bandwidth', captured: { width: 2560, height: 1440 } }, asked: 'Asked 1080p · 30 fps', reason: 'Limited by bandwidth' },
  ] as const)('an Auto share settled to $name shows the Asked line and a shortfall reason', async ({ settled, sample, asked, reason }) => {
    vi.useFakeTimers();
    try {
      const { voice, client } = panel(joined({ shareQuality: { resolution: 'auto', frameRate: 30 }, share: { kind: 'sharing', audio: false, settled } }), 'c');
      vi.spyOn(client, 'readShareStats').mockResolvedValue(sample);
      for (let i = 0; i < 9; i++) await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
      expect(within(voice).getByRole('status', { name: 'Share quality' }).textContent).toContain(asked);
      expect(within(voice).getByRole('status', { name: 'Share quality' }).textContent).toContain(reason);
      const cpuWarning = within(voice).queryByText(/Your computer is too busy to send smoothly/);
      expect(cpuWarning !== null).toBe(sample.limitation === 'cpu');
    } finally {
      vi.useRealTimers();
    }
  });

  it('is not offered while sharing, where Stop sharing stands alone', () => {
    const { voice } = panel(joined({ share: { kind: 'sharing', audio: false } }), 'c');
    expect(within(voice).queryByRole('button', { name: 'Share quality' })).toBeNull();
    expect(within(voice).getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
  });
});

// The sharer's preview of their own screen (#2197): the local picture, muted,
// in the same frame as a watched share, which the sharer may hide.
describe('the sharer\'s preview', () => {
  const mine = {
    principal_id: 7,
    can_publish: true,
    transmitting: false,
    joined_at: '2026-10-18T00:00:00Z',
    sharing: true,
    share_started_at: '2026-10-16T00:00:00.000Z',
  };
  const sharing: Snapshot = { kind: 'presence', presence: { ...presence, rooms: [{ participants: [mine] }] } };
  const joined: VoiceState = { ...inVoice('connected', 'c'), share: { kind: 'sharing', audio: false } };
  afterEach(resetSharePreview);

  it('plays the local picture muted and inline, and names it', () => {
    panel(joined, 'c', sharing);
    const own = screen.getByRole('region', { name: 'Your stream' });
    const video = own.querySelector('video');
    expect(video).not.toBeNull();
    expect(video?.muted).toBe(true);
    expect(video?.hasAttribute('playsinline')).toBe(true);
    expect(video?.getAttribute('aria-label')).toBe('Preview of your screen');
    expect(own.querySelector('audio')).toBeNull();
    expect(within(own).getByRole('img', { name: 'sharing their screen' }).textContent).toBe('LIVE');
    expect(within(own).getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
  });

  it('attaches the video to the client, and lets it go when the tile goes', () => {
    const calls: (HTMLVideoElement | null)[] = [];
    const spy = vi.spyOn(VoiceClient.prototype, 'attachShareSelf').mockImplementation((el) => { calls.push(el); });
    try {
      const { unmount } = panel(joined, 'c', sharing);
      const video = screen.getByRole('region', { name: 'Your stream' }).querySelector('video');
      expect(calls).toEqual([video]);
      unmount();
      expect(calls).toEqual([video, null]);
    } finally {
      spy.mockRestore();
    }
  });

  it('is hidden and shown again by its toggle, which the session keeps', () => {
    const calls: (HTMLVideoElement | null)[] = [];
    const spy = vi.spyOn(VoiceClient.prototype, 'attachShareSelf').mockImplementation((el) => { calls.push(el); });
    try {
      const first = panel(joined, 'c', sharing);
      const own = () => screen.getByRole('region', { name: 'Your stream' });
      fireEvent.click(within(own()).getByRole('button', { name: 'Hide preview of your screen' }));
      expect(own().querySelector('video')).toBeNull();
      expect(calls.at(-1)).toBeNull();
      expect(within(own()).getByRole('button', { name: 'Show preview of your screen' }).textContent).toBe('Show preview');
      expect(within(own()).getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
      // Drawn again elsewhere (another layout): still hidden.
      first.unmount();
      panel(joined, 'c', sharing);
      expect(own().querySelector('video')).toBeNull();
      fireEvent.click(within(own()).getByRole('button', { name: 'Show preview of your screen' }));
      const video = own().querySelector('video');
      expect(video).not.toBeNull();
      expect(calls.at(-1)).toBe(video);
      expect(within(own()).getByRole('button', { name: 'Hide preview of your screen' }).textContent).toBe('Hide preview');
    } finally {
      spy.mockRestore();
    }
  });

  it('keeps the hide choice in this browser, so a reload and the next share start hidden (#2864)', () => {
    const first = panel(joined, 'c', sharing);
    fireEvent.click(screen.getByRole('button', { name: 'Hide preview of your screen' }));
    expect(window.localStorage.getItem('conch.web.voice.share-preview-hidden.v1')).toBe('on');
    first.unmount();
    reloadSharePreview();
    panel(joined, 'c', sharing);
    const own = screen.getByRole('region', { name: 'Your stream' });
    expect(own.querySelector('video')).toBeNull();
    fireEvent.click(within(own).getByRole('button', { name: 'Show preview of your screen' }));
    expect(window.localStorage.getItem('conch.web.voice.share-preview-hidden.v1')).toBe('off');
    expect(own.querySelector('video')).not.toBeNull();
  });

  // The rate itself is selfPreview.test.ts's (#2878).
  it('is drawn only while the page is shown, and nothing is left when it is hidden or goes (#2878)', () => {
    vi.useFakeTimers();
    let page: DocumentVisibilityState = 'visible';
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => page });
    const turn = (to: DocumentVisibilityState) => {
      page = to;
      act(() => { document.dispatchEvent(new Event('visibilitychange')); });
    };
    const waiting = new Set<number>();
    let id = 0;
    const video = HTMLVideoElement.prototype;
    video.requestVideoFrameCallback = () => { waiting.add(++id); return id; };
    video.cancelVideoFrameCallback = (handle) => { waiting.delete(handle); };
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue();
    const pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockReturnValue();
    try {
      const { unmount } = render(<SelfShareView client={{ attachShareSelf: () => undefined, stopShare: () => undefined, shareSurface: () => null }} />);
      expect(waiting.size, 'shown: a picture is awaited').toBe(1);
      const asked = play.mock.calls.length;
      turn('hidden');
      expect(waiting.size, 'the page is hidden').toBe(0);
      expect(pause).toHaveBeenCalled();
      vi.advanceTimersByTime(10_000);
      expect(play).toHaveBeenCalledTimes(asked);
      turn('visible');
      expect(waiting.size, 'the page is back').toBe(1);
      fireEvent.click(screen.getByRole('button', { name: 'Hide preview of your screen' }));
      expect(waiting.size, 'the preview is hidden').toBe(0);
      fireEvent.click(screen.getByRole('button', { name: 'Show preview of your screen' }));
      expect(waiting.size, 'and shown again').toBe(1);
      unmount();
      const last = play.mock.calls.length;
      vi.advanceTimersByTime(10_000);
      expect(waiting.size, 'the tile is gone').toBe(0);
      expect(play).toHaveBeenCalledTimes(last);
    } finally {
      play.mockRestore();
      pause.mockRestore();
      Reflect.deleteProperty(video, 'requestVideoFrameCallback');
      Reflect.deleteProperty(video, 'cancelVideoFrameCallback');
      Reflect.deleteProperty(document, 'visibilityState');
      vi.useRealTimers();
    }
  });

  it('goes, and lets the capture go, when the share stops (#2864)', () => {
    const calls: (HTMLVideoElement | null)[] = [];
    const spy = vi.spyOn(VoiceClient.prototype, 'attachShareSelf').mockImplementation((el) => { calls.push(el); });
    try {
      const { redraw } = panel(joined, 'c', sharing);
      expect(screen.getByRole('region', { name: 'Your stream' })).toBeTruthy();
      redraw({ ...joined, share: { kind: 'idle', ended: 'self' } }, { kind: 'presence', presence: { ...presence, rooms: [{ participants: [{ ...mine, sharing: false }] }] } });
      expect(screen.queryByRole('region', { name: 'Your stream' })).toBeNull();
      expect(screen.queryByLabelText('Preview of your screen')).toBeNull();
      expect(calls.at(-1)).toBeNull();
    } finally {
      spy.mockRestore();
    }
  });

  it('keeps the toggle\'s name in the compact strip, where it is an icon with the words as its title', () => {
    const { client } = panel(joined, 'c', sharing);
    cleanup();
    render(<SelfShareView client={client} compact />);
    const toggle = screen.getByRole('button', { name: 'Hide preview of your screen' });
    expect(toggle.classList.contains('icon')).toBe(true);
    expect(toggle.getAttribute('title')).toBe('Hide preview');
    expect(screen.getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
  });

  it.each([
    { surface: 'monitor', words: 'You · LIVE · your entire screen · 1080p' },
    { surface: 'window', words: 'You · LIVE · a window · 1080p' },
    { surface: 'browser', words: 'You · LIVE · a tab · 1080p' },
    { surface: null, words: 'You · LIVE · 1080p' },
  ] as const)('names a $surface capture in the title', ({ surface, words }) => {
    const { client } = panel(joined, 'c', sharing);
    cleanup();
    vi.spyOn(client, 'shareSurface').mockReturnValue(surface);
    render(<SelfShareView client={client} quality="1080p" />);
    expect(screen.getByRole('region', { name: 'Your stream' }).querySelector('.share-title')?.textContent).toBe(words);
  });

  it('draws a different icon for hiding and for showing', () => {
    panel(joined, 'c', sharing);
    const icon = () => screen.getByRole('button', { name: /preview of your screen$/ }).querySelector('svg')?.innerHTML;
    const title = screen.getByRole('region', { name: 'Your stream' }).querySelector('.share-title svg')?.innerHTML;
    const hide = icon();
    fireEvent.click(screen.getByRole('button', { name: 'Hide preview of your screen' }));
    const show = icon();
    expect(hide).not.toBe(show);
    expect(hide).not.toBe(title);
    expect(show).not.toBe(title);
  });

  it('has none of a watched share\'s controls', () => {
    panel(joined, 'c', sharing);
    const own = screen.getByRole('region', { name: 'Your stream' });
    for (const name of [/mute/i, /volume/i, /full screen/i, /pop out/i, /tap to play/i]) {
      expect(within(own).queryByRole('button', { name })).toBeNull();
    }
    expect(within(own).queryByRole('slider')).toBeNull();
    expect(own.classList.contains('idle')).toBe(false);
  });
});

// Issue #3245 (Permissions V2 B4): every place voice draws someone marks an
// agent, from the member record's kind, and the mark says what the agent
// receives.
describe('the agent mark in voice', () => {
  const tip = 'This agent can hear and see this room, including screen shares';
  const one = (id: number, sharing = false) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', ...(sharing ? { sharing: true, share_started_at: '2026-10-18T00:00:00Z' } : {}) });
  const room = (sharing: boolean): Snapshot => ({ kind: 'presence', presence: { ...presence, rooms: [{ participants: [one(7), one(3, sharing), one(4, sharing)] }] } });
  const people: ReadonlyMap<number, Person> = new Map([[3, { name: 'bot', kind: 'agent' }], [4, { name: 'bob', kind: 'human' }]]);
  const joined = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...inVoice('connected', 'c'), ...patch });

  // The mark, and what it says to a pointer, a key, a tap and a screen reader.
  function expectMark(within_: HTMLElement) {
    const button = within(within_).getByRole('button', { name: /^\[\s*Agent\s*\]$/ });
    expect(within_.querySelectorAll('.identity-agent')).toHaveLength(1);
    expect(button.getAttribute('title')).toBe(tip);
    const words = document.getElementById(button.getAttribute('aria-describedby') ?? '');
    expect(words?.textContent).toBe(tip);
    expect(words?.getAttribute('popover')).toBe('auto');
    expect(button.getAttribute('popovertarget')).toBe(words?.id);
    expect(button.getAttribute('style')).toBeNull();
  }
  const noMark = (within_: HTMLElement) => { expect(within_.querySelector('.identity-agent, .agent-voice-mark')).toBeNull(); };
  const chip = (name: string) => within(screen.getByRole('list', { name: '3 in voice' })).getByText(name).closest('li') as HTMLElement;
  const camera = (name: string) => within(screen.getByRole('region', { name: 'Video call' })).getByText(name, { selector: '.call-person-name' }).closest('figure') as HTMLElement;
  const stream = (name: string) => screen.getByRole('region', { name: `${name}'s stream` });

  it.each([
    { tile: 'occupant', state: joined(), sharing: false, find: chip },
    { tile: 'camera', state: joined({ viewing: true }), sharing: false, find: camera },
    { tile: 'sharer, not watched', state: joined(), sharing: true, find: stream },
    { tile: 'sharer in the roster', state: joined(), sharing: true, find: (name: string) => within(screen.getByRole('list', { name: '3 in voice' })).getByRole('listitem', { name: `${name}, sharing their screen` }) },
  ])('marks an agent and not a person: $tile', ({ state, sharing, find }) => {
    panel(state, 'c', room(sharing), people);
    expectMark(find('bot'));
    noMark(find('bob'));
  });

  it.each([
    { tile: 'a watched stream', patch: {}, id: 3, marked: true },
    { tile: 'a watched stream', patch: {}, id: 4, marked: false },
    { tile: 'a watched stream in a compact tile', patch: { share: { kind: 'sharing' as const, audio: false } }, id: 3, marked: true },
  ])('marks $tile of $id: $marked', ({ patch, id, marked }) => {
    panel(joined({ watched: new Set([id]), ...patch }), 'c', room(true), people);
    if ('share' in patch) fireEvent.click(screen.getByRole('button', { name: 'Compact' }));
    const tile = screen.getByRole('region', { name: 'Shared screen' });
    if (marked) expectMark(tile);
    else noMark(tile);
  });

  it('keeps the mark on a watched stream held through a reconnect', () => {
    const { redraw } = panel(joined({ watched: new Set([3]) }), 'c', room(true), people);
    redraw(joined({ watched: new Set([3]) }), room(false));
    expectMark(screen.getByRole('region', { name: 'Shared screen' }));
  });

  it('says agent in the phone switcher between streams', () => {
    const width = vi.spyOn(window, 'innerWidth', 'get').mockReturnValue(390);
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: !query.includes('pointer: fine'), media: query, addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined }));
    try {
      panel(joined({ watched: new Set([3]), focusedShare: 3 }), 'c', room(true), people);
      const options = within(screen.getByRole('combobox')).getAllByRole('option').map((o) => o.textContent);
      expect(options).toEqual(['bot [agent]', 'bob']);
    } finally {
      vi.unstubAllGlobals();
      width.mockRestore();
    }
  });

  it('keeps Enter and Space on the mark from the talk key', () => {
    const heard: string[] = [];
    const listen = (event: KeyboardEvent) => { heard.push(event.key); };
    window.addEventListener('keydown', listen);
    try {
      panel(joined(), 'c', room(false), people);
      const button = within(chip('bot')).getByRole('button', { name: /^\[\s*Agent\s*\]$/ });
      for (const key of [' ', 'Enter', 'a']) fireEvent.keyDown(button, { key });
      expect(heard).toEqual(['a']);
    } finally {
      window.removeEventListener('keydown', listen);
    }
  });

  it('marks an agent occupant in the channel list, outside the row button', () => {
    const channels = [{ id: 1, name: 'c', created_at: '2026-10-18T00:00:00Z' }];
    const voiceNames = Object.assign(new Map([[3, 'bot'], [4, 'bob']]), { agents: new Set([3]) });
    render(<ChannelList channels={channels} selected="c" unread={new Map()} occupancy={new Map([[1, { count: 2, people: [3, 4] }]])} voiceNames={voiceNames} viewer={7} onOpen={() => undefined} />);
    const rows = within(screen.getByRole('list', { name: 'In voice in #c' }));
    const row = (name: string) => rows.getByText(name).closest('li') as HTMLElement;
    expectMark(row('bot'));
    expect(row('bot').querySelector('button button')).toBeNull();
    noMark(row('bob'));
  });
});
