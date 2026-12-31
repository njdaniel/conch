// The console's views of temporary voice rooms (Permissions V2 B7b, issue
// #3258), against a fake conchd (fetch): the permission row and its
// disclosure, the settings screen with the limits and their dry run, the
// lobbies, what turning the feature off says first, the warning, the audit
// words, and a server that has no temporary rooms yet, which is offered no
// switch. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AdminConsole } from './AdminConsole';
import { App } from './App';
import { actionLine, knowsAction } from './admin/auditWords';
import { activityLines } from './admin/PermissionsSection';
import { notYet, roomsOpenLine, temporaryRoomsDisclosure, temporaryRoomsNotYet } from './admin/temporaryRooms';
import type { AuditEventV1 } from './schema/generated';
import type { Permission, PermissionLimitV1, PermissionsResponseV1, TemporaryRoomSettingsV1 } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';

const origin = 'http://127.0.0.1:8080';
const at = '2026-12-30T12:00:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const row = 'Start temporary voice rooms';
const everyone: Permission[] = ['use_voice', 'manage_members', 'manage_channels', 'change_server_settings', 'read_audit_log', 'create_temporary_rooms'];

const owner: WhoAmIResponseV1 = {
  id: 1,
  kind: 'human',
  name: 'owner',
  role: 'operator',
  owner: true,
  identity_class: 'operator',
  may_invite: true,
  permissions: everyone,
  permissions_revision: 1,
  auth: { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later },
};
const operatorWith = (...permissions: Permission[]): WhoAmIResponseV1 => ({ ...owner, id: 2, name: 'operator-1', owner: false, permissions });

const roomLimits: PermissionLimitV1[] = [
  { limit: 'temporary_rooms_owned_per_person', default: 1, effective: 1, ceiling: 1 },
  { limit: 'temporary_room_creations_per_hour', default: 6, effective: 6, ceiling: 6 },
  { limit: 'temporary_rooms_at_once', default: 20, effective: 20, ceiling: 20 },
  { limit: 'temporary_room_max_capacity', default: 25, effective: 25, ceiling: 25 },
];
const limits: PermissionLimitV1[] = [{ limit: 'member_link_allowance', default: 5, effective: 5, ceiling: 5 }, ...roomLimits];

function permissionsDoc(revision: number, member: readonly Permission[] = ['use_voice'], stored: PermissionLimitV1[] = limits): PermissionsResponseV1 {
  return {
    revision,
    rows: everyone.map((permission) => ({
      permission,
      member: member.includes(permission),
      operator: true,
      ...(permission === 'use_voice' || permission === 'create_temporary_rooms' ? {} : { member_fixed: true }),
    })),
    presets: [],
    profile: 'private',
    profiles: [
      { profile: 'private', member: ['use_voice'], limits: [] },
      { profile: 'workplace', member: ['use_voice', 'create_temporary_rooms'], limits: [] },
    ],
    limits: stored,
    editable: ['member', 'operator'],
    warnings: [],
    updated_at: at,
  };
}

const nobody = { count: 0, named: [], others: 0 };
const consequences = (changed: { limit: string; old?: number; new?: number }[] = []) => ({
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
  limits: changed,
});

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

interface Call {
  readonly method: string;
  // The path with its query.
  readonly path: string;
  readonly body: unknown;
}
type Route = (call: Call) => Response | Promise<Response>;

// A server with the rooms on, and two open, unless a route says otherwise.
const on: TemporaryRoomSettingsV1 = { enabled: true, grace_seconds: 60, available: true, rooms_open: 2 };
const channels = [
  { id: 4, name: 'lounge', visibility: 'public', created_at: at, joined: true, members: 3, managers: [], temporary_room_lobby: true },
  { id: 5, name: 'general', visibility: 'public', created_at: at, joined: true, members: 3, managers: [] },
  { id: 6, name: 'old-lounge', visibility: 'public', created_at: at, joined: true, members: 0, managers: [], temporary_room_lobby: true, archived_at: at },
];

