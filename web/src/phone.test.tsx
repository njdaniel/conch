// The phone layout (issue #929): below 700 px the lobby has a bottom navigation
// of Chat, Channels and Voice, and draws one view at a time. Every view stays
// mounted, so a switch can neither join nor leave voice, lose a draft, nor
// mount the conversation or the voice section a second time.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useContext, useEffect, useState, type ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { headingId } from './Conversation';
import { InvitePanel } from './InvitePanel';
import { Lobby } from './Lobby';
import { LeaveDrawer } from './pageModal';
import { MicTestShown, nativePhoneVoiceLabel, ShowChat, useAppHeight, VoicePhase, VoiceStrip } from './phone';
import type { NativeVoiceHelper } from './platform/desktop/bridge';
import type { ChannelV0 } from './schema/channel';
import type { ChannelsState } from './state/channels';
import { Options, useOptionsDisclosure } from './voice/VoicePanel';
import type { Phase } from './voice/connection';

const events: string[] = [];

function Probe({ name }: { readonly name: string }) {
  useEffect(() => {
    events.push(`mount ${name}`);
    return () => {
      events.push(`unmount ${name}`);
    };
  }, [name]);
  return <p>{name}</p>;
}

// The conversation: a heading focus can go to, and a draft box that keeps what
// is typed in its own state, as the composer does for the page.
function Conversation() {
  const [draft, setDraft] = useState('');
  return (
    <>
      <Probe name="conversation" />
      <h2 id={headingId} tabIndex={-1}>
        general
      </h2>
      <textarea aria-label="Message #general" value={draft} onChange={(e) => { setDraft(e.target.value); }} />
    </>
  );
}

// Voice stands for the voice section: it reports whether it is in voice, and
// has a button that would join, to see that no view change presses it.
function Voice({ phase, joined }: { readonly phase: Phase; readonly joined: () => void }) {
  const report = useContext(VoicePhase);
  const micTest = useContext(MicTestShown);
  const strip = useContext(VoiceStrip);
  useEffect(() => {
    report(phase);
  }, [phase, report]);
  return (
    <section aria-label="Voice">
      <Probe name="voice" />
      {micTest ? <p>microphone test offered</p> : null}
      {/* The strip's state button, while the lobby says this is the strip. */}
      {strip === null ? null : (
        <button type="button" onClick={strip}>
          In voice in #general
        </button>
      )}
      <button type="button" onClick={joined}>
        Join voice
      </button>
    </section>
  );
}

const channel = (id: number, name: string): ChannelV0 => ({ id, name, created_at: '2026-10-18T00:00:00.000Z' });
const loaded: ChannelsState = { channels: [channel(1, 'general'), channel(2, 'game-night')], loaded: true, selected: 'general' };

// A window that is a phone or not, and can change.
function windowOf(phone: boolean): { readonly turn: (toPhone: boolean) => void } {
  const queries = new Set<{ readonly text: string; matches: boolean; readonly listeners: Set<() => void> }>();
  const matchesNow = { phone };
  vi.stubGlobal(
    'matchMedia',
    vi.fn((text: string) => {
      const query = { text, matches: text.includes('max-width: 699px') ? matchesNow.phone : false, listeners: new Set<() => void>() };
      queries.add(query);
      return {
        get matches() {
          return query.matches;
        },
        addEventListener: (_type: string, listener: () => void) => query.listeners.add(listener),
        removeEventListener: (_type: string, listener: () => void) => query.listeners.delete(listener),
      };
    }),
  );
  return {
    turn(toPhone) {
      matchesNow.phone = toPhone;
      act(() => {
        for (const query of queries) {
          if (!query.text.includes('max-width: 699px')) continue;
          query.matches = toPhone;
          for (const listener of query.listeners) listener();
        }
      });
    },
  };
}

