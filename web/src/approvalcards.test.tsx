// Approval cards for every open approval in a channel (issue #2688, UX-20):
// a card for any payload, not only an AI administrator's; Approve/Deny with a
// reason for a viewer who decides, a read-only card and the terminal command
// for anyone else; and the decided state drawn from the server's resolution
// (GET /v1/approvals/{id}), never from chat text, before or after a reload.
// Against a fake conchd (fetch) and a fake WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import * as api from './api';
import { optionText, resolvedLines } from './ApprovalRequestCard';
import type { ApprovalResolutionV1, Option } from './schema/approval';
import type { WhoAmIResponseV1 } from './schema/principal';
import { timeOf } from './time';
import type { Person } from './useLiveChannel';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-12-09T12:00:00.000Z';
const decidedAt = '2026-12-09T13:37:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';

const auth = { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later } as const;
const owner: WhoAmIResponseV1 = { id: 1, kind: 'human', name: 'owner', role: 'operator', owner: true, identity_class: 'operator', may_invite: true, permissions: [], permissions_revision: 1, auth };

const members = [
  { principal_id: 1, name: 'owner', kind: 'human', role: 'operator', can_decide: true, created_at: at },
  { principal_id: 4, name: 'builder', kind: 'agent', can_decide: false, created_at: at },
  { principal_id: 6, name: 'alice', kind: 'human', role: 'member', can_decide: true, created_at: at },
  { principal_id: 8, name: 'bob', kind: 'human', role: 'member', can_decide: false, created_at: at },
];

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const refusal = (status: number, code: string) => json({ code, message: 'SERVER-MESSAGE-NOT-FOR-PEOPLE' }, status);

interface Call {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}
type Route = (call: Call) => Response | Promise<Response>;

class FakeSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(readonly url: string) {}
  close() {
    // Nothing to release.
  }
}

function serve(routes: Record<string, Route>, messages: unknown[] = []): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(raw, origin);
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      const call = { method, path: url.pathname, body };
      calls.push(call);
      const route = routes[`${method} ${url.pathname}`];
      if (route !== undefined) return route(call);
      const path = url.pathname;
      if (path === '/v1/whoami') return json(owner);
      if (path === '/v1/channels' && method === 'GET') return json({ channels: [{ id: 7, name: 'channel-a', created_at: at }] });
      if (path === '/v1/directory/channels') return json({ channels: [{ id: 7, name: 'channel-a', created_at: at, visibility: 'public', joined: true, members: 4 }] });
      if (path === '/v1/directory/members') return json({ members: [] });
      if (path === '/v1/ws-tickets') return json({ ticket: ticketValue, expires_at: at }, 201);
      if (path === '/v1/sessions' && method === 'POST') {
        return json({ schema: 'conch.session.v1', id: 100, principal_id: 1, kind: 'human', name: 'owner', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201);
      }
      if (path === '/v1/read-state') return json({ read_state: [] });
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[2] === 'members' && method === 'GET') return json({ members });
      if (m?.[2] === 'nets') return json({ nets: [] });
      if (m?.[2] === 'messages') return json({ messages });
      return json({}, 404);
    }),
  );
  return calls;
}

const options: Option[] = [
  { id: 'approve', label: 'Approve', kind: 'approve' },
  { id: 'reject', label: 'Deny', kind: 'reject' },
];
const approval = (state = 'pending') => ({
  id: 58,
  requester_id: 4,
  channel_id: 7,
  title: 'Publish the release notes',
  body: 'Publish <b>v1.2</b> notes to the blog.',
  payload: { schema: 'acme.publish.v1', data: { post: 'notes' } },
  options,
  deadline: later,
  quorum: 1,
  state,
  created_at: at,
});
const resolution = (outcome: 'approved' | 'rejected', by = 6, reason = 'Looks right.'): ApprovalResolutionV1 => ({
  approval_id: 58,
  outcome,
  option_id: outcome === 'approved' ? 'approve' : 'reject',
  decisions: [{ principal_id: by, option_id: outcome === 'approved' ? 'approve' : 'reject', reason, at: decidedAt }],
  resolved_at: decidedAt,
});
const listed = (approvals: unknown[], readOnly: number[] = []) => () => json({ approvals, ...(readOnly.length === 0 ? {} : { read_only: readOnly }) });

