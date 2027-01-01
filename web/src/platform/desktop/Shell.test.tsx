import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { BridgeReply, CompatView, ConchDesktopBridge, DesktopInviteBridge, DesktopProfilesEventsBridge, DesktopSettingsBridge, DesktopSettingsView, DesktopUpgradeBridge, IntegrationRow, InviteCheck, ProfileAddResult, ProfilesView, ProfileView, SettingsResult } from './bridge';
import { NotificationSettings } from '../../NotificationSettings';
import { credentials } from './credentials';
import { DesktopShell } from './Shell';
import { SWAP_GUARD_MS } from './ui/InviteLink';
import { KeepSignIn } from './ui/KeepSignIn';
import { setPageModal } from '../../pageModal';
import { serverOrigin, setServerOrigin } from './state';
import { held, pressTwice } from '../../pressTwice.testing';

const ID_A = 'a'.repeat(32);
const ID_B = 'b'.repeat(32);

function profile(id: string, host: string, account: string | null, active: boolean): ProfileView {
  return { id, label: host, host, origin: `https://${host}`, account, active, signIn: account === null ? 'signed-out' : 'kept' };
}

function compat(over: Partial<CompatView> = {}): CompatView {
  return { state: 'supported', server: 'v1.0.0', desktop: '0.0.0', override: false, invalid: null, ...over };
}

function view(over: Partial<ProfilesView> = {}): ProfilesView {
  return { profiles: [], active: null, storage: { kind: 'protected' }, keep: true, keepHelp: null, recovery: false, notice: null, compat: compat(), platform: 'linux', ...over };
}

function install(overrides: Partial<ConchDesktopBridge & DesktopInviteBridge & DesktopProfilesEventsBridge>): void {
  const never = () => Promise.reject(new Error('unexpected bridge call'));
  const bridge: ConchDesktopBridge & Partial<DesktopInviteBridge> & Partial<DesktopProfilesEventsBridge> = {
    serverAddress: never,
    request: never,
    subscribe: () => () => undefined,
    restore: () => Promise.resolve({ ok: false, kind: 'unauthorized', status: 401 }),
    signInWithCredential: never,
    keepCredential: never,
    signInWithPassword: never,
    signInWithCode: never,
    redeemInvite: never,
    redeemInviteAsGuest: never,
    redeemSignInLink: never,
    redeemSetupToken: never,
    resetPassword: never,
    redeemRecoveryCode: never,
    generateRecoveryCodes: never,
    joinAsGuest: never,
    createAccount: never,
    signOut: never,
    replaceCredential: never,
    createMemberLink: never,
    createSignInLink: never,
    totpEnroll: never,
    createPrincipalSignInLink: never,
    issueRecoveryResetLink: never,
    createPrincipalCredential: never,
    createHook: never,
    profiles: () => Promise.resolve(view()),
    profileAdd: never,
    profileRename: never,
    profileRemove: never,
    profileSwitch: never,
    storageRetry: never,
    keyringQuit: never,
    profileKeep: never,
    profilesRecover: never,
    uploadFile: never,
    downloadFile: never,
    saveFile: never,
    notify: never,
    notifyClose: never,
    notificationSupported: () => false,
    onNotification: () => () => undefined,
    ...overrides,
  };
  Object.defineProperty(window, 'conchDesktop', { value: bridge, configurable: true, writable: true });
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  Reflect.deleteProperty(window, 'conchDesktop');
  setServerOrigin('');
  window.location.hash = '';
  const held = credentials.read();
  if (held !== null) credentials.drop(held);
});

const child = <p>the client</p>;

describe('with no server active', () => {
  it('asks for an address before the client, saves it and switches to it', async () => {
    const profileAdd = vi.fn((): Promise<ProfileAddResult> => Promise.resolve({ ok: true, id: ID_A }));
    const profileSwitch = vi.fn(() => Promise.resolve(true));
    install({ profileAdd, profileSwitch });
    render(<DesktopShell>{child}</DesktopShell>);
    const field = await screen.findByLabelText('Server address');
    expect(screen.queryByText('the client')).toBeNull();
    fireEvent.change(field, { target: { value: 'https://chat.example.org' } });
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenCalledWith(ID_A);
    });
    expect(profileAdd).toHaveBeenCalledWith('https://chat.example.org');
  });

  it.each([
    ['scheme', /secure \(https\)/],
    ['userinfo', /user name and password/],
    ['path', /no path/],
    ['malformed', /not a web address/],
    ['certificate', /does not trust that server’s certificate/],
    ['not-conch', /not as a Conch server/],
    ['unreachable', /could not be reached/],
  ] as const)('says why an address was refused: %s', async (refusal, words) => {
    install({ profileAdd: () => Promise.resolve({ ok: false, refusal }) });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.change(await screen.findByLabelText('Server address'), { target: { value: 'x' } });
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    await waitFor(() => {
      expect(screen.getAllByRole('alert').map((a) => a.textContent).join(' ')).toMatch(words);
    });
    expect(screen.queryByText('the client')).toBeNull();
  });

  it('says so when the bridge is missing', async () => {
    Reflect.deleteProperty(window, 'conchDesktop');
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByRole('alert')).textContent).toMatch(/connection to its main process is missing/);
  });

  it('lists the saved servers with host and account, and switches without a confirmation', async () => {
    const profileSwitch = vi.fn(() => Promise.resolve(true));
    install({ profiles: () => Promise.resolve(view({ profiles: [profile(ID_A, 'a.example', 'ada', false), profile(ID_B, 'b.example', null, false)] })), profileSwitch });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('ada');
    expect(screen.getByText('not signed in yet')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Switch to b.example' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenCalledWith(ID_B);
    });
  });

  // Issue #2467: removing the active server opens this list first, and main
  // deletes the profile only once its credential is revoked and its vault
  // entry gone. The list's first read can still hold it; the list follows.
  it('drops a server whose removal ends after the list first read the profiles, and keeps one still there', async () => {
    const both = view({ profiles: [profile(ID_A, 'a.example', 'ada', false), profile(ID_B, 'b.example', 'grace', false)] });
    let current = both;
    const profiles = vi.fn(() => Promise.resolve(current));
    install({ profiles });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    const list = screen.getByRole('region', { name: 'Servers' });
    expect(list.textContent).toContain('b.example');
    // Still running (or failed, which keeps the profile): still listed.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(list.textContent).toContain('grace');
    current = view({ profiles: [profile(ID_A, 'a.example', 'ada', false)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(list.textContent).not.toContain('b.example');
    expect(list.textContent).not.toContain('grace');
    expect(list.textContent).toContain('ada');
    // The window coming back asks too.
    current = both;
    await act(() => {
      fireEvent.focus(window);
      return Promise.resolve();
    });
    expect(list.textContent).toContain('grace');
  });

  // Issue #3444: the removal of the active server ends after this list
  // opened, so a removal that kept the profile is said here, from main's view.
  it('says a removal of the active server that kept it, once main tells the list, and on landing', async () => {
    const both = view({ profiles: [profile(ID_A, 'a.example', 'ada', false), profile(ID_B, 'b.example', 'grace', false)] });
    let current = both;
    const changed = new Set<() => void>();
    const profiles = vi.fn(() => Promise.resolve(current));
    install({
      profiles,
      onProfilesChanged: (listener) => {
        changed.add(listener);
        return () => changed.delete(listener);
      },
    });
    // No poll in this test: only main's word asks again.
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    const list = screen.getByRole('region', { name: 'Servers' });
    expect(list.textContent).toContain('b.example');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(changed.size).toBe(1);
    current = view({ ...both, unremoved: ID_B });
    await act(async () => {
      for (const listener of changed) listener();
      await Promise.resolve();
    });
    expect(screen.getByRole('alert').textContent).toBe('b.example could not be removed. Its saved sign-in could not be deleted; try again.');
    expect(list.textContent).toContain('grace');
    // A list that opens once the removal has ended says it at once.
    cleanup();
    current = view({ ...both, unremoved: ID_B });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    expect(screen.getByRole('alert').textContent).toBe('b.example could not be removed. Its saved sign-in could not be deleted; try again.');
    // Main forgets it (the next removal or switch): so does the list.
    current = both;
    await act(async () => {
      for (const listener of changed) listener();
      await Promise.resolve();
    });
    expect(screen.queryByRole('alert')).toBeNull();
  });

  // Once the person acts in the page, it no longer shows a line it has shown
  // (as the old page's line went at the next act); a new word from main does.
  it('drops a kept removal’s line once the person acts, beside a refused switch too, and shows a new one', async () => {
    const ID_C = 'c'.repeat(32);
    const three = view({ profiles: [profile(ID_A, 'a.example', 'ada', false), profile(ID_B, 'b.example', 'grace', false), profile(ID_C, 'c.example', 'lin', false)] });
    let current = view({ ...three, unremoved: ID_B });
    const changed = new Set<() => void>();
    const profileRename = vi.fn(() => Promise.resolve(true));
    const profileSwitch = vi.fn(() => Promise.resolve('operator-window-only' as const));
    install({
      profiles: () => Promise.resolve(current),
      profileRename,
      profileSwitch,
      onProfilesChanged: (listener) => {
        changed.add(listener);
        return () => changed.delete(listener);
      },
    });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    const tell = async (next: ProfilesView): Promise<void> => {
      current = next;
      await act(async () => {
        for (const listener of changed) listener();
        await Promise.resolve();
      });
    };
    const LINE_B = 'b.example could not be removed. Its saved sign-in could not be deleted; try again.';
    expect(screen.getByRole('alert').textContent).toBe(LINE_B);
    // A rename that works: the list reads the view again, still marked.
    fireEvent.click(screen.getByRole('button', { name: 'Rename a.example' }));
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Work' } });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Save name' }));
      await Promise.resolve();
    });
    expect(profileRename).toHaveBeenCalledWith(ID_A, 'Work');
    expect(screen.queryByText(LINE_B)).toBeNull();
    await tell(view({ ...three, unremoved: ID_B }));
    expect(screen.queryByText(LINE_B)).toBeNull();
    // A refused switch: the operator's prompt, and no old line beside it.
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Switch to c.example' }));
      await Promise.resolve();
    });
    expect(screen.getByRole('alertdialog', { name: 'Leave your operator sign-in' })).toBeDefined();
    expect(screen.queryByText(/could not be removed/)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Stay' }));
    // Another profile's kept removal is a new word: it shows.
    await tell(view({ ...three, unremoved: ID_C }));
    expect(screen.getByRole('alert').textContent).toBe('c.example could not be removed. Its saved sign-in could not be deleted; try again.');
    // So does a later one of the first, once main's word went in between.
    await tell(three);
    expect(screen.queryByRole('alert')).toBeNull();
    await tell(view({ ...three, unremoved: ID_B }));
    expect(screen.getByRole('alert').textContent).toBe(LINE_B);
  });

  it('asks for the profiles when main says they changed, without waiting for the poll, and stops asking when gone', async () => {
    const both = view({ profiles: [profile(ID_A, 'a.example', 'ada', false), profile(ID_B, 'b.example', 'grace', false)] });
    let current = both;
    const changed = new Set<() => void>();
    const profiles = vi.fn(() => Promise.resolve(current));
    install({
      profiles,
      onProfilesChanged: (listener) => {
        changed.add(listener);
        return () => changed.delete(listener);
      },
    });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    const list = screen.getByRole('region', { name: 'Servers' });
    expect(list.textContent).toContain('b.example');
    const asked = profiles.mock.calls.length;
    current = view({ profiles: [profile(ID_A, 'a.example', 'ada', false)] });
    await act(async () => {
      for (const listener of changed) listener();
      await Promise.resolve();
    });
    expect(profiles.mock.calls.length).toBe(asked + 1);
    expect(list.textContent).not.toContain('b.example');
    cleanup();
    expect(changed.size).toBe(0);
  });

  it('shows the recovery screen when the list cannot be read, and only starts a new list when asked', async () => {
    const profilesRecover = vi.fn(() => Promise.resolve(view()));
    install({ profiles: () => Promise.resolve(view({ recovery: true })), profilesRecover });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('The list of servers could not be read');
    expect(profilesRecover).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Start an empty list' }));
    await screen.findByLabelText('Server address');
    expect(profilesRecover).toHaveBeenCalledOnce();
  });
});

