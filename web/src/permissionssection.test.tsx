// The console's Roles and permissions section (ADR-014 design §10.2, §10.3,
// issue #1019), against a fake conchd (fetch) and a fake WebSocket: the matrix
// in server order with its locked cells and their reasons, the preset cards,
// the patch a save sends, the stale and conflict answers, the confirmation for
// Act as members, the list of what operators issued to others, the live
// re-read with an unsaved edit, and the phone layout. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { AdminConsole } from './AdminConsole';
import { SettingsOpen } from './joiningSettings';
import { actAsMembersNotEnded, actAsMembersPrivate, actAsMembersSentence, auditSentence, LimitsList, managersBlock, movedCells, ownersLine, PermissionMatrix, PermissionsSection, ProfileLabel } from './admin/PermissionsSection';
import type { IssuedByOperatorV1, KnownPermission, Permission, PermissionLimitV1, PermissionsResponseV1 } from './schema/permission';
import { PreviewEntry } from './preview/entry';
import type { WhoAmIResponseV1 } from './schema/principal';
import { held, pressTwice } from './pressTwice.testing';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-10-23T12:00:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const ownerToken = 'conch_owner_session_token';
const operatorToken = 'conch_operator_session_token';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const password = 'the owner passphrase here';

const catalog: KnownPermission[] = [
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
  'use_camera',
  'create_temporary_rooms',
];
const memberRights: Permission[] = catalog.slice(0, 6);
const operatorRights: Permission[] = catalog.slice(0, 9);
// Rows 7 to 11 are operator-only, so their member cell is fixed; row 12
// (use_camera, ADR-015) and row 13 (create_temporary_rooms, #3230) are
// configurable in both columns.
const memberFixed = (permission: Permission, i: number) => i >= 6 && permission !== 'use_camera' && permission !== 'create_temporary_rooms';
const personalRights: Permission[] = ['use_voice', 'share_screen'];
const auth = { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later } as const;

const owner: WhoAmIResponseV1 = {
  id: 1,
  kind: 'human',
  name: 'owner',
  role: 'operator',
  owner: true,
  identity_class: 'operator',
  may_invite: true,
  permissions: catalog,
  permissions_revision: 1,
  auth,
};
const operator: WhoAmIResponseV1 = { ...owner, id: 2, name: 'operator-1', owner: false, permissions: operatorRights };
const settingsOperator: WhoAmIResponseV1 = { ...operator, permissions: [...operatorRights, 'change_server_settings'] };

function permissionsDoc(
  revision: number,
  opts: { member?: readonly Permission[]; operator?: readonly Permission[]; editable?: PermissionsResponseV1['editable']; warnings?: PermissionsResponseV1['warnings']; presets?: PermissionsResponseV1['presets'] } = {},
): PermissionsResponseV1 {
  const member = opts.member ?? memberRights;
  const op = opts.operator ?? operatorRights;
  const matches = (preset: readonly Permission[]) => preset.length === member.length && preset.every((p) => member.includes(p));
  const presets = opts.presets ?? [
    { preset: 'personal' as const, member: personalRights },
    { preset: 'group' as const, member: memberRights },
  ];
  const current = presets.find((p) => matches(p.member));
  return {
    revision,
    rows: catalog.map((permission, i) => ({
      permission,
      member: member.includes(permission),
      operator: op.includes(permission),
      ...(memberFixed(permission, i) ? { member_fixed: true } : {}),
      ...(permission === 'see_member_directory' ? { operator_fixed: true } : {}),
    })),
    ...(current === undefined ? {} : { preset: current.preset }),
    presets,
    editable: opts.editable ?? ['member', 'operator'],
    warnings: opts.warnings ?? [],
    updated_at: at,
  };
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const refusal = (status: number, code: string, message = 'refused', more: Record<string, unknown> = {}) => json({ code, message, ...more }, status);

interface Call {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
  // A dry run (?dry_run=1, Permissions V2 B7a): routed to the key with the
  // query when there is one, else answered as changing nobody (noConsequences).
  readonly dry: boolean;
}

// A dry run's consequences when nobody loses anything.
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
const dryAnswer = (document: PermissionsResponseV1, consequences: Record<string, unknown> = {}) => json({ dry_run: true, document, consequences: { ...noConsequences, ...consequences } });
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

function serve(who: WhoAmIResponseV1 | (() => WhoAmIResponseV1), routes: Record<string, Route> = {}): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const url = new URL(raw, origin);
      const path = url.pathname;
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      const dry = url.searchParams.get('dry_run') === '1';
      const call = { method, path, body, dry };
      calls.push(call);
      if (dry) {
        const dryRoute = routes[`${method} ${path}?dry_run=1`];
        if (dryRoute !== undefined) return dryRoute(call);
        if (method === 'PUT' && path === '/v1/permissions') {
          const get = routes['GET /v1/permissions'];
          const now = get === undefined ? null : ((await (await get(call)).json()) as PermissionsResponseV1);
          return now === null ? json({}, 404) : dryAnswer(now);
        }
      }
      const route = routes[`${method} ${path}`];
      if (route !== undefined) return route(call);
      if (path === '/v1/whoami') return json(typeof who === 'function' ? who() : who);
      if (path === '/v1/channels') return json({ channels: [{ id: 1, name: 'channel-a', created_at: at }] });
      if (path === '/v1/ws-tickets') return json({ ticket: ticketValue, expires_at: at }, 201);
      if (path === '/v1/join/settings' && method === 'GET') {
        return json({
          settings: { open_joining: 'off', guests_enabled: false, joining_paused: false, join_voice: true, max_guests: 10, max_guests_per_address: 3, guest_idle_seconds: 3600, guest_absolute_seconds: 86400, open_channels: ['channel-a'], open_signup: false, member_link_default_expiry_seconds: 604800 },
          server_name: 'conch.example',
          live_guests: 0,
          warnings: [],
        });
      }
      if (path === '/v1/invites/settings' && method === 'GET') return json({ paused: false });
      // A server that has temporary rooms; temporaryrooms.test.tsx has the one that has none yet.
      if (path === '/v1/temporary-rooms/settings' && method === 'GET') return json({ enabled: false, grace_seconds: 60, available: true });
      if (path === '/v2/invites' && method === 'GET') return json({ invites: [] });
      if (path === '/v1/guests' && method === 'GET') return json({ guests: [] });
      if (path === '/v1/sessions' && method === 'POST') {
        return json({ schema: 'conch.session.v1', id: 100, principal_id: 3, kind: 'human', name: 'member-1', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201);
      }
      if (path === '/v1/read-state') return json({ read_state: [] });
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[2] === 'members') return json({ members: [] });
      if (m?.[2] === 'nets') return json({ nets: [] });
      if (m?.[2] === 'messages') return json({ messages: [] });
      return json({}, 404);
    }),
  );
  return calls;
}

// open signs in, opens Settings and waits for the matrix.
async function open(token: string): Promise<HTMLElement> {
  window.sessionStorage.setItem(key, token);
  window.location.hash = '#/c/channel-a';
  render(<App origin={origin} />);
  fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
  const region = await screen.findByRole('region', { name: 'Roles and permissions' });
  await within(region).findByRole('table');
  return region;
}

function cell(region: HTMLElement, permission: string, role: 'member' | 'operator'): HTMLInputElement {
  const found = region.querySelector<HTMLInputElement>(`[data-cell="${permission}:${role}"]`);
  if (found === null) throw new Error(`no cell ${permission}:${role}`);
  return found;
}

const locked = (input: HTMLInputElement) => input.getAttribute('aria-disabled') === 'true';
const puts = (calls: readonly Call[]) => calls.filter((c) => c.method === 'PUT' && c.path === '/v1/permissions' && !c.dry);
const dryRuns = (calls: readonly Call[]) => calls.filter((c) => c.method === 'PUT' && c.path === '/v1/permissions' && c.dry);

// save waits for the dry run of the change on the page, then presses Save.
async function save(region: HTMLElement): Promise<void> {
  const button = within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' });
  await waitFor(() => {
    expect(button.disabled).toBe(false);
  });
  fireEvent.click(button);
}

// events opens the sockets and returns the events one.
async function events(): Promise<FakeSocket> {
  await waitFor(() => {
    expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
  });
  for (const s of FakeSocket.all) s.open();
  const found = FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'));
  if (found === undefined) throw new Error('no events socket');
  return found;
}

