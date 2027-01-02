// The console's Members section and the one permission-aware menu on a person
// (ADR-014 design §10.2, §10.3, issue #1020, and #972), against a fake conchd
// (fetch) and a fake WebSocket: the directory with the operator fields for a
// holder of manage_members, what each viewer is offered on each kind of person,
// the request each action sends and when, the in-place confirmations, the
// page's own words for a refusal (never the server's), the voice line when the
// role's cell is off, the ways in and out of the menu, a grant that goes while
// a question is open, and the phone page. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { directoryCoalesce } from './useDirectoryChanged';
import { App } from './App';
import { AdminConsole } from './AdminConsole';
import { CommunityMembers } from './Members';
import { SettingsOpen } from './joiningSettings';
import { AIAdminCard, ManifestReads, type ManifestReadControl } from './admin/AIAdminCard';
import type { ChannelListingV1 } from './schema/channel';
import type { Permission, PermissionsResponseV1 } from './schema/permission';
import type { ServerMemberV1, WhoAmIResponseV1 } from './schema/principal';
import { held, pressTwice } from './pressTwice.testing';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-10-23T12:00:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const leak = 'SERVER-MESSAGE-NOT-FOR-PEOPLE';
const secretCode = 'conch_sil_SECRETCODESECRETCODESECRETCODE';
const secretToken = 'conch_tok_SECRETTOKENSECRETTOKENSECRET';

const catalog: Permission[] = [
  'create_public_channels',
  'create_private_channels',
  'make_member_links',
  'see_member_directory',
  'use_voice',
  'share_screen',
  'manage_members',
  'act_as_members',
  'manage_channels',
  'change_server_settings',
  'read_audit_log',
];
const operatorRights: Permission[] = catalog.slice(0, 9);
const auth = { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later } as const;

const owner: WhoAmIResponseV1 = { id: 1, kind: 'human', name: 'owner', role: 'operator', owner: true, identity_class: 'operator', may_invite: true, permissions: catalog, permissions_revision: 1, auth };
const operator: WhoAmIResponseV1 = { ...owner, id: 2, name: 'operator-1', owner: false, permissions: operatorRights };
const withoutActing: WhoAmIResponseV1 = { ...operator, permissions: operatorRights.filter((p) => p !== 'act_as_members') };
const withoutMembers: WhoAmIResponseV1 = { ...operator, permissions: operatorRights.filter((p) => p !== 'manage_members' && p !== 'act_as_members') };

const operatorFields = { voice_allowed: true, may_invite: true };
const person = (id: number, name: string, more: Partial<ServerMemberV1> = {}): ServerMemberV1 => ({ id, kind: 'human', name, role: 'member', created_at: at, ...operatorFields, ...more });
const everyone: ServerMemberV1[] = [
  person(1, 'owner', { role: 'operator', owner: true }),
  person(2, 'operator-1', { role: 'operator', invited_by: 1 }),
  person(3, 'member-1', { invited_by: 1 }),
  { id: 4, kind: 'agent', name: 'builder', created_at: at },
  person(5, 'owner-2', { role: 'operator', owner: true }),
];
// What a viewer without manage_members is told: no operator fields.
const stripped = (members: readonly ServerMemberV1[]): ServerMemberV1[] =>
  members.map((m) => {
    const rest = { ...m };
    delete rest.voice_allowed;
    delete rest.may_invite;
    delete rest.invited_by;
    return rest;
  });

const channelA: ChannelListingV1 = { id: 1, name: 'channel-a', created_at: at, visibility: 'public', default: true, joined: true, members: 2 };
const channelP: ChannelListingV1 = { id: 2, name: 'channel-p', created_at: at, visibility: 'private', joined: false, members: 1 };

function doc(voiceForMembers: boolean): PermissionsResponseV1 {
  return {
    revision: 2,
    rows: catalog.map((permission) => ({ permission, member: permission === 'use_voice' ? voiceForMembers : false, operator: operatorRights.includes(permission) })),
    preset: 'group',
    presets: [
      { preset: 'personal', member: [] },
      { preset: 'group', member: [] },
    ],
    editable: ['member', 'operator'],
    warnings: [],
    updated_at: at,
  };
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const refusal = (status: number, code: string, more: Record<string, unknown> = {}) => json({ code, message: leak, ...more }, status);
const noContent = () => new Response(null, { status: 204 });
const addedMember = (id: number, can_decide = false) => ({ principal_id: id, name: 'member-1', kind: 'human', created_at: at, can_decide });

interface Call {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  readonly body: unknown;
}
type Route = (call: Call) => Response | Promise<Response>;

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(readonly url: string) {
    FakeSocket.all.push(this);
  }
  close() {
    // Nothing to release.
  }
  open() {
    act(() => {
      this.onopen?.();
    });
  }
  send(data: unknown) {
    act(() => {
      this.onmessage?.({ data: JSON.stringify(data) });
    });
  }
}

// directoryFrame tells the page the directory changed, as the server does.
async function directoryFrame(): Promise<void> {
  await waitFor(() => {
    expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
  });
  for (const s of FakeSocket.all) s.open();
  FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'))?.send({ schema: 'conch.directory_changed.v1' });
}

async function tick(): Promise<void> {
  await waitFor(() => {
    expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
  });
  for (const s of FakeSocket.all) s.open();
  FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'))?.send({ schema: 'conch.permissions_changed.v1' });
}

interface Options {
  readonly members?: () => ServerMemberV1[];
  readonly voiceForMembers?: boolean;
  readonly routes?: Record<string, Route>;
}

// A brake's dry run that changes nobody but the person.
const nobody = { count: 0, named: [], others: 0 };
const noConsequences = {
  member_links_suspended: { links: 0, makers: nobody },
  sign_in_links_suspended: { links: 0, makers: nobody },
  lose_voice: nobody,
  lose_share: nobody,
  lose_camera: nobody,
  voice_sessions_ended: nobody,
  shares_ended: nobody,
  cameras_ended: nobody,
  directory_narrowed: nobody,
  agent_grants_suspended: { grants: 0, agents: nobody },
  limits: [],
};
function brakeDryRun(id: number, body: unknown, consequences: Record<string, unknown> = {}) {
  return { dry_run: true, principal_id: id, ...(typeof body === 'object' ? body : {}), changed: true, consequences: { ...noConsequences, ...consequences } };
}
const dryRunsOf = (calls: readonly Call[], path: RegExp) => calls.filter((c) => c.method === 'PUT' && path.test(c.path) && c.query === '?dry_run=1');

function serve(who: WhoAmIResponseV1 | (() => WhoAmIResponseV1), opts: Options = {}): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(raw, origin);
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      const call = { method, path: url.pathname, query: url.search, body };
      calls.push(call);
      // A brake's dry run (?dry_run=1, Permissions V2 B7a): its own route
      // when the test gives one, else an answer that changes nobody else.
      if (url.searchParams.get('dry_run') === '1') {
        const dry = opts.routes?.[`${method} ${url.pathname}?dry_run=1`];
        if (dry !== undefined) return dry(call);
        const brake = /^\/v1\/principals\/(\d+)\/(voice|invite)-permission$/.exec(url.pathname);
        if (method === 'PUT' && brake !== null) return json(brakeDryRun(Number(brake[1]), body));
      }
      const route = opts.routes?.[`${method} ${url.pathname}`];
      if (route !== undefined) return route(call);
      const path = url.pathname;
      if (path === '/v1/whoami') return json(typeof who === 'function' ? who() : who);
      if (path === '/v1/channels' && method === 'GET') return json({ channels: [{ id: 1, name: 'channel-a', created_at: at }] });
      if (path === '/v1/directory/channels') return json({ channels: [channelA, channelP] });
      if (path === '/v1/directory/members') return json({ members: opts.members?.() ?? everyone });
      if (path === '/v1/principals') return json({ principals: [] });
      if (path === '/v1/permissions') return json(doc(opts.voiceForMembers ?? true));
      if (path === '/v1/ws-tickets') return json({ ticket: ticketValue, expires_at: at }, 201);
      if (path === '/v1/join/settings') {
        return json({
          settings: { open_joining: 'off', guests_enabled: false, joining_paused: false, join_voice: true, max_guests: 10, max_guests_per_address: 3, guest_idle_seconds: 3600, guest_absolute_seconds: 86400, open_channels: ['channel-a'], open_signup: false, member_link_default_expiry_seconds: 604800 },
          server_name: 'conch.example',
          live_guests: 0,
          warnings: [],
        });
      }
      if (path === '/v1/invites/settings') return json({ paused: false });
      if (path === '/v2/invites') return json({ invites: [] });
      if (path === '/v1/guests') return json({ guests: [] });
      if (path === '/v1/sessions' && method === 'POST') {
        return json({ schema: 'conch.session.v1', id: 100, principal_id: 1, kind: 'human', name: 'owner', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201);
      }
      if (path === '/v1/read-state') return json({ read_state: [] });
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[2] === 'members' && method === 'GET') return json({ members: [] });
      if (m?.[2] === 'nets') return json({ nets: [] });
      if (m?.[2] === 'messages') return json({ messages: [] });
      return json({}, 404);
    }),
  );
  return calls;
}