function lobby({
  origin = 'http://127.0.0.1:8080',
  channels = loaded,
  live = false,
  onOpen = () => undefined,
  joined = () => undefined,
  firstRun,
  newChannel,
  panel = <p>Nobody</p>,
  voice = <Voice phase={live ? 'connected' : 'idle'} joined={joined} />,
}: { origin?: string; panel?: ReactNode; channels?: ChannelsState; live?: boolean; onOpen?: (name: string) => void; joined?: () => void; firstRun?: ReactNode; newChannel?: ReactNode; voice?: ReactNode } = {}) {
  const page = (voice: ReactNode, shown: ChannelsState = channels, arrivals = 0) => (
    <Lobby
      origin={origin}
      name="ada"
      me={2}
      channels={shown}
      unread={new Map()}
      connection="connected"
      conversation={firstRun === undefined ? <Conversation /> : null}
      firstRun={firstRun}
      newChannel={newChannel}
      panel={panel}
      voice={voice}
      invites={null}
      onOpen={onOpen}
      arrivals={arrivals}
      onRetry={() => undefined}
      onSignOut={() => undefined}
      onSignOutEverywhere={() => undefined}
      signOutProblem={null}
    />
  );
  const view = render(page(voice));
  const setPhase = (phase: Phase) => {
    view.rerender(page(<Voice phase={phase} joined={joined} />));
  };
  return {
    ...view,
    setLive: (next: boolean) => { setPhase(next ? 'connected' : 'idle'); },
    setPhase,
    setChannels: (next: ChannelsState) => {
      view.rerender(page(voice, next));
    },
    arrive: (count: number) => {
      view.rerender(page(voice, channels, count));
    },
  };
}

const nav = () => screen.getByRole('navigation', { name: 'Main navigation' });
const tab = (name: string) => within(nav()).getByRole('button', { name });
const root = (container: HTMLElement) => container.querySelector('.lobby');

beforeEach(() => {
  events.length = 0;
  vi.stubGlobal(
    'fetch',
    vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))),
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the bottom navigation', () => {
  it.each(['Channels', 'Voice'])('a link or a notification shows Chat from %s once (issue #3945)', (from) => {
    windowOf(true);
    const { arrive } = lobby();
    fireEvent.click(tab(from));
    arrive(1);
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    // The next choice of a view is the reader's own.
    fireEvent.click(tab(from));
    arrive(1);
    expect(tab(from).getAttribute('aria-current')).toBe('page');
    arrive(2);
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
  });

  it('a link followed while the phone is on its side shows Chat when it is upright again (issue #3945)', () => {
    const { turn } = windowOf(true);
    const { arrive } = lobby();
    fireEvent.click(tab('Channels'));
    turn(false);
    arrive(1);
    turn(true);
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    // Turning it once more does not move the focus to the heading again.
    const heading = document.activeElement;
    expect(heading?.tagName).toMatch(/^H[1-6]$/);
    tab('Channels').focus();
    turn(false);
    turn(true);
    expect(document.activeElement).not.toBe(heading);
  });

  it('omits the navigation and phone layout at 700 px and wider', () => {
    windowOf(false);
    const { container } = lobby();
    expect(screen.queryByRole('navigation', { name: 'Main navigation' })).toBeNull();
    expect(root(container)?.classList.contains('phone')).toBe(false);
  });

  it('is three labelled buttons below 700 px, the current view marked with aria-current', () => {
    windowOf(true);
    const { container } = lobby();
    expect(within(nav()).getAllByRole('button').map((b) => b.textContent)).toEqual(['Chat', 'Channels', 'Voice']);
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    expect(tab('Channels').getAttribute('aria-current')).toBeNull();
    expect(root(container)?.classList.contains('view-chat')).toBe(true);

    fireEvent.click(tab('Voice'));
    expect(tab('Voice').getAttribute('aria-current')).toBe('page');
    expect(tab('Chat').getAttribute('aria-current')).toBeNull();
    expect(root(container)?.classList.contains('view-voice')).toBe(true);

    fireEvent.click(tab('Channels'));
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
    expect(root(container)?.classList.contains('view-channels')).toBe(true);
  });

  it('opens on Channels while the channels are loading, or none is open, and on Chat once one is', () => {
    windowOf(true);
    const loading = lobby({ channels: { channels: [], loaded: false, selected: null } });
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
    loading.unmount();
    lobby({ channels: { channels: [], loaded: true, selected: null } });
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
    cleanup();
    lobby();
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
  });
});