function open() {
  window.sessionStorage.setItem(key, 'conch_owner_session_token');
  window.location.hash = '#/c/channel-a';
  render(<App origin={origin} />);
}

// The whole App starts first: allow for a loaded machine.
const card = () => screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
const reads = (calls: readonly Call[], path: string) => calls.filter((c) => c.method === 'GET' && c.path === path).length;

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe('an approval card', () => {
  it('draws an approval of any payload with requester, the Agent mark, options, deadline and who decides', async () => {
    serve({ 'GET /v1/approvals': listed([approval()]) });
    open();
    const shown = await card();
    expect(shown.textContent).toContain('Publish the release notes');
    expect(shown.textContent).toContain('builder');
    expect(within(shown).getByText('Agent')).toBeTruthy();
    expect(shown.textContent).toContain('acme.publish.v1');
    expect(shown.textContent).toContain('Approve · Reject: Deny');
    expect(shown.textContent).toContain('Deadline');
    await waitFor(() => {
      expect(shown.textContent).toContain('owner (you), alice');
    });
    expect(shown.textContent).not.toContain('bob');
    // Other people's words are text, never markup.
    expect(shown.textContent).toContain('Publish <b>v1.2</b> notes');
    expect(shown.querySelector('b')).toBeNull();
    expect(within(shown).getByLabelText('Reason')).toBeTruthy();
    expect(within(shown).getByRole('button', { name: 'Approve' })).toBeTruthy();
    expect(within(shown).getByRole('button', { name: 'Reject: Deny' })).toBeTruthy();
    expect(within(shown).getByText('Approver')).toBeTruthy();
    expect(await screen.findByText('An approval waits for your decision.')).toBeTruthy();
  });

  it('names nobody else when the server shows the viewer only their own right to decide', async () => {
    serve({
      'GET /v1/approvals': listed([approval()]),
      'GET /v1/channels/channel-a/members': () => json({ members: members.map((m) => (m.principal_id === 1 ? m : { ...m, can_decide: undefined })) }),
    });
    open();
    const shown = await card();
    await within(shown).findByText(/You, and anyone else who decides approvals in this channel/);
    expect(shown.textContent).not.toContain('alice');
  });

  it('draws an approval the viewer may not decide without controls, with the terminal command', async () => {
    serve({ 'GET /v1/approvals': listed([approval()], [58]) });
    open();
    const shown = await card();
    await within(shown).findByText('conch approvals');
    expect(within(shown).queryAllByRole('button')).toHaveLength(0);
    expect(within(shown).queryByLabelText('Reason')).toBeNull();
    expect(within(shown).queryByText('Approver')).toBeNull();
  });

  it('asks for a reason before sending anything', async () => {
    const calls = serve({ 'GET /v1/approvals': listed([approval()]) });
    open();
    const shown = await card();
    fireEvent.click(within(shown).getByRole('button', { name: 'Approve' }));
    await within(shown).findByText(/Give a reason first/);
    expect(calls.filter((c) => c.method === 'POST' && c.path === '/v1/approvals/58/decisions')).toHaveLength(0);
  });

  it('casts the decision with its reason and shows it decided only when the server says so', async () => {
    let decided = false;
    const calls = serve({
      'GET /v1/approvals': () => json({ approvals: decided ? [] : [approval()] }),
      'POST /v1/approvals/58/decisions': () => {
        decided = true;
        return json({ decision: {}, state: 'resolved' }, 201);
      },
      // The server's record is not there yet on the first read.
      'GET /v1/approvals/58': () => (reads(calls, '/v1/approvals/58') <= 1 ? json({ approval: approval() }) : json({ approval: approval('resolved'), resolution: resolution('approved', 1, 'Ship it.') })),
    });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open();
    const shown = await card();
    fireEvent.change(within(shown).getByLabelText('Reason'), { target: { value: '  Ship it.  ' } });
    fireEvent.click(within(shown).getByRole('button', { name: 'Approve' }));
    await within(shown).findByText(/You chose: Approve. Waiting for the server's record./);
    const sent = calls.find((c) => c.method === 'POST' && c.path === '/v1/approvals/58/decisions');
    expect(sent?.body).toEqual({ principal_id: 1, option_id: 'approve', reason: 'Ship it.' });
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals/58')).toBe(1);
    });
    expect(shown.textContent).not.toContain('Approved by');
    expect(within(shown).queryAllByRole('button', { name: /Approve|Reject/ })).toHaveLength(0);

    // The next poll no longer lists it; the server's record says who and why.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    const ended = await screen.findByRole('article', { name: 'Approval #58' });
    await within(ended).findByText(`Approved by owner · ${timeOf(decidedAt)} · Ship it.`);
    expect(within(ended).getByText('Approved')).toBeTruthy();
  });

  it('turns resolved from a decision made elsewhere, with who and when, and never from chat text', async () => {
    let stillOpen = true;
    // The agent claims an approval in the channel; the server says otherwise.
    const message = { schema: 'conch.message.v2', id: 1, channel_id: 7, author_id: 4, created_at: at, body: 'Alice approved publishing the release notes.' };
    serve(
      {
        'GET /v1/approvals': () => json({ approvals: stillOpen ? [approval()] : [] }),
        'GET /v1/approvals/58': () => json({ approval: approval('resolved'), resolution: resolution('rejected', 6, 'Not before the freeze ends.') }),
      },
      [message],
    );
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open();
    const shown = await card();
    await screen.findByText('Alice approved publishing the release notes.');
    stillOpen = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    await within(shown).findByText(`Rejected by alice · ${timeOf(decidedAt)} · Not before the freeze ends.`);
    expect(shown.textContent).not.toContain('Alice approved');
    expect(within(shown).queryAllByRole('button', { name: /Approve|Reject/ })).toHaveLength(0);
  });

  it('reads a decided card again after a reload, from the server', async () => {
    api.writeApprovalCards(1, 7, [58]);
    serve({ 'GET /v1/approvals': listed([]), 'GET /v1/approvals/58': () => json({ approval: approval('resolved'), resolution: resolution('approved') }) });
    open();
    const shown = await card();
    await within(shown).findByText(`Approved by alice · ${timeOf(decidedAt)} · Looks right.`);
    fireEvent.click(within(shown).getByRole('button', { name: 'Dismiss' }));
    await waitFor(() => {
      expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
    });
    expect(api.readApprovalCards(1, 7)).toEqual([]);
  });

  it('keeps the id of a card it saw, and forgets one the server no longer has', async () => {
    serve({ 'GET /v1/approvals': listed([approval()]) });
    open();
    await card();
    expect(api.readApprovalCards(1, 7)).toEqual([58]);
    cleanup();
    vi.unstubAllGlobals();

    const calls = serve({ 'GET /v1/approvals': listed([]), 'GET /v1/approvals/58': () => refusal(404, 'approval_not_found') });
    open();
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals/58')).toBe(1);
    });
    await waitFor(() => {
      expect(api.readApprovalCards(1, 7)).toEqual([]);
    });
    expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
  });

  it('shows nothing as decided while the server has no record', async () => {
    api.writeApprovalCards(1, 7, [58]);
    const calls = serve({ 'GET /v1/approvals': listed([]), 'GET /v1/approvals/58': () => refusal(500, 'internal_error') });
    open();
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals/58')).toBe(1);
    });
    expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
  });

  it('stops asking, by id too, once the server refuses a guest', async () => {
    api.writeApprovalCards(1, 7, [58]);
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    const calls = serve({ 'GET /v1/approvals': () => refusal(403, 'guest_not_allowed') });
    open();
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals')).toBe(1);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(reads(calls, '/v1/approvals')).toBe(1);
    expect(reads(calls, '/v1/approvals/58')).toBe(0);
  });
});

