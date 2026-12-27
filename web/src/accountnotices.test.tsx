import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { noticeText } from './AccountNotices';
import { dateTimeOf } from './time';
import type { KnownAccountNoticeKind } from './schema/generated';

// Account notices (issue #2042): a member is told their password was set
// through a link another principal made, on a sign-in of their own, and
// dismisses it themselves. Against a stand-in conchd that records requests.
const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const member = { id: 2, kind: 'human', name: 'ada', role: 'member' };
const notice = { id: 3, kind: 'password_set_by_link', by_name: 'opal', at: '2026-11-19T12:00:00.000Z' };

type Call = { readonly method: string; readonly path: string };

function serve(options: { notices: unknown[]; dismiss?: () => Response }) {
  const calls: Call[] = [];
  let notices = options.notices;
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      const method = init?.method ?? 'GET';
      calls.push({ method, path });
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      if (path === '/v1/whoami') return Promise.resolve(json(member));
      if (path === '/v1/channels') return Promise.resolve(json({ channels: [] }));
      if (path === '/v1/notices/mine' && method === 'GET') return Promise.resolve(json({ notices }));
      if (path.startsWith('/v1/notices/mine/') && method === 'DELETE') {
        const answer = options.dismiss?.() ?? new Response(null, { status: 204 });
        if (answer.status === 204) notices = [];
        return Promise.resolve(answer);
      }
      return Promise.resolve(json({}, 404));
    }),
  );
  return calls;
}