describe('storage status', () => {
  it('says why sign-ins are session-only, and Retry re-checks', async () => {
    const storageRetry = vi.fn(() => Promise.resolve(view({ storage: { kind: 'protected' } })));
    install({ profiles: () => Promise.resolve(view({ storage: { kind: 'session-only', reason: 'insecure-backend' } })), storageRetry });
    render(<DesktopShell>{child}</DesktopShell>);
    const status = await screen.findByRole('status', { name: 'Sign-in storage' });
    expect(status.textContent).toMatch(/protects nothing/);
    expect(status.textContent).toMatch(/sign in again next time/);
    fireEvent.click(within(status).getByRole('button', { name: 'Retry' }));
    await waitFor(() => {
      expect(screen.getByRole('status', { name: 'Sign-in storage' }).textContent).toMatch(/sealed by the system/);
    });
    expect(storageRetry).toHaveBeenCalledOnce();
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
  });

  it('says the data directory is not private to the person, as its own message', async () => {
    install({ profiles: () => Promise.resolve(view({ storage: { kind: 'session-only', reason: 'unsafe-root' } })) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByRole('status', { name: 'Sign-in storage' })).textContent).toMatch(/data directory is not private to you/);
  });

  it('says what DPAPI protects from, and what it does not', async () => {
    install({ profiles: () => Promise.resolve(view({ platform: 'win32' })) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByRole('status', { name: 'Sign-in storage' })).textContent).toMatch(/not from other apps running as you/);
  });
});

describe('with a server active', () => {
  const active = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A });

  it('warns in the sign-in form and offers to quit when the saved sign-in needs a keyring restart', async () => {
    const keyringQuit = vi.fn(() => Promise.resolve());
    const skipped = { ...active, storage: { kind: 'session-only', reason: 'no-keyring' }, keep: false, notice: 'restart-for-keyring' } satisfies ProfilesView;
    install({ profiles: () => Promise.resolve(skipped), keyringQuit });
    render(<DesktopShell><form aria-label="Sign in"><KeepSignIn /></form></DesktopShell>);

    const bar = await screen.findByRole('banner', { name: 'Server' });
    expect(bar.textContent).toContain('Conch couldn’t restore your saved sign-in. Quit Conch, unlock your keyring, and reopen Conch.');
    const form = within(screen.getByRole('form', { name: 'Sign in' }));
    const restart = await form.findByRole('button', { name: 'Quit Conch' });
    expect(form.getByRole<HTMLInputElement>('checkbox', { name: 'Keep me signed in on this computer' }).checked).toBe(false);
    const status = form.getByRole('status', { name: 'Staying signed in' });
    expect(status.textContent).toContain('If you sign in now, your sign-in won’t be kept after Conch closes.');
    expect(status.textContent).not.toContain('you’ll be asked to sign in next time');
    expect(form.getByText('Quit Conch, unlock your keyring, and reopen Conch.')).toBeTruthy();
    expect(form.queryByRole('button', { name: 'Check again' })).toBeNull();
    expect(keyringQuit).not.toHaveBeenCalled();
    fireEvent.click(restart);
    expect(keyringQuit).toHaveBeenCalledOnce();
  });

  it('shows a persistence failure when the tray brings the window back into focus', async () => {
    let current = active;
    install({ profiles: () => Promise.resolve(current) });
    // Keep the polling timer idle so the warning requires a focus refresh.
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    // The client can appear before the profile bar's effect installs the listener.
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    current = { ...active, notice: 'not-kept' };
    await act(() => {
      fireEvent.focus(window);
      return Promise.resolve();
    });
    expect(screen.getByText(/couldn’t save this sign-in to protected storage/)).toBeTruthy();
  });

  // Issue #2725: the server rail beside the client, in place of the strip's
  // Servers button; its Manage servers and Add a server open today's panel.
  it('draws the server rail beside the client; Manage servers and Add a server open the panel, which says switching is private', async () => {
    const two = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true), profile(ID_B, 'b.example', null, false)], active: ID_A });
    install({ profiles: () => Promise.resolve(two) });
    const { container } = render(<DesktopShell>{child}</DesktopShell>);
    const rail = await screen.findByRole('navigation', { name: 'Servers' });
    expect(container.firstElementChild).toBe(rail);
    expect(within(rail).getAllByRole('listitem').map((item) => within(item).getByRole('button').getAttribute('aria-label'))).toEqual([
      'chat.example.org — ada',
      'b.example — not signed in',
    ]);
    expect(within(screen.getByRole('banner', { name: 'Server' })).queryByRole('button', { name: 'Servers' })).toBeNull();
    const manage = within(rail).getByRole('button', { name: 'Manage servers' });
    expect(manage.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(manage);
    expect(manage.getAttribute('aria-expanded')).toBe('true');
    const panel = screen.getByRole('region', { name: 'Servers' });
    expect(panel.textContent).toContain('Switching is private: neither server is told about the other.');
    fireEvent.click(manage);
    expect(screen.queryByRole('region', { name: 'Servers' })).toBeNull();
    fireEvent.click(within(rail).getByRole('button', { name: 'Add a server' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('textbox', { name: 'Server address' }));
    });
  });

  // Issue #3037: the rail's Inbox opens one view across every saved server,
  // built from the same profiles view (no other call to main).
  it('opens and closes the inbox from the rail', async () => {
    const two = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true), { ...profile(ID_B, 'b.example', 'grace', false), badges: { unread: false, decisions: 1 } }], active: ID_A });
    install({ profiles: () => Promise.resolve(two) });
    render(<DesktopShell>{child}</DesktopShell>);
    const rail = await screen.findByRole('navigation', { name: 'Servers' });
    const button = within(rail).getByRole('button', { name: 'Inbox' });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(button);
    expect(button.getAttribute('aria-expanded')).toBe('true');
    const inbox = screen.getByRole('region', { name: 'Inbox' });
    expect(within(inbox).getByRole('button', { name: 'b.example — grace: 1 decision waiting' })).toBeTruthy();
    fireEvent.click(within(inbox).getByRole('button', { name: 'Close inbox' }));
    expect(screen.queryByRole('region', { name: 'Inbox' })).toBeNull();
  });

  it('shows the operator sign-in explanation once, including when Servers is open', async () => {
    install({ profiles: () => Promise.resolve({ ...active, notice: 'operator-window-only', storage: { kind: 'session-only', reason: 'unavailable' } }) });
    render(<DesktopShell>{child}</DesktopShell>);
    const note = await screen.findByText(/This operator sign-in lasts only in this window/);
    expect(note.textContent).toContain('12 hours or an hour idle');
    expect(screen.queryByText('sign-in kept until the app closes')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Manage servers' }));
    expect(screen.getAllByText(/This operator sign-in lasts only in this window/)).toHaveLength(1);
  });

  it('shows the client under a strip with the host and the account, and restores the stand-in for a sign-in main holds', async () => {
    install({
      profiles: () => Promise.resolve(active),
      restore: () => Promise.resolve({ ok: true, who: { id: 1, kind: 'human', name: 'ada', role: 'member' }, answer: {} }),
    });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    const bar = screen.getByRole('banner', { name: 'Server' });
    expect(bar.textContent).toContain('chat.example.org');
    expect(bar.textContent).toContain('ada');
    expect(screen.queryByText(/Operator sign-ins aren’t remembered/)).toBeNull();
    expect(serverOrigin()).toBe('https://chat.example.org');
    expect(credentials.read()?.place).toBe('lasting');
  });

  it('keeps an operator’s and a guest’s stand-in with this window, not lasting', async () => {
    install({
      profiles: () => Promise.resolve(active),
      restore: () => Promise.resolve({ ok: true, who: { id: 1, kind: 'human', name: 'op', role: 'operator' }, answer: {} }),
    });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    expect(credentials.read()?.place).toBe('tab');
  });

  it('follows the account once a sign-in binds it', async () => {
    const unbound = view({ profiles: [profile(ID_A, 'chat.example.org', null, true)], active: ID_A });
    let current = unbound;
    install({ profiles: () => Promise.resolve(current) });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    expect(screen.getByRole('banner', { name: 'Server' }).textContent).toContain('not signed in yet');
    current = active;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(screen.getByRole('banner', { name: 'Server' }).textContent).toContain('ada');
  });

  // Issue #3444: the strip asks too, as soon as main says.
  it('follows a removal in the strip as soon as main says the profiles changed', async () => {
    const two = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true), profile(ID_B, 'b.example', 'grace', false)], active: ID_A });
    let current = two;
    const changed = new Set<() => void>();
    install({
      profiles: () => Promise.resolve(current),
      onProfilesChanged: (listener) => {
        changed.add(listener);
        return () => changed.delete(listener);
      },
    });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await act(() => {
      render(<DesktopShell>{child}</DesktopShell>);
      return Promise.resolve();
    });
    await act(() => Promise.resolve());
    expect(screen.getByRole('button', { name: /b\.example/ })).toBeDefined();
    current = active;
    await act(async () => {
      for (const listener of changed) listener();
      await Promise.resolve();
    });
    expect(screen.queryByRole('button', { name: /b\.example/ })).toBeNull();
  });

  it('removes a server only after a confirmation that says what is deleted', async () => {
    const two = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true), profile(ID_B, 'b.example', 'grace', false)], active: ID_A });
    const profileRemove = vi.fn(() => Promise.resolve(true));
    install({ profiles: () => Promise.resolve(two), profileRemove });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Remove b.example…' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Remove b.example' });
    expect(dialog.textContent).toMatch(/deletes its saved sign-in/);
    expect(profileRemove).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Keep' }));
    expect(profileRemove).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Remove b.example…' }));
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Remove b.example' }));
    await waitFor(() => {
      expect(profileRemove).toHaveBeenCalledWith(ID_B);
    });
  });

  it('renames with a display label only', async () => {
    const profileRename = vi.fn(() => Promise.resolve(true));
    install({ profiles: () => Promise.resolve(active), profileRename });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Rename chat.example.org' }));
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Work' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save name' }));
    await waitFor(() => {
      expect(profileRename).toHaveBeenCalledWith(ID_A, 'Work');
    });
  });

  it('says when the server could not confirm a sign-out', async () => {
    install({ profiles: () => Promise.resolve(view({ ...active, notice: 'revocation-unsent' })) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByRole('banner', { name: 'Server' })).textContent).toMatch(/may still be active there\. To end it, .*Settings → Your sign-ins and choose End this sign-in/);
  });

  it('names the server and tells users how to end a saved sign-in', async () => {
    install({ profiles: () => Promise.resolve(view({ ...active, notice: 'legacy-not-ended' })) });
    render(<DesktopShell>{child}</DesktopShell>);
    const line =
      'A saved sign-in for chat.example.org may still be active. Sign in to that server with the same account and open Settings → Your sign-ins. If you recognize the sign-in by its label and the date next to “since”, choose End this sign-in. You can also choose Sign out everywhere in Settings or ask an operator to revoke the sign-in.';
    expect((await screen.findByRole('banner', { name: 'Server' })).textContent).toContain(line);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    expect((await screen.findByRole('region', { name: 'Servers' })).textContent).toContain(line);
  });
});

