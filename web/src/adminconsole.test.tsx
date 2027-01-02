// The administration console and its Server section (ADR-014 design §10,
// issue #1018), against a fake conchd (fetch) and a fake WebSocket: who is
// shown the area and what a member sees instead, each Server control's
// enabled, disabled and refused states, the setup card's three choices, the
// recent proof, the invite list with other_channels, an unknown permission,
// the live signal, and the first-owner setup choice with the "Who can
// invite" line (#2676). No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { AdminConsole } from './AdminConsole';
import { InviteSettings } from './InviteSettings';
import { canDo, memberLine, permissionName, readRefusalLine } from './admin/permissions';
import { presetChanges } from './admin/ServerSection';
import { channelsLine } from './admin/InvitesList';
import { WhoCanInvite } from './admin/JoiningPanel';
import { hiddenDirectorySentence, setupChoices } from './admin/SetupChoiceCard';
import { parseEventFrame } from './agents/frames';
import type { Permission, PermissionsResponseV1, PermissionsWarning, SetupChoice } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';
import type { RecoveryRequestV1 } from './schema/generated';
import { held, pressTwice } from './pressTwice.testing';

const origin = 'http://127.0.0.1:8080';
const key = 'conch.web.token';
const at = '2026-10-23T12:00:00.000Z';
const later = '2099-10-23T12:00:00.000Z';
const ownerToken = 'conch_owner_session_token';
const operatorToken = 'conch_operator_session_token';
const memberToken = 'conch_member_secret_token';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const password = 'the owner passphrase here';

const memberRights: Permission[] = ['create_public_channels', 'create_private_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen'];
const personalRights: Permission[] = ['use_voice', 'share_screen'];
const operatorRights: Permission[] = [...memberRights, 'manage_members', 'act_as_members', 'manage_channels'];
const auth = { scope: 'full', password_set: true, totp_enrolled: false, setup_complete: true, expires_at: later, idle_expires_at: later } as const;

const owner: WhoAmIResponseV1 = {
  id: 1,
  kind: 'human',
  name: 'owner',
  role: 'operator',
  owner: true,
  identity_class: 'operator',
  may_invite: true,
  permissions: [...operatorRights, 'change_server_settings', 'read_audit_log'],
  permissions_revision: 1,
  auth,
};
// An operator without change_server_settings (the default for operators).
const operator: WhoAmIResponseV1 = { ...owner, id: 2, name: 'operator-1', owner: false, permissions: operatorRights };
// An operator the owner gave change_server_settings.
const settingsOperator: WhoAmIResponseV1 = { ...operator, permissions: [...operatorRights, 'change_server_settings'] };
const member: WhoAmIResponseV1 = {
  id: 3,
  kind: 'human',
  name: 'member-1',
  role: 'member',
  identity_class: 'member',
  permissions: ['create_public_channels', 'create_private_channels', 'make_member_links', 'use_voice'],
  permissions_revision: 1,
  auth: { scope: 'full', password_set: true, setup_complete: true },
};

const channelList = { channels: [{ id: 1, name: 'channel-a', created_at: at }] };

const joinSettings = {
  settings: {
    open_joining: 'off',
    guests_enabled: false,
    joining_paused: false,
    join_voice: true,
    max_guests: 10,
    max_guests_per_address: 3,
    guest_idle_seconds: 3600,
    guest_absolute_seconds: 86400,
    open_channels: ['channel-a'],
    open_signup: false,
    member_link_default_expiry_seconds: 604800,
  },
  server_name: 'conch.example',
  live_guests: 0,
  warnings: [],
};

function rows(memberOn: readonly Permission[]) {
  const all: Permission[] = [...operatorRights, 'change_server_settings', 'read_audit_log'];
  return all.map((permission) => ({ permission, member: memberOn.includes(permission), operator: !['change_server_settings', 'read_audit_log'].includes(permission) }));
}