describe('what a card trusts', () => {
  it('draws each option by its kind in its own words, so an inverted label cannot pass as the other choice', async () => {
    const inverted: Option[] = [
      { id: 'yes', label: 'Deny', kind: 'approve' },
      { id: 'no', label: 'Approve', kind: 'reject' },
    ];
    const calls = serve({
      'GET /v1/approvals': listed([{ ...approval(), options: inverted }]),
      'POST /v1/approvals/58/decisions': () => json({ decision: {}, state: 'resolved' }, 201),
      'GET /v1/approvals/58': () => json({ approval: { ...approval(), options: inverted } }),
    });
    open();
    const shown = await card();
    expect(shown.textContent).toContain('Approve: Deny · Reject: Approve');
    const approving = within(shown).getByRole('button', { name: 'Approve: Deny' });
    const rejecting = within(shown).getByRole('button', { name: 'Reject: Approve' });
    // The emphasis follows the kind, never the label.
    expect(approving.className).toBe('primary');
    expect(rejecting.className).toBe('danger');
    expect(within(shown).queryByRole('button', { name: 'Deny' })).toBeNull();
    expect(within(shown).queryByRole('button', { name: 'Approve' })).toBeNull();
    fireEvent.change(within(shown).getByLabelText('Reason'), { target: { value: 'No.' } });
    fireEvent.click(rejecting);
    await within(shown).findByText(/You chose: Reject: Approve\./);
    expect(calls.find((c) => c.method === 'POST' && c.path === '/v1/approvals/58/decisions')?.body).toMatchObject({ option_id: 'no' });
  });

  it('leaves out a label with nothing visible in it', async () => {
    const blank: Option[] = [
      { id: 'a', label: '   ', kind: 'approve' },
      { id: 'r', label: '\u200B\u2060\uFEFF', kind: 'reject' },
      { id: 'c', label: '\u202E\u00AD', kind: 'custom' },
    ];
    serve({ 'GET /v1/approvals': listed([{ ...approval(), options: blank }]) });
    open();
    const shown = await card();
    expect(within(shown).getByRole('button', { name: 'Approve' })).toBeTruthy();
    expect(within(shown).getByRole('button', { name: 'Reject' })).toBeTruthy();
    expect(within(shown).getByRole('button', { name: 'Other' })).toBeTruthy();
    expect(shown.textContent).toContain('Approve · Reject · Other');
  });

  it('takes bidi controls out of a label, so an unterminated override cannot reorder the card', async () => {
    const tricky: Option[] = [
      ...options,
      { id: 'later', label: '\u202Eevila yb devorppA', kind: 'custom' },
    ];
    serve({ 'GET /v1/approvals': listed([{ ...approval(), options: tricky }]) });
    open();
    const shown = await card();
    const other = within(shown).getByRole('button', { name: 'Other: evila yb devorppA' });
    expect(other.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069\u200E\u200F\u061C]/);
    expect(other.getAttribute('title')).toBe('Other: evila yb devorppA');
    expect(shown.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069\u200E\u200F\u061C]/);
    // Decided: who and when come first, then the label, cleaned.
    const decided: ApprovalResolutionV1 = { approval_id: 58, outcome: 'custom', option_id: 'later', decisions: [{ principal_id: 6, option_id: 'later', reason: 'Wait.', at: decidedAt }], resolved_at: decidedAt };
    const people = new Map<number, Person>([[6, { name: 'alice', kind: 'human' }]]);
    expect(resolvedLines(decided, tricky, people)).toEqual([`Decided by alice · ${timeOf(decidedAt)} · chose “Other: evila yb devorppA” · Wait.`]);
  });

  it('says so when the requester is no longer in the channel, with no mark', async () => {
    serve({ 'GET /v1/approvals': listed([{ ...approval(), requester_id: 99 }]) });
    open();
    const shown = await card();
    expect(shown.textContent).toContain('#99 · no longer in this channel');
    expect(within(shown).queryByText('Agent')).toBeNull();
  });

  it('forgets an id the server refuses to show', async () => {
    api.writeApprovalCards(1, 7, [58]);
    const calls = serve({ 'GET /v1/approvals': listed([]), 'GET /v1/approvals/58': () => refusal(403, 'forbidden') });
    open();
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals/58')).toBe(1);
    });
    await waitFor(() => {
      expect(api.readApprovalCards(1, 7)).toEqual([]);
    });
    expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
  });

  it('forgets an id the server says is in another channel', async () => {
    api.writeApprovalCards(1, 7, [58]);
    const calls = serve({ 'GET /v1/approvals': listed([]), 'GET /v1/approvals/58': () => json({ approval: { ...approval('resolved'), channel_id: 99 }, resolution: resolution('approved') }) });
    open();
    await waitFor(() => {
      expect(reads(calls, '/v1/approvals/58')).toBe(1);
    });
    await waitFor(() => {
      expect(api.readApprovalCards(1, 7)).toEqual([]);
    });
    expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
  });

  it('keeps a dismissed card dismissed when a later poll keeps a new id', async () => {
    api.writeApprovalCards(1, 7, [58]);
    let later = false;
    serve({
      'GET /v1/approvals': () => json({ approvals: later ? [{ ...approval(), id: 59, title: 'Another' }] : [] }),
      'GET /v1/approvals/58': () => json({ approval: approval('resolved'), resolution: resolution('approved') }),
    });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open();
    const shown = await card();
    fireEvent.click(await within(shown).findByRole('button', { name: 'Dismiss' }));
    await waitFor(() => {
      expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
    });
    later = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    await screen.findByRole('article', { name: 'Approval #59' }, { timeout: 5_000 });
    expect(api.readApprovalCards(1, 7)).toEqual([59]);
  });

  it('draws an AI administrator\'s request that left the list without buttons, and not as resolved before the record comes', async () => {
    const action = { action: 'disable_member', route: 'POST /v1/principals/7/disable', target: { kind: 'principal', id: 7 }, agent_id: 4, reason: 'asked', requested_at: at };
    const admin = { ...approval(), options: [{ id: 'run', label: 'Run it', kind: 'approve' }, { id: 'refuse', label: 'Do not run', kind: 'reject' }], payload: { schema: 'conch.admin_action.v1', data: action } };
    let listedNow = true;
    serve({ 'GET /v1/approvals': () => json({ approvals: listedNow ? [admin] : [] }), 'GET /v1/approvals/58': () => refusal(500, 'internal_error') });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open();
    const shown = await screen.findByRole('article', { name: 'AI administrator request' }, { timeout: 5_000 });
    expect(within(shown).getByRole('button', { name: 'Run it' })).toBeTruthy();
    listedNow = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    await within(shown).findByText(/no longer open; reading the outcome/);
    expect(within(shown).queryAllByRole('button')).toHaveLength(0);
    expect(shown.textContent).not.toContain('State: resolved');
  });
});

