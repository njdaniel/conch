// Settings → Security's two-factor control (issue #3139): Set up authenticator
// and Remove authenticator for an operator on a server whose /healthz says
// operators_as_members, nothing on a required server or for a member, the
// sentence about the other sign-ins before either is confirmed, and an inline
// error that leaves the form filled. The api functions are stubbed; the wire
// shapes are pinned by the api calls at the end.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { noticeText } from './AccountNotices';
import { PasswordSettings, ScriptCredentialHint } from './Settings';
import type { WhoAmIResponseV1 } from './schema/principal';
import { held, pressTwice } from './pressTwice.testing';

const later = '2099-10-23T12:00:00.000Z';
const operator = (totp: boolean): WhoAmIResponseV1 => ({
  id: 1,
  kind: 'human',
  name: 'root',
  role: 'operator',
  identity_class: 'operator',
  auth: { scope: 'full', password_set: true, totp_enrolled: totp, setup_complete: true, expires_at: later, idle_expires_at: later },
});
const member: WhoAmIResponseV1 = { id: 12, kind: 'human', name: 'pat', role: 'member', identity_class: 'member', auth: { scope: 'full', password_set: true, setup_complete: true } };
const enrollment = { secret: 'ABCDEFGHIJKLMNOP', issuer: 'conch', account: 'root@conch', algorithm: 'SHA1', digits: 6, period_seconds: 30, uri: 'otpauth://totp/x' };

function health(operatorsAsMembers: boolean): void {
  vi.spyOn(api, 'serverHealth').mockResolvedValue({ version: 'v0', temporary: false, downloadPage: false, operatorsAsMembers });
}

function show(who: WhoAmIResponseV1, onChanged = vi.fn<() => void>(), onUnauthorized = vi.fn<() => void>()) {
  render(<PasswordSettings who={who} insecure={false} onChanged={onChanged} onUnauthorized={onUnauthorized} />);
  return { onChanged, onUnauthorized };
}

async function open(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByRole('button', { name: 'Two-factor' }));
  return screen.getByRole('region', { name: 'Two-factor' });
}

