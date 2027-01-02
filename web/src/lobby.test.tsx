// The lobby's panels and layout (issue #536): Settings and, on a narrow
// window, Members open over the page, take focus, and give it back when
// Escape, their close button or a click outside closes them. Nothing in the
// voice strip or the conversation is mounted again when a panel opens or the
// window changes width: a call or a share there carries on.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useContext, useEffect, useRef, useState, type ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { windowOf } from './fakewindow';
import { Lobby } from './Lobby';
import { platform } from './platform';
import type { NativeVoiceHelper, NativeVoiceView } from './platform/desktop/bridge';
import { DesktopOS } from './platform/os';
import type { NativeVoice } from './platform/types';
import { VoicePhase, VoiceSheet, VoiceWatching } from './phone';
import { LeaveDrawer, usePageModal } from './pageModal';
import { OpenTranslationSettings } from './joiningSettings';
import { TranslationProvider } from './translation/context';
import { rig } from './translation/fakes';
import { TranslationSettings } from './translation/TranslationSettings';
import { initialChannels } from './state/channels';
import type { ConnectionState } from './state/connection';

const events: string[] = [];

// Probe records when it is mounted and unmounted.
function Probe({ name }: { readonly name: string }) {
  useEffect(() => {
    events.push(`mount ${name}`);
    return () => {
      events.push(`unmount ${name}`);
    };
  }, [name]);
  return <p>{name}</p>;
}

function lobby(voice: ReactNode = <Probe name="voice" />, os: string | null = null, overlay?: ReactNode) {
  return render(lobbyTree(voice, os, overlay));
}

function lobbyTree(voice: ReactNode, os: string | null, overlay?: ReactNode, {
  loaded = false,
  connection = 'connected',
  conversation = <Probe name="conversation" />,
  appearance,
}: { loaded?: boolean; connection?: ConnectionState; conversation?: ReactNode; appearance?: ReactNode } = {}) {
  return (
    <DesktopOS.Provider value={os}><Lobby
      overlay={overlay}
      origin="http://127.0.0.1:8080"
      name="ada"
      me={2}
      channels={loaded ? { ...initialChannels, loaded: true } : initialChannels}
      unread={new Map()}
      connection={connection}
      conversation={conversation}
      appearance={appearance}
      panel={<p>Nobody</p>}
      voice={voice}
      invites={null}
      onOpen={() => undefined}
      onRetry={() => undefined}
      onSignOut={() => undefined}
      onSignOutEverywhere={() => undefined}
      signOutProblem={null}
    /></DesktopOS.Provider>
  );
}

beforeEach(() => {
  events.length = 0;
  // The server version is asked for; this test has no server.
  vi.stubGlobal(
    'fetch',
    vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))),
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('Keyboard shortcuts', () => {
  const sheet = () => screen.queryByRole('dialog', { name: 'Keyboard shortcuts' });

  it.each([
    ['Linux x86_64', { ctrlKey: true }, 'Ctrl+/', 'Alt+Shift+Down', 'Ctrl+B'],
    ['MacIntel', { metaKey: true }, '⌘/', '⌥⇧↓', '⌘B'],
  ] as const)('uses the platform bindings on %s and returns focus to the composer', (os, modifier, help, unread, bold) => {
    const platformName = vi.spyOn(navigator, 'platform', 'get').mockReturnValue(os);
    window.sessionStorage.setItem('conch.web.voice.key', 'Mouse4');
    try {
      render(lobbyTree(null, null, undefined, { conversation: <textarea id="composer-text" aria-label="Message" /> }));
      const composer = screen.getByRole('textbox', { name: 'Message' });
      composer.focus();
      fireEvent.keyDown(composer, { key: '/', ...modifier });
      const dialog = within(screen.getByRole('dialog', { name: 'Keyboard shortcuts' }));
      const close = dialog.getByRole('button', { name: 'Close' });
      expect(document.activeElement).toBe(close);
      const keyFor = (group: string, action: string) => within(dialog.getByRole('region', { name: group })).getByText(action).nextElementSibling?.textContent;
      expect(keyFor('Navigation', 'Keyboard shortcuts')).toBe(help);
      expect(keyFor('Navigation', 'Next unread channel')).toBe(unread);
      expect(keyFor('Formatting', 'Bold')).toBe(bold);
      expect(keyFor('Messages', 'Edit your last message (empty composer)')).toBe(os === 'MacIntel' ? '↑' : 'Up');
      expect(keyFor('Voice', 'Hold to talk')).toBe('Mouse 4');
      fireEvent.keyDown(close, { key: 'Escape' });
      expect(sheet()).toBeNull();
      expect(document.activeElement).toBe(composer);
    } finally {
      window.sessionStorage.removeItem('conch.web.voice.key');
      platformName.mockRestore();
    }
  });

  it('leaves other text fields, IME composition and open dialogs alone', () => {
    render(lobbyTree(null, null, undefined, { loaded: true, conversation: <input aria-label="Search" /> }));
    const otherField = screen.getByRole('textbox', { name: 'Search' });
    expect(fireEvent.keyDown(otherField, { key: '/', ctrlKey: true })).toBe(true);
    expect(fireEvent.keyDown(document.body, { key: '/', ctrlKey: true, isComposing: true })).toBe(true);
    expect(sheet()).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const settings = screen.getByRole('dialog', { name: 'Settings' });
    expect(fireEvent.keyDown(settings, { key: '/', ctrlKey: true })).toBe(true);
    expect(sheet()).toBeNull();
    const entry = within(settings).getByRole('button', { name: 'Keyboard shortcuts' });
    expect(entry.getAttribute('aria-keyshortcuts')).toBe('Control+/ Meta+/');
    fireEvent.click(entry);
    const close = within(screen.getByRole('dialog', { name: 'Keyboard shortcuts' })).getByRole('button', { name: 'Close' });
    expect(settings.closest('[inert]')).not.toBeNull();
    fireEvent.keyDown(close, { key: 'Escape' });
    expect(document.activeElement).toBe(entry);
  });
});

