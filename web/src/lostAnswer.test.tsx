// The ways in when the answer is lost after the server did the work (issue
// #3932): the page never says that nothing happened, and names a next step
// that works. conchd is a stand-in fetch that really does the work first.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { noLongerWorks } from './Invite';
import type { WhoAmIResponseV1 } from './schema/principal';
import { linkNoLongerWorks } from './SignInLink';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-10-23T12:00:00.000Z';
const password = 'correct horse battery staple';
const inviteCode = `conch_inv_${'Q'.repeat(43)}`;
const signInCode = `conch_sil_${'Q'.repeat(43)}`;
const setupToken = `conch_setup_${'S'.repeat(43)}`;
const memberToken = 'conch_member_secret_token';
const setupCredential = 'conch_setup_credential_token';
const wren: WhoAmIResponseV1 = { id: 9, kind: 'human', name: 'wren', role: 'member', identity_class: 'member', auth: { scope: 'full', password_set: true, setup_complete: true } };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const refusal = (status: number, code: string, message = 'refused') => json({ code, message }, status);

// The two ways an answer is lost: nothing comes, or it breaks off after its
// headers.
const losses = [
  { loss: 'no answer', lose: (): Response => { throw new TypeError('Failed to fetch'); } },
  {
    loss: 'an answer cut off',
    lose: () =>
      new Response(
        new ReadableStream({
          start(stream) {
            stream.enqueue(new TextEncoder().encode('{"codes":["'));
            stream.error(new TypeError('network error'));
          },
        }),
        { status: 200 },
      ),
  },
];

interface Call { readonly method: string; readonly path: string; readonly auth: string | null; readonly body: unknown }
type Route = (call: Call) => Response;

function serve(routes: Record<string, Route>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    await Promise.resolve();
    const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    const call: Call = {
      method: init?.method ?? 'GET',
      path: new URL(raw, origin).pathname,
      auth: new Headers(init?.headers).get('Authorization'),
      body: typeof init?.body === 'string' ? JSON.parse(init.body) as unknown : undefined,
    };
    calls.push(call);
    return routes[`${call.method} ${call.path}`]?.(call) ?? json({}, 404);
  }));
  return calls;
}
const sent = (calls: Call[], path: string) => calls.filter((c) => c.method === 'POST' && c.path === path);

const press = (name: string) => { fireEvent.click(screen.getByRole('button', { name })); };
const type = (label: string, value: string) => { fireEvent.change(screen.getByLabelText(label), { target: { value } }); };
const valueOf = (label: string) => screen.getByLabelText<HTMLInputElement>(label, { exact: true }).value;
const frontDoor = (account: boolean) => json({ server_name: 'conch.example', join: { guest: false, account }, password_login: true, voice: false, guest_idle_seconds: 7200, guest_absolute_seconds: 43200 });
const asWren: Record<string, Route> = {
  'GET /v1/whoami': (c) => (c.auth === `Bearer ${memberToken}` ? json(wren) : json({}, 401)),
  'GET /v1/channels': (c) => (c.auth === `Bearer ${memberToken}` ? json({ channels: [{ id: 1, name: 'general', created_at: at }] }) : json({}, 401)),
};

