// The desktop sign-in form's "Keep me signed in on this computer" choice and
// storage status (issue #2077), in the shared SignIn markup with the desktop
// platform's KeepSignIn. The bridge is a fake: what main says of storage is
// its view (ProfilesView), and the choice goes back as profileKeep.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { ConchDesktopBridge, ProfilesView, StorageStatus } from './platform/desktop/bridge';
import { KeepSignIn } from './platform/desktop/ui/KeepSignIn';
import { operatorKeepCompletion } from './platform/desktop/ui/text';
import { SignIn, SignInComplete } from './SignIn';

vi.mock('./api', () => ({
  joinInfo: () => Promise.resolve({ ok: false, failure: 'unreachable' }),
  serverHealth: () => Promise.resolve(null),
  createAccount: vi.fn(),
  codeDigits: 6,
}));
vi.mock('./platform', async () => {
  const { KeepSignIn: Keep } = await import('./platform/desktop/ui/KeepSignIn');
  return { platform: { name: 'desktop', SignInKeep: Keep, services: {} } };
});

const HELP = 'https://github.com/njdaniel/conch/blob/main/docs/desktop/linux.md#staying-signed-in';

function view(over: Partial<ProfilesView> = {}): ProfilesView {
  return {
    profiles: [{ id: 'a'.repeat(32), label: 'a.example', host: 'a.example', origin: 'https://a.example', account: null, active: true, signIn: 'signed-out' }],
    active: 'a'.repeat(32),
    storage: { kind: 'protected' },
    keep: true,
    keepHelp: HELP,
    recovery: false,
    notice: null,
    compat: { state: 'supported', server: 'v1.0.0', desktop: '0.0.0', override: false, invalid: null },
    platform: 'linux',
    ...over,
  };
}

function install(first: ProfilesView, more: Partial<ConchDesktopBridge> = {}): { profileKeep: ReturnType<typeof vi.fn>; storageRetry: ReturnType<typeof vi.fn> } {
  // As main does, the answer reports an explicit decline (issue #3002).
  const profileKeep = vi.fn((keep: boolean) => Promise.resolve({ ...first, keep, declined: !keep }));
  const storageRetry = vi.fn(() => Promise.resolve(first));
  const bridge = { profiles: () => Promise.resolve(first), profileKeep, storageRetry, ...more };
  Object.defineProperty(window, 'conchDesktop', { value: bridge, configurable: true, writable: true });
  return { profileKeep, storageRetry };
}

function signIn(onPassword = vi.fn()) {
  render(<SignIn origin="https://a.example" notice={null} checking={false} onSubmit={vi.fn()} onPassword={onPassword} onForget={vi.fn()} onJoined={vi.fn()} />);
  return onPassword;
}

function codeSignIn(checking = false) {
  const onCode = vi.fn();
  render(<SignIn origin="https://a.example" notice={null} checking={false} code={{ name: 'op', until: new Date(Date.now() + 60_000).toISOString(), checking }} onCode={onCode} onSubmit={vi.fn()} onPassword={vi.fn()} onForget={vi.fn()} onJoined={vi.fn()} />);
  return onCode;
}

const keepBox = () => screen.findByRole<HTMLInputElement>('checkbox', { name: 'Keep me signed in on this computer' });
const status = () => screen.findByRole('status', { name: 'Staying signed in' });

afterEach(() => {
  cleanup();
  Reflect.deleteProperty(window, 'conchDesktop');
});