// Issue #991: the directory's Join opens a channel itself, and on a phone that
// returns to Chat with focus on the heading, as choosing a row does.
describe('opening a channel from the channels column (issue #991)', () => {
  function Opener() {
    const showChat = useContext(ShowChat);
    return (
      <button type="button" onClick={showChat}>
        Join ideas
      </button>
    );
  }

  it('returns a phone to Chat with focus on the heading', () => {
    windowOf(true);
    lobby({ newChannel: <Opener /> });
    fireEvent.click(tab('Channels'));
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
    fireEvent.click(screen.getByRole('button', { name: 'Join ideas' }));
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    expect(document.activeElement?.id).toBe(headingId);
  });

  // Issue #2196: an action in the Members drawer that shows something in the
  // centre takes a phone to Chat, where the centre is drawn.
  it.each(['Voice', 'Channels'])('takes a phone from %s to Chat when the Members drawer shows something in the centre', (from) => {
    windowOf(true);
    function Action() {
      const leave = useContext(LeaveDrawer);
      return <button type="button" onClick={leave}>Open run</button>;
    }
    lobby({ panel: <Action /> });
    fireEvent.click(tab(from));
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(tab(from).getAttribute('aria-current')).toBe('page');
    fireEvent.click(screen.getByRole('button', { name: 'Open run' }));
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
  });

  it('does nothing where the conversation is already beside the list', () => {
    windowOf(false);
    lobby({ newChannel: <Opener /> });
    const before = document.activeElement;
    fireEvent.click(screen.getByRole('button', { name: 'Join ideas' }));
    expect(screen.queryByRole('navigation', { name: 'Main navigation' })).toBeNull();
    expect(document.activeElement).toBe(before);
  });
});

describe('the first-run panel (issue #1032)', () => {
  const none: ChannelsState = { channels: [], loaded: true, selected: null };
  const panel = <h2 id={headingId} tabIndex={-1}>Welcome</h2>;

  it('is drawn in the Channels view on a phone, where the centre is not shown, and once', () => {
    windowOf(true);
    lobby({ channels: none, firstRun: panel });
    expect(screen.getAllByRole('heading', { name: 'Welcome' })).toHaveLength(1);
    const channels = screen.getByRole('navigation', { name: 'Channels' });
    expect(within(channels).getByRole('heading', { name: 'Welcome' })).toBeTruthy();
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
  });

  it('stands where the conversation would on a wide window, and once', () => {
    windowOf(false);
    lobby({ channels: none, firstRun: panel });
    expect(screen.getAllByRole('heading', { name: 'Welcome' })).toHaveLength(1);
    expect(within(screen.getByRole('region', { name: 'Conversation' })).getByRole('heading', { name: 'Welcome' })).toBeTruthy();
  });
});

