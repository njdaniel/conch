// Who can, and why, and the agent preview entry (issue #3255): the chain in
// the page's words per link kind, an unknown kind by its name, the hidden
// channel's wording, the member's own "Why?", the console panel, the agent
// preview button and the banner and block of an agent's preview. The api is
// mocked: no network, no browser, no conchd.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { KnownPermissionWhyLinkKind, PermissionWhyResponseV1, PreviewAgentV1 } from '../schema/generated';
import type { ServerMemberV1, WhoAmIResponseV1 } from '../schema/principal';
import { PreviewBanner } from '../PreviewBanner';
import { PreviewEntry } from '../preview/entry';
import { PreviewAgentButton } from '../preview/PreviewAgentButton';
import { AgentPreviewEntry } from '../agents/MembersPanel';
import { PreviewControls } from '../preview/PreviewParts';
import { loadPreview, type PreviewStore } from '../preview/store';
import { deniedOwn, OwnWhy, WhoCanPanel, WhyChain } from './WhyPanel';
import { channelLabel, hiddenChannel, linkLabel, linkWords, whyActions } from './why';
import { held, pressTwice } from '../pressTwice.testing';

const api = vi.hoisted(() => ({
  permissionWhy: vi.fn(),
  joinSettings: vi.fn(),
  directoryMembers: vi.fn(),
  agentManifest: vi.fn(),
}));
vi.mock('../api', async (importOriginal) => ({ ...(await importOriginal<typeof import('../api')>()), ...api }));

const at = '2026-12-23T12:00:00.000Z';
const operator: WhoAmIResponseV1 = { id: 1, kind: 'human', name: 'root', role: 'operator', owner: true, permissions: ['manage_members', 'manage_channels'], voice_allowed: true, may_invite: true };
const member: WhoAmIResponseV1 = { id: 7, kind: 'human', name: 'alice', role: 'member', permissions: ['create_public_channels', 'use_voice', 'share_screen'], voice_allowed: false, may_invite: true };
const people: ServerMemberV1[] = [
  { id: 1, kind: 'human', name: 'root', role: 'operator', owner: true, created_at: at },
  { id: 7, kind: 'human', name: 'alice', role: 'member', created_at: at },
  { id: 9, kind: 'agent', name: 'helper', role: 'member', created_at: at },
];

const allKinds: readonly KnownPermissionWhyLinkKind[] = ['role_cell', 'owner', 'brake', 'channel_membership', 'posting_rule', 'manager_standing', 'room_owner_standing', 'manifest_grant', 'sponsor_ceiling', 'suspended_grant'];