describe('Keep me signed in on this computer', () => {
  it('is in the password form, on by default where storage is protected, and says the sign-in goes to the keyring', async () => {
    install(view());
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(true);
    expect(box.disabled).toBe(false);
    const form = screen.getByLabelText('Password').closest('form');
    expect(form).not.toBeNull();
    expect(within(form as HTMLFormElement).getByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBe(box);
    expect((await status()).textContent).toContain('Your sign-in will be kept in the system keyring.');
    // The operator rule is said before the sign-in, not only after it, and
    // does not claim everyone needs an authenticator.
    expect((await status()).textContent).toContain('Operators choose this on the code step, if the server asks for one.');
    expect((await status()).textContent).not.toContain('authenticator app is required');
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull();
    expect(screen.queryByText(/password manager/i)).toBeNull();
  });

  it('unchecked, it tells main, and the password still goes only to the sign-in', async () => {
    const { profileKeep } = install(view());
    const onPassword = signIn();
    const box = await keepBox();
    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenCalledWith(false);
    });
    await waitFor(() => {
      expect(box.checked).toBe(false);
    });
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'ada' } });
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'password-canary' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(onPassword).toHaveBeenCalledWith('ada', 'password-canary');
    expect(JSON.stringify(profileKeep.mock.calls)).not.toContain('password-canary');
  });

  it('shows main’s choice for the window, not a default of its own', async () => {
    install(view({ keep: false }));
    signIn();
    expect((await keepBox()).checked).toBe(false);
  });

  // The unavailable reasons stay out of the form until the person opts in.
  it.each<[string, StorageStatus, string, string]>([
    ['no keyring unlocked', { kind: 'session-only', reason: 'no-keyring' }, 'linux', 'No system keyring is unlocked, so you’ll be asked to sign in each time Conch starts.'],
    ['a keyring that protects nothing', { kind: 'session-only', reason: 'insecure-backend' }, 'linux', 'This desktop gives Conch no keyring that protects anything, so you’ll be asked to sign in each time Conch starts.'],
    ['no secret store', { kind: 'session-only', reason: 'unavailable' }, 'linux', 'This computer has no secret store, so you’ll be asked to sign in each time Conch starts.'],
    ['no Windows protection', { kind: 'session-only', reason: 'unavailable' }, 'win32', 'Windows credential protection is unavailable, so you’ll be asked to sign in each time Conch starts.'],
    ['an unknown keyring', { kind: 'session-only', reason: 'unknown-backend' }, 'linux', 'Conch can’t tell that this computer’s keyring is a safe one, so you’ll be asked to sign in each time Conch starts.'],
    ['a data folder that is not private', { kind: 'session-only', reason: 'unsafe-root' }, 'linux', 'Conch’s data folder is not private to you, so nothing is saved and you’ll be asked to sign in each time Conch starts.'],
    ['a keyring that has not answered', { kind: 'unavailable' }, 'linux', 'The system keyring has not answered yet.'],
  ])('%s: starts unchecked and explains the reason after opt-in', async (_name, storage, platform, line) => {
    const { profileKeep } = install(view({ storage, platform, keep: false }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    expect(box.disabled).toBe(false);
    expect((await status()).textContent).not.toContain(line);
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull();
    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenCalledWith(true);
      expect(box.disabled).toBe(false);
    });
    expect(box.checked).toBe(true);
    expect((await status()).textContent).toContain(line);
    expect(screen.queryByRole('button', { name: 'Check again' })).not.toBeNull();
    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenCalledWith(false);
    });
    expect(box.checked).toBe(false);
    expect((await status()).textContent).toContain('This sign-in will last only until Conch closes');
  });

  it('with the choice off on protected storage, says the sign-in lasts only until Conch closes', async () => {
    install(view({ keep: false }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    expect(box.disabled).toBe(false);
    const said = (await status()).textContent;
    expect(said).toContain('This sign-in will last only until Conch closes');
    expect(said).not.toContain('will be kept in the system keyring');
  });

  it.each<[string, string]>([
    ['win32', 'Your sign-in will be kept on this computer, sealed by Windows for your account.'],
    ['darwin', 'Your sign-in will be kept in your macOS keychain.'],
  ])('protected storage on %s says where it goes', async (platform, line) => {
    install(view({ platform }));
    signIn();
    expect((await status()).textContent).toContain(line);
  });

  it('keeps the restart action when the person ticks the box', async () => {
    const { profileKeep } = install(view({ storage: { kind: 'session-only', reason: 'no-keyring' }, keep: false, notice: 'restart-for-keyring' }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    expect(screen.getByRole('button', { name: 'Quit Conch' })).toBeTruthy();
    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenCalledWith(true);
      expect(box.disabled).toBe(false);
    });
    expect(box.checked).toBe(true);
    expect((await status()).textContent).toContain('If you sign in now, your sign-in won’t be kept after Conch closes.');
    expect(screen.getByRole('button', { name: 'Quit Conch' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull();
  });

  it('offers to quit on the first notice when the current process has no keyring', async () => {
    const skipped = view({ storage: { kind: 'session-only', reason: 'no-keyring' }, keep: false, notice: 'restart-for-keyring' });
    const keyringQuit = vi.fn(() => Promise.resolve());
    install(skipped, { keyringQuit });
    signIn();
    const restart = await screen.findByRole('button', { name: 'Quit Conch' });
    expect(restart.getAttribute('type')).toBe('button');
    expect(screen.getByText('Quit Conch, unlock your keyring, and reopen Conch.')).toBeTruthy();
    expect(keyringQuit).not.toHaveBeenCalled();
    fireEvent.click(restart);
    expect(keyringQuit).toHaveBeenCalledOnce();
  });

  it('says you will sign in again after explicitly unticking Keep during a keyring outage', async () => {
    const { profileKeep } = install(view({ storage: { kind: 'session-only', reason: 'no-keyring' }, notice: 'restart-for-keyring' }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenCalledWith(false);
      expect(box.disabled).toBe(false);
    });
    expect(box.checked).toBe(false);
    const said = (await status()).textContent;
    expect(said).toContain('This sign-in will last only until Conch closes, and you’ll be asked to sign in next time.');
    expect(said).not.toContain('If you sign in now, your sign-in won’t be kept after Conch closes.');
  });

  // Issue #3002: the decline is main's, so a form shown again (tick, untick,
  // leave and return) still says the person will be asked next time.
  it('keeps an explicit decline during a keyring outage when the form is shown again', async () => {
    install(view({ storage: { kind: 'session-only', reason: 'no-keyring' }, notice: 'restart-for-keyring', keep: false, declined: true }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    const said = (await status()).textContent;
    expect(said).toContain('you’ll be asked to sign in next time');
    expect(said).not.toContain('If you sign in now, your sign-in won’t be kept after Conch closes.');
  });

  it('restores the keyring restart warning after re-ticking Keep', async () => {
    const { profileKeep } = install(view({ storage: { kind: 'session-only', reason: 'no-keyring' }, notice: 'restart-for-keyring' }));
    signIn();
    const box = await keepBox();
    fireEvent.click(box);
    await waitFor(() => {
      expect(box.checked).toBe(false);
      expect(box.disabled).toBe(false);
    });
    expect((await status()).textContent).toContain('you’ll be asked to sign in next time');

    fireEvent.click(box);
    await waitFor(() => {
      expect(profileKeep).toHaveBeenLastCalledWith(true);
      expect(box.checked).toBe(true);
      expect(box.disabled).toBe(false);
    });
    const said = (await status()).textContent;
    expect(said).toContain('If you sign in now, your sign-in won’t be kept after Conch closes.');
    expect(said).not.toContain('you’ll be asked to sign in next time');
    expect(screen.getByText('Quit Conch, unlock your keyring, and reopen Conch.')).toBeTruthy();
  });

  it('offers Check again for a skipped saved sign-in while a keyring has not answered', async () => {
    const storageRetry = vi.fn(() => Promise.resolve(view({ keep: false })));
    install(view({ storage: { kind: 'unavailable' }, keep: false, notice: 'could-not-verify' }), { storageRetry });
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
    await waitFor(() => {
      expect(box.disabled).toBe(false);
    });
    expect(storageRetry).toHaveBeenCalledOnce();
    expect(box.checked).toBe(false);
  });

  it('links the help main names, and none where main names none', async () => {
    install(view());
    signIn();
    const link = await screen.findByRole('link', { name: 'How staying signed in works' });
    expect(link.getAttribute('href')).toBe(HELP);
    expect(link.getAttribute('target')).toBe('_blank');
    cleanup();
    install(view({ platform: 'win32', keepHelp: null }));
    signIn();
    await keepBox();
    expect(screen.queryByRole('link', { name: 'How staying signed in works' })).toBeNull();
  });

  it('says it is checking before main has answered', () => {
    install(view(), { profiles: () => new Promise<ProfilesView>(() => undefined) });
    render(<KeepSignIn />);
    expect(screen.getByRole('status').textContent).toContain('Checking whether this computer can keep your sign-in');
  });
});

describe('keeping an operator sign-in', () => {
  it('locks the operator choice while the code is being checked', async () => {
    install(view());
    codeSignIn(true);
    expect((await keepBox()).disabled).toBe(true);
  });

  it.each([false, true])('sends an explicit choice only when the operator ticks the box (%s)', async (checked) => {
    const { profileKeep } = install(view({ keep: true }));
    const onCode = codeSignIn();
    const box = await keepBox();
    expect(box.checked).toBe(false);
    if (checked) fireEvent.click(box);
    fireEvent.change(screen.getByLabelText('Code from your authenticator app'), { target: { value: '123456' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(onCode.mock.calls).toEqual([checked ? ['123456', true] : ['123456']]);
    expect(profileKeep).not.toHaveBeenCalled();
  });

  it.each<StorageStatus>([{ kind: 'unavailable' }, { kind: 'session-only', reason: 'no-keyring' }])('hides the operator choice without protected storage (%j)', async (storage) => {
    install(view({ storage }));
    const onCode = codeSignIn();
    expect((await status()).textContent).toContain('Protected storage is unavailable.');
    expect(screen.queryByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBeNull();
    fireEvent.change(screen.getByLabelText('Code from your authenticator app'), { target: { value: '123456' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(onCode).toHaveBeenCalledWith('123456');
  });

  it.each([
    ['operator-keep-needs-totp', 'set up an authenticator app first'],
    ['operator-keep-disabled', 'This server does not allow kept operator sign-ins'],
  ] as const)('explains %s before continuing from the sign-in form', (notice, reason) => {
    const onContinue = vi.fn();
    render(<SignInComplete origin="https://a.example" line={operatorKeepCompletion(notice) ?? ''} onContinue={onContinue} />);
    const message = screen.getByRole('status');
    expect(message.textContent).toContain('only in this window');
    expect(message.textContent).toContain(reason);
    const button = screen.getByRole('button', { name: 'Continue' });
    expect(document.activeElement).toBe(button);
    fireEvent.click(button);
    expect(onContinue).toHaveBeenCalledOnce();
  });
});

// Issue #3128 (ADR-012 amendment "Operators sign in like members"): where the
// server said operators_as_members, the keep choice is everyone's. The note
// names no operator rule and no authenticator, and the code step adds no
// choice of its own: the one made on the password step stands.
describe('where operators sign in as members', () => {
  it('the password form offers the one choice, and its note says nothing of operators or an authenticator', async () => {
    install(view({ operatorsAsMembers: true }));
    signIn();
    const box = await keepBox();
    expect(box.checked).toBe(true);
    const line = (await status()).textContent;
    expect(line).toBe('Your sign-in will be kept in the system keyring.');
    expect(line).not.toMatch(/operator|authenticator/i);
  });

  it.each([true, false])('the code step shows no keep choice and sends the code alone (main keeps it as a member’s: %s)', async (keep) => {
    const { profileKeep } = install(view({ operatorsAsMembers: true, keep }));
    const onCode = codeSignIn();
    await waitFor(() => {
      expect(screen.queryByText('Checking whether this computer can keep your sign-in…')).toBeNull();
    });
    expect(screen.queryByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBeNull();
    expect(screen.queryByRole('status', { name: 'Staying signed in' })).toBeNull();
    fireEvent.change(screen.getByLabelText('Code from your authenticator app'), { target: { value: '123456' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(onCode.mock.calls).toEqual([['123456']]);
    expect(profileKeep).not.toHaveBeenCalled();
  });

  it('a main older than the field keeps today’s operator rules', async () => {
    const first = view();
    expect('operatorsAsMembers' in first).toBe(false);
    install(first);
    codeSignIn();
    expect((await keepBox()).checked).toBe(false);
    expect((await status()).textContent).toContain('If the server allows it');
  });
});
