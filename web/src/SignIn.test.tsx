import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { JoinInfoV1 } from './schema/guest';
import { SignIn } from './SignIn';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('describes the password refusal and clears it when the operator disclosure opens', async () => {
  const line = 'The name or password is not right.';
  const joinInfo: JoinInfoV1 = {
    server_name: '',
    join: { guest: false, account: false },
    password_login: true,
    voice: false,
    guest_idle_seconds: 7200,
    guest_absolute_seconds: 86400,
  };
  vi.stubGlobal('fetch', (input: RequestInfo | URL) => Promise.resolve(input === '/v1/join'
    ? Response.json(joinInfo)
    : Response.json({}, { status: 404 })));
  const onPassword = vi.fn();
  const props = { origin: 'https://chat.example.org', notice: null, onSubmit: vi.fn(), onPassword, onForget: vi.fn(), onJoined: vi.fn() };
  const { rerender } = render(<SignIn {...props} checking={false} line={line} />);
  await screen.findByText('You need an invite link or an account to join.');

  const password = screen.getByLabelText('Password');
  const alert = screen.getByRole('alert');
  const description = password.getAttribute('aria-describedby');
  expect(description).toBeTruthy();
  expect(document.getElementById(description ?? '')).toBe(alert);
  expect(alert.textContent).toBe(line);
  const signIn = screen.getByRole('region', { name: 'Sign in' });
  expect(within(signIn).getByRole('alert')).toBe(alert);

  const summary = screen.getByText('Operator or script?');
  fireEvent.click(summary);
  await waitFor(() => { expect(screen.queryByText(line)).toBeNull(); });
  expect(password.hasAttribute('aria-describedby')).toBe(false);

  fireEvent.click(summary);
  await waitFor(() => { expect(summary.closest('details')?.open).toBe(false); });
  expect(screen.queryByText(line)).toBeNull();

  fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'ada' } });
  fireEvent.change(password, { target: { value: 'wrong-again' } });
  fireEvent.click(within(signIn).getByRole('button', { name: 'Sign in' }));
  expect(onPassword).toHaveBeenCalledWith('ada', 'wrong-again');
  rerender(<SignIn {...props} checking />);
  rerender(<SignIn {...props} checking={false} line={line} />);
  expect(screen.getByText(line)).toBeTruthy();
  expect(password.getAttribute('aria-describedby')).toBe(description);
});

describe('Get the app on the browser sign-in page', () => {
  it.each([
    ['advertised', { download_page: true }, '/get-conch'],
    ['disabled', { download_page: false }, null],
    ['missing on an older server', {}, null],
  ] as const)('when the download page is %s', async (_name, flag, href) => {
    const version = 'v1.2.3';
    vi.stubGlobal('fetch', (input: RequestInfo | URL) => Promise.resolve(input === '/healthz'
      ? Response.json({ status: 'ok', version, db: 'ok', voice: 'ok', ...flag })
      : Response.json({}, { status: 404 })));
    render(<SignIn origin="https://chat.example.org" notice={null} checking={false} onSubmit={vi.fn()} onPassword={vi.fn()} onForget={vi.fn()} onJoined={vi.fn()} />);

    await screen.findByText(version);
    const link = screen.queryByRole('link', { name: 'Get the app' });
    if (href === null) expect(link).toBeNull();
    else expect(link?.getAttribute('href')).toBe(href);
  });

  it.each([
    ['an Android phone', 'Linux; Android 10; K', 'Get the Conch Android app', '/get-conch'],
    ['Android in desktop-site mode', 'X11; Linux x86_64', 'Get Conch for Android or desktop', '/get-conch?platform=all'],
  ])('offers downloads on %s', async (_device, platform, name, href) => {
    vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(`Mozilla/5.0 (${platform}) AppleWebKit/537.36 Chrome/135.0.0.0 Safari/537.36`);
    vi.stubGlobal('navigator', Object.create(navigator, { maxTouchPoints: { value: 5 } }));
    vi.stubGlobal('fetch', (input: RequestInfo | URL) => Promise.resolve(input === '/healthz'
      ? Response.json({ status: 'ok', version: 'v1.2.3', db: 'ok', voice: 'ok', download_page: true })
      : Response.json({}, { status: 404 })));
    render(<SignIn origin="https://chat.example.org" notice={null} checking={false} onSubmit={vi.fn()} onPassword={vi.fn()} onForget={vi.fn()} onJoined={vi.fn()} />);

    expect((await screen.findByRole('link', { name })).getAttribute('href')).toBe(href);
    expect(screen.queryByRole('link', { name: 'Get the desktop app' })).toBeNull();
  });
});