// Words that would say that nothing was done.
function expectNoDenial() {
  expect(document.body.textContent).not.toMatch(/Cannot reach the server|Could not generate|nothing (was|has been) (made|changed|used)|unexpected reply/i);
}

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe.each(losses)('recovery codes, $loss', ({ lose }) => {
  const path = '/v1/password/recovery/codes';
  const warning = /cannot tell whether your recovery codes were replaced\. Codes you saved before may no longer work\. Make a new set and save it\./;
  const codes = Array.from({ length: 10 }, (_, i) => `test-recovery-code-${String(i)}`);

  async function open(answer: Route, who = wren) {
    window.localStorage.setItem(key, memberToken);
    const calls = serve({ ...asWren, 'GET /v1/whoami': () => json(who), [`GET ${path}`]: () => json({ remaining: 10 }), [`POST ${path}`]: answer });
    render(<App origin={origin} />);
    await screen.findByRole('navigation', { name: 'Channels' });
    press('Settings');
    return calls;
  }
  const unfold = () => { fireEvent.click(screen.getByRole('button', { name: 'Recovery codes' })); };

  it('says the old ones may no longer work, until a new set was shown', async () => {
    let answer: Route = lose;
    const calls = await open((c) => answer(c));
    unfold();
    fireEvent.click(await screen.findByRole('button', { name: 'Generate new recovery codes' }));
    press('Replace recovery codes');
    expect((await screen.findByText(warning)).getAttribute('role')).toBe('alert');
    expect(screen.queryByText(/recovery codes remaining/)).toBeNull();
    expectNoDenial();
    expect(sent(calls, path)).toHaveLength(1);

    // A refusal keeps its own words, and the doubt about the old codes stays.
    answer = () => refusal(500, 'internal');
    press('Replace recovery codes');
    expect(await screen.findByText('Could not generate recovery codes. Try again.')).toBeDefined();
    expect(screen.getByText(warning)).toBeDefined();

    // So it does when the panel is closed, and when the page is loaded again.
    unfold();
    unfold();
    expect(await screen.findByText(warning)).toBeDefined();
    cleanup();
    await open((c) => answer(c));
    unfold();
    expect(await screen.findByText(warning)).toBeDefined();

    answer = () => json({ codes });
    press('Generate new recovery codes');
    press('Replace recovery codes');
    await screen.findByRole('group', { name: 'New recovery codes' });
    expect(screen.queryByText(warning)).toBeNull();
    press('Done');
    expect(screen.getByText('10 recovery codes remaining.')).toBeDefined();
    expect(window.sessionStorage.getItem('conch.web.recovery-codes-unseen')).toBeNull();
  });

  it('says nothing of it to someone else who signs in in the same tab', async () => {
    const bo = { ...wren, id: 10, name: 'bo' };
    await open(lose);
    unfold();
    fireEvent.click(await screen.findByRole('button', { name: 'Generate new recovery codes' }));
    press('Replace recovery codes');
    await screen.findByText(warning);
    cleanup();

    await open(lose, bo);
    unfold();
    await screen.findByText('10 recovery codes remaining.');
    expect(screen.queryByText(warning)).toBeNull();
    cleanup();

    // The one it is about still finds it.
    await open(lose);
    unfold();
    await screen.findByText(warning);
  });

  it('a refusal alone raises no doubt', async () => {
    await open(() => refusal(500, 'internal'));
    unfold();
    fireEvent.click(await screen.findByRole('button', { name: 'Generate new recovery codes' }));
    press('Replace recovery codes');
    await screen.findByText('Could not generate recovery codes. Try again.');
    expect(screen.queryByText(warning)).toBeNull();
    unfold();
    unfold();
    await screen.findByText('10 recovery codes remaining.');
  });

  it('says so too when Settings was closed before the answer came', async () => {
    await open(lose);
    unfold();
    fireEvent.click(await screen.findByRole('button', { name: 'Generate new recovery codes' }));
    press('Replace recovery codes');
    unfold();
    unfold();
    expect(await screen.findByText(warning)).toBeDefined();
  });
});