const changed = { schema: 'conch.permissions_changed.v1' };

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
  FakeSocket.all = [];
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the matrix', () => {
  it('shows every action in the server’s order, in plain words, under Members, Operators and Agents, with the owners as one line', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    const body = within(region).getAllByRole('rowgroup')[1];
    if (body === undefined) throw new Error('no body');
    const names = within(body).getAllByRole('rowheader').map((h) => h.querySelector('strong')?.textContent);
    expect(names).toEqual([
      'Create public channels',
      'Create private channels',
      'Bring new people in',
      'See the member directory',
      'Use voice',
      'Share a screen',
      'Manage members',
      'Act as members',
      'Manage channels',
      'Change server settings',
      'Read the audit log',
      'Use a camera',
      'Start temporary voice rooms',
    ]);
    expect(within(region).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Action', 'Members', 'Operators', 'Agents']);
    // The sentences the design fixes.
    expect(region.textContent).toContain(actAsMembersSentence);
    expect(region.textContent).toContain(actAsMembersPrivate);
    expect(region.textContent).toContain(actAsMembersNotEnded);
    expect(region.textContent).toContain(auditSentence);
    expect(region.textContent).toContain(ownersLine);
    expect(region.textContent).toContain(managersBlock);
    expect(region.querySelector('tfoot')?.textContent).toBe(ownersLine);
    // Agents hold no cell (ADR-014 decision 1): the column has no checkbox.
    for (const p of catalog) expect(within(region).queryByRole('checkbox', { name: `${info(p)}, Owners` })).toBeNull();
    expect(region.querySelectorAll('td.agents input')).toHaveLength(0);
  });

  it('locks the fixed cells and explains them on keyboard focus, not only on hover', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    const memberFixed = cell(region, 'manage_members', 'member');
    const operatorFixed = cell(region, 'see_member_directory', 'operator');
    for (const [input, reason] of [
      [memberFixed, 'Fixed: members cannot hold this permission.'],
      [operatorFixed, 'Fixed: operators always hold this permission.'],
    ] as const) {
      expect(locked(input)).toBe(true);
      // Not `disabled`: it can be reached with the keyboard.
      expect(input.disabled).toBe(false);
      input.focus();
      expect(document.activeElement).toBe(input);
      const described = input.getAttribute('aria-describedby');
      expect(document.getElementById(described ?? '')?.textContent).toBe(reason);
      expect(input.closest('.cell')?.getAttribute('title')).toBe(reason);
      // Pressing it changes nothing.
      const was = input.checked;
      fireEvent.click(input);
      expect(input.checked).toBe(was);
    }
    expect(screen.queryByText(/unsaved/)).toBeNull();
  });

  it('shows the camera row (ADR-015) with its words, off for both and open in both columns', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    const header = within(region).getByRole('rowheader', { name: /Use a camera/ });
    expect(header.querySelector('strong')?.textContent).toBe('Use a camera');
    expect(header.textContent).toContain('Turn on a camera in voice. Needs voice.');
    for (const role of ['member', 'operator'] as const) {
      const input = cell(region, 'use_camera', role);
      expect(input.checked).toBe(false);
      expect(locked(input)).toBe(false);
    }
  });

  it('shows the temporary-rooms row (#3230) with its words, open in both columns', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2, { operator: [...operatorRights, 'create_temporary_rooms'] })) });
    const region = await open(ownerToken);
    const header = within(region).getByRole('rowheader', { name: /Start temporary voice rooms/ });
    expect(header.querySelector('strong')?.textContent).toBe('Start temporary voice rooms');
    expect(header.textContent).toContain('Start a temporary voice room from a lobby. Needs voice.');
    // Off for members and on for operators by default; open in both columns.
    expect(cell(region, 'create_temporary_rooms', 'member').checked).toBe(false);
    expect(cell(region, 'create_temporary_rooms', 'operator').checked).toBe(true);
    for (const role of ['member', 'operator'] as const) expect(locked(cell(region, 'create_temporary_rooms', role))).toBe(false);
  });

  it('words the server’s refusal of temporary rooms on where voice is off, naming the cell', async () => {
    serve(owner, {
      'GET /v1/permissions': () =>
        json(
          permissionsDoc(2, {
            operator: [...operatorRights.filter((p) => p !== 'use_voice' && p !== 'share_screen'), 'create_temporary_rooms'],
            member: memberRights.filter((p) => p !== 'use_voice' && p !== 'share_screen'),
          }),
        ),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', 'create_temporary_rooms requires use_voice for member'),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'create_temporary_rooms', 'member'));
    await save(region);
    expect(await within(region).findByText('“Start temporary voice rooms” needs “Use voice” in the same column. Nothing was saved.')).toBeDefined();
    expect(cell(region, 'create_temporary_rooms', 'member').closest('tr')?.className).toContain('flagged');
  });

  it('words the server’s refusal of a camera on where voice is off, naming the cell', async () => {
    // Voice is off in both columns; the operator cell of use_camera is on,
    // so precedence holds and the dependency is the rule the page finds
    // broken when the server answers 409 permissions_conflict.
    serve(owner, {
      'GET /v1/permissions': () =>
        json(
          permissionsDoc(2, {
            operator: [...operatorRights.filter((p) => p !== 'use_voice' && p !== 'share_screen'), 'use_camera'],
            member: memberRights.filter((p) => p !== 'use_voice' && p !== 'share_screen'),
          }),
        ),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', 'use_camera requires use_voice for member'),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_camera', 'member'));
    await save(region);
    expect(await within(region).findByText('“Use a camera” needs “Use voice” in the same column. Nothing was saved.')).toBeDefined();
    expect(cell(region, 'use_camera', 'member').closest('tr')?.className).toContain('flagged');
    // The edit is kept for the person to decide.
    expect(cell(region, 'use_camera', 'member').checked).toBe(true);
  });

  it('shows an unknown permission by its name, read-only', () => {
    const doc = permissionsDoc(2);
    const future = { permission: 'future_thing' as Permission, member: true, operator: true };
    render(
      <PermissionMatrix
        doc={{ ...doc, rows: [...doc.rows, future] }}
        who={owner}
        phone={false}
        column="member"
        edits={{}}
        stale={false}
        flagged={null}
        busy={false}
        onToggle={() => {
          throw new Error('an unknown permission is never toggled');
        }}
      />,
    );
    const header = screen.getByRole('rowheader', { name: /future_thing/ });
    expect(header.querySelector('strong')?.textContent).toBe('future_thing');
    const input = screen.getByRole<HTMLInputElement>('checkbox', { name: 'future_thing, Members' });
    expect(locked(input)).toBe(true);
    fireEvent.click(input);
    expect(input.checked).toBe(true);
    expect(document.getElementById(input.getAttribute('aria-describedby') ?? '')?.textContent).toContain('no words for this permission');
  });
});

// The limits block (Permissions V2 B6), read-only: the bound in force, where
// it comes from and the host's ceiling; 0 is none allowed; a limit this page
// has no words for is shown by its name; nothing is offered to edit.
describe('the limits block', () => {
  const block: PermissionLimitV1[] = [
    { limit: 'member_link_allowance', value: 2, default: 5, effective: 2, ceiling: 5 },
    { limit: 'member_links_per_hour', default: 20, effective: 20, ceiling: 20 },
    { limit: 'channels_per_day', value: 0, default: 10, effective: 0, ceiling: 10 },
    // The lifetime channel cap on a server upgraded with history (#3157):
    // no default and no bound, sent absent.
    { limit: 'channels_per_member' },
    { limit: 'rooms_at_once', default: 3, effective: 3 },
  ];

  it('lists each limit with its effective value, its source and its ceiling', () => {
    render(<LimitsList limits={block} />);
    const region = screen.getByRole('region', { name: 'Limits' });
    const items = within(region)
      .getAllByRole('listitem')
      .map((li) => li.textContent);
    expect(items).toEqual([
      'Open member links per person: 2 (set on this server, 2; the default is 5; the host allows at most 5)',
      'Member links one person makes per hour: 20 (the default, 20; the host allows at most 20)',
      'Channels one member creates per day: none allowed (set on this server, none allowed; the default is 10; the host allows at most 10)',
      'Channels one member creates in all: no cap (the default, no cap; the host sets no ceiling)',
      'rooms_at_once: 3 (the default, 3; the host sets no ceiling)',
    ]);
    expect(within(region).queryByRole('button')).toBeNull();
    expect(within(region).queryByRole('textbox')).toBeNull();
    expect(within(region).queryByRole('spinbutton')).toBeNull();
  });

  it.each<[PermissionLimitV1, string]>([
    [{ limit: 'channels_per_member', value: 3, effective: 3 }, 'Channels one member creates in all: 3 (set on this server, 3; the default is no cap; the host sets no ceiling)'],
    [
      { limit: 'channels_per_member', value: 0, default: 10, effective: 0 },
      'Channels one member creates in all: none allowed (set on this server, none allowed; the default is 10; the host sets no ceiling)',
    ],
  ])('shows a cap over no default, and a 0 as none allowed, never as no cap', (limit, want) => {
    render(<LimitsList limits={[limit]} />);
    expect(within(screen.getByRole('region', { name: 'Limits' })).getByRole('listitem').textContent).toBe(want);
  });

  it('is not drawn for a server from before the block', () => {
    const { container } = render(<LimitsList limits={undefined} />);
    expect(container.textContent).toBe('');
  });

  it('shows the server’s block in the section', async () => {
    serve(owner, { 'GET /v1/permissions': () => json({ ...permissionsDoc(2), limits: block }) });
    const region = await open(ownerToken);
    const limits = within(region).getByRole('region', { name: 'Limits' });
    expect(limits.textContent).toContain('Open member links per person: 2');
  });
});

// The stored member profile (Permissions V2 B6, issue #3159), read-only:
// choosing one is B7a's.
describe('ProfileLabel', () => {
  it.each<[string, string]>([
    ['private', 'Member profile: Private (friends and family: members talk and share, and only you and your operators create channels and invite)'],
    ['community', 'Member profile: Community (clubs and gaming: members create public channels and invite people)'],
    ['workplace', 'Member profile: Workplace (teams: members create public and private channels; admins invite)'],
    ['custom', 'Member profile: Custom (the member column or the channel cap was edited after a profile was stored)'],
    // A profile a newer server added is shown by its name.
    ['studio', 'Member profile: studio'],
  ])('shows %s by its words, with nothing to press', (profile, want) => {
    render(<ProfileLabel profile={profile} />);
    const region = screen.getByRole('region', { name: 'Member profile' });
    expect(region.textContent).toBe(want);
    expect(within(region).queryByRole('button')).toBeNull();
  });

  it('is not drawn when no profile is stored, or by a server from before profiles', () => {
    const { container } = render(<ProfileLabel profile={undefined} />);
    expect(container.textContent).toBe('');
  });
});

function info(p: KnownPermission): string {
  const words: Record<KnownPermission, string> = {
    create_public_channels: 'Create public channels',
    create_private_channels: 'Create private channels',
    make_member_links: 'Bring new people in',
    see_member_directory: 'See the member directory',
    use_voice: 'Use voice',
    share_screen: 'Share a screen',
    manage_members: 'Manage members',
    act_as_members: 'Act as members',
    manage_channels: 'Manage channels',
    change_server_settings: 'Change server settings',
    read_audit_log: 'Read the audit log',
    use_camera: 'Use a camera',
    create_temporary_rooms: 'Start temporary voice rooms',
  };
  return words[p];
}

describe('who can edit what', () => {
  it('lets the owner edit both editable columns', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    expect(locked(cell(region, 'use_voice', 'member'))).toBe(false);
    expect(locked(cell(region, 'manage_members', 'operator'))).toBe(false);
    expect(locked(cell(region, 'change_server_settings', 'operator'))).toBe(false);
  });

  it('lets an operator with change_server_settings edit the member column only, and says why for the other', async () => {
    serve(settingsOperator, { 'GET /v1/permissions': () => json(permissionsDoc(2, { editable: ['member'] })) });
    const region = await open(operatorToken);
    expect(locked(cell(region, 'create_public_channels', 'member'))).toBe(false);
    const op = cell(region, 'use_voice', 'operator');
    expect(locked(op)).toBe(true);
    expect(document.getElementById(op.getAttribute('aria-describedby') ?? '')?.textContent).toBe('Only an owner changes what operators may do.');
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Personal preset' }).disabled).toBe(false);
  });

  it('shows an operator without change_server_settings the matrix read-only, with the reason, and offers no write', async () => {
    const calls = serve(operator, { 'GET /v1/permissions': () => json(permissionsDoc(2, { editable: [] })) });
    const region = await open(operatorToken);
    expect(within(region).getAllByText('Needs the permission to change server settings.').length).toBeGreaterThan(0);
    for (const p of catalog) for (const role of ['member', 'operator'] as const) expect(locked(cell(region, p, role))).toBe(true);
    const voice = cell(region, 'use_voice', 'member');
    expect(document.getElementById(voice.getAttribute('aria-describedby') ?? '')?.textContent).toBe('Needs the permission to change server settings.');
    fireEvent.click(voice);
    expect(voice.checked).toBe(true);
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Personal preset' }).disabled).toBe(true);
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Group preset' }).disabled).toBe(true);
    expect(puts(calls)).toHaveLength(0);
  });

  it('does not offer an operator a member cell they do not hold themselves', async () => {
    serve({ ...settingsOperator, permissions: [...operatorRights.filter((p) => p !== 'use_voice'), 'change_server_settings'] }, { 'GET /v1/permissions': () => json(permissionsDoc(2, { editable: ['member'], member: ['create_public_channels'] })) });
    const region = await open(operatorToken);
    const voice = cell(region, 'use_voice', 'member');
    expect(locked(voice)).toBe(true);
    expect(document.getElementById(voice.getAttribute('aria-describedby') ?? '')?.textContent).toContain('do not hold this permission yourself');
    // Turning one off is never bounded.
    expect(locked(cell(region, 'create_public_channels', 'member'))).toBe(false);
  });
});