function serve(who: WhoAmIResponseV1, routes: Record<string, Route> = {}): Call[] {
  const calls: Call[] = [];
  const all: Record<string, Route> = {
    'GET /v1/whoami': () => json(who),
    'GET /v1/channels': () => json({ channels: [] }),
    'GET /v1/permissions': () => json(permissionsDoc(2)),
    'GET /v1/temporary-rooms/settings': () => json(on),
    'GET /v1/directory/channels': () => json({ channels: channels.filter((c) => c.archived_at === undefined).map((c) => ({ ...c, members: undefined, managers: undefined })) }),
    'GET /v1/directory/channels?scope=all': () => json({ channels }),
    ...routes,
  };
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      const call: Call = { method: init?.method ?? 'GET', path: url.pathname + url.search, body: typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined };
      calls.push(call);
      const route = all[`${call.method} ${call.path}`] ?? all[`${call.method} ${url.pathname}`];
      return route === undefined ? json({}, 404) : route(call);
    }),
  );
  return calls;
}

// console signs in through the app, then draws the administration console on
// its own.
async function openConsole(who: WhoAmIResponseV1, phone = false) {
  window.sessionStorage.setItem('conch.web.token', 'conch_owner_session_token');
  render(<App origin={origin} />);
  await screen.findByRole('button', { name: 'Settings' });
  cleanup();
  vi.stubGlobal(
    'matchMedia',
    vi.fn(() => ({ matches: phone, addEventListener: () => undefined, removeEventListener: () => undefined })),
  );
  const props = { origin, onChannelsChanged: () => undefined, onUnauthorized: () => undefined, channels: [] as [] };
  const view = render(<AdminConsole {...props} who={who} permissionsChanged={0} directoryChanged={0} />);
  return {
    directory: (n: number) => {
      view.rerender(<AdminConsole {...props} who={who} permissionsChanged={0} directoryChanged={n} />);
    },
  };
}

const settle = () =>
  act(async () => {
    for (let hop = 0; hop < 5; hop++) await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });
const puts = (calls: readonly Call[], path: string) => calls.filter((c) => c.method === 'PUT' && c.path === path).map((c) => c.body);
const screenOf = () => screen.findByRole('region', { name: 'Temporary voice rooms' });
const settingsPath = '/v1/temporary-rooms/settings';

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
  vi.stubGlobal(
    'WebSocket',
    class {
      close() {
        // Nothing to release.
      }
    },
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function permissionRow() {
  const region = await screen.findByRole('region', { name: 'Roles and permissions' });
  const header = await within(region).findByRole('rowheader', { name: new RegExp(row) });
  return { region, header, member: within(region).getByRole<HTMLInputElement>('checkbox', { name: `${row}, Members` }), operator: within(region).getByRole<HTMLInputElement>('checkbox', { name: `${row}, Operators` }) };
}
const locked = (input: HTMLInputElement) => input.getAttribute('aria-disabled') === 'true';

describe('the permission row', () => {
  it('says the disclosure of the design, word for word, only while members have the permission or are being given it', async () => {
    expect(temporaryRoomsDisclosure).toBe('Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts.');
    serve(owner, {
      'PUT /v1/permissions?dry_run=1': (call) => {
        const changes = (call.body as { profile?: string }).profile;
        return json({ dry_run: true, document: permissionsDoc(2, changes === 'workplace' ? ['use_voice', 'create_temporary_rooms'] : ['use_voice']), consequences: consequences() });
      },
    });
    await openConsole(owner);
    const { region, header, member } = await permissionRow();
    await settle();
    expect(header.textContent).toContain('Start a temporary voice room from a lobby. Needs voice.');
    expect(header.textContent).not.toContain(temporaryRoomsDisclosure);
    // Being turned on by hand, and turned back.
    fireEvent.click(member);
    expect(header.textContent).toContain(temporaryRoomsDisclosure);
    fireEvent.click(member);
    expect(header.textContent).not.toContain(temporaryRoomsDisclosure);
    // Being turned on by a profile, once the dry run says it does.
    fireEvent.click(within(region).getByRole('button', { name: 'Use Workplace profile' }));
    await waitFor(() => {
      expect(header.textContent).toContain(temporaryRoomsDisclosure);
    });
  });

  it('says it while the member cell is on, whatever the operator cell is', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2, ['use_voice', 'create_temporary_rooms'])) });
    await openConsole(owner);
    const { header } = await permissionRow();
    expect(header.textContent).toContain(temporaryRoomsDisclosure);
    expect(header.textContent).not.toContain(temporaryRoomsNotYet);
  });
});