describe.each(losses)('making an account, $loss', ({ lose }) => {
  const doubt = /cannot tell whether your account was made\. Try signing in with the name and password you just chose\./;
  const taken = 'That name is taken. Choose another.';
  const maybeYours = `${taken} It may be the account you just made: then sign in with it.`;

  function create(name: string) {
    type('Your name', name);
    type('Choose a password', password);
    type('Type the password again', password);
    press('Create account');
  }

  it.each([
    { way: 'from the front door', path: '/v1/join/account', hash: '' },
    { way: 'by an invite', path: '/v2/invites/redeem', hash: `#/invite/${inviteCode}` },
  ])('$way, offers to sign in, also when the name is taken then', async ({ path, hash }) => {
    let answer: Route = () => refusal(409, 'principal_exists');
    const calls = serve({
      'GET /v1/join': () => frontDoor(true),
      'POST /v2/invites/preview': () => json({ kind: 'member', server_name: 'Conch', inviter: 'ada', channels: ['general'], join: { guest: false, account: true } }),
      [`POST ${path}`]: (c) => answer(c),
    });
    window.location.hash = hash;
    const { container } = render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Create an account' }));

    // Before anything was lost, taken is taken.
    create('wren');
    await screen.findByText(taken);
    expect(screen.queryByRole('button', { name: 'Go to sign-in' })).toBeNull();

    answer = lose;
    create('wren');
    await screen.findByText(doubt);
    expectNoDenial();
    expect(sent(calls, path)).toHaveLength(2);
    expect(screen.getByRole('button', { name: 'Go to sign-in' })).toBeDefined();

    answer = () => refusal(409, 'principal_exists');
    create('someone-else');
    await screen.findByText(taken);
    expect(screen.queryByRole('button', { name: 'Go to sign-in' })).toBeNull();
    create(' Wren ');
    await screen.findByText(maybeYours);

    press('Go to sign-in');
    await screen.findByLabelText('Name');
    if (hash === '') {
      expect(valueOf('Name')).toBe('Wren');
      expect(document.activeElement).toBe(screen.getByLabelText('Password'));
    }
    // The password goes with the form it was typed in.
    expect(valueOf('Password')).toBe('');
    expect([...container.querySelectorAll('input')].map((input) => input.value)).not.toContain(password);
  });

  it('says what may have happened when the invite is used up then, before the server’s own words', async () => {
    let answer: Route = lose;
    serve({
      'POST /v2/invites/preview': () => json({ kind: 'member', server_name: 'Conch', inviter: 'ada', channels: ['general'], join: { guest: false, account: true } }),
      'POST /v2/invites/redeem': (c) => answer(c),
    });
    window.location.hash = `#/invite/${inviteCode}`;
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Create an account' }));
    create('wren');
    await screen.findByText(doubt);
    answer = () => refusal(404, 'invite_invalid');
    create('wren');
    const line = await screen.findByText(/may have made your account: sign in with the name and password you chose\./);
    expect(line.textContent).toContain(noLongerWorks);
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeDefined();
  });
});

describe.each(losses)('a sign-in link, $loss', ({ lose }) => {
  it('says the link may be used, and says so again when it is', async () => {
    let answer: Route = lose;
    const calls = serve({ 'POST /v1/sign-in-links/preview': () => json({ name: 'wren' }), 'POST /v1/sign-in-links/redeem': (c) => answer(c) });
    window.location.hash = `#/signin/${signInCode}`;
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in as wren' }));
    await screen.findByText(/cannot tell whether the link was used\. Try again\. If the link no longer works, ask an operator for a new one\./);
    expectNoDenial();
    expect(sent(calls, '/v1/sign-in-links/redeem')).toHaveLength(1);
    answer = () => refusal(404, 'sign_in_link_invalid');
    press('Sign in as wren');
    await screen.findByText(`Your last try, which got no answer, may have used this link. ${linkNoLongerWorks}`);
  });

  it('a link refused at the first try keeps the server’s words', async () => {
    serve({ 'POST /v1/sign-in-links/preview': () => json({ name: 'wren' }), 'POST /v1/sign-in-links/redeem': () => refusal(404, 'sign_in_link_invalid') });
    window.location.hash = `#/signin/${signInCode}`;
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in as wren' }));
    await screen.findByText(linkNoLongerWorks);
  });
});