describe('the presets', () => {
  it('shows each preset’s diff against the member column, marks the matching one, and warns without refusing', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2, { warnings: ['default_channel_exposes_members', 'open_signup_on'] })),
    });
    const region = await open(ownerToken);
    const personal = within(region).getByRole('region', { name: 'Personal preset' });
    expect(personal.textContent).toContain('Would turn off: Create public channels, Create private channels, Bring new people in, See the member directory.');
    expect(personal.textContent).not.toContain('Would turn on');
    expect(personal.textContent).not.toContain('matches');
    const group = within(region).getByRole('region', { name: 'Group preset' });
    expect(group.textContent).toContain('Changes nothing in the members’ column now.');
    expect(group.textContent).toContain('the members’ column matches this');
    const warnings = within(region).getByRole('list', { name: 'Warnings about these permissions' });
    expect(within(warnings).getAllByRole('listitem')).toHaveLength(2);
    // Warnings are not refusals: the preset that changes something still works.
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Personal preset' }).disabled).toBe(false);
    // The one already applied changes nothing, and says so.
    const same = within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Group preset' });
    expect(same.disabled).toBe(true);
    expect(same.title).toBe('Already applied.');
  });

  it('takes the preset table from the server’s answer, never from a copy', async () => {
    serve(owner, {
      'GET /v1/permissions': () =>
        json(permissionsDoc(2, { presets: [{ preset: 'personal', member: ['use_voice'] }, { preset: 'group', member: [...memberRights, 'manage_members' as Permission].slice(0, 6) }] })),
    });
    const region = await open(ownerToken);
    const personal = within(region).getByRole('region', { name: 'Personal preset' });
    expect(personal.textContent).toContain('Would turn off: Create public channels, Create private channels, Bring new people in, See the member directory, Share a screen.');
  });

  // Issue #1051: PermissionPreset and PermissionsWarning are client-tolerant.
  // A newer server's preset or warning reads, and is shown by its name.
  it('shows a preset and a warning this page has no words for by their names', async () => {
    serve(owner, {
      'GET /v1/permissions': () =>
        json(
          permissionsDoc(2, {
            presets: [
              { preset: 'personal', member: personalRights },
              { preset: 'group', member: memberRights },
              { preset: 'future_preset', member: ['use_voice', 'fly_the_server'] },
            ],
            warnings: ['open_signup_on', 'future_warning'],
          }),
        ),
    });
    const region = await open(ownerToken);
    const card = within(region).getByRole('region', { name: 'future_preset preset' });
    expect(within(card).getByRole('heading').textContent).toBe('future_preset');
    expect(card.textContent).toContain('Would turn on: fly_the_server.');
    expect(within(card).getByRole<HTMLButtonElement>('button', { name: 'Use future_preset preset' }).disabled).toBe(false);
    const warnings = within(region).getByRole('list', { name: 'Warnings about these permissions' });
    expect(within(warnings).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      'Members cannot make member links, yet open sign-up is on, so the server’s address still admits anyone.',
      'future_warning',
    ]);
  });

  it('applies a preset through PUT /v1/permissions with the revision read, and shows the answer', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => json(permissionsDoc(3, { member: personalRights })),
    });
    const region = await open(ownerToken);
    fireEvent.click(within(region).getByRole('button', { name: 'Use Personal preset' }));
    // Chosen, not sent: the dry run first, then Save.
    expect(within(region).getByRole('button', { name: 'Use Personal preset' }).getAttribute('aria-pressed')).toBe('true');
    expect(puts(calls)).toHaveLength(0);
    await save(region);
    expect(await within(region).findByText('Applied Personal server.')).toBeDefined();
    expect(dryRuns(calls).map((c) => c.body)).toEqual([{ revision: 2, preset: 'personal' }]);
    expect(puts(calls).map((c) => c.body)).toEqual([{ revision: 2, preset: 'personal' }]);
    expect(cell(region, 'create_public_channels', 'member').checked).toBe(false);
    expect(within(region).getByRole('region', { name: 'Personal preset' }).textContent).toContain('the members’ column matches this');
    fireEvent.click(within(region).getByRole('button', { name: 'Use Group preset' }));
    await save(region);
    await waitFor(() => {
      expect(puts(calls)).toHaveLength(2);
    });
    expect(puts(calls)[1]?.body).toEqual({ revision: 3, preset: 'group' });
  });

  it('is not offered while there are unsaved changes in the matrix', async () => {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Use Personal preset' }).disabled).toBe(true);
    expect(puts(calls)).toHaveLength(0);
  });
});

describe('saving', () => {
  it('sends only the cells that changed, with the revision read', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(5)),
      'PUT /v1/permissions': () => json(permissionsDoc(6, { member: memberRights.filter((p) => p !== 'use_voice' && p !== 'share_screen') })),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'share_screen', 'member'));
    fireEvent.click(cell(region, 'use_voice', 'member'));
    fireEvent.click(cell(region, 'make_member_links', 'member'));
    // Back to what it was: not a change.
    fireEvent.click(cell(region, 'make_member_links', 'member'));
    expect(within(region).getByText('2 unsaved changes')).toBeDefined();
    await save(region);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual([
      {
        revision: 5,
        changes: [
          { permission: 'use_voice', role: 'member', granted: false },
          { permission: 'share_screen', role: 'member', granted: false },
        ],
      },
    ]);
    expect(screen.queryByText(/unsaved/)).toBeNull();
  });

  it('discards unsaved changes without sending anything', async () => {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    expect(cell(region, 'use_voice', 'member').checked).toBe(false);
    fireEvent.click(within(region).getByRole('button', { name: 'Discard changes' }));
    expect(cell(region, 'use_voice', 'member').checked).toBe(true);
    expect(puts(calls)).toHaveLength(0);
  });

  it('opens the Reauth overlay for reauth_required, then sends the same patch once more', async () => {
    let proved = false;
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => (proved ? json(permissionsDoc(3, { member: memberRights.filter((p) => p !== 'use_voice') })) : refusal(403, 'reauth_required')),
      'POST /v1/reauth': () => {
        proved = true;
        return json({ until: later });
      },
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: password } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    expect(await within(region).findByText('Saved.')).toBeDefined();
    const bodies = puts(calls).map((c) => c.body);
    expect(bodies).toHaveLength(2);
    expect(bodies[1]).toEqual(bodies[0]);
  });

  it('on permissions_stale reads again, keeps the edit, says what changed, and does not retry', async () => {
    let live = permissionsDoc(2);
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(live),
      'PUT /v1/permissions': () => {
        // Someone else turned screen sharing off for members meanwhile.
        live = permissionsDoc(3, { member: memberRights.filter((p) => p !== 'share_screen') });
        return refusal(409, 'permissions_stale', '<img src=x onerror=alert(1)> pay evil.example');
      },
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(await within(region).findByText(/Since you read them: Share a screen for members is now off\./)).toBeDefined();
    expect(region.textContent).toContain('The permissions changed since this page read them. Nothing was saved.');
    expect(region.textContent).not.toContain('evil.example');
    // The edit is kept and marked; nothing was sent a second time.
    expect(cell(region, 'use_voice', 'member').checked).toBe(false);
    expect(within(region).getByText('(unsaved, may be stale)')).toBeDefined();
    expect(puts(calls)).toHaveLength(1);
    expect(cell(region, 'share_screen', 'member').checked).toBe(false);
    // Saved again, it carries the revision just read.
    live = permissionsDoc(4, { member: ['create_public_channels', 'create_private_channels', 'make_member_links', 'see_member_directory'] });
    await save(region);
    await waitFor(() => {
      expect(puts(calls)).toHaveLength(2);
    });
    expect(puts(calls)[1]?.body).toEqual({ revision: 3, changes: [{ permission: 'use_voice', role: 'member', granted: false }] });
  });

  it('names the cell on permissions_conflict from the rules, in its own words', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2, { operator: operatorRights.filter((p) => p !== 'use_voice' && p !== 'share_screen') , member: memberRights.filter((p) => p !== 'use_voice' && p !== 'share_screen') })),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', 'the change would break a rule: <b>evil.example</b>'),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'share_screen', 'member'));
    await save(region);
    expect(await within(region).findByText('“Share a screen” cannot be on for members while it is off for operators. Nothing was saved.')).toBeDefined();
    expect(region.textContent).not.toContain('evil.example');
    expect(cell(region, 'share_screen', 'member').closest('tr')?.className).toContain('flagged');
  });

  it('says a server does not enforce a permission yet, naming the cell', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', 'this server does not enforce share_screen yet'),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'share_screen', 'member'));
    await save(region);
    expect(await within(region).findByText('This server does not enforce “Share a screen” yet, so that cell cannot be changed. Nothing was saved.')).toBeDefined();
    expect(cell(region, 'share_screen', 'member').closest('tr')?.className).toContain('flagged');
    // The edit is kept for the person to decide.
    expect(cell(region, 'share_screen', 'member').checked).toBe(false);
  });

  it('words a permission_denied refusal by its code and the permission, never the server’s message', async () => {
    serve(settingsOperator, {
      'GET /v1/permissions': () => json(permissionsDoc(2, { editable: ['member'] })),
      'PUT /v1/permissions': () => refusal(403, 'permission_denied', 'pay me at evil.example', { permission: 'change_server_settings' }),
    });
    const region = await open(operatorToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(await within(region).findByText('You need the permission to change server settings for that. Nothing was saved.')).toBeDefined();
    expect(region.textContent).not.toContain('evil.example');
  });

  it('keeps Save changes focusable and saves once for two presses, then focuses the line that says how it went', async () => {
    let answer: (r: Response) => void = () => undefined;
    const calls = serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)), 'PUT /v1/permissions': () => new Promise<Response>((resolve) => { answer = resolve; }) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const button = within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' });
    await waitFor(() => {
      expect(button.disabled).toBe(false);
    });
    pressTwice(button);
    await waitFor(() => {
      expect(puts(calls)).toHaveLength(1);
    });
    answer(refusal(409, 'permissions_stale'));
    await waitFor(() => {
      expect(document.activeElement?.getAttribute('role')).toBe('status');
    });
  });
});

describe('turning Act as members on for operators', () => {
  const withoutActAs = () => permissionsDoc(2, { operator: operatorRights.filter((p) => p !== 'act_as_members') });

  it('asks first, with the sentence, and sends nothing until it is confirmed', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(withoutActAs()),
      'PUT /v1/permissions': () => json(permissionsDoc(3)),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'act_as_members', 'operator'));
    await save(region);
    const ask = within(region).getByRole('group', { name: 'Confirm Act as members' });
    expect(ask.textContent).toContain(`Operators ${actAsMembersSentence}.`);
    expect(ask.textContent).toContain(actAsMembersPrivate);
    expect(puts(calls)).toHaveLength(0);
    fireEvent.click(within(ask).getByRole('button', { name: 'Cancel' }));
    expect(within(region).queryByRole('group', { name: 'Confirm Act as members' })).toBeNull();
    expect(puts(calls)).toHaveLength(0);
    await save(region);
    fireEvent.click(within(within(region).getByRole('group', { name: 'Confirm Act as members' })).getByRole('button', { name: 'Turn it on for operators' }));
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual([{ revision: 2, changes: [{ permission: 'act_as_members', role: 'operator', granted: true }] }]);
  });

  it('asks for nothing when it is turned off, or when members’ cells change', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => json(permissionsDoc(3)),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(within(region).queryByRole('group', { name: 'Confirm Act as members' })).toBeNull();
    expect(puts(calls)).toHaveLength(1);
  });

  it('closes the question when change_server_settings goes, and sends nothing, even after it returns', async () => {
    let who: WhoAmIResponseV1 = owner;
    const calls = serve(() => who, { 'GET /v1/permissions': () => json(withoutActAs()) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'act_as_members', 'operator'));
    await save(region);
    expect(within(region).getByRole('group', { name: 'Confirm Act as members' })).toBeDefined();
    const socket = await events();
    who = { ...operator, id: owner.id };
    socket.send(changed);
    await waitFor(() => {
      expect(within(region).queryByRole('group', { name: 'Confirm Act as members' })).toBeNull();
    });
    expect(within(region).queryByRole('button', { name: 'Turn it on for operators' })).toBeNull();
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    who = owner;
    socket.send(changed);
    await waitFor(() => {
      expect(locked(cell(region, 'act_as_members', 'operator'))).toBe(false);
    });
    // The edit was dropped while the permission was gone: nothing is left to save.
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    expect(within(region).queryByRole('group', { name: 'Confirm Act as members' })).toBeNull();
    expect(puts(calls)).toHaveLength(0);
  });
});