async function open(): Promise<HTMLElement> {
  window.sessionStorage.setItem(key, 'conch_owner_session_token');
  window.location.hash = '#/c/channel-a';
  render(<App origin={origin} />);
  fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
  const region = await screen.findByRole('region', { name: 'Members' });
  await within(region).findByRole('list', { name: 'People' });
  return region;
}

const rowOf = (region: HTMLElement, name: string): HTMLElement => {
  const found = Array.from(region.querySelectorAll<HTMLElement>('li.community-member')).find((li) => li.querySelector('.community-name')?.textContent === name);
  if (found === undefined) throw new Error(`no row ${name}`);
  return found;
};

async function menu(row: HTMLElement, name: string): Promise<HTMLElement> {
  fireEvent.click(within(row).getByRole('button', { name: `Actions for ${name}` }));
  return within(row).findByRole('menu');
}

const labels = (m: HTMLElement) => within(m).getAllByRole('menuitem').map((i) => i.textContent);

async function choose(row: HTMLElement, name: string, item: string): Promise<void> {
  const m = await menu(row, name);
  fireEvent.click(within(m).getByRole('menuitem', { name: item }));
}

// The writes sent, without the dry runs before them.
const sent = (calls: readonly Call[], method: string, pattern: RegExp) => calls.filter((c) => c.method === method && pattern.test(c.path) && c.query !== '?dry_run=1');
const writes = (calls: readonly Call[]) => calls.filter((c) => c.method !== 'GET' && !/ws-tickets|sessions|read-state/.test(c.path) && c.query !== '?dry_run=1');

// yes waits for a brake's dry run, then answers its question yes.
async function yes(row: HTMLElement, name: string): Promise<void> {
  const button = await within(row).findByRole<HTMLButtonElement>('button', { name });
  await waitFor(() => {
    expect(button.disabled).toBe(false);
  });
  fireEvent.click(button);
}

beforeEach(() => {
  FakeSocket.all = [];
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the list', () => {
  it('shows the directory with the operator fields for a holder of manage_members', async () => {
    const calls = serve(owner);
    const region = await open();
    expect(calls.some((c) => c.path === '/v1/directory/members')).toBe(true);
    const row = rowOf(region, 'operator-1');
    expect(row.textContent).toContain('Operator');
    expect(row.textContent).toContain('voice on');
    expect(row.textContent).toContain('can invite');
    expect(row.textContent).toContain('invited by owner');
    expect(within(rowOf(region, 'builder')).getByText('Agent').classList.contains('identity-label')).toBe(true);
    expect(within(rowOf(region, 'owner-2')).getByText('Owner').classList.contains('identity-label')).toBe(true);
    expect(Array.from(rowOf(region, 'owner').querySelectorAll('.identity-mark')).map((mark) => mark.getAttribute('data-identity'))).toEqual(['you', 'owner', 'operator']);
  });

  it('shows no operator field the server did not send, and offers no action, to an operator without manage_members', async () => {
    const calls = serve(withoutMembers, { members: () => stripped(everyone) });
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    expect(region.textContent).not.toContain('voice on');
    expect(region.textContent).not.toContain('can invite');
    expect(region.textContent).not.toContain('invited by');
    expect(region.textContent).not.toContain('Upload storage');
    expect(calls.some((c) => c.path === '/v1/principals')).toBe(false);
    // manage_channels is still held: adding to a channel is all there is.
    const m = await menu(rowOf(region, 'member-1'), 'member-1');
    expect(labels(m)).toEqual(['Add to a channel…']);
  });

  it('matches paged upload storage to the Members rows by ID', async () => {
    const principal = (id: number) => ({ id, kind: 'human', role: 'member', name: 'from-admin-list', created_at: at, live_credentials: 1 });
    const calls = serve(owner, { routes: {
      'GET /v1/principals': (call) => call.query.includes('before=3')
        ? json({ principals: [{ ...principal(2), upload_storage: { used_bytes: 0, cap_bytes: 0 } }, principal(1)] })
        : json({ principals: [{ ...principal(3), upload_storage: { used_bytes: 4100000, cap_bytes: 1000000000 } }], next_before: 3 }),
    } });
    const region = await open();
    expect(await within(rowOf(region, 'member-1')).findByText('Upload storage: 4.1 MB of 1 GB')).toBeTruthy();
    expect(within(rowOf(region, 'operator-1')).getByText('Upload storage: 0 B used · No cap')).toBeTruthy();
    expect(within(rowOf(region, 'owner')).queryByText(/Upload storage/)).toBeNull();
    expect(calls.filter((c) => c.path === '/v1/principals').map((c) => c.query)).toEqual([
      '?state=active&limit=200',
      '?state=active&limit=200&before=3',
    ]);
    expect(within(screen.getByRole('region', { name: 'Members list' })).queryByText(/Upload storage/)).toBeNull();
  });

  it('shows no Owner when a plain-member payload omits owner, while keeping carried role and self marks', async () => {
    const plain = stripped(everyone);
    for (const member of plain) delete member.owner;
    const viewer: WhoAmIResponseV1 = { ...owner, id: 3, name: 'member-1', role: 'member', owner: false, identity_class: 'member', permissions: ['see_member_directory'] };
    serve(viewer, { members: () => plain });
    window.sessionStorage.setItem(key, 'conch_member_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    const region = await screen.findByRole('region', { name: 'Members list' });
    fireEvent.click(within(region).getByRole('button', { name: 'Community members' }));
    await within(region).findByRole('list', { name: 'People' });
    expect(within(region).queryByText('Owner')).toBeNull();
    expect(within(rowOf(region, 'operator-1')).getByText('Operator')).toBeTruthy();
    expect(within(rowOf(region, 'member-1')).getByText('You')).toBeTruthy();
  });

  it('reads the directory for the console only while Settings is open', async () => {
    const calls = serve(owner);
    window.sessionStorage.setItem(key, 'conch_owner_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    const settings = await screen.findByRole('button', { name: 'Settings' });
    const reads = () => calls.filter((c) => c.path === '/v1/directory/members').length;
    // The main page's own community list reads the directory too, again once
    // its channels arrive; under load that lands late. Wait until the count
    // holds still for several ticks, then check Settings adds nothing more.
    let before = reads();
    for (let still = 0; still < 5; ) {
      await settled();
      const now = reads();
      still = now === before ? still + 1 : 0;
      before = now;
    }
    await settled();
    expect(reads()).toBe(before);
    fireEvent.click(settings);
    await screen.findByRole('region', { name: 'Members' });
    await waitFor(() => {
      expect(reads()).toBeGreaterThan(before);
    });
  });
});

describe('what each viewer is offered', () => {
  it('offers an owner everything on a member, in words that say it acts as the person', async () => {
    serve(owner);
    const region = await open();
    const m = await menu(rowOf(region, 'member-1'), 'member-1');
    expect(labels(m)).toEqual([
      'Preview as member',
      'Turn voice off',
      'Stop member links',
      'Add to a channel…',
      'Make a link that signs in as this person…',
      'Make a credential that acts as this person…',
      'Make a hook that posts as this person…',
      'Change role…',
      'Sign out everywhere…',
      'Disable sign-in…',
      'Enable sign-in',
      'Remove from server…',
    ]);
  });

  it('offers an operator the same but for the role, and nothing on an owner', async () => {
    serve(operator);
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    expect(labels(await menu(rowOf(region, 'member-1'), 'member-1'))).not.toContain('Change role…');
    // Nobody but an owner acts on an owner.
    expect(within(rowOf(region, 'owner-2')).queryByRole('button', { name: 'Actions for owner-2' })).toBeNull();
    expect(within(rowOf(region, 'owner')).queryByRole('button', { name: /^Actions for/ })).toBeNull();
    // Their own row offers nothing.
    expect(within(rowOf(region, 'operator-1')).queryByRole('button', { name: /^Actions for/ })).toBeNull();
  });

  it('offers no sign-in-link item to an operator without act_as_members, and none for an operator target', async () => {
    serve(withoutActing);
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    const m = await menu(rowOf(region, 'member-1'), 'member-1');
    expect(labels(m).some((l) => /signs in as|acts as|posts as/.test(l))).toBe(false);
    expect(labels(m)).toContain('Remove from server…');
  });

  it('offers the owner no link to sign in as an operator, and no link brake or role on an agent', async () => {
    serve(owner);
    const region = await open();
    const op = labels(await menu(rowOf(region, 'operator-1'), 'operator-1'));
    expect(op).not.toContain('Make a link that signs in as this person…');
    expect(op).toContain('Make a credential that acts as this person…');
    fireEvent.keyDown(within(rowOf(region, 'operator-1')).getByRole('menu'), { key: 'Escape' });
    const agent = labels(await menu(rowOf(region, 'builder'), 'builder'));
    expect(agent).not.toContain('Change role…');
    expect(agent).not.toContain('Turn voice off');
    expect(agent).not.toContain('Stop member links');
  });
});

describe('the voice line', () => {
  it('shows the role-off line in place of a voice switch that would do nothing', async () => {
    serve(owner, { voiceForMembers: false });
    const region = await open();
    const row = rowOf(region, 'member-1');
    const first = await menu(row, 'member-1');
    await waitFor(() => {
      expect(first.textContent).toContain('Voice is off for all members (Roles and permissions)');
    });
    const item = within(first).getByRole('menuitem', { name: 'Turn voice off' });
    expect(item.getAttribute('aria-disabled')).toBe('true');
  });

  it('is a plain switch when the role has voice', async () => {
    serve(owner, { voiceForMembers: true });
    const region = await open();
    const m = await menu(rowOf(region, 'member-1'), 'member-1');
    await settled();
    expect(m.textContent).not.toContain('Voice is off for all members');
    expect(within(m).getByRole('menuitem', { name: 'Turn voice off' }).getAttribute('aria-disabled')).toBeNull();
  });
});

// settled drains what is already in motion: every promise the fetch stub and
// the section chain, then React's scheduled effects. It waits on that work, not
// on a number of milliseconds, so a slow runner cannot reorder it. Use it to
// show that something did not happen after the work that could have caused it.
const settled = () =>
  act(async () => {
    for (let hop = 0; hop < 3; hop++) await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });

describe('the actions send their requests', () => {
  it('switches voice off and on for a member', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/voice-permission': (c) => json({ principal_id: 3, voice_allowed: (c.body as { voice_allowed: boolean }).voice_allowed, changed: true }) } });
    const region = await open();
    await choose(rowOf(region, 'member-1'), 'member-1', 'Turn voice off');
    await yes(rowOf(region, 'member-1'), 'Yes, turn voice off');
    await waitFor(() => {
      expect(sent(calls, 'PUT', /voice-permission$/).map((c) => c.body)).toEqual([{ voice_allowed: false }]);
    });
    expect(await within(region).findByText('Voice is off for member-1.')).toBeTruthy();
  });

  it('switches member links off', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/invite-permission': noContent } });
    const region = await open();
    await choose(rowOf(region, 'member-1'), 'member-1', 'Stop member links');
    await yes(rowOf(region, 'member-1'), 'Yes, stop member links');
    await waitFor(() => {
      expect(sent(calls, 'PUT', /invite-permission$/).map((c) => c.body)).toEqual([{ may_invite: false }]);
    });
  });

  it('changes a role, sending the owner mark with it, and says what it ended', async () => {
    const response = {
      principal: { id: 3, kind: 'human', name: 'member-1', role: 'operator', created_at: at, live_credentials: 0 },
      manages: [],
      invites_closed: 0,
      credentials_revoked: 2,
      hooks_revoked: 1,
      live_credentials: 0,
      hooks_bound: 0,
    };
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/role': () => json(response) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Change role…');
    const submit = within(row).getByRole('button', { name: 'Make a member' });
    expect((submit as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(row).getByRole('radio', { name: 'Operator' }));
    expect(sent(calls, 'PUT', /role$/)).toEqual([]);
    fireEvent.click(within(row).getByRole('button', { name: 'Make an operator' }));
    await waitFor(() => {
      expect(sent(calls, 'PUT', /role$/).map((c) => c.body)).toEqual([{ role: 'operator', owner: false }]);
    });
    expect(await within(region).findByText('member-1 is now an operator. 2 sign-ins and 1 hooks ended.')).toBeTruthy();
  });

  it('makes an owner by sending the owner mark', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/2/role': () => refusal(403, 'forbidden') } });
    const region = await open();
    const row = rowOf(region, 'operator-1');
    await choose(row, 'operator-1', 'Change role…');
    fireEvent.click(within(row).getByRole('radio', { name: 'Owner' }));
    fireEvent.click(within(row).getByRole('button', { name: 'Make an owner, who holds every permission' }));
    await waitFor(() => {
      expect(sent(calls, 'PUT', /role$/).map((c) => c.body)).toEqual([{ role: 'operator', owner: true }]);
    });
  });

  it('adds a person to a channel without letting them decide approvals', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => json(addedMember(3), 201) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Add to a channel…');
    const select = within(row).getByLabelText('Add member-1 to');
    await waitFor(() => {
      expect(within(select).getAllByRole('option').length).toBeGreaterThan(2);
    });
    fireEvent.change(select, { target: { value: 'channel-p' } });
    fireEvent.click(within(row).getByRole('button', { name: 'Add to channel' }));
    await waitFor(() => {
      expect(sent(calls, 'POST', /channel-p\/members$/)).toEqual([{ method: 'POST', path: '/v1/channels/channel-p/members', query: '', body: { id: 3, can_decide: false } }]);
    });
  });

  it('enables a person at once', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/principals/3/enable': noContent } });
    const region = await open();
    await choose(rowOf(region, 'member-1'), 'member-1', 'Enable sign-in');
    await waitFor(() => {
      expect(sent(calls, 'POST', /enable$/).length).toBe(1);
    });
  });
});

