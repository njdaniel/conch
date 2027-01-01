// "Ask for a link" (Permissions V2 B2b, issue #2949): a member who may not make
// member links asks for one, reads where the request stands, and claims the
// approved link once. conchd is a stand-in fetch.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { requestsOffLine } from './MemberLinkRequests';
import { dateTimeOf } from './time';
import { held, pressTwice } from './pressTwice.testing';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const memberToken = 'conch_member_secret';
const created_at = '2026-10-14T00:00:00Z';
const claim_by = '2026-10-20T00:00:00Z';
const braked_at = '2026-10-15T00:00:00Z';
const claimedCode = `conch_inv_${'C'.repeat(43)}`;

const braked = { id: 2, kind: 'human', name: 'ada', role: 'member', may_invite: false };

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

interface Call {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}
type Route = (call: Call) => Response | Promise<Response>;

function serve(routes: Record<string, Route>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      calls.push({ method, path, body });
      const route = routes[`${method} ${path}`];
      return Promise.resolve(route === undefined ? json({}, 404) : route({ method, path, body }));
    }),
  );
  return calls;
}

const requestOf = (extra: object = {}) => ({
  id: 8,
  approval_id: 31,
  requester_id: 2,
  requester_name: 'ada',
  channel_id: 4,
  max_uses: 5,
  expires_in_seconds: 604800,
  state: 'pending',
  created_at,
  ...extra,
});

const listOf = (requests: object[], requests_on = true) => ({ requests, requests_on });

// opened shows the page as a member whose invites are off, with the panel open.
async function opened(routes: Record<string, Route>, who: object = braked): Promise<{ calls: Call[]; panel: HTMLElement }> {
  window.localStorage.setItem(key, memberToken);
  const calls = serve({
    'GET /v1/whoami': () => json(who),
    'GET /v1/channels': () => json({ channels: [{ id: 1, name: 'general', created_at }] }),
    ...routes,
  });
  render(<App origin={origin} />);
  const panel = await screen.findByRole('region', { name: 'Invites' });
  fireEvent.click(within(panel).getByRole('button', { name: 'Invite someone' }));
  return { calls, panel };
}

const posts = (calls: Call[], path: string) => calls.filter((c) => c.method === 'POST' && c.path === path);

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('asking for a member link', () => {
  it('says requests are off, and shows no form, when the server takes none', async () => {
    const { panel } = await opened({ 'GET /v2/invites/requests': () => json(listOf([], false)) });
    expect(await within(panel).findByText(requestsOffLine)).toBeDefined();
    expect(within(panel).queryByRole('button', { name: 'Ask for a link' })).toBeNull();
  });

  it('offers the form and sends nothing but what was chosen', async () => {
    const { calls, panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf([])),
      'POST /v2/invites/requests': () => json(requestOf(), 201),
    });
    fireEvent.click(await within(panel).findByRole('button', { name: 'Ask for a link' }));
    await waitFor(() => {
      expect(posts(calls, '/v2/invites/requests')).toHaveLength(1);
    });
    // The defaults are the server's own, so they are not sent.
    expect(posts(calls, '/v2/invites/requests')[0]?.body).toEqual({});
  });

  it('sends the note, the number of people and the lifetime, then lists the request waiting', async () => {
    let listed: object[] = [];
    const { calls, panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf(listed)),
      'POST /v2/invites/requests': () => {
        listed = [requestOf({ note: 'for my sister', max_uses: 2, expires_in_seconds: 86400 })];
        return json(listed[0], 201);
      },
    });
    fireEvent.change(await within(panel).findByLabelText(/Why do you need it/), { target: { value: '  for my sister ' } });
    fireEvent.change(within(panel).getByLabelText('Number of people'), { target: { value: '2' } });
    fireEvent.change(within(panel).getByLabelText('Lasts'), { target: { value: '1 day' } });
    fireEvent.click(within(panel).getByRole('button', { name: 'Ask for a link' }));
    expect(await within(panel).findByText('Waiting for a decision')).toBeDefined();
    expect(posts(calls, '/v2/invites/requests')[0]?.body).toEqual({ note: 'for my sister', max_uses: 2, expires_in_seconds: 86400 });
    // One at a time: the form is replaced by the line saying so.
    expect(within(panel).queryByRole('button', { name: 'Ask for a link' })).toBeNull();
    expect(within(panel).getByText('for my sister')).toBeDefined();
  });

  it.each([
    [409, 'link_requests_off', requestsOffLine],
    [409, 'link_request_not_needed', 'You may make invite links yourself: make one directly.'],
    [409, 'link_request_open', /already have a request waiting/],
    [409, 'channel_archived', /is archived/],
    [400, 'invalid_request', /did not accept that request/],
    [403, 'human_required', 'Only people ask for invite links.'],
    [500, 'something_new', 'The server refused the request.'],
  ])('says a refusal %i %s in the page’s own words', async (status, code, line) => {
    const { panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf([])),
      'POST /v2/invites/requests': () => json({ code, message: 'a server line that is not shown' }, status),
    });
    fireEvent.click(await within(panel).findByRole('button', { name: 'Ask for a link' }));
    const alert = await within(panel).findByRole('alert');
    expect(alert.textContent).toMatch(line);
    expect(within(panel).queryByText('a server line that is not shown')).toBeNull();
  });
});