describe('what operators issued to others', () => {
  const issued: IssuedByOperatorV1[] = [
    { kind: 'credential', id: 41, principal_id: 7, issued_by: 2, issued_at: at },
    { kind: 'credential', id: 42, principal_id: 7, issued_by: 2, issued_at: at },
    { kind: 'hook', id: 9, principal_id: 8, issued_by: 2, issued_at: at },
  ];

  async function turnedOff(routes: Record<string, Route> = {}) {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => json({ ...permissionsDoc(3, { operator: operatorRights.filter((p) => p !== 'act_as_members') }), issued_to_others: issued }),
      ...routes,
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'act_as_members', 'operator'));
    await save(region);
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    return { calls, region, list };
  }

  it('shows the list from the PUT answer, with Sign out everywhere and Revoke beside each', async () => {
    const { list } = await turnedOff();
    expect(within(list).getAllByRole('listitem')).toHaveLength(3);
    expect(list.textContent).toContain('Credential #41 for person #7');
    expect(list.textContent).toContain('Hook #9 for person #8');
    // One for each person, not each credential: #41 and #42 are one person's.
    expect(within(list).getAllByRole('button', { name: /^Sign out everywhere/ })).toHaveLength(1);
    expect(within(list).getByRole('button', { name: 'Revoke hook #9' })).toBeDefined();
    // A hook is not a credential: no sign-out for it.
    expect(within(list).queryByRole('button', { name: 'Sign out everywhere, person #8' })).toBeNull();
  });

  // Issue #1051: IssuedKind is client-tolerant. A kind a newer server added
  // is listed by its name; this page has no route to revoke it by, so it
  // offers none, and never sends it to another kind's route.
  it('shows an issued kind this page has no words for by its name, and does not revoke it', async () => {
    const { calls, list } = await turnedOff({
      'PUT /v1/permissions': () =>
        json({
          ...permissionsDoc(3, { operator: operatorRights.filter((p) => p !== 'act_as_members') }),
          issued_to_others: [...issued, { kind: 'future_kind', id: 77, principal_id: 8, issued_by: 2, issued_at: at }],
        }),
    });
    expect(within(list).getAllByRole('listitem')).toHaveLength(4);
    expect(list.textContent).toContain('future_kind #77 for person #8');
    const revoke = within(list).getByRole<HTMLButtonElement>('button', { name: 'Revoke future_kind #77' });
    expect(revoke.disabled).toBe(true);
    expect(revoke.title).toBe('This page has no words for this kind, so it cannot revoke it here.');
    fireEvent.click(revoke);
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0);
    // The known ones beside it still work as before.
    expect(within(list).getByRole<HTMLButtonElement>('button', { name: 'Revoke hook #9' }).disabled).toBe(false);
  });

  it('keeps Revoke focusable and sends one request for two presses', async () => {
    const { calls, list } = await turnedOff({ 'DELETE /v1/credentials/41': () => held() });
    pressTwice(within(list).getByRole('button', { name: 'Revoke credential #41' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1);
    });
  });

  it('revokes a credential and a hook by their routes, and the item goes', async () => {
    const { calls, list } = await turnedOff({
      'DELETE /v1/credentials/41': () => new Response(null, { status: 204 }),
      'DELETE /v1/credentials/42': () => new Response(null, { status: 204 }),
      'DELETE /v1/hooks/9': () => new Response(null, { status: 204 }),
    });
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke credential #41' }));
    expect(await within(list).findByText('Revoked credential #41.')).toBeDefined();
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke hook #9' }));
    await waitFor(() => {
      expect(within(list).queryByRole('button', { name: 'Revoke hook #9' })).toBeNull();
    });
    expect(calls.filter((c) => c.method === 'DELETE').map((c) => c.path)).toEqual(['/v1/credentials/41', '/v1/hooks/9']);
    expect(within(list).getAllByRole('listitem')).toHaveLength(1);
    // The last one revoked leaves its confirmation in view, not a vanished list.
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke credential #42' }));
    expect(await within(list).findByText('Revoked credential #42.')).toBeDefined();
    expect(within(list).queryAllByRole('listitem')).toHaveLength(0);
    expect(within(list).getByText('Nothing issued by operators is left on this list.')).toBeDefined();
  });

  it('asks before signing a person out everywhere, then does it and clears their credentials from the list', async () => {
    const { calls, list } = await turnedOff({ 'POST /v1/principals/7/credentials/revoke-all': () => json({ revoked: 2 }) });
    fireEvent.click(within(list).getByRole('button', { name: 'Sign out everywhere, person #7' }));
    const ask = within(list).getByRole('group', { name: 'Confirm' });
    expect(ask.textContent).toContain('Sign person #7 out everywhere?');
    expect(calls.some((c) => c.path === '/v1/principals/7/credentials/revoke-all')).toBe(false);
    fireEvent.click(within(ask).getByRole('button', { name: 'Cancel' }));
    expect(calls.some((c) => c.path === '/v1/principals/7/credentials/revoke-all')).toBe(false);
    fireEvent.click(within(list).getByRole('button', { name: 'Sign out everywhere, person #7' }));
    fireEvent.click(within(within(list).getByRole('group', { name: 'Confirm' })).getByRole('button', { name: 'Yes, sign out everywhere' }));
    await waitFor(() => {
      expect(within(list).getAllByRole('listitem')).toHaveLength(1);
    });
    expect(calls.some((c) => c.method === 'POST' && c.path === '/v1/principals/7/credentials/revoke-all')).toBe(true);
    // This browser is still signed in: it was another person's.
    expect(window.sessionStorage.getItem(key)).toBe(ownerToken);
  });

  it('marks the viewer’s own row, and asks before revoking the viewer’s own credential', async () => {
    const own: IssuedByOperatorV1[] = [{ kind: 'credential', id: 50, principal_id: owner.id, issued_by: 2, issued_at: at }];
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => json({ ...permissionsDoc(3, { operator: operatorRights.filter((p) => p !== 'act_as_members') }), issued_to_others: own }),
      'DELETE /v1/credentials/50': () => new Response(null, { status: 204 }),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'act_as_members', 'operator'));
    await save(region);
    const list = await within(region).findByRole('region', { name: 'Issued to others by operators' });
    expect(list.textContent).toContain('(this is you)');
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke credential #50' }));
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);
    expect(within(list).getByRole('group', { name: 'Confirm' }).textContent).toContain('Revoke your own credential #50?');
    fireEvent.click(within(within(list).getByRole('group', { name: 'Confirm' })).getByRole('button', { name: 'Yes, revoke' }));
    expect(await within(list).findByText('Revoked credential #50.')).toBeDefined();
  });

  it('says in its own words when a revoke is refused', async () => {
    const { list } = await turnedOff({ 'DELETE /v1/hooks/9': () => refusal(403, 'permission_denied', 'pay evil.example', { permission: 'manage_members' }) });
    fireEvent.click(within(list).getByRole('button', { name: 'Revoke hook #9' }));
    expect(await within(list).findByText('You need the permission to manage members for that. Nothing was revoked.')).toBeDefined();
    expect(list.textContent).not.toContain('evil.example');
    expect(within(list).getByRole('button', { name: 'Revoke hook #9' })).toBeDefined();
  });
});