describe('switching views', () => {
  function VoiceOptions() {
    const strip = useContext(VoiceStrip) !== null;
    const { options, button, panel, onClose, onShrink, sheet, onSheet } = useOptionsDisclosure({ hidden: strip });
    return (
      <section aria-label="Voice">
        {!strip && <button type="button" {...button}>Voice options</button>}
        <Options panel={panel} onClose={onClose} onShrink={onShrink} sheet={sheet} onSheet={onSheet} open={options && !strip}>
          <p>Voice preferences</p>
        </Options>
      </section>
    );
  }

  function openVoiceSheet(options: Parameters<typeof lobby>[0] = {}) {
    windowOf(true);
    const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(520);
    try {
      lobby({ ...options, voice: <VoiceOptions /> });
      fireEvent.click(tab('Voice'));
      fireEvent.click(screen.getByRole('button', { name: 'Voice options' }));
      const sheet = screen.getByRole('dialog', { name: 'Voice options' });
      const close = within(sheet).getByRole('button', { name: 'Close' });
      expect(document.activeElement).toBe(close);
      return { sheet, close };
    } finally {
      height.mockRestore();
    }
  }

  it.each(['Chat', 'Channels'])('focuses %s when Safari clicks it from an open Voice options sheet', (view) => {
    const { sheet, close } = openVoiceSheet();
    const destination = tab(view);
    const label = within(destination).getByText(view);
    // Safari blurs the previous control without focusing the clicked button.
    act(() => {
      if (fireEvent.mouseDown(label)) close.blur();
    });
    expect(document.activeElement).toBe(document.body);
    fireEvent.click(label, { detail: 1 });
    expect(destination.getAttribute('aria-current')).toBe('page');
    expect(sheet.hasAttribute('hidden')).toBe(true);
    expect(document.activeElement).toBe(destination);
  });

  it('leaves focus on a navigation control that stays visible when the sheet closes', () => {
    const { sheet } = openVoiceSheet();
    const voice = tab('Voice');
    voice.focus();
    fireEvent.click(tab('Chat'), { detail: 1 });
    expect(sheet.hasAttribute('hidden')).toBe(true);
    expect(document.activeElement).toBe(voice);
  });

  it('focuses main when a switch from the sheet has no navigation button or Chat heading', () => {
    function OpenChat() {
      const showChat = useContext(ShowChat);
      return <button type="button" onClick={showChat}>Show chat</button>;
    }
    const { sheet } = openVoiceSheet({ firstRun: <p>Welcome</p>, newChannel: <OpenChat /> });
    // A programmatic activation never gives the button focus.
    act(() => { screen.getByText('Show chat').click(); });
    expect(sheet.hasAttribute('hidden')).toBe(true);
    expect(document.activeElement).toBe(screen.getByRole('main'));
  });

  it('mounts the conversation and the voice section once and never again, through every view and a rotation', () => {
    const phone = windowOf(true);
    lobby();
    expect(events).toEqual(['mount conversation', 'mount voice']);
    for (const name of ['Channels', 'Voice', 'Chat', 'Voice', 'Channels', 'Chat']) fireEvent.click(tab(name));
    phone.turn(false);
    expect(screen.queryByRole('navigation', { name: 'Main navigation' })).toBeNull();
    phone.turn(true);
    for (const name of ['Voice', 'Chat']) fireEvent.click(tab(name));
    expect(events).toEqual(['mount conversation', 'mount voice']);
  });

  it('keeps the draft where it was, in the same box', () => {
    windowOf(true);
    lobby();
    const box = screen.getByLabelText('Message #general');
    fireEvent.change(box, { target: { value: 'half a thought' } });
    for (const name of ['Channels', 'Voice', 'Chat']) fireEvent.click(tab(name));
    expect(screen.getByLabelText('Message #general')).toBe(box);
    expect((box as HTMLTextAreaElement).value).toBe('half a thought');
  });

  it('presses nothing in the voice section and opens no channel', () => {
    windowOf(true);
    const joined = vi.fn();
    const onOpen = vi.fn();
    lobby({ joined, onOpen });
    for (const name of ['Channels', 'Voice', 'Chat', 'Voice']) fireEvent.click(tab(name));
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(joined).not.toHaveBeenCalled();
    expect(onOpen).not.toHaveBeenCalled();
  });
});

