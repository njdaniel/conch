// The count of approvals that wait for the viewer's decision (issue #2689,
// UX-20): on the Notifications button (the phone's bell is the same button),
// as a badge on the channel's row, and as a "Needs your decision" entry that
// opens the channel at the approval's card. One poll of GET /v1/approvals for
// the whole page, shared with the channel's cards (#2688). read_only ids are
// never counted, nor an approval in a channel the viewer does not have.
// Against a fake conchd (fetch) and a fake WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import type { Option } from './schema/approval';
import type { WhoAmIResponseV1 } from './schema/principal';
import { waitingByChannel, waitingForDecision, type OpenApprovals } from './useOpenApprovals';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-12-09T12:00:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';

const auth = { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later } as const;
const owner: WhoAmIResponseV1 = { id: 1, kind: 'human', name: 'owner', role: 'operator', owner: true, identity_class: 'operator', may_invite: true, permissions: [], permissions_revision: 1, auth };
const members = [
  { principal_id: 1, name: 'owner', kind: 'human', role: 'operator', can_decide: true, created_at: at },
  { principal_id: 4, name: 'builder', kind: 'agent', can_decide: false, created_at: at },
];

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

interface Call {
  readonly method: string;
  readonly path: string;
}

class FakeSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(readonly url: string) {}
  close() {
    // Nothing to release.
  }
}

// Two channels: the approval is in channel-a (7); the page opens channel-b (9).
function serve(approvals: () => Response): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(raw, origin);
      const method = init?.method ?? 'GET';
      const path = url.pathname;
      calls.push({ method, path });
      if (path === '/v1/approvals' && method === 'GET') return Promise.resolve(approvals());
      if (path === '/v1/whoami') return Promise.resolve(json(owner));
      if (path === '/v1/channels' && method === 'GET')
        return Promise.resolve(json({ channels: [{ id: 7, name: 'channel-a', created_at: at }, { id: 9, name: 'channel-b', created_at: at }] }));
      if (path === '/v1/directory/channels') return Promise.resolve(json({ channels: [] }));
      if (path === '/v1/directory/members') return Promise.resolve(json({ members: [] }));
      if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket: ticketValue, expires_at: at }, 201));
      if (path === '/v1/sessions' && method === 'POST') {
        return Promise.resolve(
          json({ schema: 'conch.session.v1', id: 100, principal_id: 1, kind: 'human', name: 'owner', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201),
        );
      }
      if (path === '/v1/read-state') return Promise.resolve(json({ read_state: [] }));
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[2] === 'members' && method === 'GET') return Promise.resolve(json({ members }));
      if (m?.[2] === 'nets') return Promise.resolve(json({ nets: [] }));
      if (m?.[2] === 'messages') return Promise.resolve(json({ messages: [] }));
      return Promise.resolve(json({}, 404));
    }),
  );
  return calls;
}

const options: Option[] = [
  { id: 'approve', label: 'Approve', kind: 'approve' },
  { id: 'reject', label: 'Deny', kind: 'reject' },
];
const approval = (id = 58, channel = 7) => ({
  id,
  requester_id: 4,
  channel_id: channel,
  title: `Publish the release notes ${String(id)}`,
  body: 'Publish the notes to the blog.',
  options,
  deadline: later,
  quorum: 1,
  state: 'pending',
  created_at: at,
});
const listed = (approvals: unknown[], readOnly: number[] = []) => () => json({ approvals, ...(readOnly.length === 0 ? {} : { read_only: readOnly }) });

function open(channel = 'channel-b') {
  window.sessionStorage.setItem(key, 'conch_owner_session_token');
  window.location.hash = `#/c/${channel}`;
  render(<App origin={origin} />);
}