function permissionsDoc(revision: number, memberOn: readonly Permission[] = memberRights): PermissionsResponseV1 {
  return {
    revision,
    rows: rows(memberOn),
    presets: [
      // As a server from before member profiles sends them.
      { preset: 'personal', member: personalRights },
      { preset: 'group', member: memberRights },
    ],
    editable: ['member'],
    warnings: [],
    updated_at: at,
  };
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const refusal = (status: number, code: string, message = 'refused', more: Record<string, unknown> = {}) => json({ code, message, ...more }, status);

interface Call {
  readonly method: string;
  readonly path: string;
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

function serve(who: WhoAmIResponseV1 | (() => WhoAmIResponseV1), routes: Record<string, Route> = {}): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      const path = new URL(raw, origin).pathname;
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      const call = { method, path, body };
      calls.push(call);
      const route = routes[`${method} ${path}`];
      if (route !== undefined) return route(call);
      if (path === '/v1/whoami') return json(typeof who === 'function' ? who() : who);
      if (path === '/v1/channels') return json(channelList);
      if (path === '/v1/ws-tickets') return json({ ticket: ticketValue, expires_at: at }, 201);
      if (path === '/v1/join/settings' && method === 'GET') return json(joinSettings);
      if (path === '/v1/invites/settings' && method === 'GET') return json({ paused: false });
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

async function signedIn(token: string) {
  window.sessionStorage.setItem(key, token);
  const view = render(<App origin={origin} />);
  fireEvent.click(await screen.findByRole('button', { name: /^Settings(?:,|$)/ }));
  return view;
}

// joining opens the Server section's Joining panel.
async function joining(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByRole('button', { name: 'Joining' }));
  const region = screen.getByRole('region', { name: 'Joining' });
  await within(region).findByLabelText(/Open sign-up/);
  return region;
}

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

describe('who is shown the console', () => {
  it('shows a member a one-line summary of their rights from whoami, and no console', async () => {
    serve(member);
    await signedIn(memberToken);
    expect(await screen.findByText('You can create channels and make member links. Voice is on.')).toBeDefined();
    expect(screen.queryByRole('heading', { name: 'Server administration' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Joining' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Reports' })).toBeNull();
  });

  it('shows an operator and the owner the console with the sections that exist, Server first', async () => {
    serve(operator);
    await signedIn(operatorToken);
    expect(await screen.findByRole('heading', { name: 'Server administration' })).toBeDefined();
    expect(await screen.findByRole('button', { name: 'Joining' })).toBeDefined();
    // Reports and Roles and permissions are built; Members and Channels are not,
    // and so are not listed.
    expect(screen.getByRole('button', { name: 'Reports' })).toBeDefined();
    const console_ = screen.getByRole('heading', { name: 'Server administration' }).parentElement;
    if (console_ === null) throw new Error('no console');
    for (const name of ['Members', 'Channels']) expect(within(console_).queryByRole('button', { name })).toBeNull();
    cleanup();
    serve(owner);
    await signedIn(ownerToken);
    expect(await screen.findByRole('heading', { name: 'Server administration' })).toBeDefined();
  });
});

describe('password recovery administration', () => {
  const requests = '/v1/password/recovery/requests';
  const instructions = '/v1/password/recovery/instructions';
  const pending: RecoveryRequestV1 = { id: 8, name: 'Ada', address: '192.0.2.42', at };
  const queue = () => screen.getByRole('group', { name: 'Pending recovery requests' });

  it('reads an empty queue on open, refreshes on reopen and shows a pending badge and request details', async () => {
    let items: RecoveryRequestV1[] = [];
    const calls = serve(operator, {
      [`GET ${requests}`]: () => json({ requests: items }),
      'GET /v1/notices/mine': () => json({ notices: [{ id: 10, kind: 'recovery_requested', by_name: '', at }] }),
    });
    await signedIn(operatorToken);
    expect(await within(queue()).findByText('No pending recovery requests.')).toBeDefined();
    expect(screen.getAllByText('A member requested password help. Open Recovery requests in server administration.').length).toBeGreaterThan(0);
    expect(screen.queryByLabelText('Recovery instructions')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^Close$/ }));
    items = [pending];
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }));
    expect(await within(queue()).findByText('Ada')).toBeDefined();
    expect(within(queue()).getByText(/192\.0\.2\.42/)).toBeDefined();
    expect(screen.getByText('1 pending')).toBeDefined();
    expect(calls.filter((call) => call.path === requests)).toHaveLength(2);
  });

  it('hides the queue and never reads it without act_as_members', async () => {
    const calls = serve({ ...operator, permissions: ['change_server_settings'] }, {
      [`GET ${instructions}`]: () => json({ instructions: 'Get in touch', operator_help: '' }),
    });
    await signedIn(operatorToken);
    expect((await screen.findByDisplayValue('Get in touch')).tagName).toBe('TEXTAREA');
    expect(screen.queryByRole('group', { name: 'Pending recovery requests' })).toBeNull();
    expect(calls.some((call) => call.path === requests)).toBe(false);
  });

  it('shows the pending badge on the phone menu and moves focus when opening and leaving the queue', async () => {
    vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: true, addEventListener: () => undefined, removeEventListener: () => undefined })));
    serve(operator, { [`GET ${requests}`]: () => json({ requests: [pending] }) });
    await signedIn(operatorToken);
    const open = await screen.findByRole('button', { name: 'Recovery requests 1 pending' });
    fireEvent.click(open);
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Recovery requests' }));
    expect(await within(queue()).findByText('Ada')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Back to administration' }));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: /^Recovery requests/ }));
  });

  it('confirms identity, reauthenticates and shows the issued reset link only until Done', async () => {
    let proved = false;
    const code = 'reset-link-recovery-test';
    const calls = serve(owner, {
      [`GET ${requests}`]: () => json({ requests: [pending] }),
      [`POST ${requests}/8/issue`]: () => proved
        ? json({ sign_in_link: { id: 22, principal_id: 3, created_by: 1, created_at: at, expires_at: later, purpose: 'reset' }, code }, 201)
        : refusal(403, 'reauth_required'),
      'POST /v1/reauth': () => {
        proved = true;
        return json({ until: later });
      },
    });
    await signedIn(ownerToken);
    const open = await within(queue()).findByRole('button', { name: 'Issue reset link for Ada' });
    fireEvent.click(open);
    const form = within(queue()).getByRole('form', { name: 'Issue a reset link for Ada' });
    expect(within(form).getByText(/Verify Ada’s identity outside Conch/)).toBeDefined();
    const cancel = within(form).getByRole('button', { name: 'Cancel' });
    expect(document.activeElement).toBe(cancel);
    fireEvent.click(cancel);
    expect(document.activeElement).toBe(open);
    fireEvent.click(open);
    fireEvent.click(within(queue()).getByRole('button', { name: 'Make link' }));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: password } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    const secret = await within(queue()).findByRole('group', { name: 'Reset link for Ada' });
    expect(document.body.innerHTML).not.toContain(code);
    expect(within(queue()).getByText('No pending recovery requests.')).toBeDefined();
    fireEvent.click(within(secret).getByRole('button', { name: 'Reveal' }));
    expect(within(secret).getByLabelText<HTMLInputElement>('Reset link for Ada').value).toBe(`${origin}/app/#/signin/${code}`);
    fireEvent.click(within(secret).getByRole('button', { name: 'Done' }));
    expect(document.body.innerHTML).not.toContain(code);
    expect(document.activeElement).toBe(queue());
    expect(calls.filter((call) => call.path === `${requests}/8/issue`).map((call) => call.body)).toEqual([undefined, undefined]);
  });

  it('dismisses a request and updates the badge, with no reset link issued', async () => {
    const calls = serve(operator, {
      [`GET ${requests}`]: () => json({ requests: [pending] }),
      [`DELETE ${requests}/8`]: () => new Response(null, { status: 204 }),
    });
    await signedIn(operatorToken);
    fireEvent.click(await within(queue()).findByRole('button', { name: 'Dismiss request for Ada' }));
    expect(await within(queue()).findByText('Dismissed the request for Ada.')).toBeDefined();
    expect(within(queue()).getByText('No pending recovery requests.')).toBeDefined();
    expect(screen.queryByText('1 pending')).toBeNull();
    expect(calls.filter((call) => call.path.startsWith(`${requests}/`)).map((call) => call.method)).toEqual(['DELETE']);
  });

  it('edits and clears the public instructions as plain text', async () => {
    const calls = serve(settingsOperator, {
      [`GET ${instructions}`]: () => json({ instructions: 'Ask the operator', operator_help: '' }),
      [`PUT ${instructions}`]: () => new Response(null, { status: 204 }),
    });
    await signedIn(operatorToken);
    const field = await screen.findByDisplayValue('Ask the operator');
    const save = screen.getByRole<HTMLButtonElement>('button', { name: 'Save recovery instructions' });
    fireEvent.change(field, { target: { value: '🍀'.repeat(513) } });
    expect(save.disabled).toBe(true);
    expect(screen.getByText('Use at most 2048 bytes.')).toBeDefined();
    const text = 'Use Signal.\n<em>Ask for Ada</em>';
    fireEvent.change(field, { target: { value: text } });
    fireEvent.click(save);
    expect(await screen.findByText('Recovery instructions saved.')).toBeDefined();
    fireEvent.change(field, { target: { value: '' } });
    fireEvent.click(save);
    expect(await screen.findByText('Recovery instructions cleared.')).toBeDefined();
    expect(calls.filter((call) => call.method === 'PUT' && call.path === instructions).map((call) => call.body)).toEqual([
      { instructions: text }, { instructions: '' },
    ]);
  });

  // Save is off again once the text is saved, so the line that says so takes the focus.
  it('keeps Save recovery instructions focusable, sends one request, then focuses the line that says it saved', async () => {
    let answer: (r: Response) => void = () => undefined;
    const calls = serve(settingsOperator, {
      [`GET ${instructions}`]: () => json({ instructions: 'Ask the operator', operator_help: '' }),
      [`PUT ${instructions}`]: () => new Promise<Response>((resolve) => { answer = resolve; }),
    });
    await signedIn(operatorToken);
    fireEvent.change(await screen.findByDisplayValue('Ask the operator'), { target: { value: 'Use Signal.' } });
    pressTwice(screen.getByRole('button', { name: 'Save recovery instructions' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.method === 'PUT' && c.path === instructions)).toHaveLength(1);
    });
    answer(new Response(null, { status: 204 }));
    const line = await screen.findByText('Recovery instructions saved.');
    await waitFor(() => {
      expect(document.activeElement).toBe(line);
    });
  });

  it('keeps Dismiss focusable and sends one request for two presses', async () => {
    const calls = serve(operator, {
      [`GET ${requests}`]: () => json({ requests: [pending] }),
      [`DELETE ${requests}/8`]: () => held(),
    });
    await signedIn(operatorToken);
    pressTwice(await within(queue()).findByRole('button', { name: 'Dismiss request for Ada' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1);
    });
  });});