// The integration list; the server rail's list (issue #2725) is not it.
async function integrationList(): Promise<HTMLElement> {
  return within(await screen.findByRole('region', { name: 'What works on this desktop' })).findByRole('list');
}

describe('the desktop app settings (issue #1587)', () => {
  const active = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A });
  const settings = (over: Partial<DesktopSettingsView> = {}): DesktopSettingsView => ({ closeToTray: false, launchAtLogin: false, trayWorking: false, trayDetected: false, trayConfirmed: false, launchAvailable: true, serverRailExpanded: false, checkForUpdates: true, checkOtherServers: true, notifyOtherServers: true, ...over });

  function installSettings(first: DesktopSettingsView, settingsSet: DesktopSettingsBridge['settingsSet'], platform = 'linux'): void {
    install({ profiles: () => Promise.resolve({ ...active, platform }) });
    const base = window.conchDesktop;
    Object.defineProperty(window, 'conchDesktop', { value: { ...base, settings: () => Promise.resolve(first), settingsSet }, configurable: true, writable: true });
  }

  async function open(): Promise<void> {
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Desktop app' }));
    await screen.findByRole('heading', { name: 'Desktop app' });
  }

  it('shows both settings, and the tray choice disabled with its reason while no tray works', async () => {
    installSettings(settings(), () => Promise.reject(new Error('unexpected')));
    await open();
    expect(screen.getByRole('radio', { name: 'Quit Conch' })).toHaveProperty('checked', true);
    const tray = screen.getByRole('radio', { name: 'Keep running in the tray' });
    expect(tray).toHaveProperty('disabled', true);
    expect(screen.getByText('No tray is available on this desktop')).toBeDefined();
    expect(screen.getByRole('checkbox', { name: 'Open Conch when I log in' })).toHaveProperty('checked', false);
  });

  // Issue #2905: the update check is on by default and the person can turn it off.
  it('turns "Check for updates automatically" off through main', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ checkForUpdates: false }) }));
    installSettings(settings(), settingsSet);
    await open();
    const box = screen.getByRole('checkbox', { name: 'Check for updates automatically' });
    expect(box).toHaveProperty('checked', true);
    fireEvent.click(box);
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ checkForUpdates: false });
    });
    await waitFor(() => {
      expect(screen.getByRole('checkbox', { name: 'Check for updates automatically' })).toHaveProperty('checked', false);
    });
  });

  // Issue #2727: the rail's badge poll is on by default and the person can turn it off.
  it('turns "Check my other servers for new messages" off through main', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ checkOtherServers: false }) }));
    installSettings(settings(), settingsSet);
    await open();
    const box = screen.getByRole('checkbox', { name: 'Check my other servers for new messages' });
    expect(box).toHaveProperty('checked', true);
    fireEvent.click(box);
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ checkOtherServers: false });
    });
    await waitFor(() => {
      expect(screen.getByRole('checkbox', { name: 'Check my other servers for new messages' })).toHaveProperty('checked', false);
    });
  });

  // Issue #3037: notices about the other servers, on by default, need the check.
  it('turns "Notify me about my other servers" off through main, and disables it without the check', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ notifyOtherServers: false }) }));
    installSettings(settings(), settingsSet);
    await open();
    const box = screen.getByRole('checkbox', { name: 'Notify me about my other servers' });
    expect(box).toHaveProperty('checked', true);
    expect(box).toHaveProperty('disabled', false);
    fireEvent.click(box);
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ notifyOtherServers: false });
    });
    await waitFor(() => {
      expect(screen.getByRole('checkbox', { name: 'Notify me about my other servers' })).toHaveProperty('checked', false);
    });
  });

  it('disables "Notify me about my other servers" while the check is off, and says why', async () => {
    installSettings(settings({ checkOtherServers: false }), vi.fn());
    await open();
    const box = screen.getByRole('checkbox', { name: 'Notify me about my other servers' });
    expect(box).toHaveProperty('disabled', true);
    expect(document.getElementById(box.getAttribute('aria-describedby') ?? '')?.textContent).toContain('Needs “Check my other servers for new messages”.');
  });

  // Issue #3785: a control keeps the focus while main saves, and a second
  // press asks main nothing.
  it.each([
    { role: 'radio', name: 'Keep running in the tray', with: { trayDetected: true } },
    { role: 'radio', name: 'Quit Conch', with: { trayDetected: true, closeToTray: true, trayConfirmed: true } },
    { role: 'button', name: 'Yes, I can see it', with: { trayDetected: true, closeToTray: true } },
    { role: 'button', name: 'No, quit when I close', with: { trayDetected: true, closeToTray: true } },
    { role: 'checkbox', name: 'Open Conch when I log in', with: {} },
    { role: 'checkbox', name: 'Check for updates automatically', with: {} },
    { role: 'checkbox', name: 'Check my other servers for new messages', with: {} },
    { role: 'checkbox', name: 'Notify me about my other servers', with: {} },
  ])('keeps "$name" focusable while main saves, and asks once for two presses', async ({ role, name, with: over }) => {
    const settingsSet = vi.fn(() => held<SettingsResult>());
    installSettings(settings(over), settingsSet);
    await open();
    pressTwice(screen.getByRole(role, { name }));
    expect(settingsSet).toHaveBeenCalledTimes(1);
  });

  it('keeps a choice that cannot be made disabled while main saves', async () => {
    installSettings(settings(), () => held<SettingsResult>());
    await open();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Check for updates automatically' }));
    expect(screen.getByRole('radio', { name: 'Keep running in the tray' })).toHaveProperty('disabled', true);
  });

  it('lets the tray choice be made once a tray works', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ trayWorking: true, trayDetected: true, trayConfirmed: true, closeToTray: true }) }));
    installSettings(settings({ trayWorking: true, trayDetected: true }), settingsSet);
    await open();
    expect(screen.queryByText('No tray is available on this desktop')).toBeNull();
    fireEvent.click(screen.getByRole('radio', { name: 'Keep running in the tray' }));
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ closeToTray: true });
    });
    await waitFor(() => {
      expect(screen.getByRole('radio', { name: 'Keep running in the tray' })).toHaveProperty('checked', true);
    });
  });

  it('after the tray is chosen, asks whether the icon can be seen, and confirms on yes', async () => {
    const settingsSet = vi.fn((change: Parameters<DesktopSettingsBridge['settingsSet']>[0]): Promise<SettingsResult> =>
      Promise.resolve({ ok: true, view: settings({ closeToTray: true, trayDetected: true, trayConfirmed: change.trayConfirmed === true, trayWorking: change.trayConfirmed === true }) }),
    );
    installSettings(settings({ closeToTray: true, trayDetected: true }), settingsSet);
    await open();
    expect(screen.getByText('Can you see the Conch icon in your panel?')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Yes, I can see it' }));
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ trayConfirmed: true });
    });
    await waitFor(() => {
      expect(screen.queryByText('Can you see the Conch icon in your panel?')).toBeNull();
    });
  });

  it('turns the tray choice off again on no', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ trayDetected: true }) }));
    installSettings(settings({ closeToTray: true, trayDetected: true }), settingsSet);
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'No, quit when I close' }));
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ closeToTray: false });
    });
  });

  it('says so when main finds no tray host', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: false, reason: 'no-tray' }));
    installSettings(settings({ trayDetected: true }), settingsSet);
    await open();
    fireEvent.click(screen.getByRole('radio', { name: 'Keep running in the tray' }));
    expect((await screen.findByRole('alert')).textContent).toMatch(/No tray is available/);
  });

  it('asks main to turn launch at login on, and says why when main refuses', async () => {
    const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: false, reason: 'foreign-file' }));
    installSettings(settings(), settingsSet);
    await open();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Open Conch when I log in' }));
    await waitFor(() => {
      expect(settingsSet).toHaveBeenCalledWith({ launchAtLogin: true });
    });
    expect((await screen.findByRole('alert')).textContent).toMatch(/left alone/);
    expect(screen.getByRole('checkbox', { name: 'Open Conch when I log in' })).toHaveProperty('checked', false);
  });

  it('says so, not nothing, when the build cannot launch at login', async () => {
    installSettings(settings({ launchAvailable: false }), () => Promise.reject(new Error('unexpected')));
    await open();
    expect(screen.getByRole('checkbox', { name: 'Open Conch when I log in' })).toHaveProperty('disabled', true);
    expect(screen.getByText(/Only an installed copy of Conch/)).toBeDefined();
  });

  it('explains what Windows supports in settings and the integration list', async () => {
    installSettings(settings({ launchAvailable: false, launchUnavailable: 'launch-unsupported' }), () => Promise.reject(new Error('unexpected')), 'win32');
    const rows: readonly IntegrationRow[] = [
      { id: 'launch', state: 'unavailable', why: 'launch-unsupported' },
      { id: 'capture', state: 'unavailable', why: 'capture-unsupported' },
      { id: 'storage', state: 'working' },
    ];
    Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, integrations: () => Promise.resolve({ rows }) }, configurable: true, writable: true });
    await open();
    const launchAtLogin = screen.getByRole('checkbox', { name: 'Open Conch when I log in' });
    expect(launchAtLogin).toHaveProperty('disabled', true);
    expect(launchAtLogin).toHaveProperty('checked', false);
    expect(screen.getByText('Open at login is not available on Windows yet.')).toBeDefined();
    const list = await integrationList();
    expect(list.textContent).toContain('Open at login is not available on Windows yet.');
    expect(list.textContent).toContain('Screen sharing is not available in this desktop app yet.');
    expect(list.textContent).toContain('sealed by Windows (DPAPI)');
  });

  it('says Windows notifications are on when the app window is hidden', async () => {
    install({ profiles: () => Promise.resolve({ ...active, platform: 'win32' }) });
    const noop = () => undefined;
    render(
      <DesktopShell>
        <NotificationSettings policy="all" native permission="granted" supported onPolicy={noop} onEnable={noop}
          push={{ state: { kind: 'unsupported' }, failure: null, onEnable: noop, onDisable: noop }} />
      </DesktopShell>,
    );
    expect(await screen.findByText(/notifications are on when the Conch window is hidden\./)).toBeDefined();
    expect(screen.getByText('Notifications when Conch is closed are not available in the desktop app.')).toBeDefined();
  });

  describe('Save diagnostics (issue #2084)', () => {
    const snapshotId = '0123456789abcdef0123456789abcdef';
    const bundle = 'Conch desktop diagnostics\nconch-desktop: one';

    it('shows the exact text first, and writes nothing until Save is clicked', async () => {
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      const diagnosticsPreview = vi.fn(() => Promise.resolve({ id: snapshotId, text: bundle }));
      const diagnosticsSave = vi.fn(() => Promise.resolve('saved' as const));
      Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, diagnosticsPreview, diagnosticsSave }, configurable: true, writable: true });
      await open();
      expect(diagnosticsPreview).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button', { name: 'Save diagnostics…' }));
      const shown = await screen.findByRole('textbox', { name: 'What the file will contain' });
      expect(shown).toHaveProperty('value', bundle);
      expect(shown).toHaveProperty('readOnly', true);
      expect(diagnosticsSave).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button', { name: 'Save to a file…' }));
      await waitFor(() => {
        expect(diagnosticsSave).toHaveBeenCalledExactlyOnceWith(snapshotId);
      });
      expect(await screen.findByText('Saved.')).toBeDefined();
    });

    it('says so when the save fails, and shows nothing when the bridge has no diagnostics', async () => {
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      const diagnosticsSave = vi.fn(() => Promise.resolve('failed' as const));
      Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, diagnosticsPreview: () => Promise.resolve({ id: snapshotId, text: bundle }), diagnosticsSave }, configurable: true, writable: true });
      await open();
      fireEvent.click(screen.getByRole('button', { name: 'Save diagnostics…' }));
      await screen.findByRole('textbox', { name: 'What the file will contain' });
      fireEvent.click(screen.getByRole('button', { name: 'Save to a file…' }));
      expect(await screen.findByText('Could not save the diagnostics. Open a new preview and try again.')).toBeDefined();
    });

    it('is absent where main has no diagnostics', async () => {
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      await open();
      expect(screen.queryByRole('button', { name: 'Save diagnostics…' })).toBeNull();
    });
  });

  describe('what works on this desktop (issue #1593)', () => {
    const states: readonly IntegrationRow[] = [
      { id: 'tray', state: 'unavailable', why: 'no-tray-host' },
      { id: 'notifications', state: 'working' },
      { id: 'lock', state: 'unavailable', why: 'lock-unobserved' },
      { id: 'capture', state: 'unknown', why: 'portal-unasked' },
      { id: 'storage', state: 'working' },
    ];

    function installIntegrations(rows: readonly IntegrationRow[]): void {
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      const base = window.conchDesktop;
      Object.defineProperty(window, 'conchDesktop', { value: { ...base, integrations: () => Promise.resolve({ rows }) }, configurable: true, writable: true });
    }

    it('lists each row with its state and a sentence, the lock one in plain words', async () => {
      installIntegrations(states);
      await open();
      const list = await integrationList();
      const items = within(list).getAllByRole('listitem');
      expect(items).toHaveLength(5);
      expect(items[0]?.textContent).toMatch(/^Tray icon: Not available here\./);
      expect(items[1]?.textContent).toMatch(/^Notifications: Working\./);
      expect(items[2]?.textContent).toBe('Screen lock: Not available here. Conch can’t tell when your screen locks on this desktop: locking won’t mute you, and notification text stays hidden.');
      expect(items[3]?.textContent).toMatch(/^Screen sharing: Unknown\./);
    });

    it('copies the list as plain text, and says so', async () => {
      installIntegrations(states);
      const writeText = vi.fn(() => Promise.resolve());
      Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
      await open();
      fireEvent.click(await screen.findByRole('button', { name: 'Copy this list' }));
      await waitFor(() => {
        expect(writeText).toHaveBeenCalledOnce();
      });
      const text = (writeText.mock.calls as unknown as string[][])[0]?.[0] ?? '';
      expect(text.split('\n')).toHaveLength(6);
      expect(text).toMatch(/^Conch desktop: what works here\nTray icon: Not available here\./);
      expect(text).toMatch(/Screen lock: Not available here\. Conch can’t tell when your screen locks/);
      expect((await screen.findByRole('status')).textContent).toBe('Copied.');
    });

    it('says so when the clipboard refuses', async () => {
      installIntegrations(states);
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: () => Promise.reject(new Error('no')) }, configurable: true });
      await open();
      fireEvent.click(await screen.findByRole('button', { name: 'Copy this list' }));
      expect((await screen.findByRole('status')).textContent).toMatch(/Could not copy/);
    });

    it('asks again when the settings view changes, so the list is not stale', async () => {
      let n = 0;
      const lines = [
        [{ id: 'tray', state: 'unavailable', why: 'no-tray-host' }],
        [{ id: 'tray', state: 'working' }],
      ] as const;
      const integrations = vi.fn((): Promise<{ rows: readonly IntegrationRow[] }> => Promise.resolve({ rows: lines[Math.min(n++, 1)] ?? [] }));
      const settingsSet = vi.fn((): Promise<SettingsResult> => Promise.resolve({ ok: true, view: settings({ launchAtLogin: true }) }));
      installSettings(settings(), settingsSet);
      Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, integrations }, configurable: true, writable: true });
      await open();
      expect(within(await integrationList()).getAllByRole('listitem')[0]?.textContent).toMatch(/^Tray icon: Not available here\./);
      fireEvent.click(screen.getByRole('checkbox', { name: 'Open Conch when I log in' }));
      await waitFor(() => {
        expect(within(screen.getByRole('region', { name: 'What works on this desktop' })).getAllByRole('listitem')[0]?.textContent).toMatch(/^Tray icon: Working\./);
      });
      expect(integrations).toHaveBeenCalledTimes(2);
    });

    it('asks again when Copy is clicked, and copies what main now says', async () => {
      let n = 0;
      const integrations = vi.fn((): Promise<{ rows: readonly IntegrationRow[] }> => Promise.resolve({ rows: n++ === 0 ? [{ id: 'tray', state: 'unavailable', why: 'no-tray-host' }] : [{ id: 'tray', state: 'working' }] }));
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, integrations }, configurable: true, writable: true });
      const writeText = vi.fn(() => Promise.resolve());
      Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
      await open();
      fireEvent.click(await screen.findByRole('button', { name: 'Copy this list' }));
      await waitFor(() => {
        expect(writeText).toHaveBeenCalledOnce();
      });
      expect(integrations).toHaveBeenCalledTimes(2);
      expect((writeText.mock.calls as unknown as string[][])[0]?.[0]).toMatch(/\nTray icon: Working\./);
    });

    it('copies the list it holds when main cannot answer the second time', async () => {
      let n = 0;
      const integrations = vi.fn((): Promise<{ rows: readonly IntegrationRow[] }> => (n++ === 0 ? Promise.resolve({ rows: states }) : Promise.reject(new Error('gone'))));
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      Object.defineProperty(window, 'conchDesktop', { value: { ...window.conchDesktop, integrations }, configurable: true, writable: true });
      const writeText = vi.fn(() => Promise.resolve());
      Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
      await open();
      fireEvent.click(await screen.findByRole('button', { name: 'Copy this list' }));
      await waitFor(() => {
        expect(writeText).toHaveBeenCalledOnce();
      });
      expect(((writeText.mock.calls as unknown as string[][])[0]?.[0] ?? '').split('\n')).toHaveLength(6);
    });

    it('says the plain thing for the new codes', async () => {
      installIntegrations([
        { id: 'lock', state: 'unknown', why: 'lock-checking' },
        { id: 'voiceHelper', state: 'unavailable', why: 'helper-failed' },
        { id: 'talkKey', state: 'unknown', why: 'key-not-configured' },
        { id: 'capture', state: 'working' },
      ]);
      await open();
      const items = within(await integrationList()).getAllByRole('listitem');
      expect(items[0]?.textContent).toBe('Screen lock: Unknown. Conch is still checking whether it can tell when your screen locks.');
      expect(items[1]?.textContent).toMatch(/^Voice helper: Not available here\. The voice helper stopped because of a problem/);
      expect(items[2]?.textContent).toMatch(/^Talk key: Unknown\. No talk key is set up yet, so set one in voice settings/);
      expect(items[3]?.textContent).toBe('Screen sharing: Working. This desktop offers screen sharing, and shows its own picker first.');
    });

    it('shows no list when the bridge cannot say (an older preload)', async () => {
      installSettings(settings(), () => Promise.reject(new Error('unexpected')));
      await open();
      expect(screen.queryAllByRole('list').filter((list) => list.closest('nav') === null)).toEqual([]);
      expect(screen.queryByRole('button', { name: 'Copy this list' })).toBeNull();
    });
  });

  it('shows no section when the bridge has no settings (an older preload)', async () => {
    install({ profiles: () => Promise.resolve(active) });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Desktop app' }));
    expect(screen.queryByRole('heading', { name: 'Desktop app' })).toBeNull();
  });
});