describe('an operator’s setup', () => {
  type Op = 'token' | 'password' | 'confirm' | 'skip';
  // A conchd that does the work whether or not its answer arrives. optional
  // is a server that asks for no authenticator: a password completes setup,
  // and the setup credential can set no second one.
  function setupServer({ optional = false, had = false } = {}) {
    const state = { password: had, set: false, totp: false, ended: false, tokenUsed: false };
    const losing = new Map<Op, () => Response>();
    const auth = () => ({ scope: 'setup', password_set: state.password, totp_enrolled: state.totp, setup_complete: state.password && (optional || state.totp) });
    const through = (op: Op, answer: Response) => {
      const lose = losing.get(op);
      losing.delete(op);
      return lose === undefined ? answer : lose();
    };
    const live = (c: Call, route: () => Response) => (c.auth === `Bearer ${setupCredential}` && !state.ended ? route() : json({}, 401));
    const calls = serve({
      'GET /v1/join': () => frontDoor(false),
      'POST /v1/setup/redeem': () => {
        if (state.tokenUsed) return refusal(404, 'setup_token_invalid');
        state.tokenUsed = true;
        return through('token', json({ principal: { id: 1, kind: 'human', name: 'root', created_at: at }, credential: { id: 9, principal_id: 1, label: 'setup', created_at: at, scope: 'setup' }, token: setupCredential, auth: auth() }, 201));
      },
      'GET /v1/whoami': (c) => live(c, () => json({ id: 1, kind: 'human', name: 'root', role: 'operator', auth: auth() })),
      'POST /v1/password/mine': (c) => live(c, () => {
        if (optional && state.set) return refusal(403, 'setup_required');
        state.password = true;
        state.set = true;
        return through('password', json({ revoked: 0 }));
      }),
      'POST /v1/totp/enroll': (c) => live(c, () => json({ secret: 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP', issuer: 'conch.example', account: 'root@conch.example', algorithm: 'SHA1', digits: 6, period_seconds: 30, uri: 'otpauth://totp/x' })),
      'POST /v1/totp/confirm': (c) => live(c, () => {
        if ((c.body as { code?: string }).code !== '246810') return refusal(401, 'auth_failed');
        state.totp = true;
        state.ended = true;
        return through('confirm', new Response(null, { status: 204 }));
      }),
      'DELETE /v1/credentials/current': (c) => live(c, () => {
        state.ended = true;
        return through('skip', new Response(null, { status: 204 }));
      }),
    });
    return { calls, state, losing };
  }
  const gone = (): Response => { throw new TypeError('Failed to fetch'); };

  async function spendToken() {
    const { container } = render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Set up an operator account' }));
    type('Setup token', setupToken);
    press('Continue');
    return container;
  }
  async function setPassword(typed = password) {
    await screen.findByLabelText('Choose a password');
    type('Choose a password', typed);
    type('Type it again', typed);
    press('Set password');
  }
  async function toCode() {
    press('Show the key');
    await screen.findByLabelText('Code the app shows now');
  }
  function confirm(code: string) {
    type('Code the app shows now', code);
    press('Finish setup');
  }
  const maybeDone = /The setup has ended, and it may be complete:.* Go to sign-in and try your name and password.* If that fails, make a new setup token/;

  it.each(losses)('the token, $loss: it may be used', async ({ lose }) => {
    const { calls, losing } = setupServer();
    losing.set('token', lose);
    await spendToken();
    await screen.findByText(/cannot tell whether the setup token was used\. Try it again\. If it no longer works, make a new one on the server’s host/);
    expectNoDenial();
    expect(sent(calls, '/v1/setup/redeem')).toHaveLength(1);
    type('Setup token', setupToken);
    press('Continue');
    await screen.findByText(/That setup token does not work\./);
  });

  it('the last step: trying again offers to sign in before it speaks of a new token', async () => {
    const { calls, losing } = setupServer();
    await spendToken();
    await setPassword();
    await screen.findByRole('heading', { name: 'Your authenticator app' });
    await toCode();
    losing.set('confirm', gone);
    confirm('246810');
    await screen.findByText(/cannot tell whether setup is complete\. Type the next code the app shows to find out\./);
    expectNoDenial();
    expect(sent(calls, '/v1/totp/confirm')).toHaveLength(1);
    confirm('135791');
    await screen.findByText(maybeDone);
    press('Go to sign-in');
    await screen.findByLabelText('Name');
  });

  it('a setup that goes on after a lost answer, and ends later, was not complete', async () => {
    const { state, losing } = setupServer();
    await spendToken();
    await setPassword();
    await screen.findByRole('heading', { name: 'Your authenticator app' });
    await toCode();
    losing.set('confirm', gone);
    confirm('246810');
    await screen.findByText(/cannot tell whether setup is complete/);
    // As if the request had never arrived.
    state.totp = false;
    state.ended = false;
    confirm('111111');
    await screen.findByText(/That code is not right/);
    state.ended = true;
    confirm('246810');
    await screen.findByText(/^The setup has ended: it lasts fifteen minutes/);
    expect(screen.getByRole('button', { name: 'Go back' })).toBeDefined();
  });

  it('leaving the authenticator out: as the last step', async () => {
    const { losing } = setupServer({ optional: true });
    await spendToken();
    await setPassword();
    await screen.findByRole('button', { name: 'Skip' });
    losing.set('skip', gone);
    press('Skip');
    await screen.findByText(/cannot tell whether setup is complete\. Choose Skip again to find out\./);
    press('Skip');
    await screen.findByText(maybeDone);
  });

  it.each(losses)('the password, $loss: the page asks what the server holds and goes on', async ({ lose }) => {
    const { calls, losing } = setupServer({ optional: true });
    losing.set('password', lose);
    const container = await spendToken();
    await setPassword();
    await screen.findByText('Your password is set: the one you typed when the server did not answer.');
    await screen.findByRole('button', { name: 'Skip' });
    expect(sent(calls, '/v1/password/mine')).toHaveLength(1);
    expect(container.innerHTML).not.toContain(password);
  });

  it('the password, replacing another: the page cannot tell, and says how to go on', async () => {
    const { losing } = setupServer({ optional: true, had: true });
    losing.set('password', gone);
    await spendToken();
    await setPassword();
    await screen.findByText(/cannot tell whether the password was set\. Set it again\. If the server then refuses it, it is set: choose Keep my password\./);
    expectNoDenial();
    await setPassword();
    await screen.findByText('The server refused. Try again.');
    press('Keep my password');
    await screen.findByRole('button', { name: 'Skip' });
  });
});

describe('small faults of the same forms', () => {
  it('sends the name without the spaces around it, and the password as typed', async () => {
    const calls = serve({ 'GET /v1/join': () => frontDoor(false), 'POST /v1/login': () => refusal(401, 'auth_failed') });
    render(<App origin={origin} />);
    await screen.findByLabelText('Name');
    type('Name', ' wren ');
    type('Password', ' pass word ');
    press('Sign in');
    await waitFor(() => { expect(sent(calls, '/v1/login').map((c) => c.body)).toEqual([{ name: 'wren', password: ' pass word ' }]); });
    await screen.findByText('The name or password is not right.');
    type('Name', '  ');
    type('Password', password);
    press('Sign in');
    expect(sent(calls, '/v1/login')).toHaveLength(1);
    expect(document.activeElement).toBe(screen.getByLabelText('Name'));
  });

  it.each([
    { name: 'a refused password', answer: () => refusal(400, 'password_unacceptable'), line: 'Choose a less common password that does not contain your name.', kept: 'the-long-code' },
    { name: 'a password the rules forbid', answer: () => refusal(400, 'invalid_request', 'schema: password holds a control character'), line: 'That password cannot be used. Choose another.', kept: 'the-long-code' },
    { name: 'a refused code', answer: () => refusal(404, 'recovery_code_invalid'), line: 'The recovery details are invalid.', kept: '' },
  ])('Forgot password, $name: the recovery code is "$kept" then', async ({ answer, line, kept }) => {
    serve({ 'GET /v1/join': () => frontDoor(false), 'POST /v1/password/recovery/codes/redeem': answer });
    render(<App origin={origin} />);
    await screen.findByLabelText('Name');
    type('Name', 'wren');
    fireEvent.click(screen.getByRole('link', { name: 'Forgot password?' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
    type('Recovery code', 'the-long-code');
    type('Authenticator code (operators only)', '123456');
    fireEvent.change(screen.getByLabelText('New password', { exact: true }), { target: { value: password } });
    type('Type it again', password);
    press('Reset password');
    // Out of the fields while it is on its way.
    expect(valueOf('Recovery code')).toBe('');
    await screen.findByText(line);
    expect([valueOf('Name'), valueOf('Recovery code'), valueOf('Authenticator code (operators only)'), valueOf('New password'), valueOf('Type it again')]).toEqual(['wren', kept, '', '', '']);
  });

  it('Create account says that a recovery code resets a password', async () => {
    serve({ 'GET /v1/join': () => frontDoor(true) });
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Create an account' }));
    const form = within(screen.getByRole('region', { name: 'Join' }));
    expect(form.getByText(/If you forget it, a recovery code lets you choose a new one/)).toBeDefined();
    expect(form.queryByText(/cannot reset it yourself/)).toBeNull();
  });
});