describe('choosing a channel in Channels', () => {
  it('opens that channel, returns to Chat and puts focus on the conversation heading', () => {
    windowOf(true);
    const onOpen = vi.fn();
    lobby({ onOpen });
    fireEvent.click(tab('Channels'));
    const list = screen.getByRole('navigation', { name: 'Channels' });
    fireEvent.click(within(list).getByRole('button', { name: 'game-night' }));
    expect(onOpen).toHaveBeenCalledExactlyOnceWith('game-night');
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    expect(document.activeElement).toBe(document.getElementById(headingId));
  });

  it('does not change the view on a wide window', () => {
    windowOf(false);
    const onOpen = vi.fn();
    lobby({ onOpen });
    const button = within(screen.getByRole('navigation', { name: 'Channels' })).getByRole('button', { name: 'game-night' });
    button.focus();
    fireEvent.click(button);
    expect(onOpen).toHaveBeenCalledWith('game-night');
    // Focus stays where the tap left it: only a phone moves it.
    expect(document.activeElement).toBe(button);
  });
});

describe('being in voice', () => {
  it('marks the Voice button and the lobby while in voice, and says so in words', () => {
    windowOf(true);
    const { container, setLive } = lobby();
    expect(root(container)?.classList.contains('in-voice')).toBe(false);
    expect(tab('Voice').getAttribute('aria-describedby')).toBeNull();
    // The name is the word alone, in voice or not.
    setLive(true);
    expect(root(container)?.classList.contains('in-voice')).toBe(true);
    expect(tab('Voice').textContent).toBe('Voice');
    const described = tab('Voice').getAttribute('aria-describedby');
    expect(document.getElementById(described ?? '')?.textContent).toBe('You are in voice');
    expect(screen.getByRole('button', { name: 'Voice' })).toBe(tab('Voice'));
    setLive(false);
    expect(root(container)?.classList.contains('in-voice')).toBe(false);
  });
});

describe('focus when the strip goes (leaving voice under Chat or Channels)', () => {
  it('goes to the Voice button when focus was in the strip that is no longer drawn', () => {
    windowOf(true);
    const { setLive } = lobby({ live: true });
    const join = screen.getByRole('button', { name: 'Join voice' });
    join.focus();
    expect(document.activeElement).toBe(join);
    setLive(false);
    expect(document.activeElement).toBe(tab('Voice'));
  });

  it('goes to the Voice button when it was lost to the page body', () => {
    windowOf(true);
    const { setLive } = lobby({ live: true });
    (document.activeElement as HTMLElement | null)?.blur();
    setLive(false);
    expect(document.activeElement).toBe(tab('Voice'));
  });

  it('leaves focus alone elsewhere: in the conversation, in the Voice view, or on a wide window', () => {
    windowOf(true);
    const first = lobby({ live: true });
    const box = screen.getByLabelText('Message #general');
    box.focus();
    first.setLive(false);
    expect(document.activeElement).toBe(box);
    cleanup();

    const second = lobby({ live: true });
    fireEvent.click(tab('Voice'));
    const join = screen.getByRole('button', { name: 'Join voice' });
    join.focus();
    second.setLive(false);
    expect(document.activeElement).toBe(join);
    cleanup();

    windowOf(false);
    const third = lobby({ live: true });
    const wideJoin = screen.getByRole('button', { name: 'Join voice' });
    wideJoin.focus();
    third.setLive(false);
    expect(document.activeElement).toBe(wideJoin);
  });
});

describe('the strip under Chat and Channels (issue #1028)', () => {
  const stateButton = () => screen.queryByRole('button', { name: 'In voice in #general' });

  it('is the strip under Chat and Channels and the whole section in the Voice view', () => {
    windowOf(true);
    lobby({ live: true });
    expect(stateButton()).not.toBeNull();
    fireEvent.click(tab('Channels'));
    expect(stateButton()).not.toBeNull();
    fireEvent.click(tab('Voice'));
    expect(stateButton()).toBeNull();
    fireEvent.click(tab('Chat'));
    expect(stateButton()).not.toBeNull();
  });

  it('is never the strip on a wide window', () => {
    windowOf(false);
    lobby({ live: true });
    expect(stateButton()).toBeNull();
  });

  it('opens the Voice view from its state button, with focus on the Voice button, and mounts nothing again', () => {
    windowOf(true);
    lobby({ live: true });
    events.length = 0;
    const button = stateButton();
    if (button === null) throw new Error('no state button');
    button.focus();
    fireEvent.click(button);
    expect(tab('Voice').getAttribute('aria-current')).toBe('page');
    expect(document.activeElement).toBe(tab('Voice'));
    expect(events).toEqual([]);
  });
});