// native stands in for the desktop app's voice, with what main says of its talk key.
function native(view: Partial<NativeVoiceView>) {
  const now: NativeVoiceView = { status: 'idle', generation: 1, channel: null, retryable: false, ...view };
  Object.assign(platform, { nativeVoice: { snapshot: () => now, subscribe: () => () => undefined } as unknown as NativeVoice });
}
afterEach(() => { Object.assign(platform, { nativeVoice: undefined }); });
const session = (ptt: NativeVoiceHelper['ptt'] = 'ready'): Partial<NativeVoiceView> => ({
  status: 'running', channel: 'general',
  helper: { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt },
});

describe('the desktop app’s talk key in Keyboard shortcuts (issue #2767)', () => {
  it.each<[string, Partial<NativeVoiceView>, string]>([
    ['saved, not in voice', { talkKey: { saved: 'Mouse 5' } }, 'Mouse 5'],
    ['the session’s, not the one saved since', { ...session(), talkKey: { saved: 'Mouse 5', session: 'Right Ctrl' } }, 'Right Ctrl'],
    ['the session’s, changed outside the app', { ...session(), talkKey: { session: 'Right Ctrl', state: 'unknown' } }, 'Right Ctrl'],
    ['the session’s has no name, the saved one has', { ...session(), talkKey: { saved: 'Mouse 5' } }, 'your talk key'],
    ['the session’s has no name, and none is saved now', session(), 'your talk key'],
    ['not known yet', { talkKey: { state: 'unknown' } }, 'your talk key'],
    ['without a name', { talkKey: { state: 'unnamed' } }, 'your talk key'],
    ['in a refused file', { talkKey: { state: 'refused' } }, 'your talk key'],
    ['none', {}, 'not set'],
    ['none, in voice', session('not_configured'), 'not set'],
  ])('%s', (_name, view, want) => {
    native(view);
    render(lobbyTree(null, null));
    fireEvent.keyDown(document.body, { key: '/', ctrlKey: true });
    const voice = within(screen.getByRole('dialog', { name: 'Keyboard shortcuts' })).getByRole('region', { name: 'Voice' });
    expect(within(voice).getByText('Hold to talk').nextElementSibling?.textContent).toBe(want);
  });
});

describe('Settings at Language and translation (issue #2863)', () => {
  function Ask() {
    const open = useContext(OpenTranslationSettings);
    return <button type="button" onClick={(event) => { open?.(event.currentTarget); }}>About translation</button>;
  }
  async function opened(appearance: ReactNode) {
    const r = rig();
    await r.client.start();
    const top = vi.fn();
    Object.assign(HTMLElement.prototype, { scrollIntoView: top });
    const tree = (conversation: ReactNode) => (
      <TranslationProvider client={r.client}>{lobbyTree(null, null, undefined, { conversation, appearance })}</TranslationProvider>
    );
    const view = render(tree(<Ask />));
    fireEvent.click(screen.getByRole('button', { name: 'About translation' }));
    return { top, gone: () => { view.rerender(tree(null)); } };
  }
  const close = () => { fireEvent.click(within(screen.getByRole('dialog', { name: 'Settings' })).getByRole('button', { name: 'Close' })); };
  const settingsButton = () => screen.getByRole('button', { name: /^Settings/ });
  afterEach(() => { Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView'); });

  it('opens at the section, with its heading focused at the top, and gives focus back', async () => {
    const { top } = await opened(<TranslationSettings />);
    const heading = screen.getByRole('heading', { name: 'Language and translation' });
    expect(document.activeElement).toBe(heading);
    expect(top.mock.contexts).toEqual([heading]);
    expect(top).toHaveBeenCalledWith({ block: 'start' });
    close();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'About translation' }));
    // The next ordinary opening starts at the top, and ends at its own button.
    settingsButton().focus();
    fireEvent.click(settingsButton());
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Settings' }));
    close();
    expect(document.activeElement).toBe(settingsButton());
  });

  it('gives focus to the Settings button when the message is gone', async () => {
    const { gone } = await opened(<TranslationSettings />);
    gone();
    close();
    expect(document.activeElement).toBe(settingsButton());
  });

  it('opens at the top when the section is not there', async () => {
    await opened(null);
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Settings' }));
  });
});