// The password section above has a field of its own with the same label, so
// every lookup is inside this section's region.
const panel = () => within(screen.getByRole('region', { name: 'Two-factor' }));
const type = (label: string | RegExp, value: string) => {
  fireEvent.change(panel().getByLabelText(label), { target: { value } });
};
const field = (label: string | RegExp): HTMLInputElement => panel().getByLabelText<HTMLInputElement>(label);

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('Settings → Two-factor', () => {
  it('shows nothing on a server that requires an authenticator', async () => {
    health(false);
    show(operator(true));
    await waitFor(() => {
      expect(api.serverHealth).toHaveBeenCalled();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.queryByRole('button', { name: 'Two-factor' })).toBeNull();
  });

  it('shows nothing to a member, even on a server that allows it', async () => {
    health(true);
    show(member);
    await screen.findByRole('button', { name: 'Password' });
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.queryByRole('button', { name: 'Two-factor' })).toBeNull();
  });

  it('offers Set up authenticator with none, then the key, the warning, and the password and code', async () => {
    health(true);
    const start = vi.spyOn(api, 'startOwnAuthenticator').mockResolvedValue({ ok: true, value: enrollment });
    const confirm = vi.spyOn(api, 'confirmOwnAuthenticator').mockResolvedValue({ ok: true, value: null });
    const { onChanged } = show(operator(false));
    const panel = await open();
    expect(panel.textContent).not.toContain('Remove authenticator');
    fireEvent.click(screen.getByRole('button', { name: 'Set up authenticator' }));
    expect(screen.queryByLabelText('Authenticator key')).toBeNull();
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal the key' }));
    const key = await screen.findByLabelText('Authenticator key');
    expect(key.textContent).toContain('ABCD EFGH IJKL MNOP');
    // The sentence is on the page before the form is sent.
    expect(screen.getByText(/signs you out everywhere else/)).toBeTruthy();
    type('Current password', 'a long passphrase');
    type(/Code the app shows now/, '123 456');
    fireEvent.click(screen.getByRole('button', { name: 'Confirm authenticator' }));
    await waitFor(() => {
      expect(confirm).toHaveBeenCalledWith('a long passphrase', '123456');
    });
    expect(start).toHaveBeenCalledTimes(1);
    await waitFor(() => {
      expect(onChanged).toHaveBeenCalledTimes(1);
    });
    expect(screen.getByText(/Two-factor is on/)).toBeTruthy();
  });

  it('offers Remove authenticator with one, with the warning, and sends the password and a code', async () => {
    health(true);
    const remove = vi.spyOn(api, 'removeOwnAuthenticator').mockResolvedValue({ ok: true, value: { revoked: 2 } });
    const { onChanged } = show(operator(true));
    await open();
    expect(screen.queryByRole('button', { name: 'Set up authenticator' })).toBeNull();
    expect(screen.getByText(/signs you out everywhere else/)).toBeTruthy();
    type('Current password', 'a long passphrase');
    type(/Code from your authenticator app/, '654321');
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    await waitFor(() => {
      expect(remove).toHaveBeenCalledWith('a long passphrase', '654321');
    });
    await waitFor(() => {
      expect(onChanged).toHaveBeenCalledTimes(1);
    });
    expect(screen.getByText(/Two-factor is off/)).toBeTruthy();
  });

  it('says a wrong password or code inline and leaves the form filled', async () => {
    health(true);
    vi.spyOn(api, 'removeOwnAuthenticator').mockResolvedValue({ ok: false, failure: 'invalid', code: 'auth_failed' });
    const { onChanged } = show(operator(true));
    await open();
    type('Current password', 'a long passphrase');
    type(/Code from your authenticator app/, '654321');
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    expect(await screen.findByText(/The password or the code is not right/)).toBeTruthy();
    expect(field('Current password').value).toBe('a long passphrase');
    expect(field(/Code from your authenticator app/).value).toBe('654321');
    expect(onChanged).not.toHaveBeenCalled();
  });

  it('keeps the form filled when enrolment is refused, and names the host’s requirement', async () => {
    health(true);
    vi.spyOn(api, 'startOwnAuthenticator').mockResolvedValue({ ok: true, value: enrollment });
    vi.spyOn(api, 'confirmOwnAuthenticator').mockResolvedValue({ ok: false, failure: 'invalid', code: 'auth_failed' });
    show(operator(false));
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'Set up authenticator' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal the key' }));
    await screen.findByLabelText('Authenticator key');
    type('Current password', 'a long passphrase');
    type(/Code the app shows now/, '111222');
    fireEvent.click(screen.getByRole('button', { name: 'Confirm authenticator' }));
    expect(await screen.findByText(/The password or the code is not right/)).toBeTruthy();
    expect(field('Current password').value).toBe('a long passphrase');
    expect(field(/Code the app shows now/).value).toBe('111222');
  });

  it('asks for a password and a code before sending anything', async () => {
    health(true);
    const remove = vi.spyOn(api, 'removeOwnAuthenticator').mockResolvedValue({ ok: true, value: { revoked: 0 } });
    show(operator(true));
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    expect(await screen.findByText('Type your current password.')).toBeTruthy();
    type('Current password', 'a long passphrase');
    type(/Code from your authenticator app/, '12');
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    expect(await screen.findByText(/Type the 6 digits/)).toBeTruthy();
    expect(remove).not.toHaveBeenCalled();
  });

  it('signs out of the page when the server says the sign-in has ended', async () => {
    health(true);
    vi.spyOn(api, 'removeOwnAuthenticator').mockResolvedValue({ ok: false, failure: 'unauthorized' });
    const { onUnauthorized } = show(operator(true));
    await open();
    type('Current password', 'a long passphrase');
    type(/Code from your authenticator app/, '654321');
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledTimes(1);
    });
  });

  it('forgets the key when the section is closed', async () => {
    health(true);
    vi.spyOn(api, 'startOwnAuthenticator').mockResolvedValue({ ok: true, value: enrollment });
    show(operator(false));
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'Set up authenticator' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal the key' }));
    await screen.findByLabelText('Authenticator key');
    fireEvent.click(screen.getByRole('button', { name: 'Two-factor' }));
    fireEvent.click(screen.getByRole('button', { name: 'Two-factor' }));
    expect(screen.queryByLabelText('Authenticator key')).toBeNull();
    expect(screen.getByRole('button', { name: 'Set up authenticator' })).toBeTruthy();
  });
});