describe('the microphone test', () => {
  it('is offered in the Voice view and, on a phone, in no other: leaving it ends a running test', () => {
    windowOf(true);
    lobby();
    expect(screen.queryByText('microphone test offered')).toBeNull();
    fireEvent.click(tab('Voice'));
    expect(screen.getByText('microphone test offered')).toBeTruthy();
    fireEvent.click(tab('Channels'));
    expect(screen.queryByText('microphone test offered')).toBeNull();
    fireEvent.click(tab('Chat'));
    expect(screen.queryByText('microphone test offered')).toBeNull();
  });

  it('is offered on a wide window, where the strip is always drawn', () => {
    windowOf(false);
    lobby();
    expect(screen.getByText('microphone test offered')).toBeTruthy();
  });
});

describe('Chat with nothing open', () => {
  it('falls back to Channels when the open channel goes, and Chat is back when one opens', () => {
    windowOf(true);
    const { setChannels } = lobby();
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
    fireEvent.click(tab('Chat'));
    setChannels({ ...loaded, selected: null });
    expect(tab('Channels').getAttribute('aria-current')).toBe('page');
    expect(tab('Chat').getAttribute('aria-current')).toBeNull();
    setChannels(loaded);
    expect(tab('Chat').getAttribute('aria-current')).toBe('page');
  });
});

describe('the height follows the visual viewport', () => {
  function Height({ on = true }: { readonly on?: boolean }) {
    useAppHeight(on);
    return null;
  }
  // A visual viewport of this height at this pinch-zoom scale.
  function viewport(height: number, scale: number) {
    const listeners = new Set<() => void>();
    const box = { height, scale };
    Object.defineProperty(window, 'visualViewport', {
      configurable: true,
      value: {
        get height() {
          return box.height;
        },
        get scale() {
          return box.scale;
        },
        addEventListener: (_type: string, listener: () => void) => listeners.add(listener),
        removeEventListener: (_type: string, listener: () => void) => listeners.delete(listener),
      },
    });
    return {
      change(next: { height?: number; scale?: number }) {
        box.height = next.height ?? box.height;
        box.scale = next.scale ?? box.scale;
        act(() => {
          for (const listener of listeners) listener();
        });
      },
    };
  }
  const height = () => document.documentElement.style.getPropertyValue('--app-height');
  afterEach(() => {
    Reflect.deleteProperty(window, 'visualViewport');
  });

  it('is the visual viewport as the layout sees it: shorter with the keyboard up', () => {
    const vv = viewport(844, 1);
    render(<Height />);
    expect(height()).toBe('844px');
    vv.change({ height: 480 });
    expect(height()).toBe('480px');
  });

  it('is not made half the screen by pinch zoom: at 2x the visual viewport is half the layout viewport, so its height is scaled back', () => {
    const vv = viewport(422, 2);
    render(<Height />);
    expect(height()).toBe('844px');
    vv.change({ height: 400, scale: 2.5 });
    expect(height()).toBe('1000px');
  });

  it('is not set off a phone layout, and is removed with it', () => {
    viewport(844, 1);
    const view = render(<Height on={false} />);
    expect(height()).toBe('');
    view.rerender(<Height />);
    expect(height()).toBe('844px');
    view.unmount();
    expect(height()).toBe('');
  });
});

