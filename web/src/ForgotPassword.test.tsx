import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { SignIn } from './SignIn';
import type { RecoveryInstructionsV1 } from './schema/generated';

const origin = 'https://conch.example';
const acknowledgment = 'If the account exists, the operator has been asked.';
const help: RecoveryInstructionsV1 = {
  instructions: 'Message the operator.\n<a href="https://example.com">This is plain text.</a>',
  operator_help: 'Operators can recover on the server host with conchd operator recover.',
};
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const submit = 'Request password help';

function serve(reply: () => Promise<Response> = () => Promise.resolve(json({ message: acknowledgment }, 202))) {
  const requests: { name: unknown; auth: string | null }[] = [];
  vi.stubGlobal('fetch', vi.fn((input: string, init?: RequestInit) => {
    if (input === '/v1/password/recovery/instructions') return Promise.resolve(json(help));
    if (input === '/v1/password/recovery/requests') {
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      requests.push({ name: body, auth: new Headers(init?.headers).get('Authorization') });
      return reply();
    }
    return Promise.resolve(json({}, 404));
  }));
  return requests;
}

async function open(name = '') {
  const view = render(<SignIn origin={origin} notice={null} checking={false} onSubmit={vi.fn()} onPassword={vi.fn()} onForget={vi.fn()} onJoined={vi.fn()} />);
  fireEvent.change(screen.getByLabelText('Name'), { target: { value: name } });
  fireEvent.click(screen.getByRole('link', { name: 'Forgot password?' }));
  await screen.findByRole('heading', { name: 'Forgot password?' });
  return view;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.location.hash = '';
});

describe('Forgot password', () => {
  it('prefills the name, shows literal instructions and host recovery, and returns keyboard focus', async () => {
    const requests = serve();
    const view = await open('Ada');
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Forgot password?' }));
    expect(screen.getByLabelText<HTMLInputElement>('Name').value).toBe('Ada');
    const instructions = await screen.findByText(/This is plain text/);
    expect(instructions.textContent).toBe(help.instructions);
    expect(view.container.querySelector('a')).toBeNull();
    expect(screen.getByText(help.operator_help)).toBeDefined();
    expect(requests).toEqual([]);
    fireEvent.click(screen.getByRole('button', { name: 'Back to sign in' }));
    const link = await screen.findByRole('link', { name: 'Forgot password?' });
    expect(document.activeElement).toBe(link);
    expect(screen.getByLabelText<HTMLInputElement>('Name').value).toBe('Ada');
  });

  it.each(['Ada', 'Unknown', 'Operator'])('gives %s the same confirmation and keeps host recovery visible', async (name) => {
    const requests = serve();
    await open(name);
    fireEvent.click(screen.getByRole('button', { name: submit }));
    expect(await screen.findByText(acknowledgment)).toBeDefined();
    expect(screen.queryByLabelText('Name')).toBeNull();
    expect(await screen.findByText(help.operator_help)).toBeDefined();
    expect(requests).toEqual([{ name: { name }, auth: null }]);
  });

  it('shows a generic try-later line on a rate limit and leaves the name available', async () => {
    serve(() => Promise.resolve(json({ code: 'rate_limited', message: 'server limit detail' }, 429)));
    await open('Ada');
    fireEvent.click(screen.getByRole('button', { name: submit }));
    expect(await screen.findByText('Too many requests. Try again later.')).toBeDefined();
    expect(screen.queryByText('server limit detail')).toBeNull();
    expect(screen.getByLabelText<HTMLInputElement>('Name').value).toBe('Ada');
  });

  it('sends the recovery details anonymously and asks for a normal sign-in after reset', async () => {
    const seen = vi.fn();
    vi.stubGlobal('fetch', vi.fn((input: string, init?: RequestInit) => {
      if (input === '/v1/password/recovery/instructions') return Promise.resolve(json(help));
      if (input !== '/v1/password/recovery/codes/redeem') return Promise.resolve(json({}, 404));
      seen(init);
      return Promise.resolve(json({ revoked: 2 }));
    }));
    await open('Ada');
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    const password = 'new passphrase for the test';
    const body = { name: 'Ada', code: 'recovery-code', password, totp: '123456' };
    fireEvent.change(screen.getByLabelText('Recovery code', { exact: true }), { target: { value: body.code } });
    fireEvent.change(screen.getByLabelText('Authenticator code (operators only)'), { target: { value: body.totp } });
    fireEvent.change(screen.getByLabelText('New password', { exact: true }), { target: { value: password } });
    fireEvent.change(screen.getByLabelText('Type it again'), { target: { value: password } });
    fireEvent.click(screen.getByRole('button', { name: 'Reset password' }));
    const done = await screen.findByRole('heading', { name: 'Password reset' });
    await waitFor(() => { expect(document.activeElement).toBe(done); });
    expect(seen).toHaveBeenCalledExactlyOnceWith({
      method: 'POST', headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(body), redirect: 'error', cache: 'no-store', credentials: 'omit',
    });
    fireEvent.click(screen.getByRole('button', { name: 'Back to sign in' }));
    expect(await screen.findByRole('link', { name: 'Forgot password?' })).toBeDefined();
  });

  it('leaves a retryable form when the request gets no answer', async () => {
    serve(() => Promise.reject(new TypeError('offline')));
    await open('Ada');
    fireEvent.click(screen.getByRole('button', { name: submit }));
    expect(await screen.findByText('Could not send the request. Try again.')).toBeDefined();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: submit }).disabled).toBe(false);
  });
});