describe('the browser reply type', () => {
  it('is still the bridge’s', () => {
    const reply: BridgeReply = { kind: 'none' };
    expect(reply.kind).toBe('none');
  });
});

describe('server compatibility (issue #946)', () => {
  const on = (over: Partial<CompatView>) => view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A, compat: compat(over) });

  it('shows the client on a supported server, and no warning', async () => {
    install({ profiles: () => Promise.resolve(on({})) });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(screen.queryByText(/has not been tested/)).toBeNull();
  });

  // The paused row never links anywhere itself (#2594 security review; issue
  // #2905): main opens the page, the server's release only when GitHub listed
  // it, the releases list otherwise.
  it.each([
    ['no update state', undefined, 'Get the app release that matches this server'],
    ['the server’s release not found', { status: 'available', newest: 'v9.9.10', server: null, show: true } as const, 'Get the app release that matches this server'],
    ['the server’s release found', { status: 'available', newest: 'v9.9.10', server: 'v9.9.9', show: true } as const, 'Get Conch v9.9.9 for this server'],
  ])('puts both versions and the update button on the paused server row (%s)', async (_name, upgrade, label) => {
    const server = 'v9.9.9';
    const restore = vi.fn(() => Promise.resolve({ ok: false as const, kind: 'unauthorized' as const, status: 401 }));
    install({ profiles: () => Promise.resolve(on({ state: 'unsupported', server, desktop: '1.2.3' })), restore });
    const upgradeOpenServer = vi.fn(() => Promise.resolve());
    if (upgrade !== undefined) {
      const base = window.conchDesktop;
      const upgradeBridge: DesktopUpgradeBridge = {
        upgradeState: () => Promise.resolve(upgrade),
        upgradeOpen: () => Promise.resolve(),
        upgradeOpenServer,
        upgradeDismiss: () => Promise.resolve(),
        onUpgradeState: () => () => undefined,
      };
      Object.defineProperty(window, 'conchDesktop', { value: { ...base, ...upgradeBridge }, configurable: true, writable: true });
    }
    render(<DesktopShell>{child}</DesktopShell>);
    const row = within(await screen.findByRole('listitem'));
    expect(row.getByRole('alert').textContent).toBe(`This app (1.2.3) hasn’t been tested with this server version (${server}).`);
    const update = await row.findByRole('button', { name: label });
    expect(row.queryByRole('link', { name: label })).toBeNull();
    fireEvent.click(update);
    if (upgrade !== undefined) expect(upgradeOpenServer).toHaveBeenCalledOnce();
    expect(row.getByText('If you have a saved sign-in, you’re still signed in, waiting for a compatible version.')).toBeTruthy();
    expect(row.queryByText('not signed in yet')).toBeNull();
    expect(screen.queryByText('the client')).toBeNull();
    expect(screen.queryByLabelText('Password')).toBeNull();
    expect(restore).not.toHaveBeenCalled();
  });

  it('puts the paused row first and explains the development compatibility list with the fields collapsed', async () => {
    const compatView = compat({ state: 'unsupported', desktop: '0.0.0-dev+123abcd', server: 'v9.9.9' });
    install({
      profiles: () => Promise.resolve(view({
        profiles: [profile(ID_B, 'b.example', 'ada', false), profile(ID_A, 'a.example', null, true)],
        active: ID_A,
        compat: compatView,
      })),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
    });
    render(<DesktopShell>{child}</DesktopShell>);
    const [first] = await screen.findAllByRole('listitem');
    if (first === undefined) throw new Error('no saved server rows');
    const row = within(first);
    expect(row.getByRole('alert').textContent).toBe('This app (0.0.0-dev+123abcd) hasn’t been tested with this server version (v9.9.9).');
    expect(row.getByText(/This is a test build.*build\/compat\.json is missing/)).toBeTruthy();
    expect(row.queryByRole('button', { name: 'Get the app release that matches this server' })).toBeNull();
    expect(row.queryByText(/signed in, waiting for a compatible version/)).toBeNull();
    // Review of #2584: the row Nick saw had no bound account; it never says
    // "not signed in yet" while paused.
    expect(row.queryByText('not signed in yet')).toBeNull();
    const disclosure = screen.getByText('Add a server or open an invite').closest('details');
    expect(disclosure?.open).toBe(false);
  });

  it('says "unknown" for a server that named no version', async () => {
    install({ profiles: () => Promise.resolve(on({ state: 'unsupported', server: null })) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByText(/hasn’t been tested/)).textContent).toMatch(/version \(unknown\)/);
  });

  it('says a server that did not answer could not be checked, and Check again asks main to recheck it', async () => {
    // A release version, so the no-link assertion below can fail.
    const current = on({ state: 'unreachable', desktop: '1.2.3' });
    const storageRetry = vi.fn(() => Promise.resolve(current));
    install({ profiles: () => Promise.resolve(current), storageRetry });
    render(<DesktopShell>{child}</DesktopShell>);
    const row = within(await screen.findByRole('listitem'));
    expect(row.getByRole('alert').textContent).toMatch(/could not be read because it did not answer/);
    expect(row.queryByRole('button', { name: 'Get the app release that matches this server' })).toBeNull();
    expect(screen.queryByText('the client')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
    await waitFor(() => {
      expect(storageRetry).toHaveBeenCalledOnce();
    });
  });

  it('offers no hand-off of an invite code for the blocked profile, and leaves the address empty', async () => {
    const CODE = 'CANARY-code-1';
    const handle = `invite-${'0'.repeat(32)}`;
    const inviteCheck = vi.fn(() =>
      Promise.resolve<InviteCheck>({
        ok: true,
        handle,
        origin: 'https://chat.example.org',
        host: 'chat.example.org',
        profiles: [{ id: ID_A, label: 'Work', account: 'ada', active: true }],
        voice: false,
      }),
    );
    const inviteAccept = vi.fn(() => Promise.resolve({ ok: true, switched: false } as const));
    const inviteTake = vi.fn(() => Promise.resolve(CODE));
    install({ profiles: () => Promise.resolve(on({ state: 'unsupported' })), inviteCheck, inviteAccept, inviteTake });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByText('Add a server or open an invite'));
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: `https://chat.example.org/app/#/invite/${CODE}` } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    const group = await screen.findByRole('group', { name: 'Open this invite' });
    expect(within(group).queryByRole('button', { name: /Open with Work/ })).toBeNull();
    expect(group.textContent).toMatch(/release is not supported/);
    expect(within(group).getByRole('button', { name: 'Open as a new server entry' })).toBeTruthy();
    expect(inviteAccept).not.toHaveBeenCalled();
    expect(inviteTake).not.toHaveBeenCalled();
    expect(window.location.hash).toBe('');
  });

  it('opens the add options when an invite arrives on the paused screen', async () => {
    install({
      profiles: () => Promise.resolve(on({ state: 'unsupported' })),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
      inviteArrived: () => Promise.resolve({ ok: false, refusal: 'type' }),
    });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('The desktop app could not read that link.');
    expect(screen.getByText('Add a server or open an invite').closest('details')?.open).toBe(true);
  });

  it('lets the person go to another saved server from the unsupported state', async () => {
    const profileSwitch = vi.fn(() => Promise.resolve(true));
    install({
      profiles: () => Promise.resolve(view({ profiles: [profile(ID_A, 'a.example', 'ada', true), profile(ID_B, 'b.example', null, false)], active: ID_A, compat: compat({ state: 'unsupported' }) })),
      profileSwitch,
    });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Switch to b.example' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenCalledWith(ID_B);
    });
  });

  it('shows the development warning persistently, and the untested version on an unlisted server it let through', async () => {
    install({ profiles: () => Promise.resolve(on({ state: 'unlisted', server: 'v9.9.9', override: true })) });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    const note = screen.getByRole('note', { name: 'Development build' });
    expect(note.textContent).toMatch(/not on the tested list are allowed/);
    expect(note.textContent).toMatch(/version \(v9\.9\.9\) has not been tested with this app \(0\.0\.0\)/);
  });

  it('shows the development warning on the server list too', async () => {
    install({ profiles: () => Promise.resolve(view({ compat: compat({ state: 'none', server: null, override: true }) })) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect((await screen.findByRole('note', { name: 'Development build' })).textContent).toMatch(/allowed/);
  });

  it('shows an answer that was not what the app expects as an incompatibility, not a network error', async () => {
    install({ profiles: () => Promise.resolve(on({ invalid: 'channels' })) });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    const alert = screen.getByRole('alert');
    expect(alert.textContent).toMatch(/channels/);
    expect(alert.textContent).toMatch(/incompatib/i);
    expect(alert.textContent).toMatch(/v1\.0\.0/);
  });
});