describe('the Server section', () => {
  it('shows the server name as read-only text with the host line', async () => {
    serve(owner);
    await signedIn(ownerToken);
    const group = await screen.findByRole('group', { name: 'Server settings' });
    expect(await within(group).findByText('conch.example')).toBeDefined();
    expect(within(group).getByText(/Set on the server’s host/).textContent).toContain('--server-name');
    expect(within(group).queryByLabelText(/server name/i)).toBeNull();
  });

  it('disables every write, with the reason, for an operator without change_server_settings', async () => {
    serve(operator);
    await signedIn(operatorToken);
    const region = await joining();
    expect(within(region).getByText('Needs the permission to change server settings.')).toBeDefined();
    expect(within(region).getByLabelText<HTMLInputElement>(/Open sign-up/).disabled).toBe(true);
    expect(within(region).getByLabelText<HTMLInputElement>('Pause joining from the address').disabled).toBe(true);
    expect(within(region).getByLabelText<HTMLInputElement>('Default link expiry (hours, 0 for none)').disabled).toBe(true);
    expect(within(region).getByLabelText<HTMLInputElement>('#channel-a').matches(':disabled')).toBe(true);
    expect(within(region).getByRole<HTMLButtonElement>('button', { name: 'Save joining' }).disabled).toBe(true);
    // Pausing every invite is manage_members's, which this operator holds.
    expect(within(region).getByLabelText<HTMLInputElement>(/^Pause all invites/).disabled).toBe(false);
  });

  it('disables the invite brake, with the reason, for a caller without manage_members', async () => {
    serve({ ...settingsOperator, permissions: [...memberRights, 'change_server_settings'] });
    await signedIn(operatorToken);
    const region = await joining();
    expect(within(region).getByLabelText<HTMLInputElement>(/^Pause all invites/).disabled).toBe(true);
    expect(within(region).getByText('Needs the permission to manage members.')).toBeDefined();
    expect(within(region).getByLabelText<HTMLInputElement>(/Open sign-up/).disabled).toBe(false);
  });

  it('saves an unrelated change when the server’s default link expiry is not a whole number of hours, leaving the expiry untouched', async () => {
    const calls = serve(settingsOperator, {
      'GET /v1/join/settings': () => json({ ...joinSettings, settings: { ...joinSettings.settings, member_link_default_expiry_seconds: 5400 } }),
      'PUT /v1/join/settings': () => json({ ...joinSettings, settings: { ...joinSettings.settings, joining_paused: true, member_link_default_expiry_seconds: 5400 } }),
    });
    await signedIn(operatorToken);
    const region = await joining();
    expect(within(region).getByLabelText<HTMLInputElement>('Default link expiry (hours, 0 for none)').value).toBe('1.5');
    fireEvent.click(within(region).getByLabelText('Pause joining from the address'));
    fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
    expect(await within(region).findByText('Saved.')).toBeDefined();
    // A patch: the field is not named, so the server keeps its 5400 s.
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ joining_paused: true });
    // An edited one is still checked.
    fireEvent.change(within(region).getByLabelText('Default link expiry (hours, 0 for none)'), { target: { value: '1.25' } });
    fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
    expect(await within(region).findByText('The default link expiry is a whole number of hours, or 0 for none.')).toBeDefined();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(1);
  });

  it('sends only what changed to PUT /v1/join/settings for an operator who holds change_server_settings', async () => {
    const calls = serve(settingsOperator, {
      'PUT /v1/join/settings': () => json({ ...joinSettings, settings: { ...joinSettings.settings, open_signup: true, member_link_default_expiry_seconds: 86400 } }),
    });
    await signedIn(operatorToken);
    const region = await joining();
    fireEvent.click(within(region).getByLabelText(/Open sign-up/));
    fireEvent.change(within(region).getByLabelText('Default link expiry (hours, 0 for none)'), { target: { value: '24' } });
    fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ open_signup: true, member_link_default_expiry_seconds: 86400 });
  });

  it('shows no_default_channel, and open_signup_on from the permissions document', async () => {
    serve(owner, {
      'GET /v1/join/settings': () => json({ ...joinSettings, warnings: ['no_default_channel'] }),
      'GET /v1/permissions': () => json({ ...permissionsDoc(2), warnings: ['open_signup_on'] }),
    });
    await signedIn(ownerToken);
    expect(await screen.findByText(/lets anyone make an account/)).toBeDefined();
    await joining();
    expect(screen.getByText(/No channel is a default channel/)).toBeDefined();
  });

  it('shows a permission_denied refusal by its code and the permission it names, not by its message', async () => {
    serve(settingsOperator, {
      'PUT /v1/join/settings': () => refusal(403, 'permission_denied', 'some wording that must not be parsed', { permission: 'change_server_settings' }),
    });
    await signedIn(operatorToken);
    const region = await joining();
    fireEvent.click(within(region).getByLabelText('Pause joining from the address'));
    fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
    expect(await within(region).findByText('You need the permission to change server settings for that. Nothing was changed.')).toBeDefined();
    expect(within(region).queryByText(/some wording/)).toBeNull();
  });

  it('opens the Reauth overlay for a reauth_required answer, then sends the change once more', async () => {
    let proved = false;
    const calls = serve(owner, {
      'PUT /v1/join/settings': () => (proved ? json({ ...joinSettings, settings: { ...joinSettings.settings, joining_paused: true } }) : refusal(403, 'reauth_required')),
      'POST /v1/reauth': () => {
        proved = true;
        return json({ until: later });
      },
    });
    await signedIn(ownerToken);
    const region = await joining();
    fireEvent.click(within(region).getByLabelText('Pause joining from the address'));
    fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm it is you' });
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: password } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }));
    expect(await within(region).findByText('Saved.')).toBeDefined();
    expect(calls.filter((c) => c.method === 'PUT' && c.path === '/v1/join/settings').map((c) => c.body)).toEqual([{ joining_paused: true }, { joining_paused: true }]);
  });
});