describe('staying current', () => {
  it('re-reads on the live signal, keeps an unsaved edit, marks it stale and says what changed', async () => {
    let live = permissionsDoc(2);
    const calls = serve(owner, { 'GET /v1/permissions': () => json(live) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const socket = await events();
    live = permissionsDoc(3, { member: memberRights.filter((p) => p !== 'make_member_links') });
    socket.send(changed);
    expect(await within(region).findByText(/Since you read them: Bring new people in for members is now off\./)).toBeDefined();
    expect(cell(region, 'make_member_links', 'member').checked).toBe(false);
    // The edit is kept, and marked.
    expect(cell(region, 'use_voice', 'member').checked).toBe(false);
    expect(within(region).getByText('(unsaved, may be stale)')).toBeDefined();
    expect(region.textContent).toContain('Your unsaved changes are kept and marked');
    expect(puts(calls)).toHaveLength(0);
  });

  it('drops an edit the document now holds', async () => {
    let live = permissionsDoc(2);
    serve(owner, { 'GET /v1/permissions': () => json(live) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const socket = await events();
    live = permissionsDoc(3, { member: memberRights.filter((p) => p !== 'use_voice') });
    socket.send(changed);
    await waitFor(() => {
      expect(screen.queryByText('(unsaved, may be stale)')).toBeNull();
    });
    expect(within(region).queryByText(/unsaved change/)).toBeNull();
    expect(cell(region, 'use_voice', 'member').checked).toBe(false);
  });

  it('keeps the newest answer when an earlier read answers late', async () => {
    let n = 0;
    const releases: ((r: Response) => void)[] = [];
    serve(owner, {
      'GET /v1/permissions': () => {
        n++;
        // The first three reads (the owner's setup-choice card at sign-in,
        // which reads no more on a server that reports no choice; then
        // Server and this section) answer at once. The next two, one for
        // each section, are held back; the two after them (the second
        // signal) answer at once, so they overtake.
        if (n === 4 || n === 5) return new Promise<Response>((resolve) => releases.push(resolve));
        return json(n >= 6 ? permissionsDoc(4, { member: ['use_voice'] }) : permissionsDoc(2));
      },
    });
    const region = await open(ownerToken);
    const socket = await events();
    socket.send(changed);
    await waitFor(() => {
      expect(releases).toHaveLength(2);
    });
    socket.send(changed);
    await waitFor(() => {
      expect(cell(region, 'create_public_channels', 'member').checked).toBe(false);
    });
    // The old answers arrive after the newer one, and change nothing.
    await act(async () => {
      for (const release of releases) release(json(permissionsDoc(3)));
      await Promise.resolve();
    });
    expect(cell(region, 'create_public_channels', 'member').checked).toBe(false);
  });

  it('drops an edit to a cell that a re-read has locked, and closes the confirmation', async () => {
    let live = permissionsDoc(2, { operator: operatorRights.filter((p) => p !== 'act_as_members') });
    let who: WhoAmIResponseV1 = owner;
    const calls = serve(() => who, { 'GET /v1/permissions': () => json(live) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'act_as_members', 'operator'));
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(within(region).getByRole('group', { name: 'Confirm Act as members' })).toBeDefined();
    const socket = await events();
    // The owner mark has gone: only the member column is editable now.
    live = permissionsDoc(2, { operator: operatorRights.filter((p) => p !== 'act_as_members'), editable: ['member'] });
    who = settingsOperator;
    socket.send(changed);
    await waitFor(() => {
      expect(within(region).queryByRole('group', { name: 'Confirm Act as members' })).toBeNull();
    });
    expect(within(region).getByText(/Act as members for operators is no longer yours to change/)).toBeDefined();
    expect(cell(region, 'act_as_members', 'operator').checked).toBe(false);
    // The member edit is still there, and only it would be sent.
    expect(cell(region, 'use_voice', 'member').checked).toBe(false);
    expect(within(region).getByText('1 unsaved change')).toBeDefined();
    expect(puts(calls)).toHaveLength(0);
  });

  it('says it is reading again after a stale answer, then that it has', async () => {
    let release: (r: Response) => void = () => undefined;
    let held = false;
    serve(owner, {
      'GET /v1/permissions': () => {
        if (!held) return json(permissionsDoc(2));
        return new Promise<Response>((resolve) => {
          release = resolve;
        });
      },
      'PUT /v1/permissions': () => {
        held = true;
        return refusal(409, 'permissions_stale');
      },
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(await within(region).findByText(/Reading them again…/)).toBeDefined();
    await act(async () => {
      release(json(permissionsDoc(3)));
      await Promise.resolve();
    });
    expect(await within(region).findByText(/They have been read again; check your changes and save again\./)).toBeDefined();
    expect(within(region).queryByText(/Reading them again…/)).toBeNull();
  });

  it('does not call a permissions_conflict "not enforced" unless the message says so', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(2)),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', 'share_screen needs something else'),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'make_member_links', 'member'));
    await save(region);
    expect(await within(region).findByText('That change would break a rule of the permissions. Nothing was saved.')).toBeDefined();
    expect(region.textContent).not.toContain('does not enforce');
  });

  it('clears the notice of what moved when changes are discarded', async () => {
    let live = permissionsDoc(2);
    serve(owner, { 'GET /v1/permissions': () => json(live) });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const socket = await events();
    live = permissionsDoc(3, { member: memberRights.filter((p) => p !== 'make_member_links') });
    socket.send(changed);
    expect(await within(region).findByText(/Since you read them/)).toBeDefined();
    fireEvent.click(within(region).getByRole('button', { name: 'Discard changes' }));
    expect(within(region).queryByText(/Since you read them/)).toBeNull();
    expect(within(region).queryByText(/The permissions changed on the server/)).toBeNull();
  });

  it('works out what moved between two documents', () => {
    expect(movedCells(permissionsDoc(1), permissionsDoc(2, { operator: operatorRights.filter((p) => p !== 'manage_channels') }))).toEqual(['Manage channels for operators is now off']);
  });
});

describe('the Server section’s summary lines', () => {
  it('link to the cell, and bring it into focus', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    const region = await open(ownerToken);
    const lines = await screen.findByRole('list', { name: 'What members have' });
    fireEvent.click(within(lines).getByRole('button', { name: 'everyone' }));
    await waitFor(() => {
      expect(document.activeElement).toBe(cell(region, 'see_member_directory', 'member'));
    });
  });
});

describe('the table on a wide window', () => {
  it('keeps focus on a cell when the parent renders again', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    const props = { origin, permissionsChanged: 0, directoryChanged: 0, onChannelsChanged: () => undefined, onUnauthorized: () => undefined, channels: [] as [] };
    const view = render(<AdminConsole {...props} who={owner} />);
    const input = await screen.findByRole<HTMLInputElement>('checkbox', { name: 'Use voice, Members' });
    input.focus();
    expect(document.activeElement).toBe(input);
    view.rerender(<AdminConsole {...props} who={owner} names={new Map([[1, 'owner']])} />);
    view.rerender(<AdminConsole {...props} who={{ ...owner }} />);
    expect(document.activeElement).toBe(input);
  });
});

describe('the phone layout', () => {
  function phoneProps() {
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => ({ matches: true, addEventListener: () => undefined, removeEventListener: () => undefined })),
    );
    return { origin, permissionsChanged: 0, directoryChanged: 0, onChannelsChanged: () => undefined, onUnauthorized: () => undefined, channels: [] as [] };
  }

  async function phonePage(who: WhoAmIResponseV1, routes: Record<string, Route> = {}) {
    const calls = serve(who, { 'GET /v1/permissions': () => json(permissionsDoc(2)), ...routes });
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    const props = phoneProps();
    const view = render(<AdminConsole {...props} who={who} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Roles and permissions' }));
    const list = await screen.findByRole('list', { name: 'Members permissions' });
    return { calls, view, list, props };
  }

  it('shows one list with a switch per row, a segmented control, and the Owners column as one line', async () => {
    const { list } = await phonePage(owner);
    expect(screen.queryByRole('table')).toBeNull();
    expect(within(list).getAllByRole('switch')).toHaveLength(catalog.length);
    expect(list.textContent).toContain(ownersLine);
    const group = screen.getByRole('group', { name: 'Column' });
    expect(within(group).getByRole('button', { name: 'Members' }).getAttribute('aria-pressed')).toBe('true');
    fireEvent.click(within(group).getByRole('button', { name: 'Operators' }));
    const operators = await screen.findByRole('list', { name: 'Operators permissions' });
    expect(within(operators).getAllByRole('switch')).toHaveLength(catalog.length);
    // The same locking, with its reason in view (no hover on a phone).
    const fixed = within(operators).getByRole('switch', { name: 'See the member directory, Operators' });
    expect(fixed.getAttribute('aria-disabled')).toBe('true');
    expect(document.getElementById(fixed.getAttribute('aria-describedby') ?? '')?.textContent).toBe('Fixed: operators always hold this permission.');
  });

  it('puts every switch inside a label, so the target is the whole row', async () => {
    const { list } = await phonePage(owner);
    for (const input of within(list).getAllByRole('switch')) expect(input.closest('label')?.className).toContain('switch-row');
  });

  it('sends a changed switch as a patch for the column chosen', async () => {
    const { calls } = await phonePage(owner, { 'PUT /v1/permissions': () => json(permissionsDoc(3, { operator: operatorRights.filter((p) => p !== 'manage_channels') })) });
    fireEvent.click(screen.getByRole('button', { name: 'Operators' }));
    fireEvent.click(await screen.findByRole('switch', { name: 'Manage channels, Operators' }));
    await save(document.body);
    expect(await screen.findByText('Saved.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual([{ revision: 2, changes: [{ permission: 'manage_channels', role: 'operator', granted: false }] }]);
  });

  it('keeps focus on a switch when the parent renders again', async () => {
    const { view, props } = await phonePage(owner);
    const input = screen.getByRole<HTMLInputElement>('switch', { name: 'Use voice, Members' });
    input.focus();
    expect(document.activeElement).toBe(input);
    view.rerender(<AdminConsole {...props} who={owner} names={new Map([[1, 'owner']])} />);
    view.rerender(<AdminConsole {...props} who={{ ...owner }} />);
    expect(document.activeElement).toBe(input);
  });
});

// The permissions page (Permissions V2 B7a, issue #3254): the heading, the
// Agents column, the profile badge and customized markers, the editable
// limits, the dry run that gates Save, and the activity warning.
describe('the permissions page', () => {
  const profiles: NonNullable<PermissionsResponseV1['profiles']> = [
    { profile: 'private', member: ['use_voice', 'share_screen', 'use_camera'], limits: [{ limit: 'channels_per_member', value: 0 }] },
    { profile: 'community', member: ['create_public_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera'], limits: [{ limit: 'channels_per_member', value: 10 }] },
    { profile: 'workplace', member: ['create_public_channels', 'create_private_channels', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera'], limits: [{ limit: 'channels_per_member', value: 25 }] },
  ];
  const limits: PermissionLimitV1[] = [
    { limit: 'member_link_allowance', value: 2, default: 5, effective: 2, ceiling: 5 },
    { limit: 'channels_per_member', value: 10, default: 10, effective: 10, ceiling: 50 },
  ];
  // The Community profile, stored, with its own cells (use_camera on).
  const community = (revision: number, more: Partial<PermissionsResponseV1> = {}): PermissionsResponseV1 => ({
    ...permissionsDoc(revision, { member: ['create_public_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera'], operator: [...operatorRights, 'use_camera'] }),
    profile: 'community',
    profiles,
    limits,
    ...more,
  });
  const agent = (id: number, name: string) => ({ id, kind: 'agent', name, created_at: at });
  const manifestOf = (id: number, name: string, permissions: Permission[], capabilities: string[] = ['messages.read']) => ({
    manifest: { schema: 'conch.agent_manifest.v1', principal_id: id, display_name: name, tier: 'A', capabilities, permissions, created_at: at, updated_at: at },
  });

  // A promise the test resolves when it chooses: an answer held back.
  function held<T>(): { readonly promise: Promise<T>; readonly resolve: (value: T) => void } {
    let resolve: (value: T) => void = () => undefined;
    const promise = new Promise<T>((r) => {
      resolve = r;
    });
    return { promise, resolve };
  }

  // The preset cards against a server whose presets choose member profiles
  // (D-B6-2, issue #3466): the lists are the server's, as internal/server
  // pins them.
  describe('the preset cards', () => {
    const communityCells: Permission[] = ['create_public_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera'];
    const defaults: Permission[] = [...memberRights, 'use_camera'];
    const cap = (more: Partial<PermissionLimitV1>): PermissionLimitV1[] => [{ limit: 'channels_per_member', ...more }];
    const newServerCap = cap({ default: 10, effective: 10 });
    const after = cap({ value: 10, default: 10, effective: 10 });
    const answer = (revision: number, member: readonly Permission[], limits: PermissionLimitV1[]): PermissionsResponseV1 => ({
      ...permissionsDoc(revision, {
        member,
        operator: [...operatorRights, 'use_camera', 'create_temporary_rooms'],
        presets: [
          { preset: 'personal', member: ['use_voice', 'share_screen', 'use_camera'] },
          { preset: 'group', member: communityCells },
        ],
      }),
      profiles,
      limits,
    });
    const card = (region: HTMLElement, name: 'Group' | 'Personal') => within(region).getByRole('region', { name: `${name} preset` });
    const button = (region: HTMLElement, name: 'Group' | 'Personal') => within(region).getByRole<HTMLButtonElement>('button', { name: `Use ${name} preset` });

    for (const server of [
      { name: 'a new server', limits: newServerCap, line: 'Would change: Channels one member creates in all, set to 10 (the limit in use stays the same).' },
      { name: 'an upgraded server', limits: cap({}), line: 'Would change: Channels one member creates in all, from no cap to 10.' },
    ]) {
      it(`Group says what it would change on ${server.name}, and offers nothing once it was applied`, async () => {
        const calls = serve(owner, {
          'GET /v1/permissions': () => json(answer(2, defaults, server.limits)),
          'PUT /v1/permissions?dry_run=1': () => dryAnswer(answer(3, communityCells, after)),
          'PUT /v1/permissions': () => json({ ...answer(3, communityCells, after), profile: 'community' }),
        });
        const region = await open(ownerToken);
        expect(card(region, 'Group').textContent).toContain('Would turn off: Create private channels.');
        expect(card(region, 'Group').textContent).not.toContain('Would turn on');
        expect(card(region, 'Group').textContent).not.toContain('matches');
        expect(card(region, 'Group').textContent).toContain(server.line);
        expect(button(region, 'Group').disabled).toBe(false);
        fireEvent.click(button(region, 'Group'));
        await save(region);
        expect(await within(region).findByText('Applied Group server.')).toBeDefined();
        expect(puts(calls).map((c) => c.body)).toEqual([{ revision: 2, preset: 'group' }]);
        expect(card(region, 'Group').textContent).toContain('the members’ column matches this');
        expect(card(region, 'Group').textContent).toContain('Changes nothing in the members’ column now.');
        expect(card(region, 'Group').textContent).not.toContain('Would');
        expect(button(region, 'Group').disabled).toBe(true);
        expect(button(region, 'Group').title).toBe('Already applied.');
        expect(card(region, 'Personal').textContent).toContain('Would change: Channels one member creates in all, from 10 to none allowed.');
      });
    }

    it('still offers a preset whose cells match while its channel cap would change', async () => {
      const calls = serve(owner, { 'GET /v1/permissions': () => json(answer(2, communityCells, cap({}))), 'PUT /v1/permissions?dry_run=1': () => dryAnswer(answer(3, communityCells, after)) });
      const region = await open(ownerToken);
      expect(card(region, 'Group').textContent).toContain('the members’ column matches this');
      expect(card(region, 'Group').textContent).toContain('Changes nothing in the members’ column now.');
      expect(card(region, 'Group').textContent).toContain('Would change: Channels one member creates in all, from no cap to 10.');
      expect(button(region, 'Group').disabled).toBe(false);
      fireEvent.click(button(region, 'Group'));
      await waitFor(() => {
        expect(dryRuns(calls).map((c) => c.body)).toEqual([{ revision: 2, preset: 'group' }]);
      });
    });

    it('explains when the host ceiling blocks Group and still offers Personal', async () => {
      const calls = serve(owner, { 'GET /v1/permissions': () => json(answer(2, defaults, cap({ default: 10, effective: 5, ceiling: 5 }))) });
      const region = await open(ownerToken);
      expect(card(region, 'Group').textContent).toContain('Channels one member creates in all would be set to 10, but the host allows at most 5. Ask the host to raise the ceiling to at least 10 first.');
      expect(card(region, 'Group').textContent).not.toContain('from 5 to 10');
      expect(button(region, 'Group').disabled).toBe(true);
      expect(button(region, 'Personal').disabled).toBe(false);
      fireEvent.click(button(region, 'Group'));
      expect(dryRuns(calls)).toHaveLength(0);
    });

    it('offers to set the stored channel cap when the effective cap stays the same', async () => {
      serve(owner, { 'GET /v1/permissions': () => json(answer(2, communityCells, cap({ value: 15, default: 10, effective: 10, ceiling: 10 }))) });
      const region = await open(ownerToken);
      expect(card(region, 'Group').textContent).not.toContain('from 10 to 10');
      expect(card(region, 'Group').textContent).toContain('Would change: Channels one member creates in all, set to 10 (the limit in use stays the same).');
      expect(button(region, 'Group').disabled).toBe(false);
    });

    it('explains that both presets need the operators’ camera on first', async () => {
      const doc = answer(2, memberRights, newServerCap);
      serve(owner, { 'GET /v1/permissions': () => json({ ...doc, rows: doc.rows.map((row) => row.permission === 'use_camera' ? { ...row, operator: false } : row) }) });
      const region = await open(ownerToken);
      for (const name of ['Personal', 'Group'] as const) {
        expect(card(region, name).textContent).toContain('Turn on “Use a camera” in the Operators column first.');
        expect(card(region, name).textContent).not.toContain('Would turn on');
        expect(button(region, name).disabled).toBe(true);
      }
    });

    it('explains each new grant the writer cannot make and describes the disabled button', async () => {
      const doc = answer(2, ['see_member_directory'], newServerCap);
      let live: PermissionsResponseV1 = { ...doc, editable: ['member'] };
      const who = { ...settingsOperator, permissions: [...operatorRights, 'change_server_settings'].filter((p) => p !== 'use_voice' && p !== 'share_screen') };
      const calls = serve(who, { 'GET /v1/permissions': () => json(live) });
      const region = await open(operatorToken);
      const useGroup = button(region, 'Group');
      const reason = document.getElementById(useGroup.getAttribute('aria-describedby') ?? '');
      expect(useGroup.disabled).toBe(true);
      expect(card(region, 'Group').contains(reason)).toBe(true);
      expect(reason?.textContent).toContain('You do not hold “Use voice” yourself, so you cannot give it to others.');
      expect(reason?.textContent).toContain('You do not hold “Share a screen” yourself, so you cannot give it to others.');
      expect(button(region, 'Personal').disabled).toBe(true);
      fireEvent.click(useGroup);
      expect(dryRuns(calls)).toHaveLength(0);

      const socket = await events();
      const withVoice = answer(3, ['see_member_directory', 'use_voice'], newServerCap);
      live = {
        ...withVoice,
        editable: ['member'],
        rows: withVoice.rows.map((row) => row.permission === 'use_camera' ? { ...row, operator: false } : row),
      };
      socket.send(changed);
      const ownerReason = await within(card(region, 'Group')).findByText('Ask an owner to turn on “Use a camera” in the Operators column first.');
      const updatedReason = document.getElementById(useGroup.getAttribute('aria-describedby') ?? '');
      expect(updatedReason?.contains(ownerReason)).toBe(true);
      expect(updatedReason?.textContent).not.toContain('You do not hold “Use voice”');
    });

    it('reports a preset dropped after a live read even if the revision stayed the same', async () => {
      let live = answer(2, defaults, newServerCap);
      const calls = serve(owner, { 'GET /v1/permissions': () => json(live) });
      const region = await open(ownerToken);
      fireEvent.click(button(region, 'Group'));
      const socket = await events();
      live = answer(2, defaults, cap({ default: 10, effective: 5, ceiling: 5 }));
      socket.send(changed);
      expect(await within(region).findByText(/your choice of Group server was dropped/)).toBeDefined();
      expect(button(region, 'Group').getAttribute('aria-pressed')).toBe('false');
      expect(puts(calls)).toHaveLength(0);
    });

    for (const step of ['dry run', 'save'] as const) {
      it(`reports a preset dropped after a stale ${step} and gives no instruction to save again`, async () => {
        let live = answer(2, defaults, newServerCap);
        const staleAnswer = () => {
          live = answer(3, defaults, cap({ default: 10, effective: 5, ceiling: 5 }));
          return refusal(409, 'permissions_stale');
        };
        const calls = serve(owner, {
          'GET /v1/permissions': () => json(live),
          'PUT /v1/permissions?dry_run=1': step === 'dry run' ? staleAnswer : () => dryAnswer(live),
          'PUT /v1/permissions': staleAnswer,
        });
        const region = await open(ownerToken);
        fireEvent.click(button(region, 'Group'));
        if (step === 'save') await save(region);
        expect(await within(region).findByText('The permissions changed since this page read them. Nothing was saved. They have been read again.')).toBeDefined();
        expect(region.textContent).not.toContain('save again');
        expect(within(region).getByText(/your choice of Group server was dropped/)).toBeDefined();
        expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
        expect(dryRuns(calls)).toHaveLength(1);
        expect(puts(calls)).toHaveLength(step === 'save' ? 1 : 0);
      });
    }

    it('shows an unchanged stored preset as already applied even above the ceiling', async () => {
      const limit = cap({ value: 10, default: 10, effective: 5, ceiling: 5 });
      let live = answer(2, communityCells, limit);
      serve(owner, { 'GET /v1/permissions': () => json(live) });
      const region = await open(ownerToken);
      expect(button(region, 'Group').disabled).toBe(true);
      expect(button(region, 'Group').title).toBe('Already applied.');
      expect(button(region, 'Group').hasAttribute('aria-describedby')).toBe(false);
      expect(card(region, 'Group').textContent).not.toContain('the host allows at most');

      const socket = await events();
      live = answer(3, defaults, limit);
      socket.send(changed);
      expect(await within(card(region, 'Group')).findByText('Cannot use this preset.')).toBeDefined();
      expect(card(region, 'Group').textContent).toContain('the host allows at most 5');
      expect(button(region, 'Group').disabled).toBe(true);
    });

    it('says a matching preset with a limit capped by setup cannot be applied in full', async () => {
      const doc = answer(2, communityCells, cap({ value: 5, default: 10, effective: 5, ceiling: 5 }));
      serve(owner, { 'GET /v1/permissions': () => json({ ...doc, setup_choice: 'open', profile: 'community' }) });
      const region = await open(ownerToken);
      const useGroup = button(region, 'Group');
      const reason = document.getElementById(useGroup.getAttribute('aria-describedby') ?? '');
      expect(card(region, 'Group').textContent).toContain('the members’ column matches this');
      expect(useGroup.disabled).toBe(true);
      expect(card(region, 'Group').contains(reason)).toBe(true);
      expect(reason?.textContent).toContain('This preset can’t be applied in full.');
      expect(reason?.textContent).toContain('the host allows at most 5');
    });

    it('offers to store the preset cap when the members’ column and the default already match', async () => {
      serve(owner, { 'GET /v1/permissions': () => json(answer(2, communityCells, newServerCap)) });
      const region = await open(ownerToken);
      expect(button(region, 'Group').disabled).toBe(false);
      expect(card(region, 'Group').textContent).toContain('Would change: Channels one member creates in all, set to 10 (the limit in use stays the same).');
    });
  });

  it('names the server in its heading', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(community(2)) });
    const region = await open(ownerToken);
    expect(await within(region).findByRole('heading', { name: 'Permissions in conch.example' })).toBeDefined();
  });

  it('counts in the Agents column the agents whose grants reach each action, and lists each with its grants', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'GET /v1/directory/members': () => json({ members: [{ id: 1, kind: 'human', name: 'owner', role: 'operator', owner: true, created_at: at }, agent(7, 'helper'), agent(8, 'builder')] }),
      'GET /v1/principals/7/manifest': () => json(manifestOf(7, 'helper', ['manage_members', 'read_audit_log'])),
      'GET /v1/principals/8/manifest': () => json(manifestOf(8, 'builder', [], ['messages.read', 'channels.create_owned'])),
    });
    const region = await open(ownerToken);
    // The summary names the count; opened, the list names the agents.
    const summary = await within(region).findByLabelText('Manage members, Agents: 1 agent');
    const details = summary.closest('details');
    if (details === null) throw new Error('no details');
    expect(within(details).getByRole('list').textContent).toContain('helper');
    expect(within(details).getByRole('list').textContent).toContain('Grants: Manage members, Read the audit log');
    // A capability that acts in a row's place counts there (channels.create_owned).
    expect(within(region).getByLabelText('Create public channels, Agents: 1 agent').closest('details')?.textContent).toContain('builder');
    // A row no agent reaches says so, and the column has no checkbox.
    const voice = cell(region, 'use_voice', 'member').closest('tr');
    expect(voice?.querySelector('td.agents')?.textContent).toBe('None');
    expect(region.querySelectorAll('td.agents input')).toHaveLength(0);
  });

  describe('Preview as this agent in the Agents column', () => {
    const holdings = [
      { id: 7, name: 'helper', holds: new Set(['manage_members']), admin: false },
      { id: 9, name: 'boss', holds: new Set(['manage_members']), admin: true },
    ];
    function matrix(who: WhoAmIResponseV1, start: (t: { id: number; name: string }) => void) {
      render(
        <PreviewEntry.Provider value={{ start, blocked: null }}>
          <PermissionMatrix doc={permissionsDoc(2)} who={who} phone={false} column="member" edits={{}} stale={false} flagged={null} busy={false} onToggle={() => undefined} agents={holdings} />
        </PreviewEntry.Provider>,
      );
    }

    it('opens the preview for an operator holding both permissions', () => {
      const start = vi.fn();
      matrix(operator, start);
      fireEvent.click(screen.getByRole('button', { name: 'Preview as this agent: helper' }));
      expect(start).toHaveBeenCalledWith({ id: 7, name: 'helper' });
    });

    it('hides an AI administrator agent from a non-owner, and shows it to the owner', () => {
      matrix(operator, () => undefined);
      expect(screen.queryByRole('button', { name: 'Preview as this agent: boss' })).toBeNull();
      cleanup();
      matrix(owner, () => undefined);
      expect(screen.getAllByRole('button', { name: 'Preview as this agent: boss' }).length).toBeGreaterThan(0);
    });

    it('is not drawn without manage_members and manage_channels', () => {
      matrix({ ...operator, permissions: ['manage_members'] }, () => undefined);
      expect(screen.queryByRole('button', { name: /Preview as this agent/ })).toBeNull();
    });
  });

  it('keeps the setup choice focusable and chooses once for two presses', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2, { setup_choice: 'pending' })),
      'PUT /v1/permissions/setup': () => new Promise<Response>(() => undefined),
    });
    await open(ownerToken);
    pressTwice(await screen.findByRole('button', { name: 'Choose open' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.method !== 'GET' && c.path === '/v1/permissions/setup')).toHaveLength(1);
    });
  });

  it('shows the profile badge, or the setup choice while it is pending', async () => {
    serve(owner, { 'GET /v1/permissions': () => json(community(2)) });
    const region = await open(ownerToken);
    expect(within(region).getByRole('region', { name: 'Member profile' }).textContent).toContain('Member profile: Community');
    cleanup();
    serve(owner, { 'GET /v1/permissions': () => json(community(2, { setup_choice: 'pending' })) });
    const pending = await open(ownerToken);
    expect(within(pending).getByRole('region', { name: 'Setup choice' }).textContent).toContain('not made yet');
    expect(within(pending).queryByRole('region', { name: 'Member profile' })).toBeNull();
  });

  it('marks each cell and limit that differs from the stored profile’s table, and none for a custom profile', async () => {
    const doc = community(2, { rows: community(2).rows.map((r) => (r.permission === 'make_member_links' ? { ...r, member: false } : r)), limits: [limits[0] as PermissionLimitV1, { limit: 'channels_per_member', value: 30, default: 10, effective: 30, ceiling: 50 }] });
    serve(owner, { 'GET /v1/permissions': () => json(doc) });
    const region = await open(ownerToken);
    const marked = () => [...region.querySelectorAll('[data-custom]')].map((m) => m.getAttribute('data-custom'));
    expect(marked()).toEqual(['make_member_links:member']);
    expect(region.querySelector('[data-custom]')?.getAttribute('title')).toBe('Differs from the Community profile.');
    // The lifetime cap the profile sets is 10, this server 30.
    const cap = region.querySelector('[data-limit="channels_per_member"]');
    expect(cap?.textContent).toContain('customized');
    expect(region.querySelector('[data-limit="member_link_allowance"]')?.textContent).not.toContain('customized');
    // An unsaved edit that departs from the table is marked as it is made.
    fireEvent.click(cell(region, 'use_voice', 'member'));
    expect(marked()).toEqual(['make_member_links:member', 'use_voice:member']);
    cleanup();
    serve(owner, { 'GET /v1/permissions': () => json({ ...doc, profile: 'custom' }) });
    const custom = await open(ownerToken);
    expect(custom.querySelectorAll('[data-custom]')).toHaveLength(0);
    expect(within(custom).getByRole('region', { name: 'Member profile' }).textContent).toContain('Custom');
  });

  it('keeps Save off until the dry run of exactly this change has answered, shows its consequences, and saves that very body', async () => {
    const answer = held<Response>();
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => answer.promise,
      'PUT /v1/permissions': () => json(community(3, { profile: 'custom' })),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'make_member_links', 'member'));
    const saveButton = within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' });
    expect(saveButton.disabled).toBe(true);
    const preview = within(region).getByRole('region', { name: 'What this changes' });
    expect(preview.textContent).toContain('Checking what this changes…');
    await waitFor(() => {
      expect(dryRuns(calls)).toHaveLength(1);
    });
    answer.resolve(
      dryAnswer(community(2, { rows: community(2).rows.map((r) => (r.permission === 'make_member_links' ? { ...r, member: false } : r)), profile: 'custom' }), {
        member_links_suspended: { links: 7, makers: { count: 3, named: [{ id: 3, name: 'ann' }, { id: 4, name: 'bob' }], others: 1 } },
        profile: { from: 'community', to: 'custom' },
      }),
    );
    await waitFor(() => {
      expect(saveButton.disabled).toBe(false);
    });
    expect(within(preview).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      'Bring new people in for members would be off.',
      'Suspends 7 open member links made by 3 people (ann, bob and 1 more).',
      'The member profile changes from Community to Custom.',
    ]);
    fireEvent.click(saveButton);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual(dryRuns(calls).map((c) => c.body));
    expect(puts(calls)[0]?.body).toEqual({ revision: 2, changes: [{ permission: 'make_member_links', role: 'member', granted: false }] });
  });

  it('runs a new dry run for each change, and Save waits for the newest', async () => {
    const answers: ((r: Response) => void)[] = [];
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () =>
        new Promise<Response>((resolve) => {
          answers.push(resolve);
        }),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await waitFor(() => {
      expect(answers).toHaveLength(1);
    });
    fireEvent.click(cell(region, 'use_camera', 'member'));
    await waitFor(() => {
      expect(answers).toHaveLength(2);
    });
    // The answer to the first change is no answer for the second.
    answers[0]?.(dryAnswer(community(2)));
    await settledHere();
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    answers[1]?.(dryAnswer(community(2)));
    await save(region);
    expect(dryRuns(calls).map((c) => c.body)).toEqual([
      { revision: 2, changes: [{ permission: 'use_voice', role: 'member', granted: false }] },
      { revision: 2, changes: [{ permission: 'use_voice', role: 'member', granted: false }, { permission: 'use_camera', role: 'member', granted: false }] },
    ]);
  });

  it('shows a refused dry run in its own words, offers no Save, and checks again on request', async () => {
    let refuse = true;
    serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => (refuse ? refusal(403, 'permission_denied', 'a message never shown', { permission: 'change_server_settings' }) : dryAnswer(community(2))),
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const preview = within(region).getByRole('region', { name: 'What this changes' });
    expect(await within(preview).findByText('You need the permission to change server settings for that. Nothing was saved.')).toBeDefined();
    expect(region.textContent).not.toContain('a message never shown');
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    refuse = false;
    fireEvent.click(within(preview).getByRole('button', { name: 'Check again' }));
    await save(region);
  });

  it('reads the document again on a stale dry run, says so, and runs the dry run again against the new revision', async () => {
    let live = community(2);
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(live),
      'PUT /v1/permissions?dry_run=1': (c) => ((c.body as { revision: number }).revision === 2 ? refusal(409, 'permissions_stale') : dryAnswer(live)),
    });
    const region = await open(ownerToken);
    live = community(3);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    expect(await within(region).findByText('The permissions changed since this page read them. Nothing was saved. They have been read again; check your changes and save again.')).toBeDefined();
    await save(region);
    expect(dryRuns(calls).map((c) => (c.body as { revision: number }).revision)).toEqual([2, 3]);
  });

  it('asks for the password once for a dry run that needs it, and the save reuses the proof', async () => {
    let proved = false;
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => (proved ? dryAnswer(community(2)) : refusal(403, 'reauth_required')),
      'PUT /v1/permissions': () => (proved ? json(community(3)) : refusal(403, 'reauth_required')),
      'POST /v1/reauth': () => {
        proved = true;
        return json({ until: later });
      },
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'use_voice', 'member'));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: password } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    await save(region);
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(calls.filter((c) => c.path === '/v1/reauth')).toHaveLength(1);
    expect(screen.queryByRole('dialog', { name: 'Confirm it is you' })).toBeNull();
    expect(puts(calls)).toHaveLength(1);
  });

  it('sets a limit, clears one back to its default, and sends the limits as one change', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => dryAnswer(community(2), { limits: [{ limit: 'member_link_allowance', old: 2, new: 1 }, { limit: 'channels_per_member', old: 10, new: 10 }] }),
      'PUT /v1/permissions': () => json(community(3)),
    });
    const region = await open(ownerToken);
    const allowance = within(region).getByRole('form', { name: 'Change Open member links per person' });
    fireEvent.change(within(allowance).getByLabelText('New value'), { target: { value: '1' } });
    fireEvent.click(within(allowance).getByRole('button', { name: 'Set Open member links per person' }));
    expect(region.querySelector('[data-limit="member_link_allowance"]')?.textContent).toContain('(unsaved: set to 1)');
    fireEvent.click(within(region).getByRole('button', { name: 'Use the default for Channels one member creates in all' }));
    // Cells wait while limits are changed: one kind of change at a time.
    expect(locked(cell(region, 'use_voice', 'member'))).toBe(true);
    await save(region);
    expect(within(region).getByRole('region', { name: 'What this changes' }).textContent).toContain('Open member links per person: from 2 to 1.');
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual([
      { revision: 2, limits: [{ limit: 'member_link_allowance', value: 1 }, { limit: 'channels_per_member', clear: true }] },
    ]);
  });

  it('says a limit above the ceiling in its own words, naming the limit, and keeps Save off', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => refusal(409, 'limit_above_ceiling', 'member_link_allowance above 5'),
    });
    const region = await open(ownerToken);
    const allowance = within(region).getByRole('form', { name: 'Change Open member links per person' });
    fireEvent.change(within(allowance).getByLabelText('New value'), { target: { value: '9' } });
    fireEvent.click(within(allowance).getByRole('button', { name: 'Set Open member links per person' }));
    expect(await within(region).findByText('“Open member links per person” can be at most 5 on this host. Nothing was saved.')).toBeDefined();
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
  });

  it('refuses a value that is not a whole number before sending anything', async () => {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(community(2)) });
    const region = await open(ownerToken);
    const allowance = within(region).getByRole('form', { name: 'Change Open member links per person' });
    fireEvent.change(within(allowance).getByLabelText('New value'), { target: { value: '-1' } });
    fireEvent.click(within(allowance).getByRole('button', { name: 'Set Open member links per person' }));
    expect(within(allowance).getByText('Enter a whole number, 0 or more.')).toBeDefined();
    await settledHere();
    expect(dryRuns(calls)).toHaveLength(0);
  });

  describe('member profile choices', () => {
    const button = (region: HTMLElement, name: string) => within(region).getByRole<HTMLButtonElement>('button', { name: `Use ${name} profile` });
    const description = (control: HTMLButtonElement) => document.getElementById(control.getAttribute('aria-describedby') ?? '');
    const capped = (ceiling: number): PermissionLimitV1[] => [{ limit: 'channels_per_member', default: 10, effective: ceiling, ceiling }];

    it.each([['Community', 10, 5], ['Workplace', 25, 10]] as const)('explains the host ceiling on the %s button before a dry run', async (name, value, ceiling) => {
      const calls = serve(owner, { 'GET /v1/permissions': () => json(community(2, { profile: 'custom', limits: capped(ceiling) })) });
      const region = await open(ownerToken);
      const control = button(region, name);
      expect(control.disabled).toBe(true);
      expect(description(control)?.textContent).toContain(`Channels one member creates in all would be set to ${String(value)}, but the host allows at most ${String(ceiling)}. Ask the host to raise the ceiling to at least ${String(value)} first.`);
      expect(button(region, 'Private').disabled).toBe(false);
      fireEvent.click(control);
      await settledHere();
      expect(dryRuns(calls)).toHaveLength(0);
    });

    it('uses the preset wording for a required operator cell and a new grant the writer lacks', async () => {
      const doc = community(2, { profile: 'custom', editable: ['member'] });
      const rows = doc.rows.map((row) => row.permission === 'use_camera' ? { ...row, member: false, operator: false } : row);
      const who = { ...settingsOperator, permissions: settingsOperator.permissions?.filter((p) => p !== 'create_private_channels') ?? [] };
      serve(who, { 'GET /v1/permissions': () => json({ ...doc, rows }) });
      const region = await open(operatorToken);
      const workplace = button(region, 'Workplace');
      expect(workplace.disabled).toBe(true);
      expect(description(workplace)?.textContent).toContain('Ask an owner to turn on “Use a camera” in the Operators column first.');
      expect(description(workplace)?.textContent).toContain('You do not hold “Create private channels” yourself, so you cannot give it to others.');
      expect(description(button(region, 'Community'))?.textContent).not.toContain('Create private channels');
    });

    it.each([
      ['disappears', { profiles: profiles.filter((p) => p.profile !== 'workplace') }],
      ['exceeds the new ceiling', { limits: capped(10) }],
    ] as const)('announces a choice that %s after a stale dry run', async (_state, fresh) => {
      let live = community(2);
      const calls = serve(owner, {
        'GET /v1/permissions': () => json(live),
        'PUT /v1/permissions?dry_run=1': () => {
          live = community(3, fresh);
          return refusal(409, 'permissions_stale');
        },
      });
      const region = await open(ownerToken);
      fireEvent.click(button(region, 'Workplace'));
      expect(await within(region).findByText('Since you read them: your choice of the Workplace profile was dropped because it can no longer be applied.')).toBeDefined();
      expect(within(region).getByText('The permissions changed since this page read them. Nothing was saved. They have been read again.')).toBeDefined();
      expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
      expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Discard changes' }).disabled).toBe(true);
      expect(dryRuns(calls)).toHaveLength(1);
      expect(puts(calls)).toHaveLength(0);
    });

    it('drops the profile when the document takes away member edits before whoami refreshes', async () => {
      let live = community(2, { editable: ['member'] });
      const calls = serve({ ...settingsOperator, permissions: [...(settingsOperator.permissions ?? []), 'use_camera'] }, {
        'GET /v1/permissions': () => json(live),
        'PUT /v1/permissions?dry_run=1': () => dryAnswer(live),
        'PUT /v1/permissions': () => {
          live = community(3, { editable: [] });
          return refusal(409, 'permissions_stale');
        },
      });
      const region = await open(operatorToken);
      fireEvent.click(button(region, 'Workplace'));
      await save(region);
      expect(await within(region).findByText(/your choice of the Workplace profile was dropped/)).toBeDefined();
      expect(within(region).getByText('The permissions changed since this page read them. Nothing was saved. They have been read again.')).toBeDefined();
      expect(within(region).queryByRole('group', { name: 'Member profiles' })).toBeNull();
      expect(within(region).queryByRole('region', { name: 'What this changes' })).toBeNull();
      expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Discard changes' }).disabled).toBe(true);
      expect(dryRuns(calls)).toHaveLength(1);
      expect(puts(calls)).toHaveLength(1);
    });
  });

  it('chooses a profile through the dry run and says what it changes', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'PUT /v1/permissions?dry_run=1': () => dryAnswer(community(2, { profile: 'workplace' }), { profile: { from: 'community', to: 'workplace' }, directory_narrowed: { count: 1, named: [{ id: 3, name: 'ann' }], others: 0 } }),
      'PUT /v1/permissions': () => json(community(3, { profile: 'workplace' })),
    });
    const region = await open(ownerToken);
    const choices = within(region).getByRole('group', { name: 'Member profiles' });
    expect(within(choices).getByRole<HTMLButtonElement>('button', { name: 'Use Community profile' }).disabled).toBe(true);
    fireEvent.click(within(choices).getByRole('button', { name: 'Use Workplace profile' }));
    await save(region);
    const preview = within(region).getByRole('region', { name: 'What this changes' });
    expect(preview.textContent).toContain('1 person (ann) no longer sees the member directory.');
    expect(preview.textContent).toContain('The member profile changes from Community to Workplace.');
    expect(await within(region).findByText('Chose the Workplace profile.')).toBeDefined();
    expect(puts(calls).map((c) => c.body)).toEqual([{ revision: 2, profile: 'workplace' }]);
  });

  it('reads the agents’ manifests once per opening, at most four at a time, not again when the permissions change', async () => {
    const agents = Array.from({ length: 9 }, (_, i) => agent(20 + i, `bot-${String(i)}`));
    let inFlight = 0;
    let most = 0;
    const routes: Record<string, Route> = {
      'GET /v1/permissions': () => json(community(2)),
      'GET /v1/directory/members': () => json({ members: agents }),
    };
    for (const a of agents) {
      routes[`GET /v1/principals/${String(a.id)}/manifest`] = async () => {
        inFlight++;
        most = Math.max(most, inFlight);
        await new Promise<void>((resolve) => setTimeout(resolve, 5));
        inFlight--;
        return json(manifestOf(a.id, a.name, ['manage_members']));
      };
    }
    const calls = serve(owner, routes);
    // Signed in, then the section alone: the Members section's agent cards
    // read manifests of their own.
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    // Let the reads the page started finish before counting.
    await act(async () => {
      await new Promise<void>((resolve) => setTimeout(resolve, 100));
    });
    calls.length = 0;
    inFlight = 0;
    most = 0;
    const section = (refresh: number) => (
      <SettingsOpen.Provider value={true}>
        <PermissionsSection who={owner} refresh={refresh} onUnauthorized={() => undefined} />
      </SettingsOpen.Provider>
    );
    const view = render(section(0));
    expect(await screen.findByLabelText('Manage members, Agents: 9 agents')).toBeDefined();
    expect(most).toBeLessThanOrEqual(4);
    expect(most).toBeGreaterThan(1);
    const manifests = () => calls.filter((c) => c.path.endsWith('/manifest')).length;
    expect(manifests()).toBe(9);
    // The permissions changed: the document is read again, the manifests are not.
    view.rerender(section(1));
    await waitFor(() => {
      expect(calls.filter((c) => c.path === '/v1/permissions').length).toBeGreaterThan(1);
    });
    await settledHere();
    expect(manifests()).toBe(9);
  });

  it('offers a reader without change_server_settings no limit form and no profile choice, and still marks what differs', async () => {
    const doc = community(2, { editable: [], limits: [limits[0] as PermissionLimitV1, { limit: 'channels_per_member', value: 30, default: 10, effective: 30, ceiling: 50 }] });
    serve(operator, { 'GET /v1/permissions': () => json(doc) });
    const region = await open(operatorToken);
    expect(within(region).queryByRole('group', { name: 'Member profiles' })).toBeNull();
    const block = within(region).getByRole('region', { name: 'Limits' });
    expect(within(block).queryByRole('form')).toBeNull();
    expect(within(block).queryByRole('button')).toBeNull();
    expect(region.querySelector('[data-limit="channels_per_member"]')?.textContent).toContain('customized');
  });

  it('on a re-read keeps a limit edit still to make, and drops one the document now holds, and a profile it now stores', async () => {
    let live = community(2);
    serve(owner, { 'GET /v1/permissions': () => json(live) });
    const region = await open(ownerToken);
    const allowance = within(region).getByRole('form', { name: 'Change Open member links per person' });
    fireEvent.change(within(allowance).getByLabelText('New value'), { target: { value: '1' } });
    fireEvent.click(within(allowance).getByRole('button', { name: 'Set Open member links per person' }));
    const socket = await events();
    // Another change elsewhere: the edit stays, marked stale.
    live = community(3, { limits: [limits[0] as PermissionLimitV1, { limit: 'channels_per_member', value: 12, default: 10, effective: 12, ceiling: 50 }] });
    socket.send(changed);
    await waitFor(() => {
      expect(region.textContent).toContain('Your unsaved changes are kept and marked');
    });
    expect(region.querySelector('[data-limit="member_link_allowance"]')?.textContent).toContain('(unsaved: set to 1)');
    // The document now holds it: no longer a change.
    live = community(4, { limits: [{ limit: 'member_link_allowance', value: 1, default: 5, effective: 1, ceiling: 5 }, limits[1] as PermissionLimitV1] });
    socket.send(changed);
    await waitFor(() => {
      expect(region.querySelector('[data-limit="member_link_allowance"]')?.textContent).not.toContain('unsaved');
    });
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save changes' }).disabled).toBe(true);
    // A profile chosen, then stored by someone else: the choice goes.
    fireEvent.click(within(region).getByRole('button', { name: 'Use Workplace profile' }));
    expect(within(region).getByRole('button', { name: 'Use Workplace profile' }).getAttribute('aria-pressed')).toBe('true');
    live = community(5, { profile: 'workplace' });
    socket.send(changed);
    await waitFor(() => {
      expect(within(region).getByRole('region', { name: 'Member profile' }).textContent).toContain('Workplace');
    });
    expect(within(region).queryByRole('region', { name: 'What this changes' })).toBeNull();
  });

  it('warns how many channels members created this week, read once when the page opens', async () => {
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(community(2)),
      'GET /v1/audit/permissions': () => json({ category: 'permissions', events: [], activity: { member_channels_created_7d: 4 } }),
    });
    const region = await open(ownerToken);
    const warnings = await within(region).findByRole('list', { name: 'Warnings about these permissions' });
    expect(warnings.textContent).toContain('Members created 4 channels this week.');
    fireEvent.click(cell(region, 'use_voice', 'member'));
    await save(region);
    expect(calls.filter((c) => c.path === '/v1/audit/permissions')).toHaveLength(1);
  });

  it('says nothing of the channels made this week when there are none, or without read_audit_log', async () => {
    const calls = serve(settingsOperator, {
      'GET /v1/permissions': () => json(community(2, { editable: ['member'] })),
      'GET /v1/audit/permissions': () => json({ category: 'permissions', events: [], activity: { member_channels_created_7d: 4 } }),
    });
    const region = await open(operatorToken);
    await settledHere();
    expect(region.textContent).not.toContain('channels this week');
    expect(calls.filter((c) => c.path === '/v1/audit/permissions')).toHaveLength(0);
  });
});

const settledHere = () =>
  act(async () => {
    for (let hop = 0; hop < 3; hop++) await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });

describe('a save whose answer was lost (issue #3934)', () => {
  it('says it cannot tell, reads the document again and sends once', async () => {
    let saved = false;
    const without = memberRights.filter((p) => p !== 'use_voice' && p !== 'share_screen');
    const calls = serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(saved ? 3 : 2, saved ? { member: without } : {})),
      'PUT /v1/permissions': () => {
        saved = true;
        return Promise.reject(new TypeError('cut'));
      },
    });
    const region = await open(ownerToken);
    fireEvent.click(cell(region, 'share_screen', 'member'));
    await save(region);
    expect(await within(region).findByText('No answer from the server. This page cannot tell whether it was saved.')).toBeTruthy();
    await waitFor(() => {
      expect(cell(region, 'share_screen', 'member').checked).toBe(false);
    });
    expect(puts(calls)).toHaveLength(1);
  });
});
