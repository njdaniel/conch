// Settings → Requests and Permission history (Permissions V2 B7a-7, issue
// #3256), signed in to a stand-in conchd (fetch) with a fake WebSocket: the
// inbox's three kinds and its empty state, a row that opens its approval card
// and one whose channel the caller is not in, Apply on an approved scope
// request, and the history's rows per category, an unknown action, the
// sponsor of an agent's row, and paging. The words module on its own too. No
// network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { actionLine, actorWords, auditCategories, categoryLabel, subjectWords, whoWords } from './admin/auditWords';
import { inboxRows } from './admin/RequestsInbox';
import type { AgentScopeRequestV1, AuditEventV1, KnownAgentScopeVoidReason, MemberLinkRequestV1, PermissionAuditPageV1, RecoveryRequestV1 } from './schema/generated';
import type { Permission } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';
import { held, pressTwice } from './pressTwice.testing';

// The permissions page (#3254) reads the audit view's activity once when it
// opens, with limit=1; the history's own reads are every other one.
function isHistoryRead(c: { path: string; query: URLSearchParams }): boolean {
  return c.path === '/v1/audit/permissions' && c.query.get('limit') !== '1';
}

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const later = '2099-10-23T12:00:00.000Z';
const ownerToken = 'conch_owner_session_token';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';

const rights: Permission[] = ['manage_members', 'act_as_members', 'manage_channels', 'change_server_settings', 'read_audit_log'];
const owner: WhoAmIResponseV1 = {
  id: 1,
  kind: 'human',
  name: 'owner',
  role: 'operator',
  owner: true,
  identity_class: 'operator',
  may_invite: true,
  permissions: rights,
  permissions_revision: 1,
  auth: { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later },
};
// An operator who may neither manage members, act as them, nor read the trail.
const plain: WhoAmIResponseV1 = { ...owner, id: 2, name: 'operator-2', owner: false, permissions: [] };

const channelList = { channels: [{ id: 1, name: 'channel-a', created_at: '2026-12-20T09:00:00.000Z' }, { id: 4, name: 'requests', created_at: '2026-12-20T09:00:00.000Z' }] };

const linkRequest: MemberLinkRequestV1 = {
  id: 3,
  approval_id: 40,
  requester_id: 7,
  requester_name: 'Ada',
  channel_id: 4,
  note: 'For my <b>sister</b>',
  max_uses: 1,
  expires_in_seconds: 86400,
  state: 'pending',
  created_at: '2026-12-23T10:00:00.000Z',
  requester_braked: true,
  braked_by_name: 'owner',
  braked_at: '2026-12-22T10:00:00.000Z',
};
const scopeRequest: AgentScopeRequestV1 = {
  id: 5,
  approval_id: 41,
  agent_id: 9,
  agent_name: 'scout',
  requested_by: 8,
  requested_by_name: 'Grace',
  sponsor_id: 8,
  channel_id: 4,
  manifest: { display_name: 'scout', tier: 'A' },
  state: 'approved',
  created_at: '2026-12-23T11:00:00.000Z',
};
const recoveryRequest: RecoveryRequestV1 = { id: 6, name: 'Linus', address: '192.0.2.9', at: '2026-12-23T09:00:00.000Z' };

const event = (id: number, action: string, more: Partial<AuditEventV1> = {}): AuditEventV1 => ({
  schema: 'conch.audit_event.v1',
  id,
  actor: 'principal:1',
  action,
  subject: 'server',
  detail: '',
  created_at: '2026-12-23T12:00:00.000Z',
  ...more,
});

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

interface Call {
  readonly method: string;
  readonly path: string;
  readonly query: URLSearchParams;
}
type Route = (call: Call) => Response | Promise<Response>;