beforeEach(() => {
  api.joinSettings.mockResolvedValue({ ok: true, value: { server_name: 'Harbor' } });
  api.directoryMembers.mockResolvedValue({ ok: true, value: { members: people } });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe('the link words', () => {
  it('has a label and words for every link kind, holding or not', () => {
    for (const kind of allKinds) {
      expect(linkLabel(kind), kind).not.toBe(kind);
      for (const holds of [true, false]) {
        for (const who of [{ self: true, agent: false }, { self: false, agent: false }, { self: false, agent: true }]) {
          const words = linkWords({ kind, holds }, 'read', who);
          expect(words, `${kind} ${String(holds)}`).not.toBeNull();
          expect(words).not.toMatch(/undefined/);
        }
      }
    }
  });

  it('shows an unknown kind by its name, with the server sentence', () => {
    expect(linkLabel('future_rule')).toBe('future_rule');
    expect(linkWords({ kind: 'future_rule', holds: false }, 'read', { self: true, agent: false })).toBeNull();
    const answer: PermissionWhyResponseV1 = { allowed: false, action: 'read', principal: 7, channel: 3, chain: [{ kind: 'future_rule', holds: false, detail: 'a later rule says no' }] };
    render(<WhyChain answer={answer} subject={{ self: false, agent: false }} question="Can alice read?" />);
    expect(screen.getByRole('list', { name: 'Why' }).textContent).toContain('future_rule: a later rule says no');
  });

  it('names the brake by the action it holds back', () => {
    const them = { self: false, agent: false };
    expect(linkWords({ kind: 'brake', holds: false }, 'make_member_links', them)).toBe('their invite permission was turned off');
    expect(linkWords({ kind: 'brake', holds: false }, 'share_screen', them)).toBe('their voice permission was turned off');
    expect(linkWords({ kind: 'sponsor_ceiling', holds: false }, 'read', { self: false, agent: true })).toBe("its sponsor can't sponsor it now, so it holds nothing");
  });

  it('offers no DM or call action', () => {
    expect(whyActions.some((a) => /dm|call/i.test(a))).toBe(false);
  });

  it('names a channel the caller cannot see as one they cannot see', () => {
    const known = new Map([[3, 'ops']]);
    expect(channelLabel(3, known)).toBe('#ops');
    expect(channelLabel(4, known)).toBe(hiddenChannel);
    expect(hiddenChannel).toBe("a channel you can't see");
  });
});

describe('the chain', () => {
  it('draws one line per link, Yes or No, and the server sentence as text', () => {
    const answer: PermissionWhyResponseV1 = {
      allowed: false,
      action: 'share_screen',
      principal: 7,
      chain: [
        { kind: 'role_cell', holds: true, detail: 'the member column of share_screen is on' },
        { kind: 'brake', holds: false, detail: '<b>voice</b> is switched off' },
      ],
    };
    render(<WhyChain answer={answer} subject={{ self: false, agent: false }} question="Can alice share their screen?" />);
    expect(screen.getByText('No')).toBeTruthy();
    const items = within(screen.getByRole('list', { name: 'Why' })).getAllByRole('listitem');
    expect(items).toHaveLength(2);
    expect(items[0]?.textContent).toContain('Role: their role allows this');
    expect(items[1]?.textContent).toContain('Brake: their voice permission was turned off');
    // Text, never markup.
    expect(items[1]?.textContent).toContain('<b>voice</b> is switched off');
    expect(items[1]?.querySelector('b')).toBeNull();
  });
});

describe('the console panel', () => {
  it('heads with the server name, asks only when asked, about an agent in a channel', async () => {
    api.permissionWhy.mockResolvedValue({
      ok: true,
      value: { allowed: false, action: 'read', principal: 9, channel: 3, chain: [{ kind: 'channel_membership', holds: true, detail: 'is a member of this channel' }, { kind: 'suspended_grant', holds: false, detail: 'the sponsor is not a member of this channel' }] },
    });
    render(<WhoCanPanel who={operator} channels={[{ id: 3, name: 'ops', created_at: at }]} onUnauthorized={() => undefined} />);
    expect(await screen.findByRole('heading', { name: 'Who can do what in Harbor' })).toBeTruthy();
    const who = screen.getByRole('combobox', { name: 'Who' });
    await waitFor(() => {
      expect(within(who).getByRole('option', { name: 'helper (agent)' })).toBeTruthy();
    });
    // The caller is "You", not listed again.
    expect(within(who).queryByRole('option', { name: 'root' })).toBeNull();
    expect(api.permissionWhy).not.toHaveBeenCalled();
    fireEvent.change(who, { target: { value: '9' } });
    fireEvent.change(screen.getByRole('combobox', { name: 'Action' }), { target: { value: 'read' } });
    const ask = screen.getByRole<HTMLButtonElement>('button', { name: 'Ask' });
    expect(ask.disabled).toBe(true);
    fireEvent.change(screen.getByRole('combobox', { name: 'Channel' }), { target: { value: '3' } });
    fireEvent.click(ask);
    expect(api.permissionWhy).toHaveBeenCalledWith('read', 9, 3);
    const answer = await screen.findByRole('group', { name: 'Answer' });
    expect(answer.textContent).toContain('Can helper read messages in #ops?');
    expect(answer.textContent).toContain("Suspended grant: its sponsor's limits suspend this grant");
  });

  it('shows a refusal by code, never the server message', async () => {
    api.permissionWhy.mockResolvedValue({ ok: false, failure: 'invalid', code: 'forbidden', message: 'SERVER TEXT' });
    render(<WhoCanPanel who={operator} channels={[]} onUnauthorized={() => undefined} />);
    fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
    expect(await screen.findByText(/only an owner asks about an owner or an AI administrator/)).toBeTruthy();
    expect(screen.queryByText(/SERVER TEXT/)).toBeNull();
  });

  it('offers only yourself without both permissions', () => {
    render(<WhoCanPanel who={{ ...operator, owner: false, permissions: ['manage_members'] }} channels={[]} onUnauthorized={() => undefined} />);
    expect(within(screen.getByRole('combobox', { name: 'Who' })).getAllByRole('option').map((o) => o.textContent)).toEqual(['You']);
    expect(api.directoryMembers).not.toHaveBeenCalled();
  });
});

describe("the member's own Why?", () => {
  it('lists the denied items, brakes included, and asks about themselves', async () => {
    expect(deniedOwn(member)).toEqual(['create_private_channels', 'make_member_links', 'see_member_directory', 'use_voice', 'share_screen', 'use_camera', 'create_temporary_rooms']);
    api.permissionWhy.mockResolvedValue({ ok: true, value: { allowed: false, action: 'use_voice', principal: 7, chain: [{ kind: 'role_cell', holds: true, detail: '' }, { kind: 'brake', holds: false, detail: '' }] } });
    render(<OwnWhy who={member} onUnauthorized={() => undefined} />);
    expect(api.permissionWhy).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: "Why can't you use voice?" }));
    // About themselves: no principal, no channel.
    expect(api.permissionWhy).toHaveBeenCalledWith('use_voice', undefined, undefined);
    const answer = await screen.findByRole('group', { name: 'Answer' });
    expect(answer.textContent).toContain('Can you use voice?');
    expect(answer.textContent).toContain('Brake: your voice permission was turned off');
    expect(screen.getByText("You can't share your screen.")).toBeTruthy();
  });

  it('draws nothing when nothing is denied, or whoami has no permissions', () => {
    const { container } = render(<OwnWhy who={{ ...member, permissions: undefined }} onUnauthorized={() => undefined} />);
    expect(container.textContent).toBe('');
  });
});