describe('the update notice (issue #1600)', () => {
  const updated = { updateState: () => Promise.resolve({ updated: true, version: '0.1.0-alpha.18' }), updateRestart: () => Promise.resolve(), onUpdateState: () => () => undefined };

  it.each([
    ['the server list', view()],
    ['the recovery screen', view({ recovery: true })],
    ['the blocked screen', view({ profiles: [profile(ID_A, 'a.example', null, true)], active: ID_A, compat: compat({ state: 'unsupported' }) })],
  ] as const)('is shown on %s', async (_name, shown) => {
    install({ profiles: () => Promise.resolve(shown), ...updated });
    render(<DesktopShell>{child}</DesktopShell>);
    expect(await screen.findByText('Conch was updated to 0.1.0-alpha.18. Restart when you’re ready.')).toBeTruthy();
    expect(screen.queryByText('the client')).toBeNull();
  });
});

describe('opening an invite link (issue #1591)', () => {
  const active = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A });
  const CODE = 'CANARY-code-1';
  const HANDLE = `invite-${'0'.repeat(32)}`;
  const LINK = `https://chat.example.org/app/#/invite/${CODE}`;

  function checkFor(over: Partial<Extract<InviteCheck, { ok: true }>> = {}): InviteCheck {
    return {
      ok: true,
      handle: HANDLE,
      origin: 'https://chat.example.org',
      host: 'chat.example.org',
      profiles: [{ id: ID_A, label: 'Work', account: 'ada', active: false }],
      voice: false,
      ...over,
    };
  }

  it('takes the staged code once, before the client mounts, and hands it to the client in the address', async () => {
    const inviteTake = vi.fn().mockResolvedValueOnce(CODE).mockResolvedValue(null);
    install({ profiles: () => Promise.resolve(active), inviteTake });
    const seen: string[] = [];
    function Client() {
      seen.push(window.location.hash);
      return <p>the client</p>;
    }
    render(
      <DesktopShell>
        <Client />
      </DesktopShell>,
    );
    await screen.findByText('the client');
    expect(inviteTake).toHaveBeenCalledOnce();
    expect(seen[0]).toBe(`#/invite/${CODE}`);
    // The code is not in the page's text.
    expect(document.body.textContent).not.toContain('CANARY');
  });

  it('hands over nothing when main has no code for this profile', async () => {
    const inviteTake = vi.fn(() => Promise.resolve(null));
    install({ profiles: () => Promise.resolve(active), inviteTake });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    expect(inviteTake).toHaveBeenCalledOnce();
    expect(window.location.hash).toBe('');
  });

  it('does not stop the client when taking fails', async () => {
    install({ profiles: () => Promise.resolve(active), inviteTake: () => Promise.reject(new Error('refused')) });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    expect(window.location.hash).toBe('');
  });

  it('shows the server and the saved profile with its account, and acts only on a click', async () => {
    const inviteCheck = vi.fn(() => Promise.resolve(checkFor()));
    const inviteAccept = vi.fn(() => Promise.resolve({ ok: true, switched: true } as const));
    const profileSwitch = vi.fn(() => Promise.resolve(true));
    const profileAdd = vi.fn();
    install({ profiles: () => Promise.resolve(view()), inviteCheck, inviteAccept, profileSwitch, profileAdd });
    render(<DesktopShell>{child}</DesktopShell>);
    const field = await screen.findByLabelText('Invite link');
    fireEvent.change(field, { target: { value: LINK } });
    const address = screen.getByLabelText('Server address');
    await act(() => {
      fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
      address.focus();
      return Promise.resolve();
    });
    const group = screen.getByRole('group', { name: 'Open this invite' });
    expect(document.activeElement).toBe(address);
    expect(group.textContent).toContain('This invite is for https://chat.example.org.');
    expect(inviteCheck).toHaveBeenCalledWith(LINK);
    // The link and its code are gone from the page; nothing has happened.
    expect((field as HTMLInputElement).value).toBe('');
    expect(document.body.textContent).not.toContain('CANARY');
    expect(inviteAccept).not.toHaveBeenCalled();
    expect(profileSwitch).not.toHaveBeenCalled();
    expect(profileAdd).not.toHaveBeenCalled();
    fireEvent.click(within(group).getByRole('button', { name: 'Open with Work (signed in as ada)' }));
    await waitFor(() => {
      expect(inviteAccept).toHaveBeenCalledWith(HANDLE, { profile: ID_A });
    });
    expect(profileSwitch).not.toHaveBeenCalled();
    expect(profileAdd).not.toHaveBeenCalled();
    await screen.findByText('Opening…');
  });

  it('offers to add the server when none is saved for it, and adds only on the click', async () => {
    const inviteAccept = vi.fn(() => Promise.resolve({ ok: true, switched: true } as const));
    install({ profiles: () => Promise.resolve(view()), inviteCheck: () => Promise.resolve(checkFor({ profiles: [] })), inviteAccept });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: LINK } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    const group = await screen.findByRole('group', { name: 'Open this invite' });
    expect(inviteAccept).not.toHaveBeenCalled();
    fireEvent.click(within(group).getByRole('button', { name: 'Add this server and open the invite' }));
    await waitFor(() => {
      expect(inviteAccept).toHaveBeenCalledWith(HANDLE, { add: true });
    });
  });

  it('says voice will be left, and declining changes nothing and spends the handle', async () => {
    const inviteCancel = vi.fn(() => Promise.resolve(true));
    const inviteAccept = vi.fn();
    install({ profiles: () => Promise.resolve(view()), inviteCheck: () => Promise.resolve(checkFor({ voice: true })), inviteAccept, inviteCancel });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: LINK } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    const group = await screen.findByRole('group', { name: 'Open this invite' });
    expect(within(group).getByRole('status').textContent).toMatch(/Voice is running\. .* leaves voice/);
    fireEvent.click(within(group).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(inviteCancel).toHaveBeenCalledWith(HANDLE);
    });
    expect(inviteAccept).not.toHaveBeenCalled();
    expect(screen.queryByRole('group', { name: 'Open this invite' })).toBeNull();
  });

  it('opens the invite without a switch for the profile in force: takes the code and hands it to the client', async () => {
    const inviteTake = vi.fn().mockResolvedValueOnce(null).mockResolvedValueOnce(CODE).mockResolvedValue(null);
    const inviteAccept = vi.fn(() => Promise.resolve({ ok: true, switched: false } as const));
    const profileSwitch = vi.fn();
    install({
      profiles: () => Promise.resolve(active),
      inviteCheck: () => Promise.resolve(checkFor({ profiles: [{ id: ID_A, label: 'Work', account: 'ada', active: true }] })),
      inviteAccept,
      inviteTake,
      profileSwitch,
    });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    fireEvent.click(screen.getByRole('button', { name: 'Manage servers' }));
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: LINK } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Open with Work (signed in as ada)' }));
    await waitFor(() => {
      expect(window.location.hash).toBe(`#/invite/${CODE}`);
    });
    expect(profileSwitch).not.toHaveBeenCalled();
    expect(inviteTake).toHaveBeenCalledTimes(2);
  });

  it.each([
    ['scheme', /secure \(https\) address/],
    ['userinfo', /user name or password/],
    ['host', /look-alike characters/],
    ['code', /code in that link/],
  ] as const)('says why a link was refused (%s) without repeating it', async (refusal, words) => {
    install({ profiles: () => Promise.resolve(view()), inviteCheck: () => Promise.resolve({ ok: false, refusal }) });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: LINK } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    await waitFor(() => {
      expect(screen.getAllByRole('alert').map((a) => a.textContent).join(' ')).toMatch(words);
    });
    expect(document.body.textContent).not.toContain('CANARY');
    expect(screen.queryByRole('group', { name: 'Open this invite' })).toBeNull();
  });

  // A conch:// link (issue #1592): main has checked it; the page is handed
  // the same answer as a pasted link gets, and acts only on a click.
  it('shows a link that arrived before the page did, as the same choice, and does nothing until the click', async () => {
    const inviteArrived = vi.fn().mockResolvedValueOnce(checkFor()).mockResolvedValue(null);
    const inviteAccept = vi.fn(() => Promise.resolve({ ok: true, switched: true } as const));
    const profileSwitch = vi.fn();
    const profileAdd = vi.fn();
    install({ profiles: () => Promise.resolve(view()), inviteCheck: () => Promise.reject(new Error('unexpected')), inviteArrived, onInviteArrived: () => () => undefined, inviteAccept, profileSwitch, profileAdd });
    const scroll = vi.fn();
    const prototype = Element.prototype;
    const original = Object.getOwnPropertyDescriptor(prototype, 'scrollIntoView');
    Object.defineProperty(prototype, 'scrollIntoView', { configurable: true, value: scroll });
    const group = await (async () => {
      try {
        render(<DesktopShell>{child}</DesktopShell>);
        // The choice is in the DOM before the effect focuses and scrolls it.
        return await waitFor(() => {
          const choice = screen.getByRole('group', { name: 'Open this invite' });
          expect(document.activeElement).toBe(choice);
          return choice;
        });
      } finally {
        if (original === undefined) Reflect.deleteProperty(prototype, 'scrollIntoView');
        else Object.defineProperty(prototype, 'scrollIntoView', original);
      }
    })();
    expect(scroll).toHaveBeenCalledExactlyOnceWith({ block: 'nearest' });
    expect(scroll.mock.contexts[0]).toBe(group);
    expect(group.textContent).toContain('This invite is for https://chat.example.org.');
    expect(document.body.textContent).not.toContain('CANARY');
    expect(inviteAccept).not.toHaveBeenCalled();
    expect(profileSwitch).not.toHaveBeenCalled();
    expect(profileAdd).not.toHaveBeenCalled();
    fireEvent.click(within(group).getByRole('button', { name: 'Open with Work (signed in as ada)' }));
    await waitFor(() => {
      expect(inviteAccept).toHaveBeenCalledWith(HANDLE, { profile: ID_A });
    });
  });

  it.each(['on launch', 'while the client is open'])('shows a fixed message for a refused link %s', async (when) => {
    const running = when === 'while the client is open';
    const refusal: InviteCheck = { ok: false, refusal: 'malformed' };
    const inviteArrived = vi.fn().mockResolvedValueOnce(running ? null : refusal);
    let tell: () => void = () => undefined;
    install({
      profiles: () => Promise.resolve(running ? active : view()),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
      inviteArrived,
      onInviteArrived: (listener) => {
        tell = listener;
        return () => undefined;
      },
    });
    render(<DesktopShell>{child}</DesktopShell>);
    if (running) {
      await screen.findByText('the client');
      await waitFor(() => {
        expect(inviteArrived).toHaveBeenCalledOnce();
      });
      inviteArrived.mockResolvedValueOnce(refusal);
      tell();
    }
    const message = await screen.findByText('The desktop app could not read that link.');
    expect(message.getAttribute('role')).toBe('alert');
    expect(screen.queryByRole('group', { name: 'Open this invite' })).toBeNull();
  });

  it.each(['server list', 'client'])('removes the previous invite choices after a refusal on the %s', async (page) => {
    const refusal: InviteCheck = { ok: false, refusal: 'malformed' };
    const inviteArrived = vi.fn().mockResolvedValueOnce(checkFor()).mockResolvedValueOnce(refusal).mockResolvedValue(null);
    const inviteAccept = vi.fn();
    let tell: () => void = () => undefined;
    install({
      profiles: () => Promise.resolve(page === 'client' ? active : view()),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
      inviteArrived,
      onInviteArrived: (listener) => {
        tell = listener;
        return () => undefined;
      },
      inviteAccept,
    });
    render(<DesktopShell>{child}</DesktopShell>);
    const group = await screen.findByRole('group', { name: 'Open this invite' });
    expect(group.textContent).toContain('https://chat.example.org');
    const open = within(group).getByRole<HTMLButtonElement>('button', { name: 'Open with Work (signed in as ada)' });
    const add = within(group).getByRole<HTMLButtonElement>('button', { name: 'Open as a new server entry' });
    expect(open.disabled).toBe(false);
    expect(add.disabled).toBe(false);

    tell();
    const message = await screen.findByText('The desktop app could not read that link.');
    expect(message.getAttribute('role')).toBe('alert');
    expect(screen.queryByRole('group', { name: 'Open this invite' })).toBeNull();
    expect(screen.getByLabelText('Invite link')).toBeTruthy();
    expect(inviteAccept).not.toHaveBeenCalled();
  });

  it('opens the server panel over the client when a link arrives, and a newer link replaces and cancels the older', async () => {
    const second = `invite-${'1'.repeat(32)}`;
    let tell: () => void = () => undefined;
    const inviteArrived = vi.fn().mockResolvedValueOnce(null).mockResolvedValueOnce(checkFor()).mockResolvedValueOnce(checkFor({ handle: second, origin: 'https://other.example.org', host: 'other.example.org', profiles: [] })).mockResolvedValue(null);
    const inviteCancel = vi.fn(() => Promise.resolve(true));
    install({
      profiles: () => Promise.resolve(active),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
      inviteArrived,
      onInviteArrived: (listener) => {
        tell = listener;
        return () => undefined;
      },
      inviteCancel,
    });
    render(<DesktopShell><textarea aria-label="Message" /></DesktopShell>);
    const message = await screen.findByRole('textbox', { name: 'Message' });
    message.focus();
    expect(screen.queryByLabelText('Invite link')).toBeNull();
    // The ask at mount has been answered (nothing waiting) before main speaks.
    await waitFor(() => {
      expect(inviteArrived).toHaveBeenCalledTimes(1);
    });
    await act(() => {
      tell();
      return Promise.resolve();
    });
    const group = screen.getByRole('group', { name: 'Open this invite' });
    expect(document.activeElement).toBe(message);
    expect(group.textContent).toContain('https://chat.example.org');
    tell();
    await waitFor(() => {
      expect(screen.getByRole('group', { name: 'Open this invite' }).textContent).toContain('https://other.example.org');
    });
    expect(inviteCancel).toHaveBeenCalledExactlyOnceWith(HANDLE);
    expect(document.body.textContent).not.toContain('CANARY');
  });

  // Security review S1: a newer link replaces the choice in place. The page
  // holds the buttons still for the interval and says why; main refuses the
  // handle in the same interval, whatever the page does.
  it('holds the choices still for a moment after a newer link replaces them, and works after', async () => {
    const second = `invite-${'1'.repeat(32)}`;
    let tell: () => void = () => undefined;
    const inviteArrived = vi
      .fn()
      .mockResolvedValueOnce(null)
      .mockResolvedValueOnce(checkFor())
      .mockResolvedValueOnce(checkFor({ handle: second, profiles: [{ id: ID_A, label: 'Work', account: 'ada', active: false }] }))
      .mockResolvedValue(null);
    const inviteAccept = vi
      .fn()
      .mockResolvedValueOnce({ ok: false, refusal: 'just-arrived' } as const)
      .mockResolvedValue({ ok: true, switched: true } as const);
    install({
      profiles: () => Promise.resolve(active),
      inviteCheck: () => Promise.reject(new Error('unexpected')),
      inviteArrived,
      onInviteArrived: (listener) => {
        tell = listener;
        return () => undefined;
      },
      inviteCancel: () => Promise.resolve(true),
      inviteAccept,
    });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByText('the client');
    await waitFor(() => {
      expect(inviteArrived).toHaveBeenCalledTimes(1);
    });
    tell();
    const first = await screen.findByRole('group', { name: 'Open this invite' });
    // A first arrival is not a swap: nothing is held on the page.
    expect(within(first).queryByText('A new invite link arrived')).toBeNull();
    expect((within(first).getByRole<HTMLButtonElement>('button', { name: 'Open with Work (signed in as ada)' })).disabled).toBe(false);
    // From here only the timer is faked, so the waits above are real.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    // No waitFor while the timers are faked: act settles the answer.
    await act(async () => {
      tell();
      await Promise.resolve();
    });
    const group = screen.getByRole('group', { name: 'Open this invite' });
    expect(within(group).getByText('A new invite link arrived')).toBeTruthy();
    const choose = within(group).getByRole<HTMLButtonElement>('button', { name: 'Open with Work (signed in as ada)' });
    const add = within(group).getByRole<HTMLButtonElement>('button', { name: 'Open as a new server entry' });
    expect(choose.disabled).toBe(true);
    expect(add.disabled).toBe(true);
    expect((within(group).getByRole<HTMLButtonElement>('button', { name: 'Cancel' })).disabled).toBe(false);
    fireEvent.click(choose);
    expect(inviteAccept).not.toHaveBeenCalled();
    act(() => {
      vi.advanceTimersByTime(SWAP_GUARD_MS);
    });
    expect(choose.disabled).toBe(false);
    expect(within(group).queryByText('A new invite link arrived')).toBeNull();
    vi.useRealTimers();
    // Main's own guard is the one that counts: when it refuses, the page says so and keeps the choice.
    fireEvent.click(choose);
    await screen.findByText('A new invite link just arrived. Check the server, then choose again.');
    expect(screen.getByRole('group', { name: 'Open this invite' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Open with Work (signed in as ada)' }));
    await waitFor(() => {
      expect(inviteAccept).toHaveBeenLastCalledWith(second, { profile: ID_A });
    });
    expect(inviteAccept).toHaveBeenCalledTimes(2);
  });

  it('ignores a failed or empty ask for an arrived link', async () => {
    install({ profiles: () => Promise.resolve(view()), inviteCheck: () => Promise.reject(new Error('x')), inviteArrived: () => Promise.reject(new Error('refused')), onInviteArrived: () => () => undefined });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByLabelText('Invite link');
    expect(screen.queryByRole('group', { name: 'Open this invite' })).toBeNull();
    expect(screen.queryAllByRole('alert').map((a) => a.textContent).join(' ')).not.toMatch(/could not/);
  });

  it('has no invite field when the bridge has no invite functions', async () => {
    install({ profiles: () => Promise.resolve(view()) });
    render(<DesktopShell>{child}</DesktopShell>);
    await screen.findByLabelText('Server address');
    expect(screen.queryByLabelText('Invite link')).toBeNull();
  });
});

// Issue #2189: the desktop strip is outside the lobby; while a modal of the
// lobby (Settings, re-authentication, the voice options sheet) is up it is
// inert, so the keyboard cannot reach Desktop app and Servers behind it.
describe('behind a modal of the lobby', () => {
  afterEach(() => {
    act(() => {
      setPageModal(false);
    });
  });

  it('makes the strip and what it opens inert, and gives them back', async () => {
    const active = view({ profiles: [profile(ID_A, 'a.example.org', 'ada', true)], active: ID_A });
    install({ profiles: () => Promise.resolve(active) });
    render(<DesktopShell>{child}</DesktopShell>);
    const servers = await screen.findByRole('button', { name: 'Manage servers' });
    const app = screen.getByRole('button', { name: 'Desktop app' });
    expect(servers.closest('[inert]')).toBeNull();
    fireEvent.click(app);
    expect(screen.getByRole('button', { name: 'Desktop app' }).closest('[inert]')).toBeNull();
    act(() => {
      setPageModal(true);
    });
    expect(servers.closest('[inert]')).not.toBeNull();
    expect(app.closest('[inert]')).not.toBeNull();
    // What the strip opened below it is behind the modal too.
    expect(document.querySelector('.page-scope')?.hasAttribute('inert')).toBe(true);
    expect(screen.getByText('the client').closest('[inert]')).toBeNull();
    act(() => {
      setPageModal(false);
    });
    expect(servers.closest('[inert]')).toBeNull();
    expect(app.closest('[inert]')).toBeNull();
  });
});

describe('switching away from an operator’s window-only sign-in (issue #2724)', () => {
  const HELP = 'https://github.com/njdaniel/conch/blob/main/docs/desktop/linux.md#staying-signed-in';
  const operator = view({
    profiles: [profile(ID_A, 'chat.example.org', 'op', true), profile(ID_B, 'b.example', 'ada', false)],
    active: ID_A,
    notice: 'operator-window-only',
    keepHelp: HELP,
  });
  const LINE = 'You’re signed in to chat.example.org as an operator for this window only. Switching signs you out; coming back needs your password and code.';

  it('asks first when main refuses, names the server, links the keep help, and switches only on Switch and sign out', async () => {
    const profileSwitch = vi.fn((_id: string | null, options?: { readonly endOperatorSignIn: true }) => Promise.resolve(options === undefined ? ('operator-window-only' as const) : true));
    install({ profiles: () => Promise.resolve(operator), profileSwitch });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Switch to b.example' }));
    const dialog = await screen.findByRole('alertdialog', { name: 'Leave your operator sign-in' });
    expect(profileSwitch).toHaveBeenCalledTimes(1);
    expect(profileSwitch).toHaveBeenLastCalledWith(ID_B);
    expect(dialog.textContent).toContain(LINE);
    expect(within(dialog).getByRole('link', { name: 'How staying signed in works' }).getAttribute('href')).toBe(HELP);
    // Stay switches nothing and asks nothing more of main.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stay' }));
    expect(screen.queryByRole('alertdialog', { name: 'Leave your operator sign-in' })).toBeNull();
    expect(profileSwitch).toHaveBeenCalledTimes(1);
    // Asked again, the confirmation goes with the click.
    fireEvent.click(screen.getByRole('button', { name: 'Switch to b.example' }));
    fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Switch and sign out' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenLastCalledWith(ID_B, { endOperatorSignIn: true });
    });
  });

  // Issue #2725: a switch from the server rail is the same call, and the same
  // confirmation follows a refusal.
  it('asks the same when the switch comes from the server rail', async () => {
    const profileSwitch = vi.fn((_id: string | null, options?: { readonly endOperatorSignIn: true }) => Promise.resolve(options === undefined ? ('operator-window-only' as const) : true));
    install({ profiles: () => Promise.resolve(operator), profileSwitch });
    render(<DesktopShell>{child}</DesktopShell>);
    const rail = await screen.findByRole('navigation', { name: 'Servers' });
    fireEvent.click(within(rail).getByRole('button', { name: 'b.example — ada' }));
    const dialog = await screen.findByRole('alertdialog', { name: 'Leave your operator sign-in' });
    expect(profileSwitch).toHaveBeenLastCalledWith(ID_B);
    expect(dialog.textContent).toContain(LINE);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Switch and sign out' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenLastCalledWith(ID_B, { endOperatorSignIn: true });
    });
  });

  it('asks nothing when main switches (a kept operator or a member)', async () => {
    const profileSwitch = vi.fn(() => Promise.resolve(true));
    install({ profiles: () => Promise.resolve({ ...operator, notice: null }), profileSwitch });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Switch to b.example' }));
    await waitFor(() => {
      expect(profileSwitch).toHaveBeenCalledWith(ID_B);
    });
    expect(screen.queryByRole('alertdialog', { name: 'Leave your operator sign-in' })).toBeNull();
  });

  it('asks the same before an invite opens on another server, and keeps the choice', async () => {
    const HANDLE = `invite-${'0'.repeat(32)}`;
    const check: InviteCheck = { ok: true, handle: HANDLE, origin: 'https://b.example', host: 'b.example', profiles: [{ id: ID_B, label: 'b.example', account: 'ada', active: false }], voice: false };
    const inviteAccept = vi.fn((_handle: string, _target: unknown, options?: { readonly endOperatorSignIn: true }) =>
      Promise.resolve(options === undefined ? ({ ok: false, refusal: 'operator-window-only' } as const) : ({ ok: true, switched: true } as const)));
    install({ profiles: () => Promise.resolve(operator), inviteCheck: () => Promise.resolve(check), inviteAccept, inviteArrived: () => Promise.resolve(null), onInviteArrived: () => () => undefined });
    render(<DesktopShell>{child}</DesktopShell>);
    fireEvent.click(await screen.findByRole('button', { name: 'Manage servers' }));
    fireEvent.change(await screen.findByLabelText('Invite link'), { target: { value: 'https://b.example/app/#/invite/x' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check link' }));
    const group = await screen.findByRole('group', { name: 'Open this invite' });
    fireEvent.click(within(group).getByRole('button', { name: 'Open with b.example (signed in as ada)' }));
    const dialog = await within(group).findByRole('alertdialog', { name: 'Leave your operator sign-in' });
    expect(dialog.textContent).toContain(LINE);
    expect(inviteAccept).toHaveBeenLastCalledWith(HANDLE, { profile: ID_B });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Switch and sign out' }));
    await waitFor(() => {
      expect(inviteAccept).toHaveBeenLastCalledWith(HANDLE, { profile: ID_B }, { endOperatorSignIn: true });
    });
    await screen.findByText('Opening…');
  });

  it('says a server that did not answer keeps the sign-in, never “sign in again”, and offers Check again', async () => {
    const unreachable = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A, notice: 'server-unreachable' });
    install({ profiles: () => Promise.resolve(unreachable) });
    render(<DesktopShell>{child}</DesktopShell>);
    const bar = await screen.findByRole('banner', { name: 'Server' });
    expect(bar.textContent).toContain('Can’t reach chat.example.org. Your sign-in is kept; Conch will keep trying.');
    expect(document.body.textContent).not.toMatch(/sign in again/i);
  });

  it('on the paused screen, says it once, without the generic saved sign-in line', async () => {
    const paused = view({ profiles: [profile(ID_A, 'chat.example.org', 'ada', true)], active: ID_A, notice: 'server-unreachable', compat: compat({ state: 'unreachable', server: null }) });
    install({ profiles: () => Promise.resolve(paused) });
    render(<DesktopShell>{child}</DesktopShell>);
    expect(await screen.findAllByText('Can’t reach chat.example.org. Your sign-in is kept; Conch will keep trying.')).toHaveLength(1);
    expect(screen.queryByText('Any saved sign-in is kept while the server is unreachable.')).toBeNull();
    expect(screen.getAllByRole('button', { name: 'Check again' }).length).toBeGreaterThan(0);
  });
});