function serve(who: WhoAmIResponseV1, routes: Record<string, Route> = {}): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal(
    'WebSocket',
    class {
      onopen: (() => void) | null = null;
      onmessage: ((event: { data: unknown }) => void) | null = null;
      onclose: ((event: { code: number }) => void) | null = null;
      close() {
        // Nothing to release.
      }
    },
  );
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(raw, origin);
      const method = init?.method ?? 'GET';
      const call = { method, path: url.pathname, query: url.searchParams };
      calls.push(call);
      const route = routes[`${method} ${url.pathname}`];
      if (route !== undefined) return route(call);
      if (url.pathname === '/v1/whoami') return json(who);
      if (url.pathname === '/v1/channels') return json(channelList);
      if (url.pathname === '/v1/ws-tickets') return json({ ticket: ticketValue, expires_at: later }, 201);
      if (url.pathname === '/v1/join/settings') return json({ code: 'not_found', message: 'none' }, 404);
      if (url.pathname === '/v1/read-state') return json({ read_state: [] });
      if (url.pathname === '/v2/invites/requests') return json({ requests: [], requests_on: true });
      if (url.pathname === '/v1/agents/scope-requests') return json({ requests: [], requests_on: true });
      if (url.pathname === '/v1/password/recovery/requests') return json({ requests: [] });
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(url.pathname);
      if (m?.[2] === 'members') return json({ members: [] });
      if (m?.[2] === 'nets') return json({ nets: [] });
      if (m?.[2] === 'messages') return json({ messages: [] });
      return json({}, 404);
    }),
  );
  return calls;
}

async function signedIn() {
  window.sessionStorage.setItem(key, ownerToken);
  render(<App origin={origin} />);
  fireEvent.click(await screen.findByRole('button', { name: /^Settings(?:,|$)/ }));
}