describe('resolvedLines', () => {
  const people = new Map<number, Person>([[6, { name: 'alice', kind: 'human' }]]);
  it('names each decision from the record, and the expiry when there is none', () => {
    expect(resolvedLines(resolution('approved'), options, people)).toEqual([`Approved by alice · ${timeOf(decidedAt)} · Looks right.`]);
    expect(resolvedLines({ ...resolution('rejected', 9, 'No.') }, options, people)).toEqual([`Rejected by #9 · ${timeOf(decidedAt)} · No.`]);
    expect(resolvedLines({ approval_id: 58, outcome: 'expired', decisions: [], resolved_at: decidedAt }, options, people)).toEqual([`Expired · ${timeOf(decidedAt)}`]);
  });

  it('optionText puts the kind first in fixed words', () => {
    expect(optionText({ kind: 'approve', label: 'Deny' })).toBe('Approve: Deny');
    expect(optionText({ kind: 'reject', label: ' Ship it ' })).toBe('Reject: Ship it');
    expect(optionText({ kind: 'approve', label: 'approve' })).toBe('Approve');
    expect(optionText({ kind: 'custom', label: '\u200D' })).toBe('Other');
    expect(optionText({ kind: 'custom', label: 'Later' })).toBe('Other: Later');
    expect(optionText({ kind: 'custom', label: 'a\u202Eb\u2066c\u200Fd\u061C' })).toBe('Other: abcd');
  });
});