describe('a server that has no temporary rooms yet', () => {
  // The answer of the servers of today, one with the switch already on, and
  // one from before the route.
  const servers: readonly { readonly name: string; readonly route: Route }[] = [
    { name: 'the switch off', route: () => json({ enabled: false, grace_seconds: 60 }) },
    { name: 'the switch on', route: () => json({ enabled: true, grace_seconds: 60 }) },
    { name: 'no such route', route: () => new Response('404 page not found', { status: 404 }) },
  ];
  it.each(servers)('offers no switch that does nothing: $name', async ({ route }) => {
    const calls = serve(owner, { [`GET ${settingsPath}`]: route });
    await openConsole(owner);
    const { region, header, member, operator } = await permissionRow();
    await waitFor(() => {
      expect(header.textContent).toContain(temporaryRoomsNotYet);
    });
    // Members cannot be given it, and the reason is said on the cell.
    expect(locked(member)).toBe(true);
    expect(document.getElementById(member.getAttribute('aria-describedby') ?? '')?.textContent).toBe(temporaryRoomsNotYet);
    fireEvent.click(member);
    expect(member.checked).toBe(false);
    // The operators' cell is on by default: it can be turned off, and back.
    expect(locked(operator)).toBe(false);
    fireEvent.click(operator);
    expect(operator.checked).toBe(false);
    expect(locked(operator)).toBe(false);
    fireEvent.click(operator);
    expect(operator.checked).toBe(true);
    // The four limits limit nothing yet; the other keeps its form.
    const block = within(region).getByRole('region', { name: 'Limits' });
    expect(within(block).getAllByRole('form').map((f) => f.getAttribute('aria-label'))).toEqual(['Change Open member links per person']);
    expect(block.querySelector('[data-limit="temporary_rooms_at_once"]')?.textContent).toContain(notYet);
    // No settings screen, no lobbies, and nothing is read for them.
    expect(screen.queryByRole('region', { name: 'Temporary voice rooms' })).toBeNull();
    expect(calls.filter((c) => c.path === '/v1/directory/channels')).toHaveLength(0);
  });

  it('claims nothing while the settings cannot be read', async () => {
    serve(owner, { [`GET ${settingsPath}`]: () => json({ code: 'internal_error', message: 'no' }, 500) });
    await openConsole(owner);
    const { header, member } = await permissionRow();
    await settle();
    expect(header.textContent).not.toContain(temporaryRoomsNotYet);
    expect(locked(member)).toBe(false);
    expect(screen.queryByRole('region', { name: 'Temporary voice rooms' })).toBeNull();
  });

  it('on a phone says so once in the row, whichever column is shown', async () => {
    serve(owner, { [`GET ${settingsPath}`]: () => json({ enabled: false, grace_seconds: 60 }) });
    await openConsole(owner, true);
    fireEvent.click(await screen.findByRole('button', { name: 'Roles and permissions' }));
    const times = async (column: string) => {
      const cell = await screen.findByRole('switch', { name: `${row}, ${column}` });
      return () => (cell.closest('li')?.textContent ?? '').split(temporaryRoomsNotYet).length - 1;
    };
    const members = await times('Members');
    await waitFor(() => {
      expect(members()).toBe(1);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Operators' }));
    expect((await times('Operators'))()).toBe(1);
  });

  it('has no such section in the phone’s list', async () => {
    serve(owner, { [`GET ${settingsPath}`]: () => json({ enabled: false, grace_seconds: 60 }) });
    await openConsole(owner, true);
    await settle();
    expect(screen.getByRole('button', { name: 'Channels' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Temporary voice rooms' })).toBeNull();
  });
});

describe('the settings screen', () => {
  it('is for a holder of change_server_settings alone', async () => {
    const calls = serve(operatorWith('use_voice', 'manage_members', 'manage_channels', 'create_temporary_rooms'), {
      [`GET ${settingsPath}`]: () => json({ enabled: true, grace_seconds: 60, available: true }),
    });
    await openConsole(operatorWith('use_voice', 'manage_members', 'manage_channels', 'create_temporary_rooms'));
    await permissionRow();
    await settle();
    expect(calls.some((c) => c.path === settingsPath)).toBe(true);
    expect(screen.queryByRole('region', { name: 'Temporary voice rooms' })).toBeNull();
    expect(document.body.textContent).not.toMatch(/temporary rooms? (is|are) open/);
    expect(calls.some((c) => c.path.startsWith('/v1/audit/permissions'))).toBe(false);
  });

  it('says what rooms are, the disclosure, and how many are open, and follows the server', async () => {
    let open = 2;
    serve(owner, { [`GET ${settingsPath}`]: () => json({ ...on, rooms_open: open }) });
    const { directory } = await openConsole(owner);
    const region = await screenOf();
    expect(region.textContent).toContain('someone in this community starts from a lobby');
    expect(region.textContent).toContain(temporaryRoomsDisclosure);
    expect(within(region).getByRole('list', { name: 'Warnings about temporary voice rooms' }).textContent).toBe('2 temporary rooms are open.');
    open = 1;
    directory(1);
    expect(await within(region).findByText('1 temporary room is open.')).toBeDefined();
    open = 0;
    directory(2);
    await waitFor(() => {
      expect(within(region).queryByRole('list', { name: 'Warnings about temporary voice rooms' })).toBeNull();
    });
  });

  it('turns the feature on and changes the grace period, sending only what changed', async () => {
    const calls = serve(owner, {
      [`GET ${settingsPath}`]: () => json({ enabled: false, grace_seconds: 60, available: true, rooms_open: 0 }),
      [`PUT ${settingsPath}`]: (call) => json({ grace_seconds: 60, ...(call.body as object), enabled: true, available: true, rooms_open: 0 }),
    });
    await openConsole(owner);
    const region = await screenOf();
    const box = within(region).getByRole<HTMLInputElement>('checkbox', { name: 'Temporary voice rooms are on in this community' });
    const save = within(region).getByRole('button', { name: 'Save settings' });
    fireEvent.click(save);
    expect(within(region).getByText('Nothing has changed.')).toBeDefined();
    fireEvent.click(box);
    fireEvent.click(save);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    const grace = within(region).getByLabelText<HTMLInputElement>('Seconds an empty room stays open');
    for (const bad of ['', '0', '601', '1.5']) {
      fireEvent.change(grace, { target: { value: bad } });
      fireEvent.click(save);
      expect(within(region).getByRole('alert').textContent).toBe('Enter a whole number from 1 to 600.');
    }
    fireEvent.change(grace, { target: { value: '120' } });
    fireEvent.click(save);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(puts(calls, settingsPath)).toEqual([{ enabled: true }, { grace_seconds: 120 }]);
    expect(grace.value).toBe('120');
  });

  it('says first that turning it off closes every room, with the number read at that moment', async () => {
    let settings: TemporaryRoomSettingsV1 = on;
    const calls = serve(owner, {
      [`GET ${settingsPath}`]: () => json(settings),
      [`PUT ${settingsPath}`]: () => json((settings = { ...on, enabled: false, rooms_open: 0 })),
    });
    await openConsole(owner);
    const region = await screenOf();
    const box = within(region).getByRole<HTMLInputElement>('checkbox', { name: 'Temporary voice rooms are on in this community' });
    const save = within(region).getByRole('button', { name: 'Save settings' });
    fireEvent.click(box);
    // Three more were started since the page read the settings.
    settings = { ...on, rooms_open: 5 };
    fireEvent.click(save);
    const question = await within(region).findByRole('group', { name: 'Confirm turning temporary voice rooms off' });
    expect(question.textContent).toContain('Turning temporary voice rooms off closes every open room at once and takes everyone in them out of voice. 5 temporary rooms are open.');
    await waitFor(() => {
      expect(document.activeElement).toBe(question);
    });
    expect(puts(calls, settingsPath)).toEqual([]);
    // Cancel sends nothing and gives focus back.
    fireEvent.click(within(question).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(save);
    });
    expect(puts(calls, settingsPath)).toEqual([]);
    fireEvent.click(save);
    fireEvent.click(await within(region).findByRole('button', { name: 'Turn off and close every room' }));
    expect(await within(region).findByText('Temporary voice rooms are off, and every room is closed.')).toBeDefined();
    expect(puts(calls, settingsPath)).toEqual([{ enabled: false }]);
    expect(box.checked).toBe(false);
  });

  it('asks before turning it off when no room is open, and when the number cannot be read', async () => {
    let answer: Route = () => json({ ...on, rooms_open: 0 });
    serve(owner, { [`GET ${settingsPath}`]: (call) => answer(call), [`PUT ${settingsPath}`]: () => json({ code: 'permission_denied', message: 'no', permission: 'change_server_settings' }, 403) });
    await openConsole(owner);
    const region = await screenOf();
    fireEvent.click(within(region).getByRole('checkbox', { name: 'Temporary voice rooms are on in this community' }));
    fireEvent.click(within(region).getByRole('button', { name: 'Save settings' }));
    const question = await within(region).findByRole('group', { name: 'Confirm turning temporary voice rooms off' });
    expect(question.textContent).toContain('None is open now.');
    fireEvent.click(within(question).getByRole('button', { name: 'Cancel' }));
    answer = () => json({ code: 'internal_error', message: 'no' }, 500);
    fireEvent.click(within(region).getByRole('button', { name: 'Save settings' }));
    expect((await within(region).findByRole('group', { name: 'Confirm turning temporary voice rooms off' })).textContent).toContain('How many are open now could not be read.');
    // A refusal is said, and what was chosen stays chosen.
    fireEvent.click(within(region).getByRole('button', { name: 'Turn off and close every room' }));
    expect(await within(region).findByText('You need the permission to change server settings for that. Nothing was changed.')).toBeDefined();
    expect(within(region).getByRole<HTMLInputElement>('checkbox', { name: 'Temporary voice rooms are on in this community' }).checked).toBe(false);
  });

  it('changes a room limit through the dry run, and saves the very change it showed', async () => {
    let doc = permissionsDoc(7);
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(doc),
      'PUT /v1/permissions?dry_run=1': () => json({ dry_run: true, document: doc, consequences: consequences([{ limit: 'temporary_rooms_at_once', old: 20, new: 5 }]) }),
      'PUT /v1/permissions': () => json((doc = permissionsDoc(8, ['use_voice'], limits.map((l) => (l.limit === 'temporary_rooms_at_once' ? { ...l, value: 5, effective: 5 } : l))))),
    });
    await openConsole(owner);
    const region = await screenOf();
    const block = await within(region).findByRole('region', { name: 'Limits for temporary voice rooms' });
    // The four, and no other limit.
    expect([...block.querySelectorAll('[data-limit]')].map((l) => l.getAttribute('data-limit'))).toEqual(roomLimits.map((l) => l.limit));
    const save = within(region).getByRole<HTMLButtonElement>('button', { name: 'Save limits' });
    expect(save.disabled).toBe(true);
    const name = 'Temporary rooms in this community at once';
    fireEvent.change(within(within(block).getByRole('form', { name: `Change ${name}` })).getByLabelText('New value'), { target: { value: '5' } });
    fireEvent.click(within(block).getByRole('button', { name: `Set ${name}` }));
    expect((await within(region).findByText(`${name}: from 20 to 5.`)).closest('section')?.getAttribute('aria-label')).toBe('What these limits change');
    expect(puts(calls, '/v1/permissions')).toEqual([]);
    fireEvent.click(save);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    const change = { revision: 7, limits: [{ limit: 'temporary_rooms_at_once', value: 5 }] };
    expect(puts(calls, '/v1/permissions?dry_run=1')).toEqual([change]);
    expect(puts(calls, '/v1/permissions')).toEqual([change]);
    expect(block.querySelector('[data-limit="temporary_rooms_at_once"]')?.textContent).toContain('set on this server, 5');
  });

  it('says a limit the dry run refuses, and saves nothing', async () => {
    const calls = serve(owner, { 'PUT /v1/permissions?dry_run=1': () => json({ code: 'limit_above_ceiling', message: 'no' }, 409) });
    await openConsole(owner);
    const region = await screenOf();
    const form = await within(region).findByRole('form', { name: 'Change Largest capacity of a temporary room' });
    fireEvent.change(within(form).getByLabelText('New value'), { target: { value: '99' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Set Largest capacity of a temporary room' }));
    expect(await within(region).findByText('That is more than this host allows. Nothing was saved.')).toBeDefined();
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save limits' }).disabled).toBe(true);
    expect(puts(calls, '/v1/permissions')).toEqual([]);
  });

  it('lists the lobbies, and opens a lobby’s row in Channels and the permission’s row', async () => {
    serve(owner);
    await openConsole(owner);
    const region = await screenOf();
    const lobbies = await within(region).findByRole('list', { name: 'Lobbies in this community' });
    expect(within(lobbies).getAllByRole('listitem').map((l) => l.querySelector('strong')?.textContent)).toEqual(['lounge']);
    fireEvent.click(within(lobbies).getByRole('button', { name: 'Channel settings for lounge' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for lounge' }));
    });
    fireEvent.click(within(region).getByRole('button', { name: 'Change who can start rooms' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('checkbox', { name: `${row}, Members` }));
    });
  });

  it('on a phone opens as a page, and a lobby’s row opens in Channels once', async () => {
    serve(owner);
    await openConsole(owner, true);
    fireEvent.click(await screen.findByRole('button', { name: 'Temporary voice rooms' }));
    expect(screen.getByRole('heading', { name: 'Temporary voice rooms' })).toBe(document.activeElement);
    fireEvent.click(await screen.findByRole('button', { name: 'Channel settings for lounge' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for lounge' }));
    });
    // Channels opened from the list later starts at its heading.
    fireEvent.click(screen.getByRole('button', { name: 'Back to administration' }));
    fireEvent.click(screen.getByRole('button', { name: 'Channels' }));
    await screen.findByRole('button', { name: 'Actions for lounge' });
    await settle();
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Channels' }));
  });

  it('without manage_channels names the public lobbies and offers no way to settings it cannot open', async () => {
    const who = operatorWith('use_voice', 'change_server_settings');
    const calls = serve(who);
    await openConsole(who);
    const region = await screenOf();
    const lobbies = await within(region).findByRole('list', { name: 'Lobbies in this community' });
    expect(lobbies.textContent).toBe('lounge');
    expect(within(region).queryByRole('button', { name: /Channel settings/ })).toBeNull();
    expect(calls.some((c) => c.path === '/v1/directory/channels?scope=all')).toBe(false);
  });

  it('says how a lobby is marked when there is none', async () => {
    serve(owner, { 'GET /v1/directory/channels?scope=all': () => json({ channels: channels.filter((c) => c.name === 'general') }) });
    await openConsole(owner);
    const region = await screenOf();
    expect(await within(region).findByText(/No channel is a lobby yet\./)).toBeDefined();
    expect(region.textContent).toContain('conch admin channel settings <channel> --lobby on');
  });
});

describe('the warning on the permissions page', () => {
  it('says how many rooms are open, only above none', () => {
    const base = { member_channels_created_7d: 0 };
    expect(activityLines({ ...base, temporary_rooms_open: 3 })).toEqual(['3 temporary rooms are open.']);
    expect(activityLines({ member_channels_created_7d: 1, temporary_rooms_open: 1 })).toEqual(['Members created 1 channel this week.', '1 temporary room is open.']);
    expect(activityLines({ ...base, temporary_rooms_open: 0 })).toEqual([]);
    expect(activityLines(base)).toEqual([]);
    expect(roomsOpenLine(2)).toBe('2 temporary rooms are open.');
  });

  it('comes from the permission audit view', async () => {
    serve(owner, { 'GET /v1/audit/permissions': () => json({ category: 'permissions', events: [], activity: { member_channels_created_7d: 0, temporary_rooms_open: 3 } }) });
    await openConsole(owner);
    const { region } = await permissionRow();
    expect((await within(region).findByRole('list', { name: 'Warnings about these permissions' })).textContent).toBe('3 temporary rooms are open.');
  });
});

describe('the history’s words', () => {
  // Every temporary_room_ action pkg/schema has a fixture for: an action
  // added there without words here fails by name.
  const fixtures = import.meta.glob<AuditEventV1>('../../pkg/schema/testdata/audit-event-v1-temporary-room-*.json', { eager: true, import: 'default' });
  const actions = Object.values(fixtures).map((f) => f.action);

  it('has some for each temporary-room action', () => {
    expect(actions.length).toBeGreaterThanOrEqual(7);
    expect(actions.filter((a) => !knowsAction(a))).toEqual([]);
    expect(new Set(actions.map(actionLine)).size).toBe(actions.length);
  });
});