const inbox = () => screen.getByRole('group', { name: 'Open requests' });

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the requests inbox', () => {
  it('lists a link, a scope and a recovery request newest first, each saying who asked for what', async () => {
    serve(owner, {
      'GET /v2/invites/requests': () => json({ requests: [linkRequest, { ...linkRequest, id: 2, state: 'claimed' }], requests_on: true }),
      'GET /v1/agents/scope-requests': () => json({ requests: [scopeRequest], requests_on: true }),
      'GET /v1/password/recovery/requests': () => json({ requests: [recoveryRequest] }),
      'GET /v1/join/settings': () => json({ code: 'x', message: 'x' }, 500),
    });
    await signedIn();
    expect(await screen.findByRole('heading', { name: 'Requests in this server' })).toBeDefined();
    const list = await within(inbox()).findByRole('list', { name: 'Requests' });
    const items = within(list).getAllByRole('listitem');
    // The claimed link request is settled: not in the inbox.
    expect(items).toHaveLength(3);
    expect(items[0]?.textContent).toContain('Grace asked to widen agent scout’s access');
    expect(items[0]?.textContent).toContain('Approved: waiting to be applied');
    expect(items[1]?.textContent).toContain('Ada asked for an invite link');
    expect(items[1]?.textContent).toContain('1 person, lasts 1 day');
    expect(items[1]?.textContent).toContain('Ada’s invite permission was turned off by owner');
    // Other people's text, as text.
    expect(within(items[1] as HTMLElement).getByText('For my <b>sister</b>')).toBeDefined();
    expect(items[1]?.querySelector('b')).toBeNull();
    expect(items[2]?.textContent).toContain('Linus asked to recover their password');
  });

  it('says so when nothing is open, and reads nothing the caller may not see', async () => {
    const calls = serve(plain);
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: /^Settings(?:,|$)/ }));
    expect(await within(inbox()).findByText('No open requests.')).toBeDefined();
    expect(calls.some((c) => c.path === '/v1/password/recovery/requests')).toBe(false);
    expect(calls.some((c) => isHistoryRead(c))).toBe(false);
    expect(screen.queryByRole('button', { name: /^Permission history/ })).toBeNull();
  });

  it('opens an approval’s card in its channel and closes Settings; no button for a channel the caller is not in', async () => {
    serve(owner, {
      'GET /v2/invites/requests': () => json({ requests: [linkRequest], requests_on: true }),
      'GET /v1/agents/scope-requests': () => json({ requests: [{ ...scopeRequest, state: 'pending', channel_id: 99 }], requests_on: true }),
    });
    await signedIn();
    const list = await within(inbox()).findByRole('list', { name: 'Requests' });
    expect(within(list).getByText('Its approval is in a channel you are not in.')).toBeDefined();
    expect(within(list).queryByRole('button', { name: 'Apply the approved access for scout' })).toBeNull();
    fireEvent.click(within(list).getByRole('button', { name: 'Open the approval for Ada’s invite link' }));
    await waitFor(() => {
      expect(document.getElementById('settings-panel')?.hidden).toBe(true);
    });
    expect(await screen.findByRole('heading', { name: /requests/ })).toBeDefined();
  });

  it('applies an approved scope request and reads the list again', async () => {
    let state: AgentScopeRequestV1['state'] = 'approved';
    const calls = serve(owner, {
      'GET /v1/agents/scope-requests': () => json({ requests: [{ ...scopeRequest, state }], requests_on: true }),
      'POST /v1/agents/scope-requests/5/apply': () => {
        state = 'applied';
        return json({ ...scopeRequest, state: 'applied', applied_at: later });
      },
    });
    await signedIn();
    fireEvent.click(await within(inbox()).findByRole('button', { name: 'Apply the approved access for scout' }));
    expect(await within(inbox()).findByText('Applied: scout now has the access that was approved.')).toBeDefined();
    expect(await within(inbox()).findByText('No open requests.')).toBeDefined();
    expect(calls.filter((c) => c.path === '/v1/agents/scope-requests/5/apply')).toHaveLength(1);
  });

  it('keeps Apply focusable and sends one request for two presses (#3777)', async () => {
    const calls = serve(owner, {
      'GET /v1/agents/scope-requests': () => json({ requests: [{ ...scopeRequest, state: 'approved' }], requests_on: true }),
      'POST /v1/agents/scope-requests/5/apply': () => held(),
    });
    await signedIn();
    pressTwice(await within(inbox()).findByRole('button', { name: 'Apply the approved access for scout' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.path === '/v1/agents/scope-requests/5/apply')).toHaveLength(1);
    });
  });

  // Every reason of the schema (the Record makes the type check ask for a new
  // one), then one a newer server might send.
  const known: Record<KnownAgentScopeVoidReason, string> = {
    stale: 'The agent’s access changed after the request was made. Write the access again.',
    sponsor_changed: 'The agent was moved to another sponsor after the request was made. Write the access again.',
    paused: 'The agent was paused or disabled. When it is enabled again, write the access again.',
    over_ceiling: 'It asked for more than the agent may be given. Write the access again with less. Only an owner can give voice.',
  };
  const neutral = 'Check the agent’s access before you write it again.';

  it.each([...Object.entries(known), ['a_reason_from_a_newer_server', neutral], ['constructor', neutral]])(
    'says why an apply was voided (%s), from the list read again',
    async (reason, sentence) => {
      let voided = false;
      let answer: (r: Response) => void = () => undefined;
      serve(owner, {
        'GET /v1/agents/scope-requests': () =>
          voided
            ? new Promise<Response>((resolve) => {
                answer = resolve;
              })
            : json({ requests: [scopeRequest], requests_on: true }),
        'POST /v1/agents/scope-requests/5/apply': () => {
          voided = true;
          // The message's reason is never read.
          return json({ code: 'agent_scope_request_stale', message: 'the request was voided (paused)' }, 409);
        },
      });
      await signedIn();
      fireEvent.click(await within(inbox()).findByRole('button', { name: 'Apply the approved access for scout' }));
      const line = (next: string) => `The request for scout no longer applies. ${next}`;
      // Before the list is read again no cause is named.
      expect(await within(inbox()).findByText(line(neutral))).toBeDefined();
      await act(async () => {
        answer(json({ requests: [{ ...scopeRequest, state: 'voided', voided_at: later, void_reason: reason }], requests_on: true }));
        await Promise.resolve();
      });
      expect(await within(inbox()).findByText('No open requests.')).toBeDefined();
      expect(within(inbox()).getByText(line(sentence))).toBeDefined();
      expect(screen.queryByText(/voided \(paused\)/)).toBeNull();
    },
  );

  it('opens a recovery request in Recovery requests', async () => {
    serve(owner, { 'GET /v1/password/recovery/requests': () => json({ requests: [recoveryRequest] }) });
    await signedIn();
    fireEvent.click(await within(inbox()).findByRole('button', { name: 'Open the recovery request from Linus' }));
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: /^Recovery requests/ }));
  });

  it('puts the three kinds in one list, newest first, and leaves out settled ones', () => {
    const rows = inboxRows(
      [linkRequest, { ...linkRequest, id: 9, state: 'refused' }, { ...linkRequest, id: 10, state: 'expired' }],
      [scopeRequest, { ...scopeRequest, id: 11, state: 'voided' }, { ...scopeRequest, id: 12, state: 'applied' }],
      [recoveryRequest],
    );
    expect(rows.map((r) => `${r.kind}:${String(r.request.id)}`)).toEqual(['scope:5', 'link:3', 'recovery:6']);
    expect(inboxRows([], [], [])).toEqual([]);
  });
});