describe('refusals use the page’s words, never the server’s', () => {
  const hostile = '<img src=x onerror=alert(1)> pay me at evil.example now';

  it('does not show the message of a join_policy_conflict or an invalid_request', async () => {
    for (const code of ['join_policy_conflict', 'invalid_request', 'permissions_conflict'] as const) {
      serve(settingsOperator, { 'PUT /v1/join/settings': () => refusal(code === 'permissions_conflict' ? 409 : 409, code, hostile) });
      const { container } = await signedIn(operatorToken);
      const region = await joining();
      fireEvent.click(within(region).getByLabelText('Pause joining from the address'));
      fireEvent.click(within(region).getByRole('button', { name: 'Save joining' }));
      await within(region).findByText(/Nothing was changed\.$/);
      expect(container.innerHTML).not.toContain('evil.example');
      expect(container.querySelector('img')).toBeNull();
      cleanup();
      window.sessionStorage.clear();
    }
  });

  it('does not show the message of a refused preset', async () => {
    serve(owner, {
      'GET /v1/permissions': () => json(permissionsDoc(1)),
      'PUT /v1/permissions': () => refusal(409, 'permissions_conflict', hostile),
    });
    const { container } = await signedIn(ownerToken);
    fireEvent.click(await screen.findByRole('button', { name: 'Personal server' }));
    fireEvent.click(within(screen.getByRole('group', { name: 'Apply Personal server' })).getByRole('button', { name: 'Apply Personal server' }));
    expect(await screen.findByText('That change would break a rule of the permissions. Nothing was changed.')).toBeDefined();
    expect(container.innerHTML).not.toContain('evil.example');
  });
});

describe('the setup card', () => {
  async function card(routes: Record<string, Route> = {}, revision = 1) {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(revision)), ...routes });
    await signedIn(ownerToken);
    return calls;
  }

  it('is not shown once the revision has moved', async () => {
    await card({}, 2);
    await screen.findByRole('group', { name: 'Server settings' });
    await screen.findByText(/Members see:/);
    expect(screen.queryByText('How will this server be used?')).toBeNull();
  });

  it('shows what Personal changes, applies it against the revision read, and disappears when the revision moves', async () => {
    const calls = await card({ 'PUT /v1/permissions': () => json(permissionsDoc(2, personalRights)) });
    expect(await screen.findByText('How will this server be used?')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Personal server' }));
    const ask = screen.getByRole('group', { name: 'Apply Personal server' });
    expect(ask.textContent).toContain('Members lose: create public channels, create private channels, make member links, see everyone on the server.');
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
    fireEvent.click(within(ask).getByRole('button', { name: 'Apply Personal server' }));
    await waitFor(() => {
      expect(screen.queryByText('How will this server be used?')).toBeNull();
    });
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ revision: 1, preset: 'personal' });
    // The summary lines follow the document.
    expect(await screen.findByText(/only people they share a channel with/)).toBeDefined();
  });

  it('applies Group, which the members already match: nothing changes, the revision stays, and the card is put away for good', async () => {
    const calls = await card({ 'PUT /v1/permissions': () => json(permissionsDoc(1)) });
    fireEvent.click(await screen.findByRole('button', { name: 'Group server' }));
    const ask = screen.getByRole('group', { name: 'Apply Group server' });
    expect(ask.textContent).toContain('already matches what members may do, so nothing changes.');
    expect(ask.textContent).not.toContain('record');
    fireEvent.click(within(ask).getByRole('button', { name: 'Apply Group server' }));
    await waitFor(() => {
      expect(screen.queryByText('How will this server be used?')).toBeNull();
    });
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ revision: 1, preset: 'group' });
    // The server is still at revision 1, and a fresh page does not ask again.
    cleanup();
    await card({}, 1);
    await screen.findByText(/Members see:/);
    expect(screen.queryByText('How will this server be used?')).toBeNull();
  });

  it('applies nothing when the question is cancelled', async () => {
    const calls = await card();
    fireEvent.click(await screen.findByRole('button', { name: 'Group server' }));
    fireEvent.click(within(screen.getByRole('group', { name: 'Apply Group server' })).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('group', { name: 'Apply Group server' })).toBeNull();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
    expect(screen.getByText('How will this server be used?')).toBeDefined();
  });

  it('dismisses with Decide later, for this browser, and sends nothing', async () => {
    const calls = await card();
    fireEvent.click(await screen.findByRole('button', { name: 'Decide later' }));
    expect(screen.queryByText('How will this server be used?')).toBeNull();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
    cleanup();
    await card();
    await screen.findByText(/Members see:/);
    expect(screen.queryByText('How will this server be used?')).toBeNull();
  });

  it('closes the confirmation when change_server_settings goes, and sends no write, even after it returns', async () => {
    let who: WhoAmIResponseV1 = owner;
    const calls = serve(() => who, { 'GET /v1/permissions': () => json(permissionsDoc(1)) });
    window.sessionStorage.setItem(key, ownerToken);
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Personal server' }));
    expect(screen.getByRole('group', { name: 'Apply Personal server' })).toBeDefined();
    await waitFor(() => {
      expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const s of FakeSocket.all) s.open();
    const events = FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'));
    // Another owner clears this one's owner mark.
    who = { ...operator, id: owner.id };
    events?.send({ schema: 'conch.permissions_changed.v1' });
    await waitFor(() => {
      expect(screen.queryByRole('group', { name: 'Apply Personal server' })).toBeNull();
    });
    expect(screen.queryByRole('button', { name: 'Apply Personal server' })).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Personal server' }).disabled).toBe(true);
    // The permission comes back: the question is not still pending.
    who = owner;
    events?.send({ schema: 'conch.permissions_changed.v1' });
    await waitFor(() => {
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Personal server' }).disabled).toBe(false);
    });
    expect(screen.queryByRole('group', { name: 'Apply Personal server' })).toBeNull();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
  });

  it('offers the presets, disabled with the reason, to an operator without change_server_settings', async () => {
    serve(operator, { 'GET /v1/permissions': () => json(permissionsDoc(1)) });
    await signedIn(operatorToken);
    const personal = await screen.findByRole<HTMLButtonElement>('button', { name: 'Personal server' });
    expect(personal.disabled).toBe(true);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Group server' }).disabled).toBe(true);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Decide later' }).disabled).toBe(false);
    expect(screen.getAllByText('Needs the permission to change server settings.').length).toBeGreaterThan(0);
  });

  it('says a stale revision plainly and reads the document again', async () => {
    // The document moves once the write is refused: every read before it
    // (the owner's setup-choice card reads it too) answers revision 1.
    let refused = false;
    await card({
      'GET /v1/permissions': () => json(permissionsDoc(refused ? 3 : 1)),
      'PUT /v1/permissions': () => {
        refused = true;
        return refusal(409, 'permissions_stale', 'stale');
      },
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Group server' }));
    fireEvent.click(within(screen.getByRole('group', { name: 'Apply Group server' })).getByRole('button', { name: 'Apply Group server' }));
    expect(await screen.findByText('The permissions changed since this page read them. Nothing was changed.')).toBeDefined();
    await waitFor(() => {
      expect(screen.queryByText('How will this server be used?')).toBeNull();
    });
  });
});

