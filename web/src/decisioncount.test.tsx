// The count of approvals that wait for the viewer's decision (issue #2689,
// UX-20): on the Notifications button (the phone's bell is the same button),
// as a badge on the channel's row, and as a "Needs your decision" entry that
// opens the channel at the approval's card. One poll of GET /v1/approvals for
// the whole page, shared with the channel's cards (#2688). read_only ids are
// never counted, nor an approval in a channel the viewer does not have.
// Against a fake conchd (fetch) and a fake WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { AdminApprovals } from './AdminApprovals';
import * as api from './api';
import { NotificationCenter, type WaitingDecision } from './NotificationCenter';
import type { ApprovalV1 } from './schema/approval';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import type { Option } from './schema/approval';
import type { WhoAmIResponseV1 } from './schema/principal';
import { approvalToShow, askToShowApproval, currentOpenApprovals, forgetRefusals, holdOpenApprovals, noteDecided, settledFor, waitingByChannel, waitingForDecision, type OpenApprovals } from './useOpenApprovals';
import type { Person } from './useLiveChannel';
import { waitingNow } from './state/unread';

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
function serve(approvals: () => Response, routes: Record<string, () => Response> = {}): Call[] {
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
      const route = routes[`${method} ${path}`];
      if (route !== undefined) return Promise.resolve(route());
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
    settled: new Map(),
  });

  it('leaves out the read_only ids', () => {
    expect(waitingForDecision(list([59])).map((a) => a.id)).toEqual([58, 60]);
    expect(waitingForDecision(list([58, 59, 60]))).toEqual([]);
    expect(waitingForDecision(null)).toEqual([]);
  });

  it('leaves out what the viewer asked for, and what the server has answered their decision on', () => {
    const mine = { ...approval(62, 7), requester_id: 1 };
    const open: OpenApprovals = { viewer: 1, approvals: [approval(58, 7), approval(59, 7), mine] as OpenApprovals['approvals'], readOnly: new Set(), settled: new Map([[59, { kind: 'decided' as const }]]) };
    expect(waitingForDecision(open).map((a) => a.id)).toEqual([58]);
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
    expect(badge.textContent).toBe('1');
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

describe('the waiting count after the viewer decides', () => {
  const card = () => screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
  async function decide() {
    const shown = await card();
    fireEvent.change(within(shown).getByLabelText('Reason'), { target: { value: 'Checked.' } });
    fireEvent.click(within(shown).getAllByRole('button', { name: /Approve/ })[0] as HTMLElement);
  }

  it('leaves the count at once when the server accepts the decision, before any poll (quorum above one)', async () => {
    serve(listed([{ ...approval(), quorum: 2 }]), { 'POST /v1/approvals/58/decisions': () => json({ decision: {}, state: 'pending' }, 201), 'GET /v1/approvals/58': () => json({ approval: { ...approval(), quorum: 2 } }) });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    open('channel-a');
    await counted(1);
    await decide();
    await waitFor(() => {
      expect(bell().querySelector('.decision-count')).toBeNull();
    });
    expect(rowBadge()).toBeNull();
  });

  it('leaves the count when the server says the viewer already decided or may not', async () => {
    for (const code of ['duplicate_decision', 'decision_not_permitted']) {
      serve(listed([approval()]), { 'POST /v1/approvals/58/decisions': () => json({ code, message: 'SERVER-MESSAGE' }, code === 'duplicate_decision' ? 409 : 403) });
      vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
      open('channel-a');
      await counted(1);
      await decide();
      await waitFor(() => {
        expect(bell().querySelector('.decision-count')).toBeNull();
      });
      cleanup();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });
});

describe('the shared poll', () => {
  function deferred() {
    let resolve: (v: Awaited<ReturnType<typeof api.openApprovals>>) => void = () => undefined;
    const promise = new Promise<Awaited<ReturnType<typeof api.openApprovals>>>((r) => {
      resolve = r;
    });
    return { promise, resolve };
  }
  const answer = { ok: true as const, value: { approvals: [] as ApprovalV1[], readOnly: [] as number[] } };

  it('asks once per interval, timed from each answer, and a later hold asks nothing more', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    let pending = deferred();
    const spy = vi.spyOn(api, 'openApprovals').mockImplementation(() => pending.promise);
    const first = holdOpenApprovals(41);
    expect(spy).toHaveBeenCalledTimes(1);
    // A channel opened while the read is out: no second request.
    const second = holdOpenApprovals(41);
    expect(spy).toHaveBeenCalledTimes(1);
    // A slow answer: no tick is skipped or doubled while it is out.
    await vi.advanceTimersByTimeAsync(12_000);
    expect(spy).toHaveBeenCalledTimes(1);
    const slow = pending;
    pending = deferred();
    slow.resolve(answer);
    await vi.advanceTimersByTimeAsync(3_999);
    expect(spy).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(spy).toHaveBeenCalledTimes(2);
    // Another channel opened with the list in hand: still nothing more.
    const third = holdOpenApprovals(41);
    expect(spy).toHaveBeenCalledTimes(2);
    const now = pending;
    pending = deferred();
    now.resolve(answer);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(spy).toHaveBeenCalledTimes(3);
    third();
    second();
    first();
    // Released: nothing more.
    pending.resolve(answer);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(spy).toHaveBeenCalledTimes(3);
  });
  // Issue #3037: the desktop inbox's row for this server reads the count,
  // never the approvals, from state/unread.
  it('publishes the count waiting for the viewer, and forgets it on release', async () => {
    const list = [approval(1), approval(2), approval(3)] as unknown as ApprovalV1[];
    vi.spyOn(api, 'openApprovals').mockResolvedValue({ ok: true as const, value: { approvals: list, readOnly: [3] } });
    const release = holdOpenApprovals(41);
    await waitFor(() => {
      expect(waitingNow().decisions).toBe(2);
    });
    release();
    await waitFor(() => {
      expect(waitingNow().decisions).toBeNull();
    });
  });
});

describe('the card asked for', () => {
  const people = new Map<number, Person>([[4, { name: 'builder', kind: 'agent' }]]);

  it('is focused only once nothing hides it, and the ask waits until then', async () => {
    vi.spyOn(api, 'openApprovals').mockResolvedValue({ ok: true, value: { approvals: [approval() as ApprovalV1], readOnly: [] } });
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    const { rerender } = render(
      <div hidden>
        <AdminApprovals channelId={7} viewer={1} people={people} />
      </div>,
    );
    const shown = await screen.findByRole('article', { name: 'Approval #58', hidden: true }, { timeout: 5_000 });
    act(() => {
      askToShowApproval(58);
    });
    expect(document.activeElement).not.toBe(shown);
    expect(approvalToShow()).toBe(58);
    rerender(
      <div>
        <AdminApprovals channelId={7} viewer={1} people={people} />
      </div>,
    );
    // The next draw (the next answer) tries again.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_100);
    });
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('article', { name: 'Approval #58' }));
    });
    expect(approvalToShow()).toBeNull();
  });
});