describe('the agent preview', () => {
  const agent: PreviewAgentV1 = {
    manifest: true,
    capabilities: ['messages.read', 'messages.post'],
    channel_grants: [{ channel_id: 3, permissions: ['read', 'post'] }],
    hidden_channel_grants: 1,
    permissions: [],
    brakes: { voice_allowed: false },
    sponsor: { principal_id: 5, name: 'op2' },
    suspended: [{ channel_id: 3, channel_permission: 'read', reason: 'sponsor_not_member' }],
  };
  const store: PreviewStore = {
    target: { id: 9, kind: 'agent', name: 'helper', role: 'member', owner: false, permissions: [], permissions_revision: 1, may_invite: false, voice_allowed: false, agent },
    channels: [{ id: 3, name: 'ops', created_at: at }],
    channelDirectory: [],
    directory: { members: [] },
    members: new Map(),
    loadedAt: Date.parse(at),
  };

  it('starts the existing preview with the agent as the target', () => {
    const start = vi.fn();
    render(
      <PreviewEntry.Provider value={{ start, blocked: null }}>
        <PreviewAgentButton agent={{ id: 9, name: 'helper' }} />
      </PreviewEntry.Provider>,
    );
    fireEvent.click(screen.getByRole('button', { name: 'Preview as this agent: helper' }));
    expect(start).toHaveBeenCalledWith({ id: 9, name: 'helper' });
  });

  it('is not drawn where the page offers no preview, and is disabled while blocked', () => {
    const { container } = render(<PreviewAgentButton agent={{ id: 9, name: 'helper' }} />);
    expect(container.textContent).toBe('');
    render(
      <PreviewEntry.Provider value={{ start: () => undefined, blocked: 'Leave voice to start a preview.' }}>
        <PreviewAgentButton agent={{ id: 9, name: 'helper' }} />
      </PreviewEntry.Provider>,
    );
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Preview as this agent: helper' }).disabled).toBe(true);
  });

  it('names the agent in the banner and marks it as one', () => {
    const exit = vi.fn();
    render(<PreviewBanner store={store} problem={null} onExit={exit} onRefresh={() => undefined} />);
    const band = screen.getByRole('region', { name: 'Preview' });
    expect(band.textContent).toMatch(/^Previewing agent helper +\[Agent\], read-only/);
    expect(band.querySelector('[data-identity="agent"]')).not.toBeNull();
    fireEvent.click(within(band).getByRole('button', { name: 'Exit preview' }));
    expect(exit).toHaveBeenCalled();
  });

  it('keeps the banner of a person as it was', () => {
    render(<PreviewBanner store={{ ...store, target: { ...store.target, kind: 'human', agent: undefined, name: 'alice' } }} problem={null} onExit={() => undefined} onRefresh={() => undefined} />);
    expect(screen.getByRole('region', { name: 'Preview' }).textContent).toContain('Previewing alice, read-only');
  });

  it('shows the agent block: capabilities, grants, brakes, sponsor and suspended grants in words', () => {
    render(<PreviewControls store={store} />);
    const block = screen.getByRole('region', { name: 'Agent grants' });
    const text = block.textContent;
    expect(text).toContain('read messages, post messages');
    expect(text).toContain('#ops: read, post');
    expect(text).toContain("1 in a channel you can't see");
    expect(text).toContain('Voice was turned off for this agent');
    expect(text).toContain('op2');
    expect(text).toContain("read in #ops: suspended, because its sponsor isn't a member of that channel");
  });

  it('shows no agent block for a person', () => {
    render(<PreviewControls store={{ ...store, target: { ...store.target, kind: 'human', agent: undefined } }} />);
    expect(screen.queryByRole('region', { name: 'Agent grants' })).toBeNull();
  });

  it("reads an agent's withheld directories as its empty view, and a person's as a refusal", async () => {
    const forbidden = { ok: false as const, failure: 'invalid' as const, status: 403, code: 'forbidden' };
    const reads = (kind: 'agent' | 'human') => ({
      summary: () => Promise.resolve({ ok: true as const, value: { ...store.target, kind } }),
      channels: () => Promise.resolve({ ok: true as const, value: [...store.channels] }),
      channelDirectory: () => Promise.resolve(forbidden),
      directoryMembers: () => Promise.resolve(forbidden),
      listMembers: () => Promise.resolve(forbidden),
    });
    const asAgent = await loadPreview(reads('agent'), null, 0);
    expect(asAgent.ok).toBe(true);
    if (asAgent.ok) {
      expect(asAgent.store.channelDirectory).toEqual([]);
      expect(asAgent.store.directory.members).toEqual([]);
      expect(asAgent.store.members.get('ops')).toEqual([]);
    }
    expect(await loadPreview(reads('human'), null, 0)).toEqual({ ok: false, failure: 'refused', code: 'forbidden' });
  });

  it("hides the agent row's preview from a non-owner when the agent is an AI administrator", async () => {
    const entry = (owner: boolean) => (
      <PreviewEntry.Provider value={{ start: () => undefined, blocked: null }}>
        <AgentPreviewEntry id={9} name="helper" owner={owner} />
      </PreviewEntry.Provider>
    );
    api.agentManifest.mockResolvedValue({ ok: true, value: { permissions: ['manage_members'] } });
    const { unmount } = render(entry(false));
    await waitFor(() => {
      expect(api.agentManifest).toHaveBeenCalledWith(9);
    });
    expect(screen.queryByRole('button', { name: 'Preview as this agent: helper' })).toBeNull();
    unmount();
    // The owner previews any agent, with no manifest read.
    api.agentManifest.mockClear();
    render(entry(true));
    expect(screen.getByRole('button', { name: 'Preview as this agent: helper' })).toBeTruthy();
    expect(api.agentManifest).not.toHaveBeenCalled();
    cleanup();
    // A non-owner previews an agent without an administrator grant.
    api.agentManifest.mockResolvedValue({ ok: true, value: { permissions: [] } });
    render(entry(false));
    expect(await screen.findByRole('button', { name: 'Preview as this agent: helper' })).toBeTruthy();
  });
});