describe('F6 region cycling', () => {
  // jsdom lays nothing out: every element is given a box, so only hidden and
  // inert decide which regions are shown.
  beforeEach(() => {
    vi.spyOn(HTMLElement.prototype, 'getClientRects').mockReturnValue([new DOMRect(0, 0, 10, 10)] as unknown as DOMRectList);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    window.sessionStorage.removeItem('conch.web.voice.key');
  });

  it('moves between the regions from any field, and gives F6 to a talk key set to it', () => {
    render(lobbyTree(<section aria-label="Voice"><p>Not in voice</p></section>, null, undefined, { loaded: true, conversation: <input aria-label="Search" /> }));
    const sidebar = screen.getByRole('region', { name: 'Channel sidebar' });
    const conversation = screen.getByRole('region', { name: 'Conversation' });
    const field = screen.getByRole('textbox', { name: 'Search' });
    field.focus();
    // A field that is not the composer still lets F6 out.
    expect(fireEvent.keyDown(field, { key: 'F6', shiftKey: true })).toBe(false);
    expect(document.activeElement).toBe(sidebar);
    expect(sidebar.hasAttribute('aria-keyshortcuts')).toBe(false);
    fireEvent.keyDown(sidebar, { key: 'F6' });
    expect(document.activeElement).toBe(conversation);
    // Not while an input method is composing.
    expect(fireEvent.keyDown(conversation, { key: 'F6', isComposing: true })).toBe(true);
    expect(document.activeElement).toBe(conversation);
    const members = screen.getByRole('region', { name: 'Members list' });
    const voice = screen.getByRole('region', { name: 'Voice' });
    fireEvent.keyDown(conversation, { key: 'F6' });
    expect(document.activeElement).toBe(members);
    fireEvent.keyDown(members, { key: 'F6' });
    expect(document.activeElement).toBe(voice);
    fireEvent.keyDown(voice, { key: 'F6' });
    expect(document.activeElement).toBe(sidebar);
    // With the members panel closed, it is skipped both ways.
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(members.closest('[hidden]')).not.toBeNull();
    fireEvent.keyDown(sidebar, { key: 'F6', shiftKey: true });
    expect(document.activeElement).toBe(voice);
    fireEvent.keyDown(voice, { key: 'F6', shiftKey: true });
    expect(document.activeElement).toBe(conversation);
    window.sessionStorage.setItem('conch.web.voice.key', 'F6');
    expect(fireEvent.keyDown(conversation, { key: 'F6' })).toBe(true);
    expect(document.activeElement).toBe(conversation);
  });

  it.each<[string, NativeVoiceView['talkKey'], boolean]>([
    ['leaves F6 to the session’s talk key', { saved: 'Mouse 5', session: 'F6' }, true],
    ['takes F6 while only the next session has it', { saved: 'F6', session: 'Mouse 5' }, false],
  ])('%s in the desktop app', (_name, talkKey, left) => {
    native({ ...session(), ...(talkKey === undefined ? {} : { talkKey }) });
    render(lobbyTree(null, null, undefined, { loaded: true }));
    expect(fireEvent.keyDown(document.body, { key: 'F6' })).toBe(left);
  });
});

describe('the desktop app banner', () => {
  const name = 'Get the desktop app';
  const copy = 'Get the Conch desktop app — push-to-talk that works in other apps.';
  const dismissName = 'Dismiss desktop app banner';

  afterEach(() => {
    window.localStorage.clear();
  });

  it('offers the download above the browser top bar at desktop width', () => {
    lobby();
    const banner = screen.getByRole('region', { name });
    expect(within(banner).getByText(copy)).toBeDefined();
    expect(banner.nextElementSibling).toBe(screen.getByRole('banner'));
    const download = within(banner).getByRole('link', { name: 'Download' });
    expect(download.getAttribute('href')).toBe('https://conchvoice.com');
    expect(download.getAttribute('target')).toBe('_blank');
    expect(download.getAttribute('rel')).toBe('noopener noreferrer');
    const dismiss = within(banner).getByRole('button', { name: dismissName });
    expect(dismiss.textContent).toBe('×');
    expect(dismiss.tabIndex).toBe(0);
  });

  it('omits the banner in the browser phone layout', () => {
    windowOf(true);
    const { container } = lobby();
    expect(container.querySelector('.lobby.phone')).not.toBeNull();
    expect(screen.queryByRole('region', { name })).toBeNull();
    expect(screen.queryByText(copy)).toBeNull();
  });

  it('stays while in voice, so joining or leaving never moves the page (issue #3127)', () => {
    function Voice({ live }: { readonly live: boolean }) {
      const reportPhase = useContext(VoicePhase);
      useEffect(() => {
        reportPhase(live ? 'connected' : 'idle');
      }, [live, reportPhase]);
      return null;
    }

    const { rerender } = lobby(<Voice live={false} />);
    expect(screen.getByRole('region', { name })).toBeDefined();

    const banner = screen.getByRole('region', { name });
    rerender(lobbyTree(<Voice live />, null));
    expect(screen.getByRole('region', { name })).toBe(banner);
    expect(screen.getByText(copy)).toBeDefined();

    rerender(lobbyTree(<Voice live={false} />, null));
    expect(screen.getByRole('region', { name })).toBe(banner);
  });

  it('gives way to a watched share, which needs the rows, and returns when it ends (issue #3127)', () => {
    function Watching({ on }: { readonly on: boolean }) {
      const report = useContext(VoiceWatching);
      useEffect(() => {
        report(on);
      }, [on, report]);
      return null;
    }

    const { rerender } = lobby(<Watching on={false} />);
    expect(screen.getByRole('region', { name })).toBeDefined();
    rerender(lobbyTree(<Watching on />, null));
    expect(screen.queryByRole('region', { name })).toBeNull();
    rerender(lobbyTree(<Watching on={false} />, null));
    expect(screen.getByRole('region', { name })).toBeDefined();
  });

  it('omits the banner in the desktop app', () => {
    const desktop = vi.spyOn(platform, 'name', 'get').mockReturnValue('desktop');
    try {
      lobby(undefined, 'win32');
      expect(screen.queryByRole('region', { name })).toBeNull();
      expect(screen.queryByText(copy)).toBeNull();
    } finally {
      desktop.mockRestore();
    }
  });

  it('removes the banner and remembers dismissal across remounts', () => {
    const { unmount } = lobby();
    const banner = screen.getByRole('region', { name });
    const dismiss = within(banner).getByRole('button', { name: dismissName });
    dismiss.focus();
    fireEvent.click(dismiss);
    expect(banner.isConnected).toBe(false);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: /^Settings/ }));
    unmount();

    lobby();
    expect(screen.queryByRole('region', { name })).toBeNull();
    expect(screen.queryByText(copy)).toBeNull();
    expect(screen.queryByRole('link', { name: 'Download' })).toBeNull();
    expect(screen.queryByRole('button', { name: dismissName })).toBeNull();
  });
});