describe('a Needs your decision entry that goes', () => {
  const entries: WaitingDecision[] = [
    { id: 58, title: 'First', channel: 'channel-a' },
    { id: 59, title: 'Second', channel: 'channel-a' },
  ];
  const center = (decisions: readonly WaitingDecision[]) => <NotificationCenter alerts={[]} onOpen={() => undefined} onClear={() => undefined} decisions={decisions} />;

  it('hands focus to the entry left in its place, then to the bell', () => {
    const { rerender } = render(center(entries));
    fireEvent.click(screen.getByRole('button', { name: /^Notifications/ }));
    const second = screen.getByRole('button', { name: 'Second, in #channel-a' });
    second.focus();
    expect(document.activeElement).toBe(second);
    rerender(center([entries[0] as WaitingDecision]));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'First, in #channel-a' }));
    rerender(center([]));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: /^Notifications/ }));
  });

  it('leaves focus alone when it is elsewhere', () => {
    const { rerender } = render(
      <>
        {center(entries)}
        <button type="button">Elsewhere</button>
      </>,
    );
    fireEvent.click(screen.getByRole('button', { name: /^Notifications/ }));
    screen.getByRole('button', { name: 'Second, in #channel-a' }).focus();
    const elsewhere = screen.getByRole('button', { name: 'Elsewhere' });
    elsewhere.focus();
    rerender(
      <>
        {center([entries[0] as WaitingDecision])}
        <button type="button">Elsewhere</button>
      </>,
    );
    expect(document.activeElement).toBe(elsewhere);
  });
});

