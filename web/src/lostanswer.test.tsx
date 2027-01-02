// The admin console's lost answers, and what Joining and Reports hold while
// Settings is shut (issue #3934). conchd is spies on api.ts: no network.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { ChannelSettingsAsk } from './ChannelSettingsAsk';
import { CreateChannel } from './CreateChannel';
import { SettingsOpen } from './joiningSettings';
import { InvitesList } from './admin/InvitesList';
import { JoiningPanel } from './admin/JoiningPanel';
import { lostAnswer, readRefusalLine, writeRefusalLine, type Refusal } from './admin/permissions';
import { ReportsSection } from './admin/ReportsSection';
import { SetupChoiceCard } from './admin/SetupChoiceCard';
import type { JoinSettingsResponseV1, PutJoinSettingsRequestV1 } from './schema/guest';
import type { PermissionsResponseV1 } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';
import type { ProblemReportSummaryV1, ProblemReportV1 } from './schema/report';

const at = '2026-10-23T12:00:00.000Z';
const who: WhoAmIResponseV1 = { id: 1, kind: 'human', name: 'owner', role: 'operator', owner: true, identity_class: 'operator', may_invite: true, permissions: ['change_server_settings', 'manage_members'], permissions_revision: 1, auth: { scope: 'full', password_set: true, setup_complete: true } };
const channels = ['general', 'news', 'team'].map((name, i) => ({ id: i + 1, name, created_at: at }));
const lost = { ok: false, failure: 'network' } as const;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('the lines', () => {
  const cases: [string, Refusal, boolean, string, string][] = [
    ['no answer', { failure: 'network' }, true, 'Cannot reach the server. Kept.', 'No answer from the server. This page cannot tell whether it was done.'],
    ['an answer cut part way', { failure: 'invalid' }, true, 'The server refused. Kept.', 'No answer from the server. This page cannot tell whether it was done.'],
    ['a refusal with a code', { failure: 'invalid', code: 'forbidden' }, false, 'The server does not allow you to do that. Kept.', 'The server does not allow you to do that. Kept.'],
    ['a refusal of a code this page does not know', { failure: 'invalid', code: 'newer' }, false, 'The server refused. Kept.', 'The server refused. Kept.'],
  ];
  it.each(cases)('for %s', (_name, result, isLost, read, write) => {
    expect(lostAnswer(result)).toBe(isLost);
    expect(readRefusalLine(result, 'Kept.')).toBe(read);
    expect(writeRefusalLine(result, 'Kept.', 'it was done')).toBe(write);
  });
});

function settings(open: readonly string[], more: Partial<JoinSettingsResponseV1['settings']> = {}): JoinSettingsResponseV1 {
  return {
    settings: { open_joining: 'off', guests_enabled: false, joining_paused: false, join_voice: true, max_guests: 10, max_guests_per_address: 3, guest_idle_seconds: 3600, guest_absolute_seconds: 86400, open_channels: [...open], open_signup: false, member_link_default_expiry_seconds: 604800, ...more },
    server_name: 'conch.example',
    live_guests: 0,
    warnings: [],
  };
}