describe('the requester’s own requests', () => {
  it.each([
    [{ state: 'pending' }, 'Waiting for a decision'],
    [{ state: 'refused' }, 'Refused'],
    [{ state: 'expired' }, /^Expired/],
    [{ state: 'claimed', claimed_at: braked_at }, new RegExp(`^The link was claimed on ${dateTimeOf(braked_at)}`)],
    [{ state: 'approved', claim_by }, `Approved: get the link by ${dateTimeOf(claim_by)}`],
    [{ state: 'a_state_from_later' }, 'a_state_from_later'],
  ])('says %o in words', async (extra, line) => {
    const { panel } = await opened({ 'GET /v2/invites/requests': () => json(listOf([requestOf(extra)])) });
    const list = await within(panel).findByRole('list');
    const shown = within(list).getByText((_, el) => el?.tagName === 'STRONG' && (typeof line === 'string' ? el.textContent === line : line.test(el.textContent)));
    expect(shown).toBeDefined();
  });

  it('says who turned the requester’s invite permission off, and when', async () => {
    const { panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf([requestOf({ state: 'refused', requester_braked: true, braked_by: 1, braked_by_name: 'nick', braked_at })])),
    });
    expect(await within(panel).findByText(`Your invite permission was turned off by nick on ${dateTimeOf(braked_at)}.`)).toBeDefined();
  });

  it('claims an approved request, shows its link once, and forgets it at Done', async () => {
    let claimed = false;
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(window.navigator, 'clipboard', { configurable: true, value: { writeText } });
    const { calls, panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf([requestOf(claimed ? { state: 'claimed', claimed_at: braked_at, invite_id: 9 } : { state: 'approved', claim_by })])),
      'POST /v2/invites/requests/8/claim': () => {
        claimed = true;
        return json(
          {
            request: requestOf({ state: 'claimed', invite_id: 9 }),
            invite: { id: 9, kind: 'member', created_by: 2, created_by_name: 'ada', created_at, uses: 0, joiners: 0, credential_lifetime_seconds: 60 },
            code: claimedCode,
          },
          200,
        );
      },
    });
    fireEvent.click(await within(panel).findByRole('button', { name: 'Get the link' }));
    const field = await within(panel).findByRole<HTMLInputElement>('textbox', { name: 'Invite link' });
    expect(field.value).toBe(`${origin}/app/#/invite/${claimedCode}`);
    expect(posts(calls, '/v2/invites/requests/8/claim')).toHaveLength(1);
    // The request now reads claimed, and offers no second claim.
    await within(panel).findByText(/^The link was claimed on/);
    expect(within(panel).queryByRole('button', { name: 'Get the link' })).toBeNull();

    fireEvent.click(within(panel).getByRole('button', { name: 'Copy link' }));
    await within(panel).findByText('Copied.');
    expect(writeText).toHaveBeenCalledWith(`${origin}/app/#/invite/${claimedCode}`);

    fireEvent.click(within(panel).getByRole('button', { name: 'Done' }));
    expect(within(panel).queryByRole('textbox', { name: 'Invite link' })).toBeNull();
    // Nowhere else holds it.
    expect(document.documentElement.outerHTML).not.toContain(claimedCode);
    expect(window.location.href).not.toContain(claimedCode);
    for (const storage of [window.localStorage, window.sessionStorage]) {
      for (let i = 0; i < storage.length; i++) expect(storage.getItem(storage.key(i) ?? '')).not.toContain(claimedCode);
    }
  });

  it.each([
    [409, 'approval_not_approved', 'That request has not been approved.'],
    [409, 'approval_run_window_passed', /time to get this link has passed/],
    [409, 'approval_already_run', /already claimed/],
    [403, 'invite_not_allowed', /can no longer approve, or your invites were turned off/],
    [403, 'invite_allowance_exceeded', /as many open links as you may/],
    [403, 'invites_paused', 'Invites are paused on this server for now.'],
    [404, 'link_request_not_found', 'That request is gone.'],
  ])('says a claim refused %i %s, and shows no link', async (status, code, line) => {
    const { panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf([requestOf({ state: 'approved', claim_by })])),
      'POST /v2/invites/requests/8/claim': () => json({ code, message: 'a server line that is not shown' }, status),
    });
    fireEvent.click(await within(panel).findByRole('button', { name: 'Get the link' }));
    const alert = await within(panel).findByRole('alert');
    expect(alert.textContent).toMatch(line);
    expect(within(panel).queryByRole('textbox', { name: 'Invite link' })).toBeNull();
  });
});

describe('while a request or a claim is sent (#3777)', () => {
  it.each([
    { button: 'Ask for a link', rows: [], post: '/v2/invites/requests' },
    { button: 'Get the link', rows: [requestOf({ state: 'approved', claim_by })], post: '/v2/invites/requests/8/claim' },
  ])('keeps $button focusable and sends one request for two presses', async ({ button, rows, post }) => {
    const { calls, panel } = await opened({
      'GET /v2/invites/requests': () => json(listOf(rows)),
      [`POST ${post}`]: () => held(),
    });
    pressTwice(await within(panel).findByRole('button', { name: button }));
    await waitFor(() => {
      expect(posts(calls, post)).toHaveLength(1);
    });
  });
});