describe('what the viewer has settled', () => {
  const answer = (readOnly: number[]) => ({ ok: true as const, value: { approvals: [approval() as ApprovalV1], readOnly } });

  it('counts a refused approval again once the list has marked it read_only and then given the right back', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    const spy = vi.spyOn(api, 'openApprovals').mockResolvedValue(answer([]));
    const release = holdOpenApprovals(1);
    await vi.advanceTimersByTimeAsync(0);
    noteDecided(1, 58, { kind: 'refused' });
    expect(waitingForDecision(currentOpenApprovals())).toEqual([]);
    // The right was taken away: the list now says read_only.
    spy.mockResolvedValue(answer([58]));
    await vi.advanceTimersByTimeAsync(4_000);
    expect(waitingForDecision(currentOpenApprovals())).toEqual([]);
    // And given back: it waits for the viewer again.
    spy.mockResolvedValue(answer([]));
    await vi.advanceTimersByTimeAsync(4_000);
    expect(waitingForDecision(currentOpenApprovals()).map((a) => a.id)).toEqual([58]);
    release();
  });

  it('counts a refused approval again when the viewer\'s permissions change', async () => {
    vi.spyOn(api, 'openApprovals').mockResolvedValue(answer([]));
    const release = holdOpenApprovals(1);
    await waitFor(() => {
      expect(currentOpenApprovals()).not.toBeNull();
    });
    noteDecided(1, 58, { kind: 'refused' });
    noteDecided(1, 59, { kind: 'decided', option: 'approve' });
    expect(waitingForDecision(currentOpenApprovals())).toEqual([]);
    forgetRefusals(1);
    expect(waitingForDecision(currentOpenApprovals()).map((a) => a.id)).toEqual([58]);
    expect(settledFor(1, 59)).toEqual({ kind: 'decided', option: 'approve' });
    release();
  });

  it('drops a reply for another account, and forgets everything on an account switch', async () => {
    vi.spyOn(api, 'openApprovals').mockResolvedValue(answer([]));
    const first = holdOpenApprovals(1);
    await waitFor(() => {
      expect(currentOpenApprovals()?.viewer).toBe(1);
    });
    noteDecided(1, 58, { kind: 'decided' });
    // A late reply for account 2 while account 1 is here: dropped.
    noteDecided(2, 58, { kind: 'decided' });
    expect(settledFor(2, 58)).toBeUndefined();
    // Account 2 signs in here: nothing of account 1 carries over.
    const second = holdOpenApprovals(2);
    await waitFor(() => {
      expect(currentOpenApprovals()?.viewer).toBe(2);
    });
    expect(settledFor(1, 58)).toBeUndefined();
    expect(settledFor(2, 58)).toBeUndefined();
    expect(waitingForDecision(currentOpenApprovals()).map((a) => a.id)).toEqual([58]);
    // A late reply for account 1 now: dropped, account 2 still counts it.
    noteDecided(1, 58, { kind: 'decided' });
    expect(waitingForDecision(currentOpenApprovals()).map((a) => a.id)).toEqual([58]);
    first();
    second();
  });
});

describe('a card drawn again after the viewer voted', () => {
  it('offers no second vote when the channel is opened again (quorum two)', async () => {
    const two = { ...approval(), quorum: 2 };
    serve(listed([two]), { 'POST /v1/approvals/58/decisions': () => json({ decision: {}, state: 'pending' }, 201), 'GET /v1/approvals/58': () => json({ approval: two }) });
    open('channel-a');
    const shown = await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    fireEvent.change(within(shown).getByLabelText('Reason'), { target: { value: 'Checked.' } });
    fireEvent.click(within(shown).getAllByRole('button', { name: /Approve/ })[0] as HTMLElement);
    await within(shown).findByText(/You chose: .*Approve/);
    fireEvent.click(screen.getByRole('button', { name: 'channel-b' }));
    await waitFor(() => {
      expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
    });
    fireEvent.click(screen.getByRole('button', { name: 'channel-a' }));
    const again = await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    await within(again).findByText(/You chose: .*Approve.*Waiting for the server's record/);
    expect(within(again).queryAllByRole('button', { name: /Approve|Deny/ })).toHaveLength(0);
  });
});

describe('an entry chosen with Search open', () => {
  it('leaves focus on the card, not on the Search button', async () => {
    serve(listed([approval()]));
    open('channel-a');
    await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    const search = document.getElementById('channel-search-open');
    if (search === null) throw new Error('no Search button');
    fireEvent.click(search);
    await waitFor(() => {
      expect(screen.queryByRole('article', { name: 'Approval #58' })).toBeNull();
    });
    await counted(1);
    fireEvent.click(bell());
    fireEvent.click(within(screen.getByRole('list', { name: 'Needs your decision' })).getByRole('button', { name: /Publish the release notes 58/ }));
    const card = await screen.findByRole('article', { name: 'Approval #58' }, { timeout: 5_000 });
    await waitFor(() => {
      expect(document.activeElement).toBe(card);
    });
    await new Promise((r) => setTimeout(r, 100));
    expect(document.activeElement).toBe(card);
  });
});

describe('a focused entry that goes after another went', () => {
  it('hands focus to the entry that followed it at the time it went', () => {
    const e = (id: number, title: string): WaitingDecision => ({ id, title, channel: 'channel-a' });
    const [a, b, c, d, f] = [e(1, 'A'), e(2, 'B'), e(3, 'C'), e(4, 'D'), e(5, 'E')];
    const center = (list: readonly WaitingDecision[]) => <NotificationCenter alerts={[]} onOpen={() => undefined} onClear={() => undefined} decisions={list} />;
    const { rerender } = render(center([a, b, c, d, f]));
    fireEvent.click(screen.getByRole('button', { name: /^Notifications/ }));
    screen.getByRole('button', { name: 'C, in #channel-a' }).focus();
    rerender(center([b, c, d, f]));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'C, in #channel-a' }));
    rerender(center([b, d, f]));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'D, in #channel-a' }));
  });
});