describe('while the question is out (#3777)', () => {
  it('keeps Why? focusable and asks once for two presses', () => {
    api.permissionWhy.mockReturnValue(held());
    render(<OwnWhy who={member} onUnauthorized={() => undefined} />);
    pressTwice(screen.getByRole('button', { name: "Why can't you use voice?" }));
    expect(api.permissionWhy).toHaveBeenCalledTimes(1);
  });

  it('keeps Ask focusable and asks once for two presses', async () => {
    api.permissionWhy.mockReturnValue(held());
    render(<WhoCanPanel who={operator} channels={[{ id: 3, name: 'ops', created_at: at }]} onUnauthorized={() => undefined} />);
    const who = await screen.findByRole('combobox', { name: 'Who' });
    await waitFor(() => {
      expect(within(who).getByRole('option', { name: 'helper (agent)' })).toBeTruthy();
    });
    fireEvent.change(who, { target: { value: '9' } });
    fireEvent.change(screen.getByRole('combobox', { name: 'Action' }), { target: { value: 'read' } });
    fireEvent.change(screen.getByRole('combobox', { name: 'Channel' }), { target: { value: '3' } });
    pressTwice(screen.getByRole('button', { name: 'Ask' }));
    expect(api.permissionWhy).toHaveBeenCalledTimes(1);
  });
});
