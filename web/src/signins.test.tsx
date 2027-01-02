import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { dateTimeOf } from './time';
import * as api from './api';
import { App } from './App';
import { platform } from './platform';
import { DesktopOS } from './platform/os';
import { insecureLine } from './transport';
import { passwordChangeWait } from './useCredentialReplacing';
import { holdShare } from './voice/heldshare';

// "Your sign-ins" in the lobby (issue #496), against a stand-in conchd that
// records each request's method and path.
const origin = 'http://127.0.0.1:8080';
const readerZone = process.env.TZ;
const secret = 'conch_secret_token_value';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

type Call = { readonly method: string; readonly path: string };
type Handler = (method: string) => Response;

const member = { id: 2, kind: 'human', name: 'ada', role: 'member' };

// Ada's three sign-ins: this browser, one a sign-in link began, and an older
// one from an invite.
const signIns = [
  { id: 9, label: 'browser', created_at: '2026-10-17T09:30:00.000Z', expires_at: '2027-01-15T09:30:00.000Z', renews: true, current: true },
  { id: 8, label: 'sign-in link 3', created_at: '2026-10-17T08:00:00.000Z', expires_at: '2027-01-15T08:00:00.000Z', renews: true },
  { id: 4, label: 'invite 2', created_at: '2026-10-08T12:00:00.000Z' },
];

function serve(routes: Record<string, Handler>) {
  const calls: Call[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      const method = init?.method ?? 'GET';
      calls.push({ method, path });
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      if (path === '/v1/whoami') return Promise.resolve(routes[path]?.(method) ?? json(member));
      if (path === '/v1/channels') return Promise.resolve(json({ channels: [] }));
      const handler = routes[path];
      return Promise.resolve(handler === undefined ? json({}, 404) : handler(method));
    }),
  );
  return calls;
}

const listed = (list: unknown[] = signIns) => ({ '/v1/credentials/mine': () => json({ credentials: list }) });

async function signInAndOpen(desktop = false) {
  render(<DesktopOS.Provider value={desktop ? 'linux' : null}><App origin={origin} /></DesktopOS.Provider>);
  fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
  fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
  // Your sign-ins are in Settings (issue #536).
  fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
  const toggle = await screen.findByRole('button', { name: 'Your sign-ins' });
  expect(toggle.getAttribute('aria-expanded')).toBe('false');
  fireEvent.click(toggle);
  expect(toggle.getAttribute('aria-expanded')).toBe('true');
  return screen.getByRole('region', { name: 'Your sign-ins' });
}

// item is the list entry whose label is exactly text.
async function item(region: HTMLElement, text: string): Promise<HTMLElement> {
  const label = await within(region).findByText(text, { selector: 'span' });
  const li = label.closest('li');
  if (li === null) throw new Error(`${text} is not in a list item`);
  return li;
}

const reads = (calls: readonly Call[]) => calls.filter((c) => c.path === '/v1/credentials/mine');
const ends = (calls: readonly Call[]) => calls.filter((c) => c.method === 'DELETE');

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  if (readerZone === undefined) delete process.env.TZ;
  else process.env.TZ = readerZone;
});