describe('Joining', () => {
  // The server as it stands; a test changes it as another operator would.
  function server(initial: JoinSettingsResponseV1) {
    const state = { doc: initial };
    vi.spyOn(api, 'joinSettings').mockImplementation(() => Promise.resolve({ ok: true, value: state.doc }));
    vi.spyOn(api, 'listGuests').mockResolvedValue({ ok: true, value: [] });
    vi.spyOn(api, 'inviteSettings').mockResolvedValue({ ok: true, value: { paused: false } });
    vi.spyOn(api, 'memberLinks').mockResolvedValue({ ok: true, value: [] });
    const put = vi.spyOn(api, 'putJoinSettings').mockImplementation((request: PutJoinSettingsRequestV1) => {
      state.doc = { ...state.doc, settings: { ...state.doc.settings, ...request } };
      return Promise.resolve({ ok: true, value: state.doc });
    });
    return { state, put };
  }

  const panel = (shown: boolean) => (
    <SettingsOpen.Provider value={shown}>
      <JoiningPanel who={who} channels={channels} onUnauthorized={() => undefined} />
    </SettingsOpen.Provider>
  );

  async function open() {
    const view = render(panel(true));
    fireEvent.click(screen.getByRole('button', { name: 'Joining' }));
    await screen.findByRole('form', { name: 'Joining' });
    return view;
  }

  const box = (name: string | RegExp) => within(screen.getByRole('form', { name: 'Joining' })).getByRole<HTMLInputElement>('checkbox', { name });
  const save = () => fireEvent.click(screen.getByRole('button', { name: 'Save joining' }));

  it('changes only the channels ticked or unticked, on the list the server has at the save', async () => {
    const { state, put } = server(settings(['general']));
    await open();
    // Another operator adds #team while this page is open.
    state.doc = settings(['general', 'team']);
    fireEvent.click(box('#news'));
    fireEvent.click(box('#general'));
    save();
    await screen.findByText('Saved.');
    expect(put.mock.calls).toEqual([[{ open_channels: ['news', 'team'] }]]);
    expect([box('#general').checked, box('#news').checked, box('#team').checked]).toEqual([false, true, true]);
  });

  it('sends nothing when the list cannot be read just before the save', async () => {
    const { put } = server(settings(['general']));
    await open();
    fireEvent.click(box('#news'));
    vi.mocked(api.joinSettings).mockResolvedValueOnce(lost);
    save();
    await screen.findByText('Cannot reach the server. Nothing was changed.');
    expect(put).not.toHaveBeenCalled();
    expect(box('#news').checked).toBe(true);
  });

  it('says it cannot tell after a lost answer, reads again, keeps what was chosen and sends once', async () => {
    const { state, put } = server(settings(['general']));
    await open();
    put.mockImplementationOnce(() => {
      state.doc = settings(['general', 'team']);
      return Promise.resolve(lost);
    });
    fireEvent.click(box('#news'));
    const reads = vi.mocked(api.joinSettings).mock.calls.length;
    save();
    await screen.findByText('No answer from the server. This page cannot tell whether the joining settings were saved.');
    // The read before the save, and the read after the lost answer.
    await waitFor(() => {
      expect(box('#team').checked).toBe(true);
    });
    expect(vi.mocked(api.joinSettings).mock.calls.length).toBe(reads + 2);
    expect(box('#news').checked).toBe(true);
    expect(put).toHaveBeenCalledTimes(1);
  });

  it('reads again when Settings opens with the section open, and keeps what is not saved', async () => {
    const { state, put } = server(settings(['general']));
    const view = await open();
    fireEvent.click(box('#news'));
    fireEvent.change(screen.getByLabelText(/Default link expiry/), { target: { value: '12' } });
    view.rerender(panel(false));
    state.doc = settings(['team'], { open_signup: true });
    view.rerender(panel(true));
    await waitFor(() => {
      expect(box(/Open sign-up/).checked).toBe(true);
    });
    expect([box('#general').checked, box('#news').checked, box('#team').checked]).toEqual([false, true, true]);
    expect(screen.getByLabelText<HTMLInputElement>(/Default link expiry/).value).toBe('12');
    expect(put).not.toHaveBeenCalled();
  });
});

const summary: ProblemReportSummaryV1 = { id: 8, state: 'open', created_at: at, principal_id: 12, client_name: 'conch-web', client_version: 'v1', server_version: 'v1', often: 'once' };
const report: ProblemReportV1 = { id: 8, state: 'open', created_at: at, principal_id: 12, server_version: 'v1', voice: 'ok', did: 'Sent', expected: 'Arrival', happened: 'Nothing', often: 'once', client: { name: 'conch-web', version: 'v1', user_agent: 'agent', platform: 'Linux', screen: '1x1', voice: 'idle' }, diagnostics: [], server: { requests: [], socket_closes: [] } };