describe('Settings keyboard', () => {
  it('wraps Tab at both ends of Settings', () => {
    lobby();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = within(screen.getByRole('dialog', { name: 'Settings' }));
    const first = panel.getByRole('button', { name: 'Close' });
    const last = panel.getByRole('link', { name: 'Get the desktop app' });
    first.focus();
    fireEvent.keyDown(first, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(last);
    fireEvent.keyDown(last, { key: 'Tab' });
    expect(document.activeElement).toBe(first);
  });

  it('keeps the header outside the part of Settings that scrolls', () => {
    lobby();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = screen.getByRole('dialog', { name: 'Settings' });
    const body = panel.querySelector('.drawer-body');
    expect(body?.contains(within(panel).getByRole('region', { name: 'Account' }))).toBe(true);
    expect(body?.contains(within(panel).getByRole('button', { name: 'Close' }))).toBe(false);
  });

  it('leaves Escape to the input method, a native select, or a menu inside Settings', () => {
    render(lobbyTree(null, null, undefined, { appearance: <><select aria-label="Choice"><option>One</option></select><div role="menu"><button role="menuitem" onKeyDown={(event) => { event.preventDefault(); }}>Item</button></div></> }));
    const opener = screen.getByRole('button', { name: /^Settings/ });
    fireEvent.click(opener);
    const panel = screen.getByRole('dialog', { name: 'Settings' });
    fireEvent.keyDown(within(panel).getByRole('combobox'), { key: 'Escape' });
    expect(panel.hidden).toBe(false);
    const close = within(panel).getByRole('button', { name: 'Close' });
    close.focus();
    fireEvent.keyDown(close, { key: 'Escape', isComposing: true });
    expect(panel.hidden).toBe(false);
    fireEvent.keyDown(within(panel).getByRole('menuitem'), { key: 'Escape' });
    expect(panel.hidden).toBe(false);
    fireEvent.keyDown(close, { key: 'Escape' });
    expect(panel.hidden).toBe(true);
    expect(document.activeElement).toBe(opener);
  });
});

describe('Settings', () => {
  it.each([
    ['desktop-width browser', 'browser', false, { download_page: true }, '/get-conch'],
    ['phone browser', 'browser', true, { download_page: true }, '/get-conch'],
    ['browser with downloads disabled', 'browser', false, { download_page: false }, null],
    ['browser on an older server', 'browser', false, {}, null],
    ['desktop app', 'desktop', false, { download_page: true }, null],
  ] as const)('shows Get the apps only when available in the %s', async (_client, platformName, phone, flag, href) => {
    const platformSpy = vi.spyOn(platform, 'name', 'get').mockReturnValue(platformName);
    try {
      const version = 'v1.2.3';
      vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(Response.json({ status: 'ok', version, db: 'ok', voice: 'ok', ...flag }))));
      if (phone) windowOf(true);
      lobby(undefined, platformName === 'desktop' ? 'win32' : null);
      fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
      const panel = within(screen.getByRole('dialog', { name: 'Settings' }));
      const account = within(panel.getByRole('region', { name: 'Account' }));
      expect(account.getByText(/Signed in as/).textContent).toContain('ada');
      await panel.findByText(version);

      const link = panel.queryByRole('link', { name: 'Get the apps' });
      if (href === null) {
        expect(link).toBeNull();
      } else {
        expect(link?.getAttribute('href')).toBe(href);
        expect(link?.getAttribute('target')).toBe('_blank');
        expect(link?.getAttribute('rel')).toBe('noopener noreferrer');
      }
    } finally {
      platformSpy.mockRestore();
    }
  });

  it('refreshes Get the apps after reconnects, including after an initial failure and a rollback', async () => {
    const health = { status: 'ok', db: 'ok', voice: 'ok' };
    const fetchHealth = vi.fn<typeof fetch>()
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(Response.json({ ...health, version: 'v1.2.3', download_page: true }))
      .mockResolvedValueOnce(Response.json({ ...health, version: 'v1.2.2' }));
    vi.stubGlobal('fetch', fetchHealth);
    const tree = (connection: ConnectionState) => lobbyTree(null, null, undefined, { connection });
    const { rerender } = render(tree('connected'));
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = within(screen.getByRole('dialog', { name: 'Settings' }));
    const link = { name: 'Get the apps' };
    await act(async () => {});
    expect(fetchHealth).toHaveBeenCalledTimes(1);
    expect(panel.queryByRole('link', link)).toBeNull();

    rerender(tree('reconnecting'));
    rerender(tree('connected'));
    expect((await panel.findByRole('link', link)).getAttribute('href')).toBe('/get-conch');

    rerender(tree('reconnecting'));
    rerender(tree('connected'));
    await panel.findByText('v1.2.2');
    expect(fetchHealth).toHaveBeenCalledTimes(3);
    expect(panel.queryByRole('link', link)).toBeNull();
  });

  it.each(['desktop', 'phone'] as const)('offers the desktop app download in browser Settings at %s width', (layout) => {
    if (layout === 'phone') windowOf(true);
    lobby();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = screen.getByRole('dialog', { name: 'Settings' });
    const help = within(panel).getByRole('region', { name: 'Help' });
    const link = within(help).getByRole('link', { name: 'Get the desktop app' });
    expect(link.getAttribute('href')).toBe('https://conchvoice.com');
    expect(link.getAttribute('target')).toBe('_blank');
    expect(link.getAttribute('rel')).toBe('noopener noreferrer');
    expect(link.tabIndex).toBe(0);
  });

  it('omits the download link in desktop Settings', () => {
    const desktop = vi.spyOn(platform, 'name', 'get').mockReturnValue('desktop');
    try {
      windowOf(true);
      lobby(undefined, 'win32');
      fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
      const panel = screen.getByRole('dialog', { name: 'Settings' });
      expect(within(panel).queryByRole('link', { name: 'Get the desktop app' })).toBeNull();
    } finally {
      desktop.mockRestore();
    }
  });

  it('opens as a panel with focus on its heading; Escape closes it and focus goes back to Settings', async () => {
    windowOf(true);
    lobby();
    const button = screen.getByRole('button', { name: /^Settings/ });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    fireEvent.click(button);
    const panel = screen.getByRole('dialog', { name: 'Settings' });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Settings' }));
    expect(panel.textContent).toContain('Signed in as ada');
    expect(panel.textContent).toContain('in every tab of this browser');
    // Modal: the rest of the page is inert while it is open, and only then.
    expect(panel.getAttribute('aria-modal')).toBe('true');
    expect(button.closest('[inert]')).not.toBeNull();
    fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    expect(document.activeElement).toBe(button);
    expect(button.closest('[inert]')).toBeNull();
    await act(async () => {});
  });

  it('uses app wording in desktop Settings and the sign-out confirmation', () => {
    windowOf(true);
    lobby(undefined, 'win32');
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = screen.getByRole('dialog', { name: 'Settings' });
    expect(panel.textContent).toContain('Sign out ends this sign-in in this app.');
    expect(panel.textContent).not.toContain('browser');
    fireEvent.click(within(panel).getByRole('button', { name: 'Sign out' }));
    expect(within(panel).getByText(/Sign out of this app\?/)).toBeDefined();
  });

  it('closes on its close button and on a click outside, each time giving focus back', () => {
    windowOf(true);
    const { container } = lobby();
    const button = screen.getByRole('button', { name: /^Settings/ });
    fireEvent.click(button);
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Settings' })).getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    expect(document.activeElement).toBe(button);
    fireEvent.click(button);
    const outside = container.querySelector('.backdrop');
    if (outside === null) throw new Error('no backdrop');
    fireEvent.click(outside);
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it('asks before signing out, and Escape there leaves the question and the panel', () => {
    windowOf(true);
    lobby();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    const cancel = screen.getByRole('button', { name: 'Cancel' });
    expect(document.activeElement).toBe(cancel);
    fireEvent.keyDown(cancel, { key: 'Escape' });
    expect(screen.queryByRole('button', { name: 'Yes, sign out' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeDefined();
  });
});

describe('Members', () => {
  it('on a wide window is a column that Members folds away, focus staying on the button', () => {
    windowOf(true);
    lobby();
    const button = screen.getByRole('button', { name: 'Members' });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(screen.getByRole('region', { name: 'Members list' })).toBeDefined();
    button.focus();
    fireEvent.click(button);
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(button);
    expect(screen.queryByRole('button', { name: 'Close' })).toBeNull();
  });

  it('on a narrow window starts closed, opens over the page with focus in it, and Escape gives focus back', () => {
    windowOf(false);
    lobby();
    const button = screen.getByRole('button', { name: 'Members' });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    fireEvent.click(button);
    const list = screen.getByRole('region', { name: 'Members list' });
    expect(document.activeElement).toBe(list);
    fireEvent.keyDown(list, { key: 'Escape' });
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(button);
    // Its close button does the same.
    fireEvent.click(button);
    fireEvent.click(within(screen.getByRole('region', { name: 'Members list' })).getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it('closes when the window narrows, rather than cover the page', () => {
    const size = windowOf(true);
    lobby();
    expect(screen.getByRole('region', { name: 'Members list' })).toBeDefined();
    size.resize(false);
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Members' }).getAttribute('aria-expanded')).toBe('false');
  });

  it('gives focus to Members when the window narrows with focus in the column', () => {
    const size = windowOf(true);
    lobby();
    screen.getByRole('region', { name: 'Members list' }).focus();
    size.resize(false);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Members' }));
  });
});

// Issue #2196: below the wide breakpoint the members panel is a modal drawer
// with a backdrop, and the lobby, the one owner of inert, makes the rest of the
// page inert while it is over it.
describe('Members as a modal drawer', () => {
  const inert = (selector: string) => document.querySelector(selector)?.hasAttribute('inert');
  const list = () => screen.getByRole('region', { name: 'Members list' });
  function Outside() {
    return <button type="button" inert={usePageModal()}>Servers</button>;
  }
  function Behind() {
    return <p>{useContext(VoiceSheet).behind ? 'behind' : 'clear'}</p>;
  }

  it('makes the channels, conversation, topbar, dock and nav inert, and not the panel', () => {
    windowOf(false);
    lobby();
    for (const s of ['.channels', '.centre', '.topbar', '.dock', '.areas']) expect(inert(s), s).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(inert('.channels')).toBe(true);
    expect(inert('.centre')).toBe(true);
    expect(inert('.topbar')).toBe(true);
    expect(inert('.dock')).toBe(true);
    // The panel, its close button and the backdrop are live.
    expect(inert('.areas')).toBe(false);
    expect(list().closest('[inert]')).toBeNull();
    expect(document.querySelector('.backdrop')?.closest('[inert]')).toBeNull();
    expect(screen.getByRole('button', { name: 'Close' }).closest('[inert]')).toBeNull();
  });

  it('clears on close, and on widening', () => {
    const size = windowOf(false);
    lobby();
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(inert('.centre')).toBe(true);
    fireEvent.keyDown(list(), { key: 'Escape' });
    for (const s of ['.channels', '.centre', '.topbar', '.dock']) expect(inert(s), s).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(inert('.centre')).toBe(true);
    size.resize(true);
    for (const s of ['.channels', '.centre', '.topbar', '.dock', '.areas']) expect(inert(s), s).toBe(false);
  });

  it('is nothing at a wide width, where Members is a side column', () => {
    windowOf(true);
    lobby();
    for (const s of ['.channels', '.centre', '.topbar', '.dock', '.areas']) expect(inert(s), s).toBe(false);
  });

  it('returns focus to the Members button on Escape, the button being inert until then', () => {
    windowOf(false);
    lobby();
    const button = screen.getByRole('button', { name: 'Members' });
    fireEvent.click(button);
    expect(document.activeElement).toBe(list());
    fireEvent.keyDown(list(), { key: 'Escape' });
    expect(document.activeElement).toBe(button);
    expect(button.closest('[inert]')).toBeNull();
  });

  it('wraps Tab and Shift+Tab inside the panel, so focus never reaches the browser chrome', () => {
    windowOf(false);
    lobby();
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    const close = screen.getByRole('button', { name: 'Close' });
    // The list takes focus first, then Close is the last stop.
    fireEvent.keyDown(list(), { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: 'Tab' });
    expect(document.activeElement).toBe(list());
    // In the middle of the panel Tab is the browser's own.
    expect(fireEvent.keyDown(list(), { key: 'Tab' })).toBe(true);
  });

  it('returns focus to the Members button on a click on the backdrop', () => {
    windowOf(false);
    lobby();
    const button = screen.getByRole('button', { name: 'Members' });
    fireEvent.click(button);
    fireEvent.click(document.querySelector('.backdrop') as Element);
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it('says to the page outside the lobby that a modal is up, and to the sheet that it is behind', () => {
    windowOf(false);
    render(
      <>
        <Outside />
        {lobbyTree(<Behind />, null)}
      </>,
    );
    const outside = () => screen.getByRole('button', { name: 'Servers', hidden: true });
    expect(outside().hasAttribute('inert')).toBe(false);
    expect(screen.getByText('clear')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    expect(outside().hasAttribute('inert')).toBe(true);
    expect(screen.getByText('behind')).toBeTruthy();
    fireEvent.keyDown(list(), { key: 'Escape' });
    expect(outside().hasAttribute('inert')).toBe(false);
    expect(screen.getByText('clear')).toBeTruthy();
  });
});

// Issue #2196, round 2: what else reaches the page behind the drawer, and what
// strands focus in it.
describe('Members as a modal drawer: shortcuts, stranded focus, other channels, the centre', () => {
  const at = '2026-10-25T00:00:00.000Z';
  const two = [{ id: 1, name: 'a', created_at: at }, { id: 2, name: 'b', created_at: at }];
  const inert = (selector: string) => document.querySelector(selector)?.hasAttribute('inert');
  const list = () => screen.getByRole('region', { name: 'Members list' });
  const membersButton = () => screen.getByRole('button', { name: 'Members' });
  function tree(props: { list?: typeof two; selected?: string | null; panel?: ReactNode; conversation?: ReactNode; onOpen?: (name: string) => void; overlay?: ReactNode }) {
    return (
      <Lobby
        overlay={props.overlay}
        origin="http://127.0.0.1:8080"
        name="ada"
        me={2}
        channels={{ ...initialChannels, loaded: true, channels: props.list ?? two, selected: props.selected === undefined ? 'a' : props.selected }}
        unread={new Map()}
        connection="connected"
        conversation={props.conversation ?? <p>conversation</p>}
        panel={props.panel ?? <p>Nobody</p>}
        voice={null}
        invites={null}
        onOpen={props.onOpen ?? (() => undefined)}
        onRetry={() => undefined}
        onSignOut={() => undefined}
        onSignOutEverywhere={() => undefined}
        signOutProblem={null}
      />
    );
  }

  it('leaves Ctrl+K and Alt+Down alone while the drawer is over the page, and works as before without it', () => {
    windowOf(false);
    const onOpen = vi.fn();
    render(tree({ onOpen }));
    fireEvent.click(membersButton());
    fireEvent.keyDown(list(), { key: 'k', ctrlKey: true });
    expect(screen.queryByRole('dialog', { name: 'Find a channel' })).toBeNull();
    fireEvent.keyDown(list(), { key: 'ArrowDown', altKey: true });
    expect(onOpen).not.toHaveBeenCalled();
    fireEvent.keyDown(list(), { key: 'Escape' });
    fireEvent.keyDown(document.body, { key: 'ArrowDown', altKey: true });
    expect(onOpen).toHaveBeenCalledWith('b');
    fireEvent.keyDown(document.body, { key: 'k', ctrlKey: true });
    expect(screen.getByRole('dialog', { name: 'Find a channel' })).toBeTruthy();
  });

  it('puts focus back in the drawer when re-authentication that stranded it goes away', () => {
    windowOf(false);
    const reauth = <div className="reauth-layer"><input aria-label="Password" /></div>;
    const { rerender } = render(tree({}));
    fireEvent.click(membersButton());
    rerender(tree({ overlay: reauth }));
    (document.activeElement as HTMLElement | null)?.blur();
    expect(document.activeElement).toBe(document.body);
    rerender(tree({}));
    expect(document.activeElement).toBe(list());
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(membersButton());
  });

  it('leaves focus on re-authentication alone while it is up', () => {
    windowOf(false);
    const reauth = <div className="reauth-layer"><input aria-label="Password" /></div>;
    const { rerender } = render(tree({}));
    fireEvent.click(membersButton());
    rerender(tree({ overlay: reauth }));
    const field = screen.getByLabelText('Password');
    field.focus();
    rerender(tree({ overlay: reauth, panel: <p>Somebody</p> }));
    expect(document.activeElement).toBe(field);
  });

  it('keeps focus in the drawer when the focused row remounts, and Escape still works', async () => {
    windowOf(false);
    function Rows() {
      const [group, setGroup] = useState('Online');
      return (
        <>
          <button type="button" onClick={() => { setGroup('Offline'); }}>Move</button>
          <ul key={group} aria-label={group}><li><button type="button">ada</button></li></ul>
        </>
      );
    }
    render(tree({ panel: <Rows /> }));
    fireEvent.click(membersButton());
    screen.getByRole('button', { name: 'ada' }).focus();
    fireEvent.click(screen.getByRole('button', { name: 'Move' }));
    expect(screen.getByRole('list', { name: 'Offline' })).toBeTruthy();
    await waitFor(() => { expect(document.activeElement).toBe(list()); });
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    expect(document.activeElement).toBe(membersButton());
  });

  it.each([['another channel', 'b'], ['none', null]] as const)('closes when the shown channel changes to %s, focus on Members', (_name, next) => {
    windowOf(false);
    const { rerender } = render(tree({}));
    fireEvent.click(membersButton());
    expect(document.activeElement).toBe(list());
    rerender(tree({ selected: next }));
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    for (const s of ['.channels', '.centre', '.topbar', '.dock']) expect(inert(s), s).toBe(false);
    expect(document.activeElement).toBe(membersButton());
  });

  it('stays open when the shown channel settles through none, then A, then B before it opens, and after on none to A', () => {
    windowOf(false);
    const { rerender } = render(tree({ selected: null }));
    rerender(tree({ selected: 'a' }));
    rerender(tree({ selected: 'b' }));
    fireEvent.click(membersButton());
    expect(screen.getByRole('region', { name: 'Members list' })).toBeTruthy();
    // Shown again, same channel: nothing.
    rerender(tree({ selected: 'b', panel: <p>Somebody</p> }));
    expect(screen.getByRole('region', { name: 'Members list' })).toBeTruthy();
    // Opened before the first channel was shown: that one is the channel it opened on.
    cleanup();
    const early = render(tree({ selected: null }));
    fireEvent.click(membersButton());
    early.rerender(tree({ selected: 'a' }));
    expect(screen.getByRole('region', { name: 'Members list' })).toBeTruthy();
    early.rerender(tree({ selected: 'b' }));
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
  });

  it('stays open when the open channel is renamed, which changes the name shown and not the channel', () => {
    windowOf(false);
    const { rerender } = render(tree({}));
    fireEvent.click(membersButton());
    rerender(tree({ list: [{ id: 1, name: 'renamed', created_at: at }, two[1] as (typeof two)[number]], selected: 'renamed' }));
    expect(screen.getByRole('region', { name: 'Members list' })).toBeTruthy();
  });

  it('leaves the wide side column open across channels', () => {
    windowOf(true);
    const { rerender } = render(tree({}));
    rerender(tree({ selected: 'b' }));
    expect(screen.getByRole('region', { name: 'Members list' })).toBeTruthy();
  });

  it('closes before an action in it shows something in the centre, and focuses what it showed', () => {
    windowOf(false);
    // The page draws the detail in the conversation, in the same update.
    function Open({ show }: { readonly show: () => void }) {
      const leave = useContext(LeaveDrawer);
      return <button type="button" onClick={() => { leave(); show(); }}>Open run #4</button>;
    }
    function Page() {
      const [run, setRun] = useState(false);
      return tree({
        panel: <Open show={() => { setRun(true); }} />,
        conversation: run ? <article aria-label="Run detail" tabIndex={-1} data-centre-target>Run</article> : <p>conversation</p>,
      });
    }
    render(<Page />);
    fireEvent.click(membersButton());
    fireEvent.click(screen.getByRole('button', { name: 'Open run #4' }));
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
    for (const s of ['.channels', '.centre', '.topbar', '.dock']) expect(inert(s), s).toBe(false);
    expect(document.activeElement).toBe(screen.getByRole('article', { name: 'Run detail' }));
  });
});

describe('what is playing', () => {
  it('is never mounted again when panels open and close or the window changes width', () => {
    const size = windowOf(true);
    lobby();
    expect(events).toEqual(['mount conversation', 'mount voice']);
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    fireEvent.keyDown(screen.getByRole('dialog', { name: 'Settings' }), { key: 'Escape' });
    size.resize(false);
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    fireEvent.keyDown(screen.getByRole('region', { name: 'Members list' }), { key: 'Escape' });
    size.resize(true);
    expect(events).toEqual(['mount conversation', 'mount voice']);
  });
});

// Issue #2189: the voice options sheet is modal, and the lobby owns every
// inert: the page behind it is inert with Settings' and re-authentication's
// own attribute, one expression each, and re-authentication outranks it.
describe('the voice options sheet and the lobby', () => {
  // Reports the sheet open (or not) as VoicePanel does, and shows what the lobby says back.
  function Sheet({ open }: { readonly open: boolean }) {
    const { report, blocked } = useContext(VoiceSheet);
    useEffect(() => {
      report(open);
      return () => { report(false); };
    }, [open, report]);
    return <p>{blocked ? 'blocked' : 'free'}</p>;
  }
  const reauth = <div className="reauth-layer"><input aria-label="Password" /></div>;
  const inert = (selector: string) => document.querySelector(selector)?.hasAttribute('inert');

  it('makes the page behind an open sheet inert, and not the dock or the overlay', () => {
    lobby(<Sheet open />);
    expect(inert('.areas')).toBe(true);
    expect(inert('.topbar')).toBe(true);
    expect(inert('.dock')).toBe(false);
  });

  it('leaves the page alone while the sheet is closed', () => {
    lobby(<Sheet open={false} />);
    expect(inert('.areas')).toBe(false);
  });

  it('keeps the page inert through re-authentication over an open sheet, and the prompt usable', () => {
    const { rerender } = lobby(<Sheet open />);
    rerender(lobbyTree(<Sheet open />, null, reauth));
    expect(screen.getByText('blocked')).toBeTruthy();
    expect(inert('.areas')).toBe(true);
    expect(inert('.reauth-layer')).toBe(false);
    expect(document.querySelector('.reauth-layer')?.closest('[inert]')).toBeNull();
    // The sheet closes in answer (it is blocked): re-authentication still holds the page.
    rerender(lobbyTree(<Sheet open={false} />, null, reauth));
    expect(inert('.areas')).toBe(true);
    expect(inert('.dock')).toBe(true);
    // Re-authentication done, the sheet closed: the page is free.
    rerender(lobbyTree(<Sheet open={false} />, null, undefined));
    expect(inert('.areas')).toBe(false);
  });

  it('keeps the page inert when re-authentication is dismissed while the sheet stays open', () => {
    const { rerender } = lobby(<Sheet open />);
    rerender(lobbyTree(<Sheet open />, null, reauth));
    rerender(lobbyTree(<Sheet open />, null, undefined));
    expect(inert('.areas')).toBe(true);
  });

  // What the page draws outside the lobby (the desktop strip, the update
  // notices) reads the lobby's one answer, pageModal.
  function Outside() {
    return <button type="button" inert={usePageModal()}>Servers</button>;
  }
  const outside = () => screen.getByRole('button', { name: 'Servers', hidden: true });
  const withOutside = (voice: ReactNode, overlay?: ReactNode) => (
    <>
      <Outside />
      {lobbyTree(voice, null, overlay)}
    </>
  );

  it('makes what is outside the lobby inert for the sheet, Settings and re-authentication', () => {
    windowOf(true);
    const { rerender } = render(withOutside(<Sheet open={false} />));
    expect(outside().hasAttribute('inert')).toBe(false);
    rerender(withOutside(<Sheet open />));
    expect(outside().hasAttribute('inert')).toBe(true);
    rerender(withOutside(<Sheet open={false} />));
    expect(outside().hasAttribute('inert')).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    expect(outside().hasAttribute('inert')).toBe(true);
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Settings' })).getByRole('button', { name: 'Close' }));
    expect(outside().hasAttribute('inert')).toBe(false);
    rerender(withOutside(<Sheet open={false} />, reauth));
    expect(outside().hasAttribute('inert')).toBe(true);
    rerender(withOutside(<Sheet open={false} />));
    expect(outside().hasAttribute('inert')).toBe(false);
  });

  it('clears it when the lobby goes', () => {
    const { rerender } = render(withOutside(<Sheet open />));
    expect(outside().hasAttribute('inert')).toBe(true);
    rerender(<Outside />);
    expect(outside().hasAttribute('inert')).toBe(false);
  });

  // Re-authentication over Settings (issue #2189): whichever of the two goes
  // first, focus ends up on something usable, never the body or an inert button.
  it('re-authentication clearing over open Settings puts focus back in Settings', () => {
    windowOf(true);
    const { rerender } = render(lobbyTree(<Sheet open={false} />, null));
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    rerender(lobbyTree(<Sheet open={false} />, null, reauth));
    (document.activeElement as HTMLElement | null)?.blur();
    expect(document.activeElement).toBe(document.body);
    rerender(lobbyTree(<Sheet open={false} />, null));
    expect(screen.getByRole('dialog', { name: 'Settings' })).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Settings' }));
  });

  it('Settings closing while re-authentication is up waits, and focus goes to the Settings button when it clears', () => {
    windowOf(true);
    const { rerender } = render(lobbyTree(<Sheet open={false} />, null));
    const settings = screen.getByRole('button', { name: /^Settings/ });
    fireEvent.click(settings);
    rerender(lobbyTree(<Sheet open={false} />, null, reauth));
    fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    // The button is still inert behind re-authentication: nothing was focused on it.
    expect(document.activeElement).not.toBe(settings);
    rerender(lobbyTree(<Sheet open={false} />, null));
    expect(document.activeElement).toBe(settings);
  });

  // The quick switcher is drawn into the body: the sheet is told it is behind.
  it('tells the sheet it is behind while the quick switcher is open', () => {
    windowOf(true);
    function Behind() {
      return <p>{useContext(VoiceSheet).behind ? 'behind' : 'clear'}</p>;
    }
    render(lobbyTree(<Behind />, null, undefined, { loaded: true }));
    expect(screen.getByText('clear')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /Find a channel/ }));
    expect(screen.getByRole('dialog', { name: 'Find a channel' })).toBeTruthy();
    expect(screen.getByText('behind')).toBeTruthy();
    fireEvent.keyDown(screen.getByRole('combobox', { name: 'Find a channel' }), { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: 'Find a channel' })).toBeNull();
    expect(screen.getByText('clear')).toBeTruthy();
  });

  it('re-authentication clearing leaves usable focus the person already has', () => {
    windowOf(true);
    const { rerender } = render(<><input aria-label="Elsewhere" />{lobbyTree(<Sheet open={false} />, null)}</>);
    const settings = screen.getByRole('button', { name: /^Settings/ });
    fireEvent.click(settings);
    const wrapped = (overlay?: ReactNode) => <><input aria-label="Elsewhere" />{lobbyTree(<Sheet open={false} />, null, overlay)}</>;
    rerender(wrapped(reauth));
    fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
    // Focus the person has on a usable control outside the lobby.
    screen.getByLabelText('Elsewhere').focus();
    rerender(wrapped());
    expect(document.activeElement).toBe(screen.getByLabelText('Elsewhere'));
    expect(document.activeElement).not.toBe(settings);
  });

  // The sheet, as VoicePanel does, takes focus into its Close when nothing is over it.
  function Focusing() {
    const { report, behind } = useContext(VoiceSheet);
    const close = useRef<HTMLButtonElement>(null);
    useEffect(() => {
      report(true);
      return () => { report(false); };
    }, [report]);
    useEffect(() => {
      if (!behind) close.current?.focus();
    }, [behind]);
    return <button ref={close} type="button">Close sheet</button>;
  }

  it('gives focus to the sheet, not the inert Settings button, when Settings closes over it', () => {
    windowOf(true);
    lobby(<Focusing />);
    const settings = screen.getByRole('button', { name: /^Settings/ });
    fireEvent.click(settings);
    fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: 'Settings' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close sheet' }));
    expect(document.activeElement).not.toBe(settings);
  });
});