describe('your sign-ins', () => {
  it('lists every sign-in once opened, marks this browser, and shows a sign-in link that was used', async () => {
    const calls = serve(listed());
    render(<App origin={origin} />);
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    await screen.findByRole('button', { name: 'Your sign-ins' });
    // Nothing is read until the person asks.
    expect(reads(calls)).toEqual([]);
    fireEvent.click(screen.getByRole('button', { name: 'Your sign-ins' }));
    const region = screen.getByRole('region', { name: 'Your sign-ins' });

    const list = await within(region).findByRole('list', { name: 'Sign-ins' });
    expect(within(list).getAllByRole('listitem')).toHaveLength(3);
    const here = await item(region, 'browser');
    expect(within(here).getByText('This device')).toBeDefined();
    expect(within(here).getByRole('button', { name: 'Sign out here' })).toBeDefined();
    const link = await item(region, 'sign-in link 3');
    expect(within(link).queryByText('This device')).toBeNull();
    expect(within(link).getByText(dateTimeOf(signIns[1]?.created_at ?? '')).getAttribute('datetime')).toBe(signIns[1]?.created_at);
    for (const li of within(list).getAllByRole('listitem')) {
      if (li === here) expect(within(li).queryByRole('button', { name: 'End this sign-in' })).toBeNull();
      else expect(within(li).getByRole('button', { name: 'End this sign-in' })).toBeDefined();
    }
    expect(reads(calls)).toEqual([{ method: 'GET', path: '/v1/credentials/mine' }]);
  });

  it('moves start times in the open list to a new reader zone without reading again', async () => {
    process.env.TZ = 'UTC';
    const calls = serve(listed());
    const region = await signInAndOpen();
    const here = await item(region, 'browser');
    const start = within(here).getByText('Oct 17, 2026, 09:30');
    process.env.TZ = 'America/Los_Angeles';
    fireEvent.focus(window);
    expect(within(here).getByText('Oct 17, 2026, 02:30')).toBe(start);
    expect(reads(calls)).toEqual([{ method: 'GET', path: '/v1/credentials/mine' }]);
  });

  // The server does not yet say what kind of sign-in a credential is (a
  // browser, the desktop app, a script's): "Other sign-in" stands in until
  // the kind on the credential, issue #2757, lands.
  it.each([
    [{}, 'Other sign-in'],
    [{ device_name: 'Study laptop' }, 'On Study laptop'],
    [{ kept: true }, 'Kept sign-in'],
    [{ kept: true, device_name: 'Study laptop' }, 'Kept on Study laptop'],
  ])('describes an account-name-only label with metadata %j as %s (no kind until #2757)', async (metadata, label) => {
    const createdAt = '2026-10-17T08:00:00.000Z';
    serve({
      ...listed([{ id: 8, label: member.name, created_at: createdAt, ...metadata }]),
      '/v1/credentials/mine/8': () => new Response(null, { status: 204 }),
    });
    const region = await signInAndOpen();
    const row = await item(region, label);
    const end = within(row).getByRole('button', { name: 'End this sign-in', description: `${label} · since ${dateTimeOf(createdAt)}` });
    fireEvent.click(end);
    const question = within(row).getByRole('group');
    expect(question.textContent).toContain(`End the sign-in “${label}”?`);
    expect(within(question).getByText(dateTimeOf(createdAt)).getAttribute('datetime')).toBe(createdAt);
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText(`Ended the sign-in “${label}”.`);
  });

  it('distinguishes sign-ins with the same label and displayed start time', async () => {
    const first = '2026-10-17T08:00:02.000Z';
    const second = '2026-10-17T08:00:48.000Z';
    const calls = serve({
      ...listed([
        { id: 8, label: member.name, created_at: first },
        { id: 7, label: member.name, created_at: second },
      ]),
      '/v1/credentials/mine/8': () => new Response(null, { status: 204 }),
    });
    const region = await signInAndOpen();
    const firstRow = await item(region, 'Other sign-in (1)');
    const secondRow = await item(region, 'Other sign-in (2)');
    const start = dateTimeOf(first);
    expect(dateTimeOf(second)).toBe(start);

    const endButton = (row: HTMLElement, ordinal: number) =>
      within(row).getByRole('button', { name: 'End this sign-in', description: `Other sign-in (${String(ordinal)}) · since ${start}` });
    fireEvent.click(endButton(secondRow, 2));
    const secondQuestion = within(secondRow).getByRole('group', { name: /^End the sign-in “Other sign-in \(2\)”\?/ });
    expect(within(secondQuestion).getByText(start).getAttribute('datetime')).toBe(second);
    fireEvent.click(within(secondQuestion).getByRole('button', { name: 'Cancel' }));

    fireEvent.click(endButton(firstRow, 1));
    const firstQuestion = within(firstRow).getByRole('group', { name: /^End the sign-in “Other sign-in \(1\)”\?/ });
    expect(within(firstQuestion).getByText(start).getAttribute('datetime')).toBe(first);
    fireEvent.click(within(firstQuestion).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText('Ended the sign-in “Other sign-in (1)”.');
    expect(ends(calls)).toEqual([{ method: 'DELETE', path: '/v1/credentials/mine/8' }]);
    expect(endButton(secondRow, 2)).toBeDefined();
  });

  // A made-up label is numbered so that it never reads as a label the server
  // has, and its number skips one a server label already uses (issue #2706).
  it.each([
    {
      name: 'one made-up label against the same server label',
      list: [
        { id: 8, label: member.name, created_at: '2026-10-17T08:00:00.000Z' },
        { id: 5, label: 'Other sign-in', created_at: '2026-10-08T12:00:00.000Z' },
      ],
      shown: ['Other sign-in (1)', 'Other sign-in'],
      ended: 'Other sign-in (1)',
    },
    {
      name: 'two made-up labels in one minute against a numbered server label',
      list: [
        { id: 8, label: member.name, created_at: '2026-10-17T08:00:00.000Z' },
        { id: 7, label: 'Other sign-in (1)', created_at: '2026-10-17T08:00:30.000Z' },
        { id: 6, label: member.name, created_at: '2026-10-17T08:00:40.000Z' },
        { id: 5, label: 'Other sign-in', created_at: '2026-10-08T12:00:00.000Z' },
      ],
      shown: ['Other sign-in (2)', 'Other sign-in (1)', 'Other sign-in (3)', 'Other sign-in'],
      ended: 'Other sign-in (2)',
    },
    {
      // The page draws a run of spaces as one: the server label reads
      // "Other sign-in", so the made-up one is numbered.
      name: 'a made-up label against a server label that differs only in spaces',
      list: [
        { id: 8, label: member.name, created_at: '2026-10-17T08:00:00.000Z' },
        { id: 5, label: ' Other   sign-in ', created_at: '2026-10-17T08:00:30.000Z' },
      ],
      shown: ['Other sign-in (1)', 'Other sign-in'],
      ended: 'Other sign-in (1)',
    },
    {
      // Two server labels alike in one minute are numbered; a made-up label
      // in another minute skips the numbers they took.
      name: 'a made-up label against numbered server labels from another minute',
      list: [
        { id: 8, label: member.name, created_at: '2026-10-08T12:00:00.000Z' },
        { id: 7, label: 'Other sign-in', created_at: '2026-10-17T08:00:00.000Z' },
        { id: 6, label: 'Other sign-in', created_at: '2026-10-17T08:00:30.000Z' },
      ],
      shown: ['Other sign-in (3)', 'Other sign-in (1)', 'Other sign-in (2)'],
      ended: 'Other sign-in (3)',
    },
  ])('names $name apart from every server label', async ({ list, shown, ended }: { list: object[]; shown: readonly string[]; ended: string }) => {
    const calls = serve({ ...listed(list), '/v1/credentials/mine/8': () => new Response(null, { status: 204 }) });
    const region = await signInAndOpen();
    const rows = within(await within(region).findByRole('list', { name: 'Sign-ins' })).getAllByRole('listitem');
    expect(rows).toHaveLength(list.length);
    expect(new Set(shown).size).toBe(shown.length);
    for (const label of shown) expect(within(region).getAllByText(label, { selector: 'span' })).toHaveLength(1);

    // ended is the first sign-in's, id 8, which has only the account name.
    const generated = await item(region, ended);
    fireEvent.click(within(generated).getByRole('button', { name: 'End this sign-in' }));
    const question = within(generated).getByRole('group');
    expect(question.textContent).toContain(`End the sign-in “${ended}”?`);
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText(`Ended the sign-in “${ended}”.`);
    expect(ends(calls)).toEqual([{ method: 'DELETE', path: '/v1/credentials/mine/8' }]);
  });

  // The account name is compared as the page draws it, as the label is: a
  // label that reads as the name says nothing, whatever its spaces (#2706).
  it('describes a label that reads as an account name with doubled spaces as Other sign-in', async () => {
    serve({
      '/v1/whoami': () => json({ ...member, name: 'Ada  Lovelace' }),
      ...listed([{ id: 8, label: 'Ada  Lovelace', created_at: '2026-10-17T08:00:00.000Z' }]),
    });
    const region = await signInAndOpen();
    await item(region, 'Other sign-in');
    expect(within(region).queryByText('Ada Lovelace', { selector: 'span' })).toBeNull();
  });

  it('keeps the account-name fallback during a rename and after reopening the list', async () => {
    serve({
      ...listed([{ id: 8, label: member.name, created_at: '2026-10-17T08:00:00.000Z' }]),
      '/v1/principals/2/name': () => json({ principal: { ...member, name: 'ada-renamed', created_at: '2026-10-08T12:00:00.000Z' } }),
    });
    const region = await signInAndOpen();
    const row = await item(region, 'Other sign-in');
    fireEvent.click(within(row).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(screen.getByRole('button', { name: 'Change your name' }));
    fireEvent.change(screen.getByLabelText('New name'), { target: { value: 'ada-renamed' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save name' }));
    await screen.findByText('Your name is now ada-renamed');

    expect(within(row).getByText('Other sign-in', { selector: 'span' })).toBeDefined();
    expect(within(row).getByRole('group', { name: /^End the sign-in “Other sign-in”\?/ })).toBeDefined();
    const toggle = screen.getByRole('button', { name: 'Your sign-ins' });
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    await item(region, 'Other sign-in');
  });

  it('ends another sign-in only after a yes, with one DELETE of its id', async () => {
    const calls = serve({ ...listed(), '/v1/credentials/mine/4': () => new Response(null, { status: 204 }) });
    const region = await signInAndOpen();
    const invite = await item(region, 'invite 2');

    fireEvent.click(within(invite).getByRole('button', { name: 'End this sign-in' }));
    const question = within(invite).getByRole('group');
    expect(question.textContent).toContain('End the sign-in “invite 2”?');
    expect(ends(calls)).toEqual([]);
    // Cancel keeps it, and is where focus waits.
    await screen.findByRole('button', { name: 'Cancel' });
    expect(document.activeElement?.textContent).toBe('Cancel');
    fireEvent.click(within(question).getByRole('button', { name: 'Cancel' }));
    expect(within(invite).queryByRole('group')).toBeNull();
    expect(ends(calls)).toEqual([]);

    fireEvent.click(within(invite).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(within(invite).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText('Ended the sign-in “invite 2”.');
    expect(ends(calls)).toEqual([{ method: 'DELETE', path: '/v1/credentials/mine/4' }]);
    expect(within(region).queryByText('invite 2', { selector: 'span' })).toBeNull();
    expect(within(region).getAllByRole('listitem')).toHaveLength(2);
    // Still signed in here.
    expect(screen.getByRole('navigation', { name: 'Channels' })).toBeDefined();
  });

  it.each([
    { desktop: false, metadata: {}, rowLabel: 'This device', questionLabel: 'This device' },
    { desktop: true, metadata: {}, rowLabel: 'This device', questionLabel: 'This device' },
    { desktop: true, metadata: { device_name: 'Study laptop' }, rowLabel: 'On Study laptop This device', questionLabel: 'On Study laptop (This device)' },
  ])('ends the current sign-in with its label $questionLabel, then signs out', async ({ desktop, metadata, rowLabel, questionLabel }) => {
    if (desktop) {
      const name = vi.spyOn(platform, 'name', 'get').mockReturnValue('desktop');
      onTestFinished(() => { name.mockRestore(); });
    }
    const createdAt = '2026-10-17T09:30:00.000Z';
    const calls = serve({
      ...listed([{ id: 9, label: member.name, created_at: createdAt, current: true, ...metadata }]),
      '/v1/credentials/current': () => new Response(null, { status: 204 }),
    });
    const region = await signInAndOpen(desktop);
    const end = await within(region).findByRole('button', { name: 'Sign out here', description: `${rowLabel} · since ${dateTimeOf(createdAt)}` });
    fireEvent.click(end);

    const question = await screen.findByRole('group', { name: /^End the sign-in / });
    expect(question.textContent).toContain(`End the sign-in “${questionLabel}”?`);
    expect(question.textContent).toContain('you will need a new link from an operator');
    expect(ends(calls)).toEqual([]);
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    expect(ends(calls)).toEqual([{ method: 'DELETE', path: '/v1/credentials/current' }]);
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
  });

  // The current sign-in's question names one credential. A password change
  // in the same drawer replaces it: Yes must not then end the new one, which
  // the question does not name (issue #2706).
  it('drops the current sign-in’s question when a password change replaces the credential', async () => {
    const rotatedToken = 'conch_rotated_token_value';
    const passphrase = 'ada’s own long passphrase';
    const next = 'a brand new passphrase for ada';
    const who = { ...member, identity_class: 'member', auth: { scope: 'full', password_set: true, setup_complete: true } };
    const before = { id: 9, label: member.name, device_name: 'Study laptop', created_at: '2026-10-17T09:30:00.000Z', current: true };
    const after = { id: 40, label: 'Kitchen tablet', created_at: '2026-10-23T12:00:00.000Z', current: true };
    const sent: { readonly method: string; readonly path: string; readonly auth: string | null }[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
        const method = init?.method ?? 'GET';
        const auth = new Headers(init?.headers).get('Authorization');
        sent.push({ method, path, auth });
        const token = auth?.replace(/^Bearer /, '');
        if (token !== secret && token !== rotatedToken) return Promise.resolve(json({}, 401));
        if (path === '/v1/whoami') return Promise.resolve(json(who));
        if (path === '/v1/channels') return Promise.resolve(json({ channels: [] }));
        if (path === '/v1/credentials/mine') return Promise.resolve(json({ credentials: [token === secret ? before : after] }));
        if (path === '/v1/password/mine' && method === 'PUT') {
          return Promise.resolve(json({ credential: { ...after, principal_id: 2, renews: true }, token: rotatedToken, revoked: 1 }));
        }
        if (path === '/v1/credentials/current' && method === 'DELETE') return Promise.resolve(new Response(null, { status: 204 }));
        return Promise.resolve(json({}, 404));
      }),
    );
    const region = await signInAndOpen();
    const here = await item(region, 'On Study laptop');
    fireEvent.click(within(here).getByRole('button', { name: 'Sign out here' }));
    const question = await screen.findByRole('group', { name: /^End the sign-in “On Study laptop \(This device\)”\?/ });
    expect(within(question).getByRole('button', { name: 'Yes, sign out' })).toBeDefined();

    fireEvent.click(screen.getByRole('button', { name: 'Password' }));
    const password = screen.getByRole('region', { name: 'Password' });
    fireEvent.change(within(password).getByLabelText('Current password'), { target: { value: passphrase } });
    fireEvent.change(within(password).getByLabelText('New password'), { target: { value: next } });
    fireEvent.change(within(password).getByLabelText('Type it again'), { target: { value: next } });
    fireEvent.click(within(password).getByRole('button', { name: 'Change password' }));
    await within(password).findByText(/^Your password is changed\./);
    expect(window.localStorage.getItem('conch.web.token') ?? window.sessionStorage.getItem('conch.web.token')).toBe(rotatedToken);

    // The question about the old credential is gone, and the list is read
    // again with the new one, which it now names.
    expect(screen.queryByRole('group', { name: /^End the sign-in “On Study laptop/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Yes, sign out' })).toBeNull();
    const now = await item(region, 'Kitchen tablet');
    expect(within(region).queryByText('On Study laptop', { selector: 'span' })).toBeNull();
    expect(sent.filter((c) => c.path === '/v1/credentials/mine').map((c) => c.auth)).toEqual([`Bearer ${secret}`, `Bearer ${rotatedToken}`]);

    // Asked again, the question names the credential Yes would end.
    fireEvent.click(within(now).getByRole('button', { name: 'Sign out here' }));
    const again = await screen.findByRole('group', { name: /^End the sign-in “Kitchen tablet \(This device\)”\?/ });
    fireEvent.click(within(again).getByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    expect(sent.filter((c) => c.method === 'DELETE')).toEqual([{ method: 'DELETE', path: '/v1/credentials/current', auth: `Bearer ${rotatedToken}` }]);
  });

  // A stand-in conchd for ada with a password, whose password change answers
  // only when the test says, with a new credential for this page.
  function rotating() {
    const rotatedToken = 'conch_rotated_token_value';
    const who = { ...member, identity_class: 'member', auth: { scope: 'full', password_set: true, setup_complete: true } };
    const before = { id: 9, label: member.name, device_name: 'Study laptop', created_at: '2026-10-17T09:30:00.000Z', current: true };
    const after = { id: 40, label: 'Kitchen tablet', created_at: '2026-10-23T12:00:00.000Z', current: true };
    const control = {
      rotatedToken,
      sent: [] as { readonly method: string; readonly path: string; readonly auth: string | null }[],
      answerPassword: (): void => undefined,
      answerSignOut: (): void => undefined,
    };
    // Nothing is left waiting for the next test.
    onTestFinished(() => {
      control.answerPassword();
      control.answerSignOut();
    });
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
        const method = init?.method ?? 'GET';
        const auth = new Headers(init?.headers).get('Authorization');
        control.sent.push({ method, path, auth });
        const token = auth?.replace(/^Bearer /, '');
        if (token !== secret && token !== rotatedToken) return Promise.resolve(json({}, 401));
        if (path === '/v1/whoami') return Promise.resolve(json(who));
        if (path === '/v1/channels') return Promise.resolve(json({ channels: [] }));
        if (path === '/v1/credentials/mine') return Promise.resolve(json({ credentials: [token === secret ? before : after] }));
        // The browser's own session, which a sign-out ends first.
        if (path === '/v1/sessions' && method === 'POST') {
          const at = '2026-10-23T12:00:00.000Z';
          return Promise.resolve(json({ schema: 'conch.session.v1', id: 100, principal_id: 2, kind: 'human', name: member.name, client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201));
        }
        if (path === '/v1/sessions/100' && method === 'DELETE') return Promise.resolve(new Response(null, { status: 204 }));
        if (path === '/v1/password/mine' && method === 'PUT') {
          return new Promise<Response>((resolve) => {
            control.answerPassword = () => {
              resolve(json({ credential: { ...after, principal_id: 2, renews: true }, token: rotatedToken, revoked: 1 }));
            };
          });
        }
        if (path === '/v1/credentials/current' && method === 'DELETE') {
          return new Promise<Response>((resolve) => {
            control.answerSignOut = () => {
              resolve(new Response(null, { status: 204 }));
            };
          });
        }
        return Promise.resolve(json({}, 404));
      }),
    );
    return control;
  }

  function changePassword() {
    const next = 'a brand new passphrase for ada';
    fireEvent.click(screen.getByRole('button', { name: 'Password' }));
    const password = screen.getByRole('region', { name: 'Password' });
    fireEvent.change(within(password).getByLabelText('Current password'), { target: { value: 'ada’s own long passphrase' } });
    fireEvent.change(within(password).getByLabelText('New password'), { target: { value: next } });
    fireEvent.change(within(password).getByLabelText('Type it again'), { target: { value: next } });
    fireEvent.click(within(password).getByRole('button', { name: 'Change password' }));
    return password;
  }

  // Ending this browser's sign-in and changing the password exclude each
  // other (issue #2706): while the change is out, End this sign-in and an
  // open question's Yes wait, and say why; the change then replaces the
  // credential, and the question about the old one is gone.
  it('makes ending this sign-in wait while a password change is out', async () => {
    const server = rotating();
    const region = await signInAndOpen();
    const here = await item(region, 'On Study laptop');
    fireEvent.click(within(here).getByRole('button', { name: 'Sign out here' }));
    const question = await screen.findByRole('group', { name: /^End the sign-in “On Study laptop \(This device\)”\?/ });

    changePassword();
    await waitFor(() => {
      expect(server.sent.some((c) => c.method === 'PUT' && c.path === '/v1/password/mine')).toBe(true);
    });
    const yes = within(question).getByRole<HTMLButtonElement>('button', { name: 'Yes, sign out' });
    expect(yes.disabled).toBe(true);
    expect(within(question).getByText(passwordChangeWait)).toBeDefined();
    const end = within(here).getByRole<HTMLButtonElement>('button', { name: 'Sign out here', description: /Your password is being changed/ });
    expect(end.disabled).toBe(true);
    fireEvent.click(yes);
    fireEvent.click(end);
    expect(server.sent.filter((c) => c.method === 'DELETE')).toEqual([]);

    await act(async () => {
      server.answerPassword();
      await Promise.resolve();
    });
    await item(region, 'Kitchen tablet');
    expect(screen.queryByRole('group', { name: /^End the sign-in “On Study laptop/ })).toBeNull();
    expect(within(region).queryByText(passwordChangeWait)).toBeNull();
    expect(server.sent.filter((c) => c.method === 'DELETE')).toEqual([]);
    expect(screen.queryByLabelText('Credential')).toBeNull();
  });

  it('makes a password change wait while this sign-in is being ended', async () => {
    const server = rotating();
    const region = await signInAndOpen();
    fireEvent.click(screen.getByRole('button', { name: 'Password' }));
    const password = screen.getByRole('region', { name: 'Password' });
    const change = within(password).getByRole<HTMLButtonElement>('button', { name: 'Change password' });
    expect(change.disabled).toBe(false);

    const here = await item(region, 'On Study laptop');
    fireEvent.click(within(here).getByRole('button', { name: 'Sign out here' }));
    const question = await screen.findByRole('group', { name: /^End the sign-in “On Study laptop \(This device\)”\?/ });
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, sign out' }));
    await waitFor(() => {
      expect(server.sent.some((c) => c.method === 'DELETE' && c.path === '/v1/credentials/current')).toBe(true);
    });
    expect(change.disabled).toBe(true);
    expect(within(password).getByText('Signing out. The password cannot change meanwhile.')).toBeDefined();
    // The session was let go first, as every sign-out does.
    expect(server.sent.some((c) => c.method === 'DELETE' && c.path === '/v1/sessions/100')).toBe(true);
    fireEvent.click(change);
    expect(server.sent.some((c) => c.path === '/v1/password/mine')).toBe(false);

    await act(async () => {
      server.answerSignOut();
      await Promise.resolve();
    });
    await screen.findByLabelText('Credential');
    expect(server.sent.some((c) => c.path === '/v1/password/mine')).toBe(false);
  });

  // The last check, at Yes: the credential held is still the one the
  // question named. Another tab changing it meanwhile gets the person asked
  // again, with nothing revoked and nothing released first (issue #2706).
  it('asks again, ending and releasing nothing, when the credential changed since the question', async () => {
    const server = rotating();
    const region = await signInAndOpen();
    const here = await item(region, 'On Study laptop');
    fireEvent.click(within(here).getByRole('button', { name: 'Sign out here' }));
    const question = await screen.findByRole('group', { name: /^End the sign-in “On Study laptop \(This device\)”\?/ });
    // The session a sign-out would end first is there.
    await waitFor(() => {
      expect(server.sent.some((c) => c.method === 'POST' && c.path === '/v1/sessions')).toBe(true);
    });
    const before = server.sent.length;
    const ended = vi.spyOn(api, 'endSession');
    onTestFinished(() => { ended.mockRestore(); });
    const key = window.localStorage.getItem('conch.web.token') === null ? window.sessionStorage : window.localStorage;
    key.setItem('conch.web.token', server.rotatedToken);
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, sign out' }));
    expect((await screen.findByText(/^This sign-in changed after you were asked/)).getAttribute('role')).toBe('alert');
    // Nothing was sent: no revoke, and the session was not let go first,
    // so it is not marked as ended on purpose (issue #2706).
    expect(server.sent.slice(before).filter((c) => c.method !== 'GET')).toEqual([]);
    expect(ended).not.toHaveBeenCalled();
  });

  it.each([
    ['refuses', () => json({ code: 'internal_error', message: 'no' }, 500), 'The server refused. The sign-in was not ended.'],
  ])('keeps the sign-in listed, and says so, when the server %s', async (_case, handler, line) => {
    serve({ ...listed(), '/v1/credentials/mine/8': handler });
    const region = await signInAndOpen();
    const link = await item(region, 'sign-in link 3');
    fireEvent.click(within(link).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(within(link).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText(line);
    expect(within(region).getByText('sign-in link 3', { selector: 'span' })).toBeDefined();
  });

  it('#3938 reads the sign-ins again after a lost answer to ending one', async () => {
    let ended = false;
    let asked = false;
    const calls = serve({
      '/v1/credentials/mine': () => json({ credentials: signIns.filter((signIn) => !ended || signIn.id !== 8) }),
      '/v1/credentials/mine/8': () => {
        if (!asked) {
          asked = true;
          return json({ code: 'forbidden', message: 'no' }, 403);
        }
        ended = true;
        throw new TypeError('cut');
      },
    });
    const region = await signInAndOpen();
    const link = await item(region, 'sign-in link 3');
    fireEvent.click(within(link).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(within(link).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText('The server refused. The sign-in was not ended.');
    fireEvent.click(within(link).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(within(link).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText('No answer from the server. This page cannot tell whether the sign-in was ended.');
    await waitFor(() => {
      expect(within(region).getAllByRole('listitem')).toHaveLength(2);
    });
    expect(within(region).queryByText('sign-in link 3', { selector: 'span' })).toBeNull();
    expect(reads(calls)).toHaveLength(2);
    expect(ends(calls)).toHaveLength(2);
  });

  it('drops a sign-in the server no longer knows as the caller’s', async () => {
    serve({ ...listed(), '/v1/credentials/mine/8': () => json({ code: 'credential_not_found', message: 'credential not found' }, 404) });
    const region = await signInAndOpen();
    const link = await item(region, 'sign-in link 3');
    fireEvent.click(within(link).getByRole('button', { name: 'End this sign-in' }));
    fireEvent.click(within(link).getByRole('button', { name: 'Yes, end it' }));
    await within(region).findByText('The sign-in “sign-in link 3” had already ended.');
    expect(within(region).queryByText('sign-in link 3', { selector: 'span' })).toBeNull();
  });

  it('says so when the list cannot be read', async () => {
    serve({ '/v1/credentials/mine': () => json({ code: 'internal_error', message: 'no' }, 500) });
    const region = await signInAndOpen();
    expect((await within(region).findByRole('alert')).textContent).toBe('Could not read your sign-ins.');
  });

  it('returns to sign-in when the credential is no longer valid', async () => {
    serve({ '/v1/credentials/mine': () => json({}, 401) });
    await signInAndOpen();
    await screen.findByText('Signed out: the credential is no longer valid');
  });
});

// Add a device (issue #714, design §6.2): a member's own link for another
// device, made after a recent proof of the password, shown only on Reveal
// and never while this tab shares its screen.
describe('add a device', () => {
  const linkCode = `conch_sil_${'D'.repeat(43)}`;
  const accountWho = { ...member, identity_class: 'member', auth: { scope: 'full', password_set: true, setup_complete: true } };
  const link = { id: 21, principal_id: 2, created_by: 2, created_at: '2026-10-23T12:00:00.000Z', expires_at: '2026-10-23T12:10:00.000Z', purpose: 'device', label: 'phone' };

  interface Sent {
    readonly method: string;
    readonly path: string;
    readonly body: unknown;
  }

  // device is ada's server, with a password: the first try to make a link
  // asks for a recent proof (unless proved), and the proof is the one
  // password.
  function device(options: { proved?: boolean; who?: object } = {}) {
    const sent: Sent[] = [];
    let proved = options.proved ?? false;
    let open: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
        const method = init?.method ?? 'GET';
        const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
        sent.push({ method, path, body });
        if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
        if (path === '/v1/whoami') return Promise.resolve(json(options.who ?? accountWho));
        if (path === '/v1/channels') return Promise.resolve(json({ channels: [] }));
        if (path === '/v1/credentials/mine') return Promise.resolve(json({ credentials: signIns }));
        if (path === '/v1/sign-in-links/mine' && method === 'GET') return Promise.resolve(json({ sign_in_links: open }));
        if (path === '/v1/sign-in-links/mine' && method === 'POST') {
          if (!proved) return Promise.resolve(json({ code: 'reauth_required', message: 'needs a recent proof' }, 403));
          open = [link];
          return Promise.resolve(json({ sign_in_link: link, code: linkCode }, 201));
        }
        if (path === '/v1/sign-in-links/mine/21' && method === 'DELETE') {
          open = [];
          return Promise.resolve(new Response(null, { status: 204 }));
        }
        if (path === '/v1/reauth') {
          if ((body as { password?: string }).password !== 'ada’s own long passphrase') return Promise.resolve(json({ code: 'auth_failed', message: 'no' }, 401));
          proved = true;
          return Promise.resolve(json({ until: '2026-10-23T12:10:00.000Z' }));
        }
        return Promise.resolve(json({}, 404));
      }),
    );
    return sent;
  }

  async function openAddDevice() {
    const region = await signInAndOpen();
    return within(region).findByRole('region', { name: 'Add a device' });
  }

  it('#3938 keeps a coded refusal, then lists a device link whose answer was lost', async () => {
    let attempts = 0;
    const calls = serve({
      '/v1/whoami': () => json(accountWho),
      '/v1/sign-in-links/mine': (method) => {
        if (method === 'GET') return json({ sign_in_links: attempts === 2 ? [link] : [] });
        attempts++;
        if (attempts === 1) return json({ code: 'too_many_device_links', message: 'no' }, 409);
        throw new TypeError('cut');
      },
    });
    const section = within(await openAddDevice());
    await section.findByText('None open.');
    const field = section.getByLabelText<HTMLInputElement>('Name for the device (optional)');
    fireEvent.change(field, { target: { value: 'phone' } });
    fireEvent.click(section.getByRole('button', { name: 'Make a device link' }));
    await section.findByText('You already have as many open device links as you may. Close one below first.');
    fireEvent.click(section.getByRole('button', { name: 'Make a device link' }));
    await section.findByText('No answer from the server. This page cannot tell whether the link was made. It may exist now: look for it below before you make another.');
    await section.findByRole('button', { name: 'Close link', description: 'phone' });
    expect(field.value).toBe('phone');
    expect(calls.filter((call) => call.path === '/v1/sign-in-links/mine').map((call) => call.method)).toEqual(['GET', 'POST', 'POST', 'GET']);
  });

  it('#3938 keeps a coded close refusal, then reads the device links after a lost close answer', async () => {
    let attempts = 0;
    const calls = serve({
      '/v1/whoami': () => json(accountWho),
      '/v1/sign-in-links/mine': () => json({ sign_in_links: attempts === 2 ? [] : [link] }),
      '/v1/sign-in-links/mine/21': () => {
        attempts++;
        if (attempts === 1) return json({ code: 'forbidden', message: 'no' }, 403);
        throw new TypeError('cut');
      },
    });
    const section = within(await openAddDevice());
    fireEvent.click(await section.findByRole('button', { name: 'Close link' }));
    await section.findByText('Could not close that link.');
    fireEvent.click(section.getByRole('button', { name: 'Close link' }));
    await section.findByText('No answer from the server. This page cannot tell whether the link was closed.');
    await section.findByText('None open.');
    expect(calls.filter((call) => call.path.startsWith('/v1/sign-in-links/mine')).map((call) => call.method)).toEqual(['GET', 'DELETE', 'DELETE', 'GET']);
  });

  it('asks for the password first, then makes the link, hidden until Reveal, and forgets it on Done', async () => {
    const sent = device();
    const writes: string[] = [];
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: (text: string) => {
          writes.push(text);
          return Promise.resolve();
        },
      },
    });
    onTestFinished(() => {
      Reflect.deleteProperty(navigator, 'clipboard');
    });
    const container = document.body;
    const section = await openAddDevice();
    fireEvent.change(within(section).getByLabelText('Name for the device (optional)'), { target: { value: 'phone' } });
    fireEvent.click(within(section).getByRole('button', { name: 'Make a device link' }));

    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    expect(within(dialog).queryByLabelText('Code from your authenticator app')).toBeNull();
    // What was typed in the form is kept underneath.
    expect(within(section).getByLabelText<HTMLInputElement>('Name for the device (optional)').value).toBe('phone');
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: 'ada’s own long passphrase' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));

    const made = await within(section).findByRole('group', { name: 'New device link' });
    expect(made.textContent).toContain('It is shown only here, and only now.');
    expect(within(made).getByText(/it cannot know about another tab, another app/)).toBeDefined();
    expect(container.innerHTML).not.toContain(linkCode);
    expect(sent.filter((c) => c.path === '/v1/sign-in-links/mine' && c.method === 'POST').map((c) => c.body)).toEqual([{ label: 'phone' }, { label: 'phone' }]);

    fireEvent.click(within(made).getByRole('button', { name: 'Copy link' }));
    await within(made).findByText('Copied.');
    expect(writes).toEqual([`${origin}/app/#/signin/${linkCode}`]);
    expect(container.innerHTML).not.toContain(linkCode);

    fireEvent.click(within(made).getByRole('button', { name: 'Reveal link' }));
    expect(within(made).getByLabelText<HTMLInputElement>('Device link').value).toBe(`${origin}/app/#/signin/${linkCode}`);
    fireEvent.click(within(made).getByRole('button', { name: 'Hide link' }));
    expect(within(made).queryByLabelText('Device link')).toBeNull();

    fireEvent.click(within(made).getByRole('button', { name: 'Done' }));
    expect(within(section).queryByRole('group', { name: 'New device link' })).toBeNull();
    expect(container.innerHTML).not.toContain(linkCode);
    // It is listed as open, without its code, and Close ends it.
    const list = await within(section).findByRole('list', { name: 'Open device links' });
    fireEvent.click(within(list).getByRole('button', { name: 'Close link' }));
    await within(section).findByText('None open.');
    expect(sent.some((c) => c.method === 'DELETE' && c.path === '/v1/sign-in-links/mine/21')).toBe(true);
  });

  it('refuses to reveal the link while this tab shares its screen, and hides it when a share starts', async () => {
    device({ proved: true });
    const section = await openAddDevice();
    fireEvent.click(within(section).getByRole('button', { name: 'Make a device link' }));
    const made = await within(section).findByRole('group', { name: 'New device link' });
    fireEvent.click(within(made).getByRole('button', { name: 'Reveal link' }));
    expect(within(made).getByLabelText('Device link')).toBeDefined();

    const share = await holdShare();
    await act(async () => {});
    expect(within(made).queryByLabelText('Device link')).toBeNull();
    expect(within(made).getByText(/This tab is sharing its screen/)).toBeDefined();
    expect(within(made).getByRole<HTMLButtonElement>('button', { name: 'Reveal link' }).disabled).toBe(true);
    expect(document.body.innerHTML).not.toContain(linkCode);

    await act(async () => {
      await share.stop();
    });
    fireEvent.click(within(made).getByRole('button', { name: 'Reveal link' }));
    expect(within(made).getByLabelText('Device link')).toBeDefined();
  });

  it('makes no link on a page served over plain HTTP beyond this machine, since it asks for the password', async () => {
    device();
    render(<App origin="http://192.168.1.20:8080" />);
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Your sign-ins' }));
    const section = await screen.findByRole('region', { name: 'Add a device' });
    expect(within(section).getByText(insecureLine)).toBeDefined();
    expect(within(section).queryByRole('button', { name: 'Make a device link' })).toBeNull();
  });

  // Security review N5: only the routes that take a password or a code are
  // believed when they answer 401 auth_failed; on any other, it is the
  // credential refused, and the page signs out.
  it('signs out on a 401 auth_failed from a route that takes no password', async () => {
    device();
    const real = globalThis.fetch;
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
        if (path === '/v1/sign-in-links/mine' && init?.method === 'POST') return Promise.resolve(json({ code: 'auth_failed', message: 'no' }, 401));
        return real(input, init);
      }),
    );
    const section = await openAddDevice();
    fireEvent.click(within(section).getByRole('button', { name: 'Make a device link' }));
    await screen.findByText('Signed out: the credential is no longer valid');
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
    expect(screen.queryByRole('dialog', { name: 'Confirm it is you' })).toBeNull();
  });

  it('is not offered to an operator', async () => {
    device({ who: { ...accountWho, role: 'operator' } });
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Your sign-ins' }));
    await within(screen.getByRole('region', { name: 'Your sign-ins' })).findByRole('list', { name: 'Sign-ins' });
    expect(screen.queryByRole('heading', { name: 'Add a device' })).toBeNull();
  });
});