describe('destructive actions ask first', () => {
  const cases = [
    { item: 'Sign out everywhere…', yes: 'Yes, sign out', method: 'POST', route: 'POST /v1/principals/3/credentials/revoke-all', path: '/v1/principals/3/credentials/revoke-all', answer: () => json({ revoked: 2 }) },
    { item: 'Disable sign-in…', yes: 'Yes, disable', method: 'POST', route: 'POST /v1/principals/3/disable', path: '/v1/principals/3/disable', answer: noContent },
    {
      item: 'Remove from server…',
      yes: 'Yes, remove',
      method: 'POST',
      route: 'POST /v1/principals/3/hide',
      path: '/v1/principals/3/hide',
      answer: () => json({ principal: { id: 3, kind: 'human', name: 'member-1', role: 'member', created_at: at, hidden_at: at, live_credentials: 0 } }),
    },
  ];

  it.each(cases)('$item sends nothing until the question is answered yes', async ({ item, yes, method, route, path, answer }) => {
    const calls = serve(owner, { routes: { [route]: answer } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', item);
    const question = within(row).getByRole('group');
    expect(question.textContent).toContain('member-1');
    expect(writes(calls)).toEqual([]);
    // Cancel is where focus starts, so Enter does not confirm by accident.
    expect(document.activeElement).toBe(within(row).getByRole('button', { name: 'Cancel' }));
    fireEvent.click(within(row).getByRole('button', { name: yes }));
    await waitFor(() => {
      expect(writes(calls).map((c) => `${c.method} ${c.path}`)).toEqual([`${method} ${path}`]);
    });
  });

  it('Cancel and Escape send nothing and put focus back on the ⋯ button', async () => {
    const calls = serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    fireEvent.click(within(row).getByRole('button', { name: 'Cancel' }));
    expect(within(row).queryByRole('group')).toBeNull();
    expect(document.activeElement).toBe(within(row).getByRole('button', { name: 'Actions for member-1' }));
    await choose(row, 'member-1', 'Disable sign-in…');
    fireEvent.keyDown(within(row).getByRole('button', { name: 'Cancel' }), { key: 'Escape' });
    expect(within(row).queryByRole('group')).toBeNull();
    expect(document.activeElement).toBe(within(row).getByRole('button', { name: 'Actions for member-1' }));
    expect(writes(calls)).toEqual([]);
  });

  it('sends once however often Yes is pressed', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/principals/3/disable': noContent } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Disable sign-in…');
    const yes = within(row).getByRole('button', { name: 'Yes, disable' });
    fireEvent.click(yes);
    fireEvent.click(yes);
    await settled();
    expect(sent(calls, 'POST', /disable$/).length).toBe(1);
  });

  it('removes a person from the list once the server has said so, and says it', async () => {
    let gone = false;
    serve(owner, {
      members: () => (gone ? everyone.filter((p) => p.id !== 3) : everyone),
      routes: {
        'POST /v1/principals/3/hide': () => {
          gone = true;
          return json({ principal: { id: 3, kind: 'human', name: 'member-1', role: 'member', created_at: at, hidden_at: at, live_credentials: 0 } });
        },
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    fireEvent.click(within(row).getByRole('button', { name: 'Yes, remove' }));
    expect(await within(region).findByText('member-1 is removed from the server.')).toBeTruthy();
    await waitFor(() => {
      expect(Array.from(region.querySelectorAll('.community-name')).map((e) => e.textContent)).not.toContain('member-1');
    });
  });
});

describe('what acts as a person shows its secret once', () => {
  it('makes a link, hides it until Reveal and forgets it at Done', async () => {
    const calls = serve(owner, {
      routes: {
        'POST /v1/principals/3/sign-in-links': () =>
          json(
            { sign_in_link: { id: 7, principal_id: 3, created_by: 1, purpose: 'reset', created_at: at, expires_at: later }, code: secretCode },
            201,
          ),
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Make a link that signs in as this person…');
    // The default is the milder one: a password reset, not signing in as them.
    expect(within(row).getByLabelText<HTMLSelectElement>('What the link does').value).toBe('reset');
    fireEvent.change(within(row).getByLabelText('What the link does'), { target: { value: 'sign_in' } });
    fireEvent.click(within(row).getByRole('button', { name: 'Make link' }));
    await waitFor(() => {
      expect(sent(calls, 'POST', /sign-in-links$/).map((c) => c.body)).toEqual([{ purpose: 'sign_in' }]);
    });
    const secret = await within(row).findByRole('group', { name: 'Link that signs in as member-1' });
    expect(document.body.textContent).not.toContain(secretCode);
    fireEvent.click(within(secret).getByRole('button', { name: 'Reveal' }));
    const shown = within(secret).getByRole<HTMLInputElement>('textbox');
    expect(shown.value).toContain(encodeURIComponent(secretCode));
    fireEvent.click(within(secret).getByRole('button', { name: 'Done' }));
    expect(row.querySelector('.secret-once')).toBeNull();
    expect(document.body.innerHTML).not.toContain(secretCode);
  });

  it('issues a credential and binds a hook, each with a label, and shows the token once', async () => {
    const calls = serve(owner, {
      routes: {
        'POST /v1/principals/4/credentials': () => json({ credential: { id: 9, principal_id: 4, label: 'ci', created_at: at }, token: secretToken }, 201),
        'POST /v1/hooks': () => json({ id: 3, token: secretToken }, 201),
      },
    });
    const region = await open();
    const row = rowOf(region, 'builder');
    await choose(row, 'builder', 'Make a credential that acts as this agent…');
    const submit = within(row).getByRole('button', { name: 'Make credential' });
    expect((submit as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(within(row).getByLabelText('Name for it'), { target: { value: 'ci' } });
    fireEvent.click(submit);
    await waitFor(() => {
      expect(sent(calls, 'POST', /credentials$/).map((c) => c.body)).toEqual([{ label: 'ci' }]);
    });
    fireEvent.click(await within(row).findByRole('button', { name: 'Done' }));
    expect(document.body.textContent).not.toContain(secretToken);

    await choose(row, 'builder', 'Make a hook that posts as this agent…');
    await waitFor(() => {
      expect(within(within(row).getByLabelText('Channel')).getAllByRole('option').length).toBeGreaterThan(2);
    });
    fireEvent.change(within(row).getByLabelText('Channel'), { target: { value: 'channel-a' } });
    fireEvent.click(within(row).getByRole('button', { name: 'Make hook' }));
    await waitFor(() => {
      expect(sent(calls, 'POST', /\/v1\/hooks$/).map((c) => c.body)).toEqual([{ channel: 'channel-a', principal: 4 }]);
    });
    expect(await within(row).findByRole('group', { name: 'Hook that posts as builder' })).toBeTruthy();
    expect(document.body.textContent).not.toContain(secretToken);
  });
});

// The brakes' dry run (Permissions V2 B7a, #3250, #3254): the question shows
// what the change would do, and Yes waits for that answer.
describe('the brakes’ dry run', () => {
  it('asks with the consequences, offers Yes only once they are in, and sends the same body', async () => {
    let answer: (r: Response) => void = () => undefined;
    const calls = serve(owner, {
      routes: {
        'PUT /v1/principals/3/voice-permission?dry_run=1': () =>
          new Promise<Response>((resolve) => {
            answer = resolve;
          }),
        'PUT /v1/principals/3/voice-permission': (c) => json({ principal_id: 3, voice_allowed: (c.body as { voice_allowed: boolean }).voice_allowed, changed: true }),
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Turn voice off');
    const ask = within(row).getByRole('group', { name: 'Turn voice off for member-1?' });
    const yesButton = within(ask).getByRole<HTMLButtonElement>('button', { name: 'Yes, turn voice off' });
    expect(yesButton.disabled).toBe(true);
    expect(ask.textContent).toContain('Checking what this changes…');
    expect(document.activeElement).toBe(within(ask).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(dryRunsOf(calls, /voice-permission$/)).toHaveLength(1);
    });
    expect(sent(calls, 'PUT', /voice-permission$/)).toHaveLength(0);
    answer(json(brakeDryRun(3, { voice_allowed: false }, { lose_voice: { count: 1, named: [{ id: 3, name: 'member-1' }], others: 0 }, voice_sessions_ended: { count: 1, named: [{ id: 3, name: 'member-1' }], others: 0 } })));
    await waitFor(() => {
      expect(yesButton.disabled).toBe(false);
    });
    expect(within(ask).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['1 person (member-1) loses voice.', '1 person (member-1) in voice now is taken out of it.']);
    fireEvent.click(yesButton);
    expect(await within(region).findByText('Voice is off for member-1.')).toBeTruthy();
    expect(sent(calls, 'PUT', /voice-permission$/).map((c) => c.body)).toEqual(dryRunsOf(calls, /voice-permission$/).map((c) => c.body));
  });

  it('shows a refused dry run in its own words and sends nothing', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/invite-permission?dry_run=1': () => refusal(403, 'permission_denied', { permission: 'manage_members' }) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Stop member links');
    const ask = within(row).getByRole('group', { name: 'Stop member links for member-1?' });
    expect(await within(ask).findByText('You need the permission to manage members for that. Member links were not changed.')).toBeTruthy();
    expect(within(ask).getByRole<HTMLButtonElement>('button', { name: 'Yes, stop member links' }).disabled).toBe(true);
    fireEvent.click(within(ask).getByRole('button', { name: 'Cancel' }));
    expect(within(row).queryByRole('group', { name: 'Stop member links for member-1?' })).toBeNull();
    expect(sent(calls, 'PUT', /invite-permission$/)).toHaveLength(0);
    expect(region.textContent).not.toContain(leak);
  });
});

describe('refusals', () => {
  it('shows a refusal by its permission, never the server’s message', async () => {
    serve(owner, { routes: { 'PUT /v1/principals/3/invite-permission': () => refusal(403, 'permission_denied', { permission: 'manage_members' }) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Stop member links');
    await yes(row, 'Yes, stop member links');
    expect(await within(row).findByText('You need the permission to manage members for that. Member links were not changed.')).toBeTruthy();
    expect(region.textContent).not.toContain(leak);
  });

  it.each([
    { code: 'last_operator', status: 409, line: 'The server keeps at least one operator. Nothing was changed.' },
    { code: 'principal_not_found', status: 404, line: 'That person is gone, or you can no longer see them. Nothing was changed.' },
    { code: 'forbidden', status: 403, line: 'The server does not allow you to do that. Nothing was changed.' },
  ])('says $code in the page’s own words', async ({ code, status, line }) => {
    serve(owner, { routes: { 'POST /v1/principals/3/disable': () => refusal(status, code) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Disable sign-in…');
    fireEvent.click(within(row).getByRole('button', { name: 'Yes, disable' }));
    expect(await within(row).findByText(line)).toBeTruthy();
    expect(region.textContent).not.toContain(leak);
  });

  it('says plainly that nothing was reached when the network fails', async () => {
    serve(owner, { routes: { 'PUT /v1/principals/3/voice-permission': () => Promise.reject(new TypeError('offline')) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Turn voice off');
    await yes(row, 'Yes, turn voice off');
    expect(await within(row).findByText(`No answer from the server. This page cannot tell whether voice was changed.`)).toBeTruthy();
  });
});

describe('the ways in and out of the menu', () => {
  it('opens from the ⋯ button, a right-click on the row and a long press, and the native menu is kept elsewhere', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    // Right-click on the row: the native menu is suppressed, ours opens.
    expect(fireEvent.contextMenu(within(row).getByText('member-1'))).toBe(false);
    expect(await within(row).findByRole('menu')).toBeTruthy();
    fireEvent.keyDown(within(row).getByRole('menu'), { key: 'Escape' });
    expect(within(row).queryByRole('menu')).toBeNull();
    // Right-click outside any row: the browser's own menu stays.
    expect(fireEvent.contextMenu(within(region).getByRole('heading', { name: 'Members' }))).toBe(true);
    expect(fireEvent.contextMenu(region)).toBe(true);
    // A row with no actions (the viewer's own) keeps it too.
    expect(fireEvent.contextMenu(within(rowOf(region, 'owner')).getByText('owner'))).toBe(true);
    // A long press opens it.
    const target = within(row).getByText('member-1');
    fireEvent.touchStart(target, { touches: [{ clientX: 5, clientY: 5 }] });
    await new Promise((resolve) => setTimeout(resolve, 600));
    expect(await within(row).findByRole('menu')).toBeTruthy();
  });

  it('opens from the keyboard: the context-menu key on the focused ⋯ button', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    const button = within(row).getByRole('button', { name: 'Actions for member-1' });
    button.focus();
    // The context-menu key and Shift+F10 reach the page as a contextmenu event on the focused control.
    expect(fireEvent.contextMenu(button)).toBe(false);
    expect(await within(row).findByRole('menu')).toBeTruthy();
    expect(document.activeElement).toBe(within(row).getAllByRole('menuitem')[0]);
  });

  it('does not open on a touch that moved, as a scroll does', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    const target = within(row).getByText('member-1');
    fireEvent.touchStart(target, { touches: [{ clientX: 5, clientY: 5 }] });
    fireEvent.touchMove(target, { touches: [{ clientX: 5, clientY: 60 }] });
    await new Promise((resolve) => setTimeout(resolve, 600));
    expect(within(row).queryByRole('menu')).toBeNull();
  });

  it('moves with the arrow keys, closes on Escape with focus back on the button, and on an outside press', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    const button = within(row).getByRole('button', { name: 'Actions for member-1' });
    expect(button.getAttribute('aria-haspopup')).toBe('menu');
    const m = await menu(row, 'member-1');
    expect(button.getAttribute('aria-expanded')).toBe('true');
    const items = within(m).getAllByRole('menuitem');
    expect(document.activeElement).toBe(items[0]);
    fireEvent.keyDown(m, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(items[1]);
    fireEvent.keyDown(m, { key: 'End' });
    expect(document.activeElement).toBe(items[items.length - 1]);
    fireEvent.keyDown(m, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(items[0]);
    fireEvent.keyDown(m, { key: 'Escape' });
    expect(within(row).queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(button);
    await menu(row, 'member-1');
    fireEvent.pointerDown(document.body);
    expect(within(row).queryByRole('menu')).toBeNull();
  });

  it('closes after an action is chosen', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Disable sign-in…');
    expect(within(row).queryByRole('menu')).toBeNull();
  });
});

describe('a grant that goes while a question is open', () => {
  it('takes the question away and sends nothing', async () => {
    let who: WhoAmIResponseV1 = operator;
    const calls = serve(() => who);
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    const yes = within(row).getByRole('button', { name: 'Yes, remove' });
    who = { ...operator, permissions: operatorRights.filter((p) => p !== 'manage_members' && p !== 'act_as_members') };
    await tick();
    await waitFor(() => {
      expect(within(row).queryByRole('group', { name: /Remove/ })).toBeNull();
    });
    fireEvent.click(yes);
    await settled();
    expect(sent(calls, 'POST', /hide$/)).toEqual([]);
    expect(await within(region).findByText('You can no longer do that. Nothing was sent.')).toBeTruthy();
  });
});

describe('Add a person', () => {
  it('is offered with make_member_links, closes Settings and opens the member-link panel', async () => {
    serve(owner);
    const region = await open();
    fireEvent.click(within(region).getByRole('button', { name: 'Add a person' }));
    await waitFor(() => {
      expect(screen.queryByRole('region', { name: 'Members' })).toBeNull();
    });
    // The member-link panel is open and focus is in it. A member link names no
    // channel (#990): the panel says where its people land.
    const invites = await screen.findByRole('region', { name: 'Invites' });
    await waitFor(() => {
      expect(within(invites).getByRole('button', { name: 'Invite someone' }).getAttribute('aria-expanded')).toBe('true');
    });
    expect(within(invites).getByText("A link lands the people who use it in the server's default channels.")).toBeTruthy();
    await waitFor(() => {
      expect(invites.contains(document.activeElement)).toBe(true);
    });
  });

  it('is not offered without make_member_links', async () => {
    serve({ ...operator, permissions: operatorRights.filter((p) => p !== 'make_member_links') });
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    expect(within(region).queryByRole('button', { name: 'Add a person' })).toBeNull();
  });
});

describe('the phone', () => {
  it('lists Members among the sections, opens it as a page, and offers the actions from the ⋯ button', async () => {
    serve(owner);
    window.sessionStorage.setItem(key, 'conch_owner_session_token');
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => ({ matches: true, addEventListener: () => undefined, removeEventListener: () => undefined })),
    );
    render(<AdminConsole who={owner} origin={origin} channels={[]} permissionsChanged={0} directoryChanged={0} onChannelsChanged={() => undefined} onUnauthorized={() => undefined} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Members' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    const m = await menu(rowOf(region, 'member-1'), 'member-1');
    expect(within(m).getAllByRole('menuitem').length).toBeGreaterThan(5);
    // A destructive item asks in the page, with a button that has room for a finger.
    fireEvent.click(within(m).getByRole('menuitem', { name: 'Remove from server…' }));
    expect(within(rowOf(region, 'member-1')).getByRole('button', { name: 'Yes, remove' })).toBeTruthy();
  });
});


describe('adding to a channel never changes who decides approvals', () => {
  async function submit(row: HTMLElement) {
    await choose(row, 'member-1', 'Add to a channel…');
    const select = within(row).getByLabelText('Add member-1 to');
    await waitFor(() => {
      expect(within(select).getAllByRole('option').length).toBeGreaterThan(2);
    });
    fireEvent.change(select, { target: { value: 'channel-p' } });
    fireEvent.click(within(row).getByRole('button', { name: 'Add to channel' }));
  }
  const noReadNoPut = (calls: readonly Call[]) => {
    expect(sent(calls, 'PUT', /members/)).toEqual([]);
    expect(sent(calls, 'GET', /channel-p\/members/)).toEqual([]);
  };

  it('says they were added on a 201, with one add-if-absent POST and no PUT or members read', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => json(addedMember(3), 201) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    expect(await within(region).findByText('member-1 is in channel-p.')).toBeTruthy();
    expect(sent(calls, 'POST', /channel-p\/members$/).map((c) => c.body)).toEqual([{ id: 3, can_decide: false }]);
    noReadNoPut(calls);
  });

  it('asks before joining on operator standing (issue #3160), and confirm retries with the flag', async () => {
    let n = 0;
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => (++n === 1 ? refusal(409, 'operator_join_needs_confirmation') : json(addedMember(3), 201)) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    const ask = await within(row).findByRole('group', { name: /operator standing/ });
    expect(ask.textContent).toMatch(/managers will be told/);
    expect(ask.textContent).toMatch(/audited/);
    expect(sent(calls, 'POST', /channel-p\/members$/).length).toBe(1);
    fireEvent.click(within(ask).getByRole('button', { name: 'Join anyway' }));
    expect(await within(region).findByText('member-1 is in channel-p.')).toBeTruthy();
    expect(sent(calls, 'POST', /channel-p\/members$/).map((c) => c.body)).toEqual([{ id: 3, can_decide: false }, { id: 3, can_decide: false, confirm_operator_standing: true }]);
  });

  it('drops a pending question when the panel changes', async () => {
    serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => refusal(409, 'operator_join_needs_confirmation') } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    await within(row).findByRole('group', { name: /operator standing/ });
    await choose(row, 'member-1', 'Change role…');
    await choose(row, 'member-1', 'Add to a channel…');
    expect(within(row).queryByRole('group', { name: /operator standing/ })).toBeNull();
  });

  it('sends nothing more when the confirmation is cancelled', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => refusal(409, 'operator_join_needs_confirmation') } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    const ask = await within(row).findByRole('group', { name: /operator standing/ });
    fireEvent.click(within(ask).getByRole('button', { name: 'Cancel' }));
    expect(within(row).queryByRole('group', { name: /operator standing/ })).toBeNull();
    expect(sent(calls, 'POST', /channel-p\/members$/).length).toBe(1);
  });

  it('says nothing changed on a 200, because they were already in it', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': () => json(addedMember(3, true), 200) } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    expect(await within(region).findByText('member-1 is already in that channel. Nothing changed.')).toBeTruthy();
    expect(sent(calls, 'POST', /channel-p\/members$/).length).toBe(1);
    noReadNoPut(calls);
  });

  const refusals: readonly { readonly name: string; readonly res: () => Response; readonly line: string }[] = [
    { name: 'principal_not_found', res: () => refusal(404, 'principal_not_found'), line: 'That person is gone, or you can no longer see them. Nothing was sent.' },
    { name: 'channel_not_found', res: () => refusal(404, 'channel_not_found'), line: 'That channel is gone, or you can no longer see it. Nothing was sent.' },
    { name: 'forbidden', res: () => refusal(403, 'forbidden'), line: 'The server does not allow you to do that. Nothing was sent.' },
    { name: 'rate_limited', res: () => refusal(429, 'rate_limited'), line: 'Too many attempts; try again later. Nothing was sent.' },
  ];
  it.each(refusals)('words a $name refusal itself, never the server’s message', async ({ res, line }) => {
    const calls = serve(owner, { routes: { 'POST /v1/channels/channel-p/members': res } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await submit(row);
    expect(await within(row).findByText(line)).toBeTruthy();
    expect(screen.queryByText(leak)).toBeNull();
    noReadNoPut(calls);
  });
});

describe('after an action', () => {
  it('puts focus back on the row’s ⋯ button', async () => {
    serve(owner, { routes: { 'PUT /v1/principals/3/invite-permission': noContent } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Stop member links');
    await yes(row, 'Yes, stop member links');
    await waitFor(() => {
      expect(document.activeElement).toBe(within(rowOf(region, 'member-1')).getByRole('button', { name: 'Actions for member-1' }));
    });
  });

  it('puts focus on the list’s status line when the row is gone', async () => {
    let gone = false;
    serve(owner, {
      members: () => (gone ? everyone.filter((p) => p.id !== 3) : everyone),
      routes: {
        'POST /v1/principals/3/hide': () => {
          gone = true;
          return json({ principal: { id: 3, kind: 'human', name: 'member-1', role: 'member', created_at: at, hidden_at: at, live_credentials: 0 } });
        },
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    fireEvent.click(within(row).getByRole('button', { name: 'Yes, remove' }));
    const line = await within(region).findByText('member-1 is removed from the server.');
    await waitFor(() => {
      expect(document.activeElement).toBe(line);
    });
  });
});

describe('the owner mark', () => {
  it('shows its own warning, and its own button, for Owner only', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Change role…');
    const warning = 'An owner holds every permission, is never braked, and only another owner can change or remove them.';
    expect(within(row).queryByText(warning)).toBeNull();
    fireEvent.click(within(row).getByRole('radio', { name: 'Operator' }));
    expect(within(row).queryByText(warning)).toBeNull();
    fireEvent.click(within(row).getByRole('radio', { name: 'Owner' }));
    expect(within(row).getByText(warning)).toBeTruthy();
    expect(within(row).getByRole('button', { name: 'Make an owner, who holds every permission' })).toBeTruthy();
    fireEvent.click(within(row).getByRole('radio', { name: 'Member' }));
    expect(within(row).queryByText(warning)).toBeNull();
  });
});

describe('the secret panel', () => {
  const credentialRoute = (held?: Promise<void>): Route => async () => {
    if (held !== undefined) await held;
    return json({ credential: { id: 9, principal_id: 4, label: 'ci', created_at: at }, token: secretToken }, 201);
  };

  async function makeCredential(row: HTMLElement) {
    await choose(row, 'builder', 'Make a credential that acts as this agent…');
    fireEvent.change(within(row).getByLabelText('Name for it'), { target: { value: 'ci' } });
    fireEvent.click(within(row).getByRole('button', { name: 'Make credential' }));
  }

  it('keeps Escape to itself, so Settings stays open and the secret is not lost', async () => {
    serve(owner, { routes: { 'POST /v1/principals/4/credentials': credentialRoute() } });
    const region = await open();
    const row = rowOf(region, 'builder');
    await makeCredential(row);
    const secret = await within(row).findByRole('group', { name: 'Credential that acts as builder' });
    fireEvent.keyDown(within(secret).getByRole('button', { name: 'Reveal' }), { key: 'Escape' });
    // Settings is still open (Escape would close it) and the secret is still there.
    expect(screen.getByRole('dialog', { name: 'Settings' })).toBeTruthy();
    expect(within(row).getByRole('group', { name: 'Credential that acts as builder' })).toBeTruthy();
  });

  it('never shows a secret that arrives after its row is gone, and says what became of it', async () => {
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    let gone = false;
    serve(owner, { members: () => (gone ? everyone.filter((p) => p.id !== 4) : everyone), routes: { 'POST /v1/principals/4/credentials': credentialRoute(held) } });
    const region = await open();
    const row = rowOf(region, 'builder');
    await makeCredential(row);
    // The agent leaves the list while the answer is on its way. The page
    // coalesces directory frames behind a timer (directoryCoalesce); the test
    // advances that timer itself, so nothing here waits on the wall clock.
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ['setTimeout', 'clearTimeout'] });
    try {
      gone = true;
      await directoryFrame();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(directoryCoalesce);
      });
      await waitFor(() => {
        expect(document.body.contains(row)).toBe(false);
      }, { timeout: 3000 });
      release();
      // The answer is released, then the list reads again before the line shows.
      await waitFor(() => {
        expect(within(region).getByText('A credential for builder was made but could not be shown; revoke it under Sign-ins.')).toBeTruthy();
      }, { timeout: 3000 });
    } finally {
      vi.useRealTimers();
    }
    expect(document.body.textContent).not.toContain(secretToken);
    // The whole App renders and Settings opens first (open()), which is most of
    // the time; under a loaded CI machine that alone can near vitest's 5 s
    // default, so this test has its own bound (#1301).
  }, 60_000); // slow on CI runners (#1940)
});

describe('the hook form’s channels', () => {
  it('lists the viewer’s own channels, not the directory, without manage_channels', async () => {
    const calls = serve({ ...operator, permissions: operatorRights.filter((p) => p !== 'manage_channels') });
    window.sessionStorage.setItem(key, 'conch_operator_session_token');
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    const row = rowOf(region, 'builder');
    await choose(row, 'builder', 'Make a hook that posts as this agent…');
    await waitFor(() => {
      expect(within(within(row).getByLabelText('Channel')).getAllByRole('option').map((o) => o.textContent)).toEqual(['Choose a channel', 'channel-a']);
    });
    expect(calls.some((c) => c.path === '/v1/directory/channels')).toBe(false);
  });
});

describe('the row’s status line', () => {
  it('is drawn only for a row with actions or a line', async () => {
    serve(owner);
    const region = await open();
    expect(rowOf(region, 'owner').querySelector('[role="status"]')).toBeNull();
    expect(rowOf(region, 'member-1').querySelector('[role="status"]')).not.toBeNull();
  });
});

describe('a secondary click inside an open question', () => {
  it('does not open the menu again', async () => {
    serve(owner);
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    expect(fireEvent.contextMenu(within(row).getByRole('button', { name: 'Cancel' }))).toBe(true);
    expect(within(row).queryByRole('menu')).toBeNull();
  });
});

describe('the section follows the directory frame (issue #1226)', () => {
  // The page signs in once, which sets the api's origin and token; the console is then drawn alone.
  async function signedIn() {
    window.sessionStorage.setItem(key, 'conch_owner_session_token');
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
  }
  const console = (shown: boolean, directoryChanged: number) => (
    <SettingsOpen.Provider value={shown}>
      <AdminConsole who={owner} origin={origin} channels={[]} permissionsChanged={0} directoryChanged={directoryChanged} onChannelsChanged={() => undefined} onUnauthorized={() => undefined} />
    </SettingsOpen.Provider>
  );
  const reads = (calls: readonly Call[]) => calls.filter((c) => c.path === '/v1/directory/members').length;

  it('reads again on a tick while shown, and has no Refresh button', async () => {
    let list = everyone;
    const calls = serve(owner, { members: () => list });
    await signedIn();
    const view = render(console(true, 0));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    expect(within(region).queryByRole('button', { name: 'Refresh' })).toBeNull();
    const before = reads(calls);
    list = [...everyone, person(9, 'newcomer')];
    view.rerender(console(true, 1));
    await waitFor(() => {
      expect(rowOf(region, 'newcomer')).toBeTruthy();
    });
    expect(reads(calls)).toBe(before + 1);
  });

  it('draws its own answer when the shared order calls it stale', async () => {
    serve(owner);
    await signedIn();
    // Another view's newer answer was applied first: the order refuses this one.
    const applied: number[] = [];
    const control: ManifestReadControl = {
      mayRead: () => true,
      generation: () => 0,
      stop: () => undefined,
      beginDirectory: () => ({ ticket: 1, generation: 0 }),
      acceptDirectory: (request) => {
        applied.push(request.ticket);
        return false;
      },
    };
    render(<ManifestReads.Provider value={control}>{console(true, 0)}</ManifestReads.Provider>);
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    expect(applied.length).toBeGreaterThan(0);
  });

  it('records a manifest 404 for the session even when the card has gone before it answers', async () => {
    let answer: (response: Response) => void = () => undefined;
    serve(owner, { routes: { 'GET /v1/principals/4/manifest': () => new Promise<Response>((resolve) => { answer = resolve; }) } });
    await signedIn();
    const stopped: [number, number][] = [];
    const control: ManifestReadControl = {
      mayRead: () => true,
      generation: () => 7,
      stop: (id, sent) => {
        stopped.push([id, sent]);
      },
      beginDirectory: () => ({ ticket: 1, generation: 7 }),
      acceptDirectory: () => true,
    };
    const agent: ServerMemberV1 = { id: 4, kind: 'agent', name: 'builder', created_at: at };
    const view = render(
      <ManifestReads.Provider value={control}>
        <AIAdminCard who={owner} person={agent} onChanged={() => undefined} onUnauthorized={() => undefined} />
      </ManifestReads.Provider>,
    );
    await settled();
    view.unmount();
    await act(async () => {
      answer(json({}, 404));
      await Promise.resolve();
    });
    await settled();
    expect(stopped).toEqual([[4, 7]]);
  });

  it('sends nothing while hidden', async () => {
    const calls = serve(owner);
    await signedIn();
    await settled();
    const seen = calls.length;
    const view = render(console(false, 0));
    await settled();
    view.rerender(console(false, 1));
    view.rerender(console(false, 2));
    await settled();
    expect(reads(calls.slice(seen))).toBe(0);
  });

  it('keeps an open question and its focus through the re-read', async () => {
    const calls = serve(owner);
    await signedIn();
    const view = render(console(true, 0));
    const region = await screen.findByRole('region', { name: 'Members' });
    await within(region).findByRole('list', { name: 'People' });
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Remove from server…');
    const yes = within(row).getByRole('button', { name: 'Yes, remove' });
    yes.focus();
    const before = reads(calls);
    view.rerender(console(true, 1));
    await waitFor(() => {
      expect(reads(calls)).toBe(before + 1);
    });
    await settled();
    expect(within(rowOf(region, 'member-1')).getByRole('button', { name: 'Yes, remove' })).toBe(yes);
    expect(document.activeElement).toBe(yes);
  });
});

// What a disabled or demoted person issued to others (issue #1464): listed under
// them, and the owner's one Revoke all.
describe('what a person issued to others', () => {
  const stamp = '2026-10-23T12:00:00Z';
  const issuedList = [
    { kind: 'credential', id: 41, principal_id: 3, issued_by: 2, issued_at: stamp },
    { kind: 'credential', id: 42, principal_id: 9, issued_by: 2, issued_at: stamp },
    { kind: 'hook', id: 7, principal_id: 3, issued_by: 2, issued_at: stamp },
  ];
  const roleAnswer = (more: Record<string, unknown> = {}) => ({
    principal: { id: 2, kind: 'human', name: 'operator-1', role: 'member', created_at: at, live_credentials: 0 },
    manages: [],
    invites_closed: 0,
    credentials_revoked: 0,
    hooks_revoked: 0,
    live_credentials: 0,
    hooks_bound: 0,
    ...more,
  });
  const disableOperator = async (region: HTMLElement) => {
    const row = rowOf(region, 'operator-1');
    await choose(row, 'operator-1', 'Disable sign-in…');
    fireEvent.click(within(row).getByRole('button', { name: 'Yes, disable' }));
    return row;
  };

  it('lists them under the person after a disable, by the names the page knows', async () => {
    serve(owner, { routes: { 'POST /v1/principals/2/disable': () => json({ issued_to_others: issuedList }) } });
    const region = await open();
    await disableOperator(region);
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    expect(within(list).getByText(/credential #41 for member-1, issued by operator-1/i)).toBeTruthy();
    expect(within(list).getByText(/credential #42 for person #9, issued by operator-1/i)).toBeTruthy();
    expect(within(list).getByText(/hook #7 for member-1/i)).toBeTruthy();
    expect(within(list).getByRole('button', { name: 'Revoke all (3)' })).toBeTruthy();
  });

  it('keeps the list and Revoke all when the directory drops the disabled person', async () => {
    let disabled = false;
    const calls = serve(owner, {
      members: () => (disabled ? everyone.filter((p) => p.id !== 2) : everyone),
      routes: {
        'POST /v1/principals/2/disable': () => {
          disabled = true;
          return json({ issued_to_others: issuedList });
        },
        'POST /v1/principals/2/issued/revoke-all': () => json({ credentials_revoked: 2, hooks_revoked: 1 }),
      },
    });
    const region = await open();
    await disableOperator(region);
    await waitFor(() => {
      expect(Array.from(region.querySelectorAll('.community-name')).map((e) => e.textContent)).not.toContain('operator-1');
    });
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    expect(within(list).getByText(/credential #41 for member-1, issued by operator-1/i)).toBeTruthy();
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke all (3)' }));
    fireEvent.click(within(list).getByRole('button', { name: 'Yes, revoke all' }));
    expect(await within(list).findByText('Revoked 2 credentials and 1 hooks.')).toBeTruthy();
    expect(sent(calls, 'POST', /issued\/revoke-all$/).length).toBe(1);
    expect(list.querySelectorAll('li').length).toBe(0);
  });

  it('keeps the result when the directory drops the person before the answer lands', async () => {
    let disabled = false;
    let answer: (r: Response) => void = () => undefined;
    serve(owner, {
      members: () => (disabled ? everyone.filter((p) => p.id !== 2) : everyone),
      routes: {
        'POST /v1/principals/2/disable': () => {
          disabled = true;
          return new Promise<Response>((resolve) => {
            answer = resolve;
          });
        },
      },
    });
    const region = await open();
    await disableOperator(region);
    await waitFor(() => {
      expect(answer).not.toBe(undefined);
      expect(disabled).toBe(true);
    });
    await directoryFrame();
    await waitFor(() => {
      expect(Array.from(region.querySelectorAll('.community-name')).map((e) => e.textContent)).not.toContain('operator-1');
    });
    answer(json({ issued_to_others: issuedList }));
    expect(await within(region).findByRole('region', { name: 'Issued to others by operators' })).toBeTruthy();
  });

  it('takes the list away, with its names, when the viewer loses manage_members', async () => {
    let viewer: WhoAmIResponseV1 = owner;
    serve(() => viewer, { routes: { 'POST /v1/principals/2/disable': () => json({ issued_to_others: issuedList }) } });
    const region = await open();
    await disableOperator(region);
    await within(region).findByRole('region', { name: 'Issued to others by operators' });
    viewer = { ...owner, owner: false, permissions: operatorRights.filter((p) => p !== 'manage_members' && p !== 'act_as_members') };
    await tick();
    await waitFor(() => {
      expect(document.querySelector('.issued-list')).toBeNull();
    });
    expect(document.body.textContent).not.toContain('issued by operator-1');
    // Given back, the list is still gone: it was cleared, not only hidden.
    viewer = owner;
    await tick();
    await within(region).findByRole('list', { name: 'People' });
    await settled();
    expect(document.querySelector('.issued-list')).toBeNull();
  });

  // An answer to a request sent before a change of standing, person or server
  // does not refill the list (it is dropped, not held).
  it.each([
    ['standing lost and given back', { ...owner, owner: false, permissions: operatorRights.filter((p) => p !== 'manage_members') }, origin, true],
    ['another principal', { ...operator, id: 7, name: 'someone-else' }, origin, false],
    ['another server', owner, 'http://127.0.0.1:9090', false],
  ])('drops a late answer after %s', async (_label, mid, midOrigin, back) => {
    let answer: (r: Response) => void = () => undefined;
    let asked = false;
    serve(owner, {
      routes: {
        'POST /v1/principals/2/disable': () =>
          new Promise<Response>((resolve) => {
            asked = true;
            answer = resolve;
          }),
      },
    });
    window.sessionStorage.setItem(key, 'conch_owner_session_token');
    const props = { channelIds: '1', onUnauthorized: () => undefined };
    const shown = render(<CommunityMembers viewer={owner.id} who={owner} origin={origin} {...props} />);
    const region = await screen.findByRole('region', { name: 'Community members' });
    fireEvent.click(within(region).getByRole('button', { name: 'Community members' }));
    await within(region).findByRole('list', { name: 'People' });
    await disableOperator(region);
    await waitFor(() => {
      expect(asked).toBe(true);
    });
    shown.rerender(<CommunityMembers viewer={mid.id} who={mid} origin={midOrigin} {...props} />);
    if (back) shown.rerender(<CommunityMembers viewer={owner.id} who={owner} origin={origin} {...props} />);
    answer(json({ issued_to_others: issuedList }));
    await settled();
    expect(document.querySelector('.issued-list')).toBeNull();
    expect(document.body.textContent).not.toContain('issued by operator-1');
  });

  // The App ignores a whoami for another principal (auth.ts, 'refreshed'), so
  // this identity change is made on the list itself, the way a switch of person
  // or server reaches it.
  it.each([
    ['another principal who also holds manage_members', { ...operator, id: 7, name: 'someone-else' }, origin],
    ['the same principal on another server', owner, 'http://127.0.0.1:9090'],
  ])('takes every list away when the viewer becomes %s', async (_label, next, nextOrigin) => {
    serve(owner, { routes: { 'POST /v1/principals/2/disable': () => json({ issued_to_others: issuedList }) } });
    window.sessionStorage.setItem(key, 'conch_owner_session_token');
    const props = { channelIds: '1', onUnauthorized: () => undefined };
    const shown = render(<CommunityMembers viewer={owner.id} who={owner} origin={origin} {...props} />);
    const region = await screen.findByRole('region', { name: 'Community members' });
    fireEvent.click(within(region).getByRole('button', { name: 'Community members' }));
    await within(region).findByRole('list', { name: 'People' });
    await disableOperator(region);
    await within(region).findByRole('region', { name: 'Issued to others by operators' });
    shown.rerender(<CommunityMembers viewer={next.id} who={next} origin={nextOrigin} {...props} />);
    await waitFor(() => {
      expect(document.querySelector('.issued-list')).toBeNull();
    });
    expect(document.body.textContent).not.toContain('issued by operator-1');
  });

  it('lists them after a demotion too', async () => {
    serve(owner, { routes: { 'PUT /v1/principals/2/role': () => json(roleAnswer({ issued_to_others: issuedList })) } });
    const region = await open();
    const row = rowOf(region, 'operator-1');
    await choose(row, 'operator-1', 'Change role…');
    fireEvent.click(within(row).getByRole('radio', { name: 'Member' }));
    fireEvent.click(within(row).getByRole('button', { name: 'Make a member' }));
    expect(await within(region).findByRole('region', { name: 'Issued to others by operators' })).toBeTruthy();
  });

  it.each([
    ['an empty list', () => json({ issued_to_others: [] })],
    ['no list', () => json({})],
    ['a 204 from an older server', noContent],
  ])('shows today’s line and no list for %s', async (_label, answer) => {
    serve(owner, { routes: { 'POST /v1/principals/2/disable': answer } });
    const region = await open();
    await disableOperator(region);
    expect(await within(region).findByText('operator-1 is disabled and signed out.')).toBeTruthy();
    expect(region.querySelector('.issued-list')).toBeNull();
  });

  it('offers no Revoke all to an operator, who may still revoke one', async () => {
    const calls = serve(operator, {
      routes: {
        'POST /v1/principals/3/disable': () => json({ issued_to_others: [issuedList[0]] }),
        'DELETE /v1/credentials/41': noContent,
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Disable sign-in…');
    fireEvent.click(within(row).getByRole('button', { name: 'Yes, disable' }));
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    expect(within(list).queryByRole('button', { name: /Revoke all/ })).toBeNull();
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke credential #41' }));
    await waitFor(() => {
      expect(sent(calls, 'DELETE', /credentials\/41$/).length).toBe(1);
    });
    expect(await within(list).findByText('Revoked credential #41.')).toBeTruthy();
    expect(within(list).queryByText(/credential #41 for/i)).toBeNull();
  });

  it('asks with the real scope, proves it is the owner again, reports the counts and clears the list', async () => {
    let proved = false;
    const calls = serve(owner, {
      routes: {
        'POST /v1/principals/2/disable': () => json({ issued_to_others: issuedList }),
        'POST /v1/principals/2/issued/revoke-all': () => (proved ? json({ credentials_revoked: 3, hooks_revoked: 1 }) : refusal(403, 'reauth_required')),
        'POST /v1/reauth': () => {
          proved = true;
          return json({ until: later });
        },
      },
    });
    const region = await open();
    await disableOperator(region);
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke all (3)' }));
    const question = within(list).getByRole('group', { name: 'Confirm' });
    expect(question.textContent).toContain('operator-1 issued to other people');
    expect(question.textContent).toContain('2 credentials and 1 hook');
    expect(question.textContent).toContain(
      'This also ends what other people made while using a credential operator-1 gave them, including credentials and hooks of agents. Sign-ins of their own stay.',
    );
    expect(question.textContent).toContain('Open sign-in links and invites that operator-1, or somebody using such a credential, made close too; whoever already joined stays.');
    expect(sent(calls, 'POST', /issued\/revoke-all$/)).toEqual([]);
    fireEvent.click(within(question).getByRole('button', { name: 'Yes, revoke all' }));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: 'a long enough password' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    expect(await within(list).findByText('Revoked 3 credentials and 1 hooks.')).toBeTruthy();
    expect(sent(calls, 'POST', /issued\/revoke-all$/).length).toBe(2);
    expect(list.querySelectorAll('li').length).toBe(0);
    expect(within(list).queryByRole('button', { name: /Revoke all/ })).toBeNull();
  });

  it('keeps the list and says why when the server refuses Revoke all', async () => {
    serve(owner, {
      routes: {
        'POST /v1/principals/2/disable': () => json({ issued_to_others: issuedList }),
        'POST /v1/principals/2/issued/revoke-all': () => refusal(403, 'forbidden'),
      },
    });
    const region = await open();
    await disableOperator(region);
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke all (3)' }));
    fireEvent.click(within(list).getByRole('button', { name: 'Yes, revoke all' }));
    await waitFor(() => {
      expect(within(list).getByText(/Nothing was revoked/)).toBeTruthy();
    });
    expect(list.querySelectorAll('li').length).toBe(3);
    expect(region.textContent).not.toContain(leak);
  });
});

describe('buttons while their request runs (#3777)', () => {
  const posted = async (calls: readonly Call[], method: string, pattern: RegExp) => {
    await waitFor(() => {
      expect(sent(calls, method, pattern)).toHaveLength(1);
    });
  };

  it.each([
    { item: 'Disable sign-in…', button: 'Yes, disable', method: 'POST', route: '/v1/principals/3/disable', fill: null },
    { item: 'Turn voice off', button: 'Yes, turn voice off', method: 'PUT', route: '/v1/principals/3/voice-permission', fill: null },
    { item: 'Add to a channel…', button: 'Add to channel', method: 'POST', route: '/v1/channels/channel-p/members', fill: { label: 'Add member-1 to', value: 'channel-p' } },
    { item: 'Make a link that signs in as this person…', button: 'Make link', method: 'POST', route: '/v1/principals/3/sign-in-links', fill: null },
  ])('keeps $button focusable and sends one request for two presses', async ({ item, button, method, route, fill }) => {
    const calls = serve(owner, {
      routes: {
        [`${method} ${route}`]: () => held(),
        'PUT /v1/principals/3/voice-permission?dry_run=1': () => json(brakeDryRun(3, { voice_allowed: false })),
      },
    });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', item);
    if (fill !== null) {
      const select = within(row).getByLabelText(fill.label);
      await waitFor(() => {
        expect(within(select).getAllByRole('option').length).toBeGreaterThan(2);
      });
      fireEvent.change(select, { target: { value: fill.value } });
    }
    const found = await within(row).findByRole<HTMLButtonElement>('button', { name: button });
    await waitFor(() => {
      expect(found.disabled).toBe(false);
    });
    pressTwice(found);
    await posted(calls, method, new RegExp(`${route}$`));
  });

  it('keeps the role button focusable and sends one request for two presses', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/role': () => held() } });
    const region = await open();
    const row = rowOf(region, 'member-1');
    await choose(row, 'member-1', 'Change role…');
    fireEvent.click(within(row).getByRole('radio', { name: 'Operator' }));
    pressTwice(within(row).getByRole('button', { name: 'Make an operator' }));
    await posted(calls, 'PUT', /role$/);
  });

  it('keeps Make credential focusable and sends one request for two presses', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/principals/4/credentials': () => held() } });
    const region = await open();
    const row = rowOf(region, 'builder');
    await choose(row, 'builder', 'Make a credential that acts as this agent…');
    fireEvent.change(within(row).getByLabelText('Name for it'), { target: { value: 'ci' } });
    pressTwice(within(row).getByRole('button', { name: 'Make credential' }));
    await posted(calls, 'POST', /credentials$/);
  });
});

// Issue #3934: a write whose answer was lost may have been done. The page
// says it cannot tell, reads the list again and sends nothing again.
describe('a lost answer', () => {
  const cut = () => Promise.reject(new TypeError('cut'));
  const signOut = 'use “Sign out everywhere…” in their ⋯ menu.';
  const reads = (calls: readonly Call[]) => calls.filter((c) => c.path === '/v1/directory/members').length;

  async function says(row: HTMLElement, line: string, calls: readonly Call[], before: number) {
    expect(await within(row).findByText(line)).toBeTruthy();
    await waitFor(() => {
      expect(reads(calls)).toBeGreaterThan(before);
    });
  }

  it('for a credential says one may exist and how to revoke it', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/principals/3/credentials': cut } });
    const row = rowOf(await open(), 'member-1');
    await choose(row, 'member-1', 'Make a credential that acts as this person…');
    fireEvent.change(within(row).getByRole('textbox'), { target: { value: 'laptop' } });
    const before = reads(calls);
    fireEvent.click(within(row).getByRole('button', { name: 'Make credential' }));
    await says(row, `No answer from the server. This page cannot tell whether a credential was made. A credential that acts as member-1 may exist now, and its secret cannot be shown again. To revoke it, ${signOut}`, calls, before);
    expect(within(row).getByRole<HTMLInputElement>('textbox').value).toBe('laptop');
    expect(sent(calls, 'POST', /credentials$/)).toHaveLength(1);
  });

  it('for a sign-in link says one may exist and how to close it', async () => {
    const calls = serve(owner, { routes: { 'POST /v1/principals/3/sign-in-links': cut } });
    const row = rowOf(await open(), 'member-1');
    await choose(row, 'member-1', 'Make a link that signs in as this person…');
    const before = reads(calls);
    fireEvent.click(within(row).getByRole('button', { name: /^Make link/ }));
    await says(row, `No answer from the server. This page cannot tell whether a link was made. A link that signs in as member-1 may exist now, and it cannot be shown again. To close it, ${signOut}`, calls, before);
  });

  it('for a role says nothing about what it was left as', async () => {
    const calls = serve(owner, { routes: { 'PUT /v1/principals/3/role': cut } });
    const row = rowOf(await open(), 'member-1');
    await choose(row, 'member-1', 'Change role…');
    fireEvent.click(within(row).getByRole('radio', { name: 'Operator' }));
    const before = reads(calls);
    fireEvent.click(within(row).getByRole('button', { name: 'Make an operator' }));
    await says(row, 'No answer from the server. This page cannot tell whether the role was changed.', calls, before);
    expect(sent(calls, 'PUT', /role$/)).toHaveLength(1);
  });

  it('keeps the words of a refusal the server gave', async () => {
    serve(owner, { routes: { 'PUT /v1/principals/3/role': () => refusal(403, 'forbidden') } });
    const row = rowOf(await open(), 'member-1');
    await choose(row, 'member-1', 'Change role…');
    fireEvent.click(within(row).getByRole('radio', { name: 'Operator' }));
    fireEvent.click(within(row).getByRole('button', { name: 'Make an operator' }));
    expect(await within(row).findByText('The server does not allow you to do that. The role was not changed.')).toBeTruthy();
  });
});