describe('the permission history', () => {
  const page = (category: string, events: AuditEventV1[], next?: number): PermissionAuditPageV1 => ({ category, events, ...(next === undefined ? {} : { next_before: next }) });

  function history(pages: (call: Call) => PermissionAuditPageV1) {
    return serve(owner, {
      'GET /v1/audit/permissions': (call) => json(pages(call)),
      'GET /v1/principals': () => json({ principals: [{ id: 1, kind: 'human', name: 'owner', role: 'operator', created_at: later, live_credentials: 1 }, { id: 3, kind: 'human', name: 'Sam', role: 'operator', created_at: later, live_credentials: 1 }] }),
    });
  }

  async function open(): Promise<HTMLElement> {
    await signedIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Permission history in this server' }));
    return screen.getByRole('region', { name: 'Permission history' });
  }

  it('reads nothing until it is opened, then shows each row in words', async () => {
    const calls = history(() => page('all', [event(12, 'permissions_changed', { detail: 'member.make_member_links=off' })]));
    await signedIn();
    expect(await screen.findByRole('button', { name: 'Permission history in this server' })).toBeDefined();
    expect(calls.some((c) => isHistoryRead(c))).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Permission history in this server' }));
    const region = screen.getByRole('region', { name: 'Permission history' });
    const rows = await within(region).findByRole('list', { name: 'Permission changes' });
    expect(rows.textContent).toContain('Changed the permissions');
    expect(rows.textContent).toContain('member.make_member_links=off');
    await waitFor(() => {
      expect(rows.textContent).toContain('By owner · the server');
    });
    expect(calls.find((c) => isHistoryRead(c))?.query.get('category')).toBe('all');
  });

  it('reads the category chosen, with each category’s rows', async () => {
    const byCategory: Record<string, AuditEventV1[]> = {
      all: [event(30, 'permissions_changed')],
      permissions: [event(29, 'principal_role_changed', { subject: 'principal:3' })],
      brakes: [event(28, 'invite_permission_changed', { subject: 'principal:3' })],
      member_links: [event(27, 'invite_created', { actor: 'principal:3', subject: 'invite:12' })],
      agents: [event(26, 'agent_scope_requested', { actor: 'principal:9', subject: 'principal:9', sponsor: 'principal:3' })],
      operator_standing: [event(25, 'channel_joined_by_operator_standing', { subject: 'channel:4' })],
      temporary_rooms: [],
    };
    const calls = history((call) => page(call.query.get('category') ?? 'all', byCategory[call.query.get('category') ?? 'all'] ?? []));
    const region = await open();
    const expected: Record<string, string> = {
      permissions: 'Changed a role',
      brakes: 'Changed whether someone may invite',
      member_links: 'Made an invite link',
      agents: 'Asked to widen an agent’s access',
      operator_standing: 'Joined a private channel as an operator',
    };
    for (const [category, words] of Object.entries(expected)) {
      fireEvent.change(within(region).getByRole('combobox'), { target: { value: category } });
      expect(await within(region).findByText(words)).toBeDefined();
    }
    // The agent's row names its sponsor; the operator-standing row its channel.
    fireEvent.change(within(region).getByRole('combobox'), { target: { value: 'agents' } });
    await waitFor(() => {
      expect(within(region).getByRole('list', { name: 'Permission changes' }).textContent).toContain('agent of Sam');
    });
    fireEvent.change(within(region).getByRole('combobox'), { target: { value: 'temporary_rooms' } });
    expect(await within(region).findByText('Nothing recorded here yet.')).toBeDefined();
    expect(within(region).getByText('Changes to temporary rooms and their settings.')).toBeDefined();
    expect(new Set(calls.filter((c) => isHistoryRead(c)).map((c) => c.query.get('category')))).toEqual(
      new Set(['all', 'permissions', 'brakes', 'member_links', 'agents', 'operator_standing', 'temporary_rooms']),
    );
  });

  it('shows an action it has no words for by its name', async () => {
    history(() => page('all', [event(5, 'cell_tilted_sideways')]));
    const region = await open();
    expect(await within(region).findByText('cell_tilted_sideways')).toBeDefined();
    expect(within(region).getByText(/an action this page has no words for/)).toBeDefined();
  });

  it('pages back with the server’s cursor until there is no more', async () => {
    const calls = history((call) =>
      call.query.get('before') === '20' ? page('all', [event(19, 'invite_closed', { subject: 'invite:2' })]) : page('all', [event(21, 'permissions_changed'), event(20, 'setup_chosen')], 20),
    );
    const region = await open();
    fireEvent.click(await within(region).findByRole('button', { name: 'Show older' }));
    expect(await within(region).findByText('Closed an invite link')).toBeDefined();
    expect(within(within(region).getByRole('list', { name: 'Permission changes' })).getAllByRole('listitem')).toHaveLength(3);
    expect(within(region).queryByRole('button', { name: 'Show older' })).toBeNull();
    expect(calls.filter((c) => isHistoryRead(c)).map((c) => c.query.get('before'))).toEqual([null, '20']);
  });

  // An operator who is not the owner proves who they are before reading
  // (reauthNonOwners): the read is asked again once the proof stands.
  const reader: WhoAmIResponseV1 = { ...owner, id: 3, name: 'Sam', owner: false };

  it('asks a non-owner for a proof on reauth_required, then reads the page once more', async () => {
    let proved = false;
    const calls = serve(reader, {
      'GET /v1/audit/permissions': () => (proved ? json(page('all', [event(12, 'permissions_changed')])) : json({ code: 'reauth_required', message: 'prove it' }, 403)),
      'POST /v1/reauth': () => {
        proved = true;
        return json({ until: later });
      },
      'GET /v1/principals': () => json({ principals: [] }),
    });
    const region = await open();
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: 'the reader passphrase here' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    expect(await within(region).findByText('Changed the permissions')).toBeDefined();
    expect(calls.filter((c) => isHistoryRead(c))).toHaveLength(2);
    expect(calls.filter((c) => c.path === '/v1/reauth')).toHaveLength(1);
  });

  it('shows one refusal line and asks no second time when the proof is cancelled', async () => {
    const calls = serve(reader, {
      'GET /v1/audit/permissions': () => json({ code: 'reauth_required', message: 'prove it' }, 403),
      'GET /v1/principals': () => json({ principals: [] }),
    });
    const region = await open();
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(await within(region).findByText('Confirm it is you to read the permission history.')).toBeDefined();
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Confirm it is you' })).toBeNull();
    });
    expect(within(region).getAllByRole('alert')).toHaveLength(1);
    expect(calls.filter((c) => isHistoryRead(c))).toHaveLength(1);
    expect(calls.some((c) => c.path === '/v1/reauth')).toBe(false);
  });

  it('takes a refused name list as final', async () => {
    const calls = serve(owner, {
      'GET /v1/audit/permissions': () => json(page('all', [event(12, 'permissions_changed', { actor: 'principal:3' })])),
      'GET /v1/principals': (call) => (call.query.has('state') ? json({ principals: [] }) : json({ code: 'forbidden', message: 'no' }, 403)),
    });
    const region = await open();
    expect(await within(region).findByText(/By person #3/)).toBeDefined();
    const select = within(region).getByRole('combobox');
    fireEvent.change(select, { target: { value: 'permissions' } });
    await within(region).findByText(/By person #3/);
    fireEvent.change(select, { target: { value: 'all' } });
    await within(region).findByText(/By person #3/);
    await waitFor(() => {
      expect(calls.filter((c) => isHistoryRead(c))).toHaveLength(3);
    });
    // The Members section reads the active list for itself (state=active).
    expect(calls.filter((c) => c.path === '/v1/principals' && !c.query.has('state'))).toHaveLength(1);
  });

  it('asks for the names again after no answer', async () => {
    let lost = true;
    const calls = serve(owner, {
      'GET /v1/audit/permissions': () => json(page('all', [event(12, 'permissions_changed', { actor: 'principal:3' })])),
      'GET /v1/principals': (call) => {
        if (call.query.has('state')) return json({ principals: [] });
        if (lost) {
          lost = false;
          throw new TypeError('no answer');
        }
        return json({ principals: [{ id: 3, kind: 'human', name: 'Sam', role: 'operator', created_at: later, live_credentials: 1 }] });
      },
    });
    const region = await open();
    expect(await within(region).findByText(/By person #3/)).toBeDefined();
    fireEvent.change(within(region).getByRole('combobox'), { target: { value: 'permissions' } });
    expect(await within(region).findByText(/By Sam/)).toBeDefined();
    expect(calls.filter((c) => c.path === '/v1/principals' && !c.query.has('state'))).toHaveLength(2);
  });

  it('says a refusal in its own words and offers to try again', async () => {
    let refuse = true;
    serve(owner, {
      'GET /v1/audit/permissions': () => (refuse ? json({ code: 'forbidden', message: 'no' }, 403) : json(page('all', []))),
      'GET /v1/principals': () => json({ principals: [] }),
    });
    const region = await open();
    expect(await within(region).findByText('Permission history is not open to you on this server.')).toBeDefined();
    refuse = false;
    act(() => {
      fireEvent.click(within(region).getByRole('button', { name: 'Try again' }));
    });
    expect(await within(region).findByText('Nothing recorded here yet.')).toBeDefined();
  });

  it('keeps Show older focusable and reads one page for two presses', async () => {
    const calls = serve(owner, {
      'GET /v1/audit/permissions': (call) => (call.query.get('before') === '20' ? held() : json(page('all', [event(21, 'permissions_changed'), event(20, 'setup_chosen')], 20))),
    });
    const region = await open();
    pressTwice(await within(region).findByRole('button', { name: 'Show older' }));
    await waitFor(() => {
      expect(calls.filter((c) => isHistoryRead(c) && c.query.get('before') === '20')).toHaveLength(1);
    });
  });
});

describe('the words of the history', () => {
  const names = { principals: new Map([[3, 'Sam']]), channels: new Map([[4, 'requests']]) };

  it('says each reference in words, and what it cannot read as it came', () => {
    expect(whoWords('principal:3', names)).toBe('Sam');
    expect(whoWords('principal:77', names)).toBe('person #77');
    expect(whoWords('channel:4', names)).toBe('#requests');
    expect(whoWords('channel:5', names)).toBe('channel #5');
    expect(whoWords('invite:12', names)).toBe('invite link #12');
    expect(whoWords('approval:2', names)).toBe('approval #2');
    expect(whoWords('server', names)).toBe('the server');
    expect(whoWords('audit:permissions', names)).toBe('audit:permissions');
    expect(whoWords('something else', names)).toBe('something else');
  });

  it('names an agent’s sponsor, and leaves out a subject that is the actor', () => {
    expect(actorWords({ actor: 'principal:9', sponsor: 'principal:3' }, names)).toBe('person #9, agent of Sam');
    expect(actorWords({ actor: 'principal:3' }, names)).toBe('Sam');
    expect(subjectWords({ actor: 'principal:9', subject: 'principal:9' }, names)).toBeNull();
  });

  it('has words for every category and shows an unknown one or an unknown action by its name', () => {
    expect(auditCategories.map((c) => c.value)).toEqual(['all', 'permissions', 'brakes', 'member_links', 'agents', 'operator_standing', 'temporary_rooms']);
    expect(categoryLabel('member_links')).toBe('Links made by members');
    expect(categoryLabel('later_category')).toBe('later_category');
    expect(actionLine('permissions_changed')).toBe('Changed the permissions');
    expect(actionLine('later_action')).toBe('later_action');
  });
});