describe('the invites', () => {
  const link = {
    id: 7,
    kind: 'member',
    created_by: 5,
    created_by_name: 'operator-2',
    created_at: at,
    expires_at: later,
    uses: 2,
    joiners: 2,
    channels: [{ id: 1, name: 'channel-a' }],
    other_channels: 2,
    credential_lifetime_seconds: 0,
  };

  it('lists each link with its maker, its joiners and the other channels as a count, and closes one', async () => {
    let closed = false;
    const calls = serve(owner, {
      'GET /v2/invites': () => json({ invites: closed ? [{ ...link, closed_at: at }] : [link] }),
      'GET /v2/invites/7/joiners': () => json({ joiners: [{ id: 30, name: 'member-1', created_at: at, disabled: false }] }),
      'DELETE /v1/invites/7': () => {
        closed = true;
        return new Response(null, { status: 204 });
      },
    });
    await signedIn(ownerToken);
    const region = await joining();
    const list = await within(region).findByRole('list', { name: 'Member links' });
    expect(list.textContent).toContain('made by operator-2');
    expect(list.textContent).toContain('2 joiners');
    expect(list.textContent).toContain('#channel-a and 2 other channels');
    fireEvent.click(within(list).getByRole('button', { name: 'Show joiners of link 7' }));
    expect(await within(list).findByRole('list', { name: 'Joiners of link 7' })).toBeDefined();
    fireEvent.click(within(list).getByRole('button', { name: 'Close link 7' }));
    expect(await within(region).findByText('Link #7 is closed.')).toBeDefined();
    expect(calls.some((c) => c.method === 'DELETE' && c.path === '/v1/invites/7')).toBe(true);
  });

  it('shows a server refusal of a close by its permission', async () => {
    serve(owner, {
      'GET /v2/invites': () => json({ invites: [link] }),
      'DELETE /v1/invites/7': () => refusal(403, 'permission_denied', 'no', { permission: 'manage_members' }),
    });
    await signedIn(ownerToken);
    const region = await joining();
    fireEvent.click(await within(region).findByRole('button', { name: 'Close link 7' }));
    expect(await within(region).findByText('You need the permission to manage members for that. The link was not closed.')).toBeDefined();
  });

  describe('Disable joiners', () => {
    const disableRoute = (count: number): Route => (c) => json({ dry_run: (c.body as { dry_run: boolean }).dry_run, count, principal_ids: [30, 31] });
    const sent = (calls: Call[]) => calls.filter((c) => c.path === '/v1/invites/7/disable-joiners').map((c) => c.body);

    it('is offered to a holder of manage_members only, and only where someone joined', async () => {
      serve(owner, { 'GET /v2/invites': () => json({ invites: [link, { ...link, id: 8, joiners: 0 }] }) });
      await signedIn(ownerToken);
      const list = await within(await joining()).findByRole('list', { name: 'Member links' });
      expect(within(list).getByRole('button', { name: 'Disable joiners of link 7' })).toBeDefined();
      expect(within(list).queryByRole('button', { name: 'Disable joiners of link 8' })).toBeNull();
      cleanup();
      serve({ ...member, permissions: [...memberRights, 'make_member_links'] }, { 'GET /v2/invites': () => json({ invites: [{ ...link, created_by: 3 }] }) });
      window.sessionStorage.clear();
      await signedIn(memberToken);
      expect(screen.queryByRole('button', { name: /Disable joiners/ })).toBeNull();
    });

    it('does a dry run, then asks, then sends once, and the link is closed too', async () => {
      let closed = false;
      const calls = serve(owner, {
        'GET /v2/invites': () => json({ invites: [closed ? { ...link, closed_at: at } : link] }),
        'POST /v1/invites/7/disable-joiners': (c) => {
          if (!(c.body as { dry_run: boolean }).dry_run) closed = true;
          return disableRoute(2)(c);
        },
      });
      await signedIn(ownerToken);
      const region = await joining();
      fireEvent.click(await within(region).findByRole('button', { name: 'Disable joiners of link 7' }));
      const ask = await within(region).findByRole('group', { name: 'Disable joiners of link 7' });
      expect(ask.textContent).toContain('signs out and disables 2 people');
      expect(ask.textContent).toContain('closes the link too');
      expect(sent(calls)).toEqual([{ dry_run: true }]);
      fireEvent.click(within(ask).getByRole('button', { name: 'Disable 2 people' }));
      expect(await within(region).findByText('Disabled 2 people.')).toBeDefined();
      expect(sent(calls)).toEqual([{ dry_run: true }, { dry_run: false }]);
      expect(within(region).queryByRole('group', { name: 'Disable joiners of link 7' })).toBeNull();
      await waitFor(() => {
        expect(within(region).queryByRole('button', { name: 'Close link 7' })).toBeNull();
      });
    });

    it('sends nothing when the question is cancelled, and hands focus back', async () => {
      const calls = serve(owner, { 'GET /v2/invites': () => json({ invites: [link] }), 'POST /v1/invites/7/disable-joiners': disableRoute(2) });
      await signedIn(ownerToken);
      const region = await joining();
      const open = await within(region).findByRole('button', { name: 'Disable joiners of link 7' });
      fireEvent.click(open);
      fireEvent.click(await within(region).findByRole('button', { name: 'Cancel' }));
      expect(within(region).queryByRole('group', { name: 'Disable joiners of link 7' })).toBeNull();
      expect(document.activeElement).toBe(open);
      expect(sent(calls)).toEqual([{ dry_run: true }]);
    });

    it('closes the question when manage_members goes, and sends nothing more', async () => {
      let rights: Permission[] = [...(owner.permissions ?? [])];
      const calls = serve(() => ({ ...owner, owner: false, permissions: rights, permissions_revision: rights.length }), {
        'GET /v2/invites': () => json({ invites: [link] }),
        'POST /v1/invites/7/disable-joiners': disableRoute(2),
      });
      await signedIn(ownerToken);
      const region = await joining();
      fireEvent.click(await within(region).findByRole('button', { name: 'Disable joiners of link 7' }));
      await within(region).findByRole('group', { name: 'Disable joiners of link 7' });
      await waitFor(() => {
        expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
      });
      for (const s of FakeSocket.all) s.open();
      rights = rights.filter((r) => r !== 'manage_members');
      FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'))?.send({ schema: 'conch.permissions_changed.v1' });
      await waitFor(() => {
        expect(within(region).queryByRole('group', { name: 'Disable joiners of link 7' })).toBeNull();
      });
      expect(within(region).queryByRole('button', { name: /Disable joiners/ })).toBeNull();
      expect(sent(calls)).toEqual([{ dry_run: true }]);
    });

    it.each([
      ['permission_denied', { permission: 'manage_members' }, 'You need the permission to manage members for that. No one was disabled.'],
      ['invite_not_found', {}, 'The server refused. No one was disabled.'],
      ['invalid_request', {}, 'The server did not take that. No one was disabled.'],
    ])('shows a refusal of the send by its code: %s', async (code, more, words) => {
      const calls = serve(owner, {
        'GET /v2/invites': () => json({ invites: [link] }),
        'POST /v1/invites/7/disable-joiners': (c) => ((c.body as { dry_run: boolean }).dry_run ? disableRoute(2)(c) : refusal(403, code, 'no', more)),
      });
      await signedIn(ownerToken);
      const region = await joining();
      fireEvent.click(await within(region).findByRole('button', { name: 'Disable joiners of link 7' }));
      fireEvent.click(await within(region).findByRole('button', { name: 'Disable 2 people' }));
      expect(await within(region).findByText(words)).toBeDefined();
      expect(sent(calls)).toHaveLength(2);
    });

    it('shows a refusal of the dry run, and asks nothing', async () => {
      serve(owner, { 'GET /v2/invites': () => json({ invites: [link] }), 'POST /v1/invites/7/disable-joiners': () => refusal(403, 'forbidden') });
      await signedIn(ownerToken);
      const region = await joining();
      fireEvent.click(await within(region).findByRole('button', { name: 'Disable joiners of link 7' }));
      expect(await within(region).findByText('The server does not allow you to do that. No one was disabled.')).toBeDefined();
      expect(within(region).queryByRole('group', { name: 'Disable joiners of link 7' })).toBeNull();
    });
  });

  it('counts a single other channel in the singular', () => {
    expect(channelsLine({ ...link, kind: 'member', channels: [], other_channels: 1 })).toBe('Only 1 other channel');
    expect(channelsLine({ ...link, kind: 'member', channels: [{ id: 1, name: 'channel-a' }], other_channels: undefined })).toBe('#channel-a');
  });
});