describe('Reports', () => {
  const section = (shown: boolean) => (
    <SettingsOpen.Provider value={shown}>
      <ReportsSection onUnauthorized={() => undefined} />
    </SettingsOpen.Provider>
  );

  it('reads again when Settings opens with the section open', async () => {
    const list = vi.spyOn(api, 'listReports').mockResolvedValue({ ok: true, value: [] });
    const view = render(section(true));
    fireEvent.click(screen.getByRole('button', { name: 'Reports' }));
    await screen.findByText('No reports yet.');
    view.rerender(section(false));
    list.mockResolvedValue({ ok: true, value: [summary] });
    view.rerender(section(true));
    await screen.findByRole('button', { name: 'Report #8' });
  });

  async function filing() {
    vi.spyOn(api, 'listReports').mockResolvedValue({ ok: true, value: [summary] });
    const get = vi.spyOn(api, 'getReport').mockResolvedValue({ ok: true, value: report });
    const view = render(section(true));
    fireEvent.click(screen.getByRole('button', { name: 'Reports' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Report #8' }));
    const field = await screen.findByLabelText<HTMLInputElement>('Issue address');
    fireEvent.change(field, { target: { value: 'https://example.test/1' } });
    return { view, get, field };
  }

  it('keeps an address being typed when Settings opens again', async () => {
    const { view, get } = await filing();
    view.rerender(section(false));
    view.rerender(section(true));
    await waitFor(() => {
      expect(get).toHaveBeenCalledTimes(2);
    });
    expect(screen.getByLabelText<HTMLInputElement>('Issue address').value).toBe('https://example.test/1');
  });

  it('says it cannot tell whether a report was filed, and reads it again', async () => {
    const { get } = await filing();
    const file = vi.spyOn(api, 'fileReport').mockResolvedValue(lost);
    fireEvent.click(screen.getByRole('button', { name: 'Mark filed' }));
    await screen.findByText('No answer from the server. This page cannot tell whether the report was marked filed.');
    await waitFor(() => {
      expect(get).toHaveBeenCalledTimes(2);
    });
    expect(file).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText<HTMLInputElement>('Issue address').value).toBe('https://example.test/1');
  });
});

describe('a channel', () => {
  it('made with a lost answer: the list is read again', async () => {
    vi.spyOn(api, 'createChannel').mockResolvedValue(lost);
    const onLost = vi.fn();
    render(<CreateChannel onCreated={() => undefined} onUnauthorized={() => undefined} onLost={onLost} />);
    fireEvent.click(screen.getByRole('button', { name: 'New channel' }));
    fireEvent.change(screen.getByLabelText('Channel name'), { target: { value: 'ops' } });
    fireEvent.submit(screen.getByRole('form', { name: 'New channel' }));
    await screen.findByText(/cannot tell whether the channel was made/);
    expect(onLost).toHaveBeenCalledTimes(1);
  });

  it('changed with a lost answer: the channel is read again', async () => {
    vi.spyOn(api, 'channelSettings').mockResolvedValue(lost);
    const onLost = vi.fn();
    render(<ChannelSettingsAsk channel={{ id: 1, name: 'general', created_at: at }} change={{ kind: 'default', to: true }} onApplied={() => undefined} onUnauthorized={() => undefined} onClose={() => undefined} onLost={onLost} />);
    await screen.findByText(/cannot tell whether the channel was changed/);
    expect(onLost).toHaveBeenCalledTimes(1);
  });
});

describe('the setup choice', () => {
  const doc = (choice: 'pending' | 'open') => ({ revision: 1, rows: [], presets: [], editable: [], warnings: [], setup_choice: choice, updated_at: at }) as unknown as PermissionsResponseV1;

  it('made with a lost answer: says so, and that a choice is now made', async () => {
    const read = vi.spyOn(api, 'permissions').mockResolvedValue({ ok: true, value: doc('pending') });
    vi.spyOn(api, 'putPermissionsSetup').mockImplementation(() => {
      read.mockResolvedValue({ ok: true, value: doc('open') });
      return Promise.resolve(lost);
    });
    render(<SetupChoiceCard who={who} refresh={0} onUnauthorized={() => undefined} />);
    const buttons = await screen.findAllByRole('button', { name: /^Choose / });
    fireEvent.click(buttons[0] as HTMLElement);
    await screen.findByText(/cannot tell whether your choice was saved\. A choice has now been made/);
  });
});

describe('closing an invite', () => {
  it('with a lost answer reads the list again', async () => {
    const list = vi.spyOn(api, 'memberLinks').mockResolvedValue({ ok: true, value: [{ id: 3, created_by: 1, created_by_name: 'owner', created_at: at, uses: 0, joiners: 0 }] as never });
    const close = vi.spyOn(api, 'closeInvite').mockResolvedValue(lost);
    render(<InvitesList who={who} open onUnauthorized={() => undefined} />);
    fireEvent.click(await screen.findByRole('button', { name: /^Close/ }));
    await screen.findByText('No answer from the server. This page cannot tell whether the link was closed.');
    expect(list).toHaveBeenCalledTimes(2);
    expect(close).toHaveBeenCalledTimes(1);
  });
});