// Issues #1030 and #2704: the phone keeps the connection state readable and
// shows the server host and voice state. The Settings button also names the person.
describe('the top bar', () => {
  it('shows the host and current voice state on a phone (issue #2704)', () => {
    windowOf(true);
    const { setPhase } = lobby();
    const status = within(screen.getByRole('status', { name: 'Status' }));
    expect(status.getByText('127.0.0.1:8080')).toBeTruthy();
    expect(status.getByText('Connected')).toBeTruthy();
    expect(status.getByText('Not in voice')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Settings, signed in as ada' })).toBeTruthy();

    for (const [phase, label] of [
      ['connecting', 'Voice connecting'],
      ['connected', 'In voice'],
      ['reconnecting', 'Voice reconnecting'],
      ['unavailable', 'Voice unavailable'],
      ['connected', 'In voice'],
      ['stopped', 'Voice stopped'],
      ['idle', 'Not in voice'],
    ] as const) {
      setPhase(phase);
      expect(status.getByText(label, { exact: true })).toBeTruthy();
      if (phase !== 'connected') expect(status.queryByText('In voice', { exact: true })).toBeNull();
    }
  });

  it('reveals the full address for a long host in phone Settings', () => {
    windowOf(true);
    const host = `${'a'.repeat(63)}.${'b'.repeat(63)}.example:8080`;
    const origin = `https://${host}`;
    lobby({ origin });
    expect(within(screen.getByRole('status', { name: 'Status' })).getByText(host)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Settings, signed in as ada' }));
    expect(within(screen.getByRole('dialog', { name: 'Settings' })).getByText(origin)).toBeTruthy();
  });

  it('uses the native helper’s confirmed phase for the narrow desktop layout', () => {
    const view = { status: 'running', generation: 1, channel: 'general', retryable: false } as const;
    const helper: NativeVoiceHelper = {
      version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready',
    };
    expect(nativePhoneVoiceLabel(view)).toBe('Voice connecting');
    expect(nativePhoneVoiceLabel({ ...view, helper })).toBe('In voice');
    expect(nativePhoneVoiceLabel({ ...view, helper: { ...helper, phase: 'reconnecting' } })).toBe('Voice reconnecting');
    expect(nativePhoneVoiceLabel({ ...view, status: 'stopping' })).toBe('Leaving voice');
  });

  it('off a phone keeps the address and the plain Settings name', () => {
    windowOf(false);
    lobby();
    expect(within(screen.getByRole('status', { name: 'Status' })).getByText('http://127.0.0.1:8080')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Settings' }).getAttribute('aria-label')).toBeNull();
  });
});

// Issue #990: the member-link panel on a phone. The panel is in the top bar,
// outside the three views, so it is reachable from each of them, and its form
// is the whole of what it was.
describe('member links on a phone (issue #990)', () => {
  const who = { id: 2, kind: 'human', name: 'ada', role: 'member', may_invite: true } as const;

  function withPanel() {
    return render(
      <Lobby
        origin="http://127.0.0.1:8080"
        name="ada"
        me={2}
        channels={loaded}
        unread={new Map()}
        connection="connected"
        conversation={<Conversation />}
        panel={<p>Nobody</p>}
        voice={<Voice phase="idle" joined={() => undefined} />}
        invites={<InvitePanel origin="http://127.0.0.1:8080" me={who} onUnauthorized={() => undefined} />}
        onOpen={() => undefined}
        onRetry={() => undefined}
        onSignOut={() => undefined}
        onSignOutEverywhere={() => undefined}
        signOutProblem={null}
      />,
    );
  }

  it.each(['Chat', 'Channels', 'Voice'])('reaches Invite someone from the %s view, and the form with it', (view) => {
    windowOf(true);
    withPanel();
    fireEvent.click(tab(view));
    const panel = screen.getByRole('region', { name: 'Invites' });
    expect(panel.closest('[hidden]')).toBeNull();
    fireEvent.click(within(panel).getByRole('button', { name: 'Invite someone' }));
    expect(within(panel).getByRole('button', { name: 'Make link' }).closest('[hidden]')).toBeNull();
    expect(within(panel).getByRole('combobox')).toBeTruthy();
  });
});