const bell = () => screen.getByRole('button', { name: /^Notifications/ });
const counted = (n: number) => screen.findByRole('button', { name: new RegExp(`^Notifications.*${String(n)} approvals? waits? for your decision`) }, { timeout: 5_000 });
const rowBadge = () => screen.queryByRole('img', { name: /approvals? waits? for your decision/ });
const reads = (calls: readonly Call[]) => calls.filter((c) => c.method === 'GET' && c.path === '/v1/approvals').length;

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

describe('waitingForDecision', () => {
  const list = (readOnly: number[]): OpenApprovals => ({
    viewer: 1,
    approvals: [approval(58, 7), approval(59, 7), approval(60, 9)] as OpenApprovals['approvals'],
    readOnly: new Set(readOnly),
  });

  it('leaves out the read_only ids', () => {
    expect(waitingForDecision(list([59])).map((a) => a.id)).toEqual([58, 60]);
    expect(waitingForDecision(list([58, 59, 60]))).toEqual([]);
    expect(waitingForDecision(null)).toEqual([]);
  });

  it('counts by channel, and a channel with none has no entry', () => {
    expect([...waitingByChannel(list([]))]).toEqual([
      [7, 2],
      [9, 1],
    ]);
    expect([...waitingByChannel(list([60]))]).toEqual([[7, 2]]);
  });
});

describe('the waiting-decision count', () => {
  it('shows on the Notifications button and as a badge on the channel row, in words', async () => {
    serve(listed([approval()]));
    open();
    const button = await counted(1);
    // Seen as a number, said in words.
    expect(button.querySelector('.decision-count')?.textContent).toBe('1');
    expect(button.querySelector('.decision-count')?.getAttribute('aria-hidden')).toBe('true');
    const row = screen.getByRole('button', { name: 'channel-a' });
    const badge = await screen.findByRole('img', { name: '1 approval waits for your decision' });
    expect(badge.textContent).toBe('1 to decide');
    expect(row.getAttribute('aria-describedby')?.split(' ')).toContain(badge.id);
  });

  it('never counts an approval the viewer may only see', async () => {
    const calls = serve(listed([approval()], [58]));
    open();
    await waitFor(() => {
      expect(reads(calls)).toBeGreaterThan(0);
    });
    await new Promise((r) => setTimeout(r, 100));
    expect(bell().textContent).not.toMatch(/decision/);
    expect(bell().querySelector('.decision-count')).toBeNull();
    expect(rowBadge()).toBeNull();
  });

  it('never counts an approval in a channel the viewer does not have', async () => {
    serve(listed([approval(58, 7), approval(61, 99)]));
    open();
    await counted(1);
    fireEvent.click(bell());
    const list = screen.getByRole('list', { name: 'Needs your decision' });
    expect(within(list).getAllByRole('button')).toHaveLength(1);
  });

  it('lists "Needs your decision", which opens the channel at the card', async () => {
    serve(listed([approval()]));
    open();
    await counted(1);
    fireEvent.click(bell());
    const entry = within(screen.getByRole('list', { name: 'Needs your decision' })).getByRole('button', { name: 'Publish the release notes 58, in #channel-a' });
    fireEvent.click(entry);
    const card = await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    await waitFor(() => {
      expect(document.activeElement).toBe(card);
    });
    expect(window.location.hash).toBe('#/c/channel-a');
  });

  it('clears within the poll once the approval is no longer open', async () => {
    let stillOpen = true;
    serve(() => json({ approvals: stillOpen ? [approval()] : [] }));
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open();
    await counted(1);
    stillOpen = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    await waitFor(() => {
      expect(bell().querySelector('.decision-count')).toBeNull();
    });
    expect(bell().textContent).not.toMatch(/decision/);
    expect(rowBadge()).toBeNull();
  });

  it('is one poll for the whole page, shared with the open channel', async () => {
    const calls = serve(listed([approval()]));
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open('channel-a');
    await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    await counted(1);
    await new Promise((r) => setTimeout(r, 50));
    const before = reads(calls);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_000 * 3);
    });
    expect(reads(calls) - before).toBe(3);
  });
});