function signIn() {
  render(<App origin={origin} />);
  fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
  fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

describe('account notices', () => {
  it('says whose link set the password, and when, in words of the page', () => {
    const text = noticeText({ id: 3, kind: 'password_set_by_link', by_name: 'opal', at: '2026-11-19T12:00:00.000Z' });
    expect(text).toContain('Your password was set through a link made by opal');
    expect(text).toContain(dateTimeOf('2026-11-19T12:00:00.000Z'));
  });

  it('names the device in a kept operator sign-in notice', () => {
    const text = noticeText({ ...notice, kind: 'operator_sign_in_kept', by_name: '', device_name: 'Workstation' });
    expect(text).toContain('A kept sign-in was created on Workstation');
    expect(text).toContain('Your sign-ins');
  });

  it('names who joined a private channel on operator standing, and when', () => {
    const at = '2026-12-22T12:00:00.000Z';
    const self = noticeText({ id: 7, kind: 'operator_joined_by_standing', by_name: 'opal', at, channel_name: 'cove', member_name: 'opal' });
    expect(self).toContain('opal joined #cove using operator standing');
    expect(self).toContain(dateTimeOf(at));
    expect(self).not.toContain('credential');
    const other = noticeText({ id: 8, kind: 'operator_joined_by_standing', by_name: 'opal', at, channel_name: 'cove', member_name: 'dave', issuer_name: 'root' });
    expect(other).toContain('opal added dave to #cove using operator standing');
    expect(other).toContain('The request used a credential root issued.');
  });

  it('names who was made a manager of a private channel on operator standing', () => {
    const at = '2026-12-22T12:00:00.000Z';
    const other = noticeText({ id: 9, kind: 'operator_granted_manages_by_standing', by_name: 'opal', at, channel_name: 'cove', member_name: 'dave', issuer_name: 'root' });
    expect(other).toContain('opal made dave a manager of #cove using operator standing');
    expect(other).toContain(dateTimeOf(at));
    expect(other).toContain('The request used a credential root issued.');
    expect(other).not.toContain('added');
    const self = noticeText({ id: 10, kind: 'operator_granted_manages_by_standing', by_name: 'opal', at, channel_name: 'cove', member_name: 'opal' });
    expect(self).toContain('opal made themselves a manager of #cove using operator standing');
    expect(self).not.toContain('credential');
  });

  it('shows the notice after sign-in and dismisses it on the member’s click', async () => {
    const calls = serve({ notices: [notice] });
    signIn();
    const banner = (await screen.findAllByText(/Your password was set through a link made by opal/))[0];
    expect(banner?.closest('[role="status"]')).not.toBeNull();
    fireEvent.click(screen.getAllByRole('button', { name: 'Dismiss' })[0] as HTMLElement);
    await waitFor(() => {
      expect(screen.queryByText(/Your password was set through a link made by opal/)).toBeNull();
    });
    expect(calls.filter((c) => c.method === 'DELETE')).toEqual([{ method: 'DELETE', path: '/v1/notices/mine/3' }]);
  });

  it('shows nothing when there is no notice', async () => {
    const calls = serve({ notices: [] });
    signIn();
    await screen.findByRole('button', { name: 'Settings' });
    await waitFor(() => {
      expect(calls.some((c) => c.path === '/v1/notices/mine')).toBe(true);
    });
    expect(screen.queryByText(/Your password was set through a link/)).toBeNull();
  });

  it('keeps the notice when the server did not dismiss it', async () => {
    serve({ notices: [notice], dismiss: () => json({ code: 'internal' }, 500) });
    signIn();
    await screen.findAllByText(/Your password was set through a link made by opal/);
    fireEvent.click(screen.getAllByRole('button', { name: 'Dismiss' })[0] as HTMLElement);
    await screen.findAllByText('Could not dismiss that notice. Try again.');
    expect(screen.getAllByText(/Your password was set through a link made by opal/).length).toBeGreaterThanOrEqual(1);
  });

  it('is also in Settings', async () => {
    serve({ notices: [notice] });
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    await waitFor(() => {
      expect(screen.getAllByText(/Your password was set through a link made by opal/).length).toBeGreaterThanOrEqual(1);
    });
  });
});

// Every kind in the schema's vocabulary has words (issue #3270). The record is
// exhaustive over KnownAccountNoticeKind, so a new code fails tsc here until it
// is listed, and then fails the test until noticeText has a sentence for it.
describe('every notice kind has words', () => {
  const kinds: Record<KnownAccountNoticeKind, true> = {
    password_set_by_link: true,
    operator_sign_in_kept: true,
    recovery_requested: true,
    password_reset_with_recovery_code: true,
    agent_paused_sponsor_lost: true,
    agent_grants_over_ceiling: true,
    agent_sponsor_reassigned: true,
    passkey_added: true,
    passkey_removed: true,
    two_factor_removed: true,
    two_factor_enrolled: true,
    operator_joined_by_standing: true,
    operator_granted_manages_by_standing: true,
  };
  const generic = 'There is a notice for you. Open Settings to see it.';
  for (const kind of Object.keys(kinds)) {
    it(kind, () => {
      const text = noticeText({ id: 1, kind, by_name: 'opal', at: '2026-11-19T12:00:00.000Z' });
      expect(text).not.toContain(kind);
      expect(text).not.toBe(generic);
      expect(text).not.toMatch(/^Notice:/);
    });
  }

  it('names the agent when the server sends one', () => {
    const text = noticeText({ id: 2, kind: 'agent_grants_over_ceiling', by_name: '', at: '2026-11-19T12:00:00.000Z', agent_name: 'scribe' });
    expect(text).toContain('scribe');
    expect(text).toContain('Open Permissions');
  });

  it('tells who did not add a passkey to change the password and tell the operator (#3414)', () => {
    const text = noticeText({ id: 5, kind: 'passkey_added', by_name: '', at: '2026-11-19T12:00:00.000Z', device_name: 'YubiKey' });
    expect(text.endsWith("If that was not you, change your password in Settings and tell the server's operator, who can remove the passkey.")).toBe(true);
  });

  it('names the passkey and who removed it', () => {
    const text = noticeText({ id: 4, kind: 'passkey_removed', by_name: 'opal', at: '2026-11-19T12:00:00.000Z', device_name: 'YubiKey' });
    expect(text).toContain('YubiKey');
    expect(text).toContain('by opal');
  });

  it('shows a generic sentence for a kind it does not know, never the code', () => {
    const text = noticeText({ id: 3, kind: 'some_future_kind', by_name: '', at: '2026-11-19T12:00:00.000Z' });
    expect(text).toBe(generic);
    expect(text).not.toContain('some_future_kind');
  });
});