describe('Settings → Two-factor, hardening', () => {
  it('clears the key and both fields once an enrolment is confirmed, whatever whoami says next', async () => {
    health(true);
    vi.spyOn(api, 'startOwnAuthenticator').mockResolvedValue({ ok: true, value: enrollment });
    vi.spyOn(api, 'confirmOwnAuthenticator').mockResolvedValue({ ok: true, value: null });
    // onChanged is a stub: whoami is not refreshed, so `enrolled` stays false.
    const { onChanged } = show(operator(false));
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'Set up authenticator' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal the key' }));
    await screen.findByLabelText('Authenticator key');
    type('Current password', 'a long passphrase');
    type(/Code the app shows now/, '123456');
    fireEvent.click(screen.getByRole('button', { name: 'Confirm authenticator' }));
    await waitFor(() => {
      expect(onChanged).toHaveBeenCalled();
    });
    expect(screen.getByText(/Two-factor is on/)).toBeTruthy();
    expect(panel().queryByLabelText('Authenticator key')).toBeNull();
    expect(document.body.textContent).not.toContain('ABCD EFGH IJKL MNOP');
    expect(screen.getByRole('button', { name: 'Set up authenticator' })).toBeTruthy();
  });

  it('empties both fields once a removal is done', async () => {
    health(true);
    vi.spyOn(api, 'removeOwnAuthenticator').mockResolvedValue({ ok: true, value: { revoked: 1 } });
    const { onChanged } = show(operator(true));
    await open();
    type('Current password', 'a long passphrase');
    type(/Code from your authenticator app/, '654321');
    fireEvent.click(screen.getByRole('button', { name: 'Remove authenticator' }));
    await waitFor(() => {
      expect(onChanged).toHaveBeenCalled();
    });
    expect(field('Current password').value).toBe('');
    expect(field(/Code from your authenticator app/).value).toBe('');
  });

  it('shows no key until Reveal is clicked, and the caution is on the page with it', async () => {
    health(true);
    vi.spyOn(api, 'startOwnAuthenticator').mockResolvedValue({ ok: true, value: enrollment });
    show(operator(false));
    await open();
    fireEvent.click(screen.getByRole('button', { name: 'Set up authenticator' }));
    await screen.findByRole('button', { name: 'Reveal the key' });
    expect(document.body.textContent).not.toContain('ABCD EFGH IJKL MNOP');
    expect(document.body.textContent).toContain('Reveal it only where nobody else can see your screen');
  });

  it('drops an enrolment that is answered after the section was closed', async () => {
    health(true);
    let answer: (v: api.InviteResult<typeof enrollment>) => void = () => undefined;
    vi.spyOn(api, 'startOwnAuthenticator').mockReturnValue(
      new Promise((resolve) => {
        answer = resolve;
      }),
    );
    show(operator(false));
    const toggle = await screen.findByRole('button', { name: 'Two-factor' });
    fireEvent.click(toggle);
    fireEvent.click(panel().getByRole('button', { name: 'Set up authenticator' }));
    fireEvent.click(toggle);
    await act(async () => {
      answer({ ok: true, value: enrollment });
      await Promise.resolve();
    });
    fireEvent.click(toggle);
    expect(document.body.textContent).not.toContain('ABCD EFGH IJKL MNOP');
    expect(panel().getByRole('button', { name: 'Set up authenticator' })).toBeTruthy();
  });
});

describe('the two-factor calls', () => {
  it('send the password with the confirmation, and the password and code to remove', async () => {
    vi.restoreAllMocks();
    const sent: { path: string; body: unknown }[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
        const path = new URL(raw, 'http://127.0.0.1:8080').pathname;
        if (path === '/v1/whoami') return Promise.resolve(new Response(JSON.stringify(member), { status: 200 }));
        sent.push({ path, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined });
        return Promise.resolve(new Response(JSON.stringify({ revoked: 1 }), { status: 200 }));
      }),
    );
    await api.signIn('conch_member_secret_token');
    await api.confirmOwnAuthenticator('pw', '123456');
    const removed = await api.removeOwnAuthenticator('pw', '123456');
    vi.unstubAllGlobals();
    window.localStorage.clear();
    expect(sent).toEqual([
      { path: '/v1/totp/confirm', body: { code: '123456', password: 'pw' } },
      { path: '/v1/totp/remove', body: { password: 'pw', code: '123456' } },
    ]);
    expect(removed).toEqual({ ok: true, value: { revoked: 1 } });
  });
});

describe('the notices of two-factor', () => {
  const base = { id: 1, by_name: '', at: '2026-12-19T12:00:00.000Z' };

  it('say what happened, in words of the page and not the generic fallback', () => {
    for (const kind of ['two_factor_enrolled', 'two_factor_removed']) {
      const text = noticeText({ ...base, kind });
      expect(text).not.toContain('Notice:');
      expect(text).toContain('other sign-ins ended');
    }
    expect(noticeText({ ...base, kind: 'two_factor_enrolled' })).toContain('turned on');
    expect(noticeText({ ...base, kind: 'two_factor_removed' })).toContain('turned off');
  });
});

describe('the script’s credential hint', () => {
  const shaped: WhoAmIResponseV1 = { ...operator(false), auth: { scope: 'full', password_set: true, setup_complete: true, expires_at: later } };
  const hint = /uses a script’s credential/;

  it('is not said of a member-shaped sign-in where /healthz says operators_as_members', async () => {
    health(true);
    render(<ScriptCredentialHint who={shaped} />);
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.queryByText(hint)).toBeNull();
  });

  it.each([
    { name: 'the server does not say it', ask: () => { health(false); } },
    { name: '/healthz cannot be read', ask: () => vi.spyOn(api, 'serverHealth').mockResolvedValue(null) },
  ])('is said of the same shape when $name', async ({ ask }) => {
    ask();
    render(<ScriptCredentialHint who={shaped} />);
    expect(await screen.findByText(hint)).toBeTruthy();
  });

  it('is said of a credential without the member shape', () => {
    health(true);
    render(<ScriptCredentialHint who={operator(false)} />);
    expect(screen.getByText(hint)).toBeTruthy();
  });
});

describe('while the key is asked for (#3777)', () => {
  it('keeps Set up authenticator focusable and asks once for two presses', async () => {
    health(true);
    const start = vi.spyOn(api, 'startOwnAuthenticator').mockReturnValue(held());
    show(operator(false));
    await open();
    pressTwice(screen.getByRole('button', { name: 'Set up authenticator' }));
    expect(start).toHaveBeenCalledTimes(1);
  });
});