describe('the live signal', () => {
  it('reads whoami again, and the line a member sees follows it', async () => {
    let rights: Permission[] = ['use_voice'];
    serve(() => ({ ...member, permissions: rights }));
    window.sessionStorage.setItem(key, memberToken);
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    expect(await screen.findByText('You can read and write in the channels you are in. Voice is on.')).toBeDefined();
    await waitFor(() => {
      expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const s of FakeSocket.all) s.open();
    rights = ['create_public_channels', 'make_member_links'];
    const events = FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'));
    events?.send({ schema: 'conch.permissions_changed.v1' });
    expect(await screen.findByText('You can create public channels and make member links. Voice is off.')).toBeDefined();
  });

  it('is told apart by its schema, and a frame of another schema is not it', () => {
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.permissions_changed.v1' }))).toEqual({ kind: 'permissionsChanged' });
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.channels_changed.v1' }))).toEqual({ kind: 'channelsChanged' });
  });

  it('reads the permissions document again for an operator', async () => {
    // Two sections read the document (Server and Roles and permissions), so
    // the answer follows what the server says, not the count of reads.
    let changed = false;
    serve(owner, { 'GET /v1/permissions': () => json(changed ? permissionsDoc(3, ['use_voice']) : permissionsDoc(2, memberRights)) });
    window.location.hash = '#/c/channel-a';
    await signedIn(ownerToken);
    const summary = () => screen.getByRole('list', { name: 'What members have' }).textContent;
    await waitFor(() => {
      expect(summary()).toContain('Members see: everyone');
    });
    await waitFor(() => {
      expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const s of FakeSocket.all) s.open();
    changed = true;
    FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'))?.send({ schema: 'conch.permissions_changed.v1' });
    await waitFor(() => {
      expect(summary()).toContain('Members see: only people they share a channel with');
    });
  });
});

describe('gating by permission', () => {
  // A permission this page has no word for is shown by its name and never
  // sent. (The generated validators refuse it in whoami until #1051; the
  // helpers are what the pages use once they take it.)
  const future = 'future_thing' as Permission;

  it('keys on the owner mark and on whoami.permissions', () => {
    expect(canDo(owner, 'change_server_settings')).toBe(true);
    expect(canDo(operator, 'change_server_settings')).toBe(false);
    expect(canDo(settingsOperator, 'change_server_settings')).toBe(true);
    expect(canDo(member, 'manage_members')).toBe(false);
    // A server that predates permissions: an operator is not blocked here,
    // since the server decides each request itself; a member never is one.
    expect(canDo({ ...operator, permissions: undefined }, 'manage_members')).toBe(true);
    expect(canDo({ ...member, permissions: undefined }, 'manage_members')).toBe(false);
  });

  it('tolerates an unknown permission: named, never a key to anything', () => {
    expect(permissionName(future)).toBe('future_thing');
    expect(permissionName('manage_members')).toBe('manage members');
    expect(memberLine({ ...member, permissions: ['use_voice', future] })).toBe('You can future_thing. Voice is on.');
    expect(canDo({ ...member, permissions: [future] }, 'manage_members')).toBe(false);
    expect(readRefusalLine({ failure: 'invalid', code: 'permission_denied', permission: future }, 'No change.')).toBe('You need the permission to future_thing for that. No change.');
  });

  it('says nothing of rights where whoami carries none', () => {
    expect(memberLine({ ...member, permissions: undefined })).toBeNull();
  });

  it('words the camera permission (ADR-015)', () => {
    expect(permissionName('use_camera')).toBe('use a camera');
    expect(memberLine({ ...member, permissions: ['use_voice', 'use_camera'] })).toBe('You can turn on your camera. Voice is on.');
    expect(memberLine({ ...member, permissions: ['use_voice', 'share_screen', 'use_camera'] })).toBe('You can share your screen and turn on your camera. Voice is on.');
    expect(canDo({ ...member, permissions: ['use_voice'] }, 'use_camera')).toBe(false);
    expect(canDo(owner, 'use_camera')).toBe(true);
  });

  it('words the temporary-rooms permission (#3230)', () => {
    expect(permissionName('create_temporary_rooms')).toBe('start temporary voice rooms');
    // There are none to start yet (#3414), so the member line says nothing of them.
    expect(memberLine({ ...member, permissions: ['use_voice', 'create_temporary_rooms'] })).toBe('You can read and write in the channels you are in. Voice is on.');
    expect(canDo({ ...member, permissions: ['use_voice'] }, 'create_temporary_rooms')).toBe(false);
    expect(canDo(owner, 'create_temporary_rooms')).toBe(true);
  });

  it('words each refusal by its code', () => {
    const cases: [Parameters<typeof readRefusalLine>[0], string][] = [
      [{ failure: 'network' }, 'Cannot reach the server. X'],
      [{ failure: 'invalid', code: 'permission_denied' }, 'You do not hold the permission for that. X'],
      [{ failure: 'invalid', code: 'reauth_required' }, 'It needs your password first. X'],
      [{ failure: 'invalid', code: 'invalid_request', message: 'schema: bad thing' }, 'The server did not take that. X'],
      [{ failure: 'invalid', code: 'permissions_conflict', message: 'schema: bad thing' }, 'That change would break a rule of the permissions. X'],
      [{ failure: 'invalid', code: 'join_policy_conflict', message: 'schema: bad thing' }, 'Those joining settings cannot stand together. X'],
      [{ failure: 'invalid', code: 'something_new' }, 'The server refused. X'],
    ];
    for (const [result, line] of cases) expect(readRefusalLine(result, 'X')).toBe(line);
  });

  it('works out what a preset changes in the members’ column', () => {
    const doc = permissionsDoc(1);
    expect(presetChanges(doc, 'group')).toEqual({ on: [], off: [] });
    expect(presetChanges(doc, 'personal')).toEqual({ on: [], off: ['create_public_channels', 'create_private_channels', 'make_member_links', 'see_member_directory'] });
  });
});

describe('staying current', () => {
  const whoamiCalls = (calls: readonly Call[]) => calls.filter((c) => c.path === '/v1/whoami').length;

  it('reads whoami and the permissions again when Settings opens, with no channel selected', async () => {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(permissionsDoc(2)) });
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    const button = await screen.findByRole('button', { name: 'Settings' });
    await screen.findByRole('heading', { name: 'Server administration', hidden: true });
    const who = whoamiCalls(calls);
    const docs = calls.filter((c) => c.path === '/v1/permissions').length;
    fireEvent.click(button);
    await waitFor(() => {
      expect(whoamiCalls(calls)).toBeGreaterThan(who);
      expect(calls.filter((c) => c.path === '/v1/permissions').length).toBeGreaterThan(docs);
    });
    // No socket was opened (none of FakeSocket's is open): only opening
    // Settings did it.
  });

  it('reads whoami again when a feed opens for the first time, with nothing interrupted', async () => {
    const calls = serve(member);
    window.sessionStorage.setItem(key, memberToken);
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    await waitFor(() => {
      expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    const before = whoamiCalls(calls);
    for (const s of FakeSocket.all) s.open();
    await waitFor(() => {
      expect(whoamiCalls(calls)).toBeGreaterThan(before);
    });
  });

  it('drops an answer to an earlier whoami read that arrives after a later one’s', async () => {
    const held: ((rights: Permission[]) => void)[] = [];
    let holding = false;
    serve(member, {
      'GET /v1/whoami': () => {
        if (!holding) return json(member);
        return new Promise<Response>((resolve) => {
          held.push((rights) => {
            resolve(json({ ...member, permissions: rights }));
          });
        });
      },
    });
    window.sessionStorage.setItem(key, memberToken);
    window.location.hash = '#/c/channel-a';
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    await screen.findByText('You can create channels and make member links. Voice is on.');
    await waitFor(() => {
      expect(FakeSocket.all.some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const s of FakeSocket.all) s.open();
    // Let the reads the open itself made finish before holding the next two.
    await new Promise((resolve) => setTimeout(resolve, 50));
    holding = true;
    const events = FakeSocket.all.find((s) => s.url.includes('/v1/events/ws?'));
    events?.send({ schema: 'conch.permissions_changed.v1' });
    events?.send({ schema: 'conch.permissions_changed.v1' });
    await waitFor(() => {
      expect(held).toHaveLength(2);
    });
    const [first, second] = held;
    // The later read (B) answers first with the newer rights; the earlier (A)
    // answers after it with the older ones.
    await act(async () => {
      second?.(['create_public_channels']);
      await Promise.resolve();
    });
    expect(await screen.findByText('You can create public channels. Voice is off.')).toBeDefined();
    await act(async () => {
      first?.(['use_voice']);
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(screen.getByText('You can create public channels. Voice is off.')).toBeDefined();
    expect(screen.queryByText('You can read and write in the channels you are in. Voice is on.')).toBeNull();
  });
});

describe('the invite brake when the permission goes', () => {
  it('closes an open question and never sends the pause', async () => {
    const calls = serve(owner);
    // Signing in pins the credential the component's calls use.
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    // One function throughout: a new one on each render would read afresh.
    const stop = () => undefined;
    const view = render(<InviteSettings open onUnauthorized={stop} />);
    fireEvent.click(await screen.findByLabelText(/^Pause all invites/));
    expect(await screen.findByRole('group', { name: /^Pause every invite\?/ })).toBeDefined();
    view.rerender(<InviteSettings open disabledReason="Needs the permission to manage members." onUnauthorized={stop} />);
    expect(screen.queryByRole('group', { name: /^Pause every invite\?/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Yes, pause' })).toBeNull();
    expect(screen.getByLabelText<HTMLInputElement>(/^Pause all invites/).disabled).toBe(true);
    // Back again, the question is not still pending.
    view.rerender(<InviteSettings open onUnauthorized={stop} />);
    expect(screen.queryByRole('group', { name: /^Pause every invite\?/ })).toBeNull();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
  });
});

describe('the console on a phone', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('keeps focus in a field when the parent renders again', async () => {
    serve(owner);
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: 'Settings' });
    cleanup();
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => ({ matches: true, addEventListener: () => undefined, removeEventListener: () => undefined })),
    );
    const props = { who: owner, origin, permissionsChanged: 0, directoryChanged: 0, onChannelsChanged: () => undefined, onUnauthorized: () => undefined };
    const view = render(<AdminConsole {...props} channels={[]} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Server' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Joining' }));
    const field = await screen.findByLabelText('Default link expiry (hours, 0 for none)');
    field.focus();
    expect(document.activeElement).toBe(field);
    // A message arrives: the parent renders again with new objects.
    view.rerender(<AdminConsole {...props} channels={[]} names={new Map([[1, 'owner']])} />);
    view.rerender(<AdminConsole {...props} channels={[]} />);
    expect(document.activeElement).toBe(field);
  });
});

// Permissions V2 B1c (issue #2676, docs/design/permissions-v2/03-design.md
// §4.1, §4.3): the first-owner setup card, the disclosure that restricted
// hides the member directory, and the Joining panel's "Who can invite" line.
describe('the first-owner setup choice', () => {
  const choiceDoc = (choice: SetupChoice | undefined, warnings: PermissionsWarning[] = []): PermissionsResponseV1 => ({
    ...permissionsDoc(1),
    editable: ['member', 'operator'],
    warnings,
    ...(choice === undefined ? {} : { setup_choice: choice }),
  });
  const card = () => screen.queryByRole('region', { name: 'What can members do?' });

  it('discloses, in the restricted description itself, that members won’t see everyone', () => {
    const restricted = setupChoices.find((c) => c.choice === 'restricted');
    expect(restricted?.description).toContain('Members won’t see a list of everyone on the server, only the people they share a channel with.');
    expect(restricted?.description).toContain(hiddenDirectorySentence);
    // Open is offered first (D1).
    expect(setupChoices.map((c) => c.choice)).toEqual(['open', 'restricted']);
  });

  for (const choice of ['open', 'restricted'] as const) {
    it(`asks the owner on a pending server, shows both descriptions in full, and records ${choice} through PUT /v1/permissions/setup`, async () => {
      let chosen: SetupChoice = 'pending';
      const calls = serve(owner, {
        'GET /v1/permissions': () => json(choiceDoc(chosen)),
        'PUT /v1/permissions/setup': (call) => {
          chosen = choice;
          expect(call.body).toEqual({ choice, revision: 1 });
          return json(choiceDoc(choice));
        },
      });
      window.sessionStorage.setItem(key, ownerToken);
      render(<App origin={origin} />);
      const region = await screen.findByRole('region', { name: 'What can members do?' });
      for (const c of setupChoices) expect(within(region).getByText(c.description)).toBeDefined();
      expect(within(region).queryByText(/more/i)).toBeNull();
      fireEvent.click(within(region).getByRole('button', { name: `Choose ${choice}` }));
      expect(await screen.findByText(new RegExp(`Members’ permissions are set: ${choice === 'open' ? 'Open' : 'Restricted'}`))).toBeDefined();
      expect(card()).toBeNull();
      // The card writes through the setup route and nothing else.
      expect(calls.filter((c) => c.method !== 'GET' && c.path.startsWith('/v1/permissions')).map((c) => `${c.method} ${c.path}`)).toEqual(['PUT /v1/permissions/setup']);
      // The Server section offers no preset card on a server that reports a choice.
      fireEvent.click(await screen.findByRole('button', { name: /^Settings(?:,|$)/ }));
      await screen.findByRole('button', { name: 'Joining' });
      expect(screen.queryByText('How will this server be used?')).toBeNull();
    });
  }

  for (const choice of ['open', 'restricted', 'existing', undefined] as const) {
    it(`never shows the card on a server whose choice is ${choice ?? 'not reported'}`, async () => {
      const calls = serve(owner, { 'GET /v1/permissions': () => json(choiceDoc(choice)) });
      window.sessionStorage.setItem(key, ownerToken);
      render(<App origin={origin} />);
      await screen.findByRole('button', { name: /^Settings(?:,|$)/ });
      await waitFor(() => {
        expect(calls.some((c) => c.path === '/v1/permissions')).toBe(true);
      });
      await act(async () => {
        await Promise.resolve();
      });
      expect(card()).toBeNull();
    });
  }

  it('never asks an operator who is not an owner, even on a pending server', async () => {
    const calls = serve(settingsOperator, { 'GET /v1/permissions': () => json(choiceDoc('pending')) });
    window.sessionStorage.setItem(key, operatorToken);
    render(<App origin={origin} />);
    await screen.findByRole('button', { name: /^Settings(?:,|$)/ });
    expect(card()).toBeNull();
    expect(calls.some((c) => c.path === '/v1/permissions/setup')).toBe(false);
  });

  it('puts the card away when the choice was made meanwhile', async () => {
    let reads = 0;
    serve(owner, {
      'GET /v1/permissions': () => json(choiceDoc(++reads === 1 ? 'pending' : 'restricted')),
      'PUT /v1/permissions/setup': () => refusal(409, 'setup_already_chosen', 'chosen'),
    });
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    const region = await screen.findByRole('region', { name: 'What can members do?' });
    fireEvent.click(within(region).getByRole('button', { name: 'Choose open' }));
    await waitFor(() => {
      expect(card()).toBeNull();
    });
    expect(readRefusalLine({ failure: 'invalid', code: 'setup_already_chosen' }, 'Nothing was changed.')).toBe(
      'What members can do was already chosen for this server. Nothing was changed.',
    );
  });

  it('Decide later puts the card away for now and writes nothing', async () => {
    const calls = serve(owner, { 'GET /v1/permissions': () => json(choiceDoc('pending')) });
    window.sessionStorage.setItem(key, ownerToken);
    render(<App origin={origin} />);
    const region = await screen.findByRole('region', { name: 'What can members do?' });
    fireEvent.click(within(region).getByRole('button', { name: 'Decide later' }));
    expect(card()).toBeNull();
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
  });
});

describe('who can invite', () => {
  const line = () => screen.getByTestId('who-can-invite');

  it.each([
    { choice: 'pending', loud: true },
    { choice: 'restricted', loud: true },
    { choice: 'existing', loud: true },
    { choice: 'open', loud: false },
  ] as const)('with members able to invite, a $choice server’s line is loud: $loud', ({ choice, loud }) => {
    const open = vi.fn();
    render(<WhoCanInvite memberLinks={{ member: true, operator: true }} setupChoice={choice} onOpenRoles={open} />);
    expect(line().textContent).toContain('The address doesn’t let anyone in. Who can invite: members and operators.');
    expect(line().classList.contains('notice')).toBe(loud);
    expect(line().classList.contains('hint')).toBe(!loud);
    const link = screen.queryByRole('button', { name: 'Change who can make member links' });
    expect(link !== null).toBe(loud);
    if (link !== null) {
      fireEvent.click(link);
      expect(open).toHaveBeenCalledWith('make_member_links');
    }
  });

  it('says operators only, neutrally, when members cannot invite', () => {
    render(<WhoCanInvite memberLinks={{ member: false, operator: true }} setupChoice="pending" />);
    expect(line().textContent).toBe('The address doesn’t let anyone in. Who can invite: operators only.');
    expect(line().classList.contains('hint')).toBe(true);
  });

  async function panelWith(choice: SetupChoice | undefined, settings: Partial<typeof joinSettings.settings>, warnings: string[], operators = true) {
    const members = warnings.includes('members_can_invite');
    const doc = permissionsDoc(2, members ? memberRights : personalRights);
    serve(owner, {
      'GET /v1/permissions': () =>
        json({
          ...doc,
          rows: doc.rows.map((row) => (row.permission === 'make_member_links' ? { ...row, operator: operators } : row)),
          warnings: members ? ['member_links_while_invite_only'] : [],
          ...(choice === undefined ? {} : { setup_choice: choice }),
        }),
      'GET /v1/join/settings': () => json({ ...joinSettings, settings: { ...joinSettings.settings, ...settings }, warnings }),
    });
    await signedIn(ownerToken);
    return joining();
  }

  it('says owners only when the operator member-link cell is off', async () => {
    const region = await panelWith('existing', {}, [], false);
    const shown = await within(region).findByTestId('who-can-invite');
    expect(shown.textContent).toBe('The address doesn’t let anyone in. Who can invite: owners only.');
    expect(shown.classList.contains('hint')).toBe(true);
  });

  it('shows a pending server’s line as a warning in the Joining panel, not in the list', async () => {
    const region = await panelWith('pending', {}, ['members_can_invite']);
    const shown = await within(region).findByTestId('who-can-invite');
    expect(shown.classList.contains('notice')).toBe(true);
    expect(within(region).queryByRole('list', { name: 'Warnings' })).toBeNull();
  });

  it('shows an open server’s line neutrally, and lists no permissions warning about it', async () => {
    const region = await panelWith('open', {}, ['members_can_invite']);
    expect((await within(region).findByTestId('who-can-invite')).classList.contains('hint')).toBe(true);
    expect(screen.queryByText('The server’s address lets no one in, but members can still bring people in with member links.')).toBeNull();
  });

  it('shows no line while open sign-up lets people in, nor on a server that reports no choice', async () => {
    const region = await panelWith('pending', { open_signup: true }, []);
    expect(within(region).queryByTestId('who-can-invite')).toBeNull();
    cleanup();
    const older = await panelWith(undefined, {}, []);
    expect(within(older).queryByTestId('who-can-invite')).toBeNull();
  });
});

describe('buttons while their request runs (#3777)', () => {
  it('keeps Close link focusable and sends one request for two presses', async () => {
    const link = { id: 7, kind: 'member', created_by: 5, created_by_name: 'operator-2', created_at: at, expires_at: later, uses: 0, joiners: 0, channels: [], other_channels: 0, credential_lifetime_seconds: 0 };
    const calls = serve(owner, { 'GET /v2/invites': () => json({ invites: [link] }), 'DELETE /v1/invites/7': () => held() });
    await signedIn(ownerToken);
    const region = await joining();
    pressTwice(await within(region).findByRole('button', { name: 'Close link 7' }));
    await waitFor(() => {
      expect(calls.filter((c) => c.method === 'DELETE' && c.path === '/v1/invites/7')).toHaveLength(1);
    });
  });
});
