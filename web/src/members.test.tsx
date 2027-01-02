import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { CommunityMembers, MemberRow, Members, type MemberControlsProps } from './Members';
import type { Entry } from './agents/join';
import { DmProvider } from './dm/DmContext';
import type { DmApi } from './dm/api';
import { fake, snapshot } from './dm/testkit';
import { windowOf } from './fakewindow';
import { Lobby } from './Lobby';
import { initialChannels } from './state/channels';
import { longPressMs } from './MessageMenu';
import type { ChannelMemberV1 } from './schema/channel';
import type { ChannelTarget } from './channelTarget';

vi.mock('./api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./api')>();
  return {
    ...actual,
    addChannelMember: vi.fn(),
    directoryMembers: vi.fn(),
    listMembers: vi.fn(),
    putChannelMember: vi.fn(),
    removeChannelMember: vi.fn(),
  };
});

const at = '2026-10-25T00:00:00.000Z';
const nameOf = (target: ChannelTarget) => (typeof target === 'string' ? target : target.name);
const channel = { id: 1, name: 'general', created_at: at, manages: true };
const channels = [channel, { id: 2, name: 'ops', created_at: at }, { id: 3, name: 'dev', created_at: at }];
const memberList: ChannelMemberV1[] = [
  { principal_id: 1, created_at: at, name: 'olivia', kind: 'human', role: 'operator', can_decide: true, manages: false },
  { principal_id: 2, created_at: at, name: 'ada', kind: 'human', role: 'member', can_decide: false, manages: true },
  { principal_id: 3, created_at: at, name: 'avery', kind: 'human', role: 'member', can_decide: true, manages: false },
  { principal_id: 4, created_at: at, name: 'bot', kind: 'agent', manages: false },
  {
    principal_id: 5,
    created_at: at,
    kind: 'human',
    can_decide: false,
    manages: false,
    guest: { handle: 'guest-a7k4m2q9x3h5t8wz', label: 'Pat', tag: 'a7k4' },
  },
];

function entry(member: ChannelMemberV1): Entry {
  const name = member.name ?? member.guest?.label ?? `#${String(member.principal_id)}`;
  return { id: member.principal_id, name, kind: member.kind ?? 'human', sessions: [], live: 0, state: 'offline', status: 'offline' };
}

const people = memberList.filter((member) => member.kind === 'human').map(entry);
const refreshMembers = vi.fn();
const onUnauthorized = vi.fn();

function props(role: 'operator' | 'member', guest = false): MemberControlsProps {
  return { channel, channels, members: memberList, viewer: { role, guest }, refreshMembers, onUnauthorized };
}

function controlsView(controlProps: MemberControlsProps) {
  return (
    <>
      <Members {...controlProps} people={people} />
      <ul aria-label="Agents">
        <MemberRow key={`${String(controlProps.channel.id)}:4`} {...controlProps} principalId={4} className="ag-agent">
          <span className="ag-name">bot</span>
        </MemberRow>
      </ul>
    </>
  );
}

function draw(controlProps: MemberControlsProps) {
  return render(controlsView(controlProps));
}

// The row of a person, found by the name in it.
function row(name: string): HTMLElement {
  const found = screen.getAllByRole('listitem').find((item) => within(item).queryByText(name, { exact: true }) !== null);
  if (found === undefined) throw new Error(`no row for ${name}`);
  return found;
}

function openMenu(name: string): HTMLElement {
  fireEvent.click(within(row(name)).getByRole('button', { name: `Actions for ${name}` }));
  return screen.getByRole('menu', { name: `Actions for ${name}` });
}

function labels(menu: HTMLElement): string[] {
  return within(menu).getAllByRole('menuitem').map((item) => item.textContent);
}

function choose(name: string, item: string) {
  fireEvent.click(within(openMenu(name)).getByRole('menuitem', { name: item }));
}

// confirmRemoval answers the question "Remove from channel" asks.
function confirmRemoval(name: string) {
  fireEvent.click(within(row(name)).getByRole('button', { name: 'Yes, remove' }));
}

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(api.listMembers).mockResolvedValue({ ok: true, value: [] });
});

afterEach(cleanup);

// One DM control in both lists (issue #2702): the same icon button, named
// and with the tooltip "Message <name>".
it('shows the same Message button, with its tooltip, for a person in both member lists (#2702)', async () => {
  const controls: MemberControlsProps = {
    ...props('member'),
    channel: { ...channel, manages: false },
    viewer: { id: 2, role: 'member', guest: false },
  };
  vi.mocked(api.directoryMembers).mockResolvedValue({
    ok: true,
    value: { members: [{ id: 3, name: 'avery', kind: 'human', created_at: at }] },
  });
  render(
    <DmProvider api={fake().api} scope="members-test" me={2}>
      <Members {...controls} people={people} />
      <CommunityMembers viewer={2} channelIds="1" onUnauthorized={onUnauthorized} />
    </DmProvider>,
  );

  const channelPeople = screen.getByRole('list', { name: /^Offline/ });
  const communityPeople = screen.getByRole('region', { name: 'Community members' });
  fireEvent.click(within(communityPeople).getByRole('button', { name: 'Community members' }));
  for (const list of [channelPeople, communityPeople]) {
    const button = await within(list).findByRole('button', { name: 'Message avery' });
    expect(button.getAttribute('title')).toBe('Message avery');
    expect(button.className).toBe('icon-button');
    expect(button.querySelector('svg')).not.toBeNull();
  }
});

// While the inbox loads, both lists keep Message's place, unseen and out of
// reach, so its arrival moves nothing (issue #2702). A ready inbox fills the
// place; one with DMs off, or one refused for good, gives it up.
type SnapshotAnswer = Awaited<ReturnType<DmApi['snapshot']>>;

function renderBothLists(snapshot: DmApi['snapshot']) {
  const controls: MemberControlsProps = {
    ...props('member'),
    channel: { ...channel, manages: false },
    viewer: { id: 2, role: 'member', guest: false },
  };
  vi.mocked(api.directoryMembers).mockResolvedValue({
    ok: true,
    value: { members: [{ id: 3, name: 'avery', kind: 'human', created_at: at }] },
  });
  render(
    <DmProvider api={fake({ snapshot }).api} scope="members-held" me={2}>
      <Members {...controls} people={people} />
      <CommunityMembers viewer={2} channelIds="1" onUnauthorized={onUnauthorized} />
    </DmProvider>,
  );
  const communityPeople = screen.getByRole('region', { name: 'Community members' });
  fireEvent.click(within(communityPeople).getByRole('button', { name: 'Community members' }));
  return [screen.getByRole('list', { name: /^Offline/ }), communityPeople] as const;
}

function expectHeld(list: HTMLElement) {
  const place = list.querySelector('.dm-message-held');
  expect(place?.querySelector('button.icon-button')).not.toBeNull();
  expect(place?.getAttribute('aria-hidden')).toBe('true');
  expect(place?.hasAttribute('inert')).toBe(true);
  expect(within(list).queryByRole('button', { name: 'Message avery' })).toBeNull();
}

it.each([
  ['ready', { ok: true as const, value: snapshot() }, true],
  ['off', { ok: true as const, value: { ...snapshot(), dms_enabled: false } }, false],
  ['refused for good', { ok: false as const, failure: 'forbidden' as const }, false],
])('keeps Message’s place in both member lists while the inbox loads, then the inbox is %s', async (_case, answer: SnapshotAnswer, shown) => {
  let answerSnapshot: (result: SnapshotAnswer) => void = () => undefined;
  const held = new Promise<SnapshotAnswer>((resolve) => { answerSnapshot = resolve; });
  const lists = renderBothLists(vi.fn(() => held));
  await within(lists[1]).findByRole('button', { name: 'avery' });
  for (const list of lists) expectHeld(list);

  await act(async () => { answerSnapshot(answer); await held; });
  for (const list of lists) {
    await waitFor(() => { expect(list.querySelector('.dm-message-held')).toBeNull(); });
    expect(within(list).queryByRole('button', { name: 'Message avery' }) !== null).toBe(shown);
  }
});

// A failed read is tried again after a while (useDmInbox): the place is kept
// through the failure and the retry, and the button fills it once ready.
it('keeps Message’s place in both member lists through a failed inbox read and its retry', async () => {
  let answerFirst: (result: SnapshotAnswer) => void = () => undefined;
  const first = new Promise<SnapshotAnswer>((resolve) => { answerFirst = resolve; });
  const read = vi.fn<DmApi['snapshot']>()
    .mockReturnValueOnce(first)
    .mockResolvedValue({ ok: true, value: snapshot() });
  const lists = renderBothLists(read);
  await within(lists[1]).findByRole('button', { name: 'avery' });
  for (const list of lists) expectHeld(list);

  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  try {
    await act(async () => { answerFirst({ ok: false, failure: 'network' }); await first; });
    for (const list of lists) expectHeld(list);
    expect(read).toHaveBeenCalledTimes(1);

    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(read).toHaveBeenCalledTimes(2);
    for (const list of lists) {
      expect(list.querySelector('.dm-message-held')).toBeNull();
      expect(within(list).getByRole('button', { name: 'Message avery' }).getAttribute('title')).toBe('Message avery');
    }
  } finally {
    vi.useRealTimers();
  }
});

describe('removing someone from a channel asks first (issue #1083)', () => {
  it.each([
    { who: 'an operator', role: 'operator' as const, target: 'bot', id: 4, channelName: 'general' },
    { who: 'an operator, of a person', role: 'operator' as const, target: 'avery', id: 3, channelName: 'general' },
    { who: 'a channel manager', role: 'member' as const, target: 'ada', id: 2, channelName: 'general' },
  ])('$who: the menu item shows the question, with focus on Cancel, and sends nothing', ({ role, target, channelName }) => {
    draw(props(role));
    choose(target, 'Remove from channel');
    expect(api.removeChannelMember).not.toHaveBeenCalled();
    expect(screen.queryByRole('menu')).toBeNull();
    const group = within(row(target)).getByRole('group', { name: `Remove ${target} from #${channelName} and its nets? They lose this channel and its history. This does not ban them or revoke their account.` });
    expect(within(group).getByRole('button', { name: 'Yes, remove' })).toBeDefined();
    expect(document.activeElement).toBe(within(group).getByRole('button', { name: 'Cancel' }));
  });

  it.each([
    { how: 'Cancel', leave: (name: string) => fireEvent.click(within(row(name)).getByRole('button', { name: 'Cancel' })) },
    { how: 'Escape', leave: (name: string) => fireEvent.keyDown(within(row(name)).getByRole('button', { name: 'Cancel' }), { key: 'Escape' }) },
  ])('$how leaves the person in the channel, sends nothing and returns focus to the row’s ⋯ button', ({ leave }) => {
    draw(props('operator'));
    choose('avery', 'Remove from channel');
    leave('avery');
    expect(within(row('avery')).queryByRole('group')).toBeNull();
    expect(api.removeChannelMember).not.toHaveBeenCalled();
    expect(refreshMembers).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(within(row('avery')).getByRole('button', { name: 'Actions for avery' }));
  });

  it.each([
    { who: 'an operator', role: 'operator' as const, target: 'avery', id: 3 },
    { who: 'a channel manager', role: 'member' as const, target: 'ada', id: 2 },
  ])('$who: "Yes, remove" sends one request', async ({ role, target, id }) => {
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: true, value: null });
    draw(props(role));
    choose(target, 'Remove from channel');
    confirmRemoval(target);
    await waitFor(() => {
      expect(refreshMembers).toHaveBeenCalledTimes(1);
    });
    expect(api.removeChannelMember).toHaveBeenCalledTimes(1);
    expect(api.removeChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, id);
    expect(within(row(target)).queryByRole('group')).toBeNull();
  });

  it('a refusal after the yes shows the same line as before, in the row', async () => {
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: false, failure: 'invalid', code: 'forbidden', message: 'the owner membership is protected' });
    draw(props('operator'));
    choose('avery', 'Remove from channel');
    confirmRemoval('avery');
    expect((await within(row('avery')).findByText('the owner membership is protected')).getAttribute('role')).toBe('status');
  });

  it('making a manager and the approver item do not ask', async () => {
    vi.mocked(api.putChannelMember).mockResolvedValue({ ok: true, value: null });
    draw(props('operator'));
    choose('avery', 'Make manager');
    expect(within(row('avery')).queryByRole('group')).toBeNull();
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledTimes(1);
    });
    await waitFor(() => {
      expect(refreshMembers).toHaveBeenCalledTimes(1);
    });
    choose('avery', 'Stop deciding approvals');
    expect(within(row('avery')).queryByRole('group')).toBeNull();
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledTimes(2);
    });
  });
});

describe('administration controls', () => {
  it('gives an operator add and, in each row, a menu with the items the target allows', () => {
    draw(props('operator'));
    expect(screen.getByRole('form', { name: 'Add person by name' })).toBeDefined();
    expect(screen.getByRole('button', { name: 'Add from another channel' })).toBeDefined();
    // Nothing is inline any more.
    expect(screen.queryByRole('checkbox')).toBeNull();
    expect(screen.queryByRole('button', { name: /^(Remove|Make)/ })).toBeNull();
    expect(screen.queryByRole('menu')).toBeNull();
    expect(labels(openMenu('olivia'))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel', 'Make manager', 'Stop deciding approvals']);
    expect(labels(openMenu('ada'))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel', 'Remove as manager', 'Let decide approvals']);
    expect(labels(openMenu('avery'))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel', 'Make manager', 'Stop deciding approvals']);
    fireEvent.click(within(row('Pat')).getByRole('button', { name: 'Actions for Guest: Pat · a7k4' }));
    expect(labels(screen.getByRole('menu', { name: 'Actions for Guest: Pat · a7k4' }))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel']);
    expect(labels(openMenu('bot'))).toEqual(['Ban from channel', 'Remove from channel']);
    expect(screen.getAllByText('Manager')).toHaveLength(1);
    expect(screen.getAllByText('Approver')).toHaveLength(2);
  });

  it('gives the viewer own row no menu and leaves the native one alone (issue #1020: no self-removal, the last owner too)', () => {
    // olivia is the viewer: an operator whose own row would otherwise offer all three items.
    draw({ ...props('operator'), viewer: { id: 1, role: 'operator', guest: false } });
    expect(within(row('olivia')).queryByRole('button', { name: 'Actions for olivia' })).toBeNull();
    expect(fireEvent.contextMenu(row('olivia'))).toBe(true);
    // Another person row still has its menu.
    expect(labels(openMenu('ada'))).toContain('Remove from channel');
  });

  it('lets a manager ban and remove an active guest, which memberDoc sends without a role, but not one who decides approvals', () => {
    draw(props('member'));
    const pat = 'Actions for Guest: Pat · a7k4';
    fireEvent.click(within(row('Pat')).getByRole('button', { name: pat }));
    expect(labels(screen.getByRole('menu', { name: pat }))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel']);
    cleanup();
    const guest = memberList.find((m) => m.principal_id === 5);
    if (guest === undefined) throw new Error('fixture');
    draw({ ...props('member'), members: memberList.map((m) => (m === guest ? { ...guest, can_decide: true } : m)) });
    fireEvent.click(within(row('Pat')).getByRole('button', { name: pat }));
    expect(labels(screen.getByRole('menu', { name: pat }))).toEqual(['Remove from voice']);
  });

  it('gives a manager add and a menu of only the removals the rules allow, with no per-row explanations', () => {
    draw(props('member'));
    expect(screen.getByRole('form', { name: 'Add person by name' })).toBeDefined();
    expect(labels(openMenu('ada'))).toEqual(['Remove from voice', 'Ban from channel', 'Remove from channel']);
    for (const name of ['bot']) {
      expect(within(row(name)).queryByRole('button', { name: `Actions for ${name}` })).toBeNull();
    }
    expect(labels(openMenu('olivia'))).toEqual(['Remove from voice']);
    expect(labels(openMenu('avery'))).toEqual(['Remove from voice']);
    expect(screen.queryByText('Operators can only be removed by an operator.')).toBeNull();
    expect(screen.queryByText('Approvers are removed by an operator.')).toBeNull();
    expect(screen.queryByText('Agents are managed by operators.')).toBeNull();
    // One line, not three (issue #1020, F23).
    expect(screen.getByText('Only operators choose who manages a channel or decides approvals.')).toBeDefined();
    expect(screen.queryByText('Only operators choose who manages a channel.')).toBeNull();
    expect(screen.queryByText('Only operators choose who decides approvals.')).toBeNull();
    expect(document.querySelectorAll('.hint').length).toBe(1);
    expect(screen.queryByRole('checkbox')).toBeNull();
  });

  it.each([false, true])('gives a plain member or guest no menu and no button (guest: %s)', (guest) => {
    draw({ ...props('member', guest), channel: { ...channel, manages: false } });
    expect(screen.queryByRole('form', { name: 'Add person by name' })).toBeNull();
    expect(screen.queryByRole('button', { name: /^(Add|Remove|Make|Actions)/ })).toBeNull();
    expect(screen.queryByRole('checkbox')).toBeNull();
    // At most one explanatory line (issue #1020, F23).
    expect(document.querySelectorAll('.hint').length).toBeLessThanOrEqual(1);
    if (guest) expect(screen.getByText('A guest visit cannot do this; create an account and ask an operator.')).toBeDefined();
    else expect(screen.getByText('Only operators and this channel\'s managers add people.')).toBeDefined();
    // The native menu is left alone on a row with no actions.
    expect(fireEvent.contextMenu(row('ada'))).toBe(true);
  });
});

describe('identity marks', () => {
  it('marks only agent avatars in the community member rows (#2713)', async () => {
    vi.mocked(api.directoryMembers).mockResolvedValue({
      ok: true,
      value: { members: [
        { id: 3, name: 'avery', kind: 'human', created_at: at },
        { id: 4, name: 'bot', kind: 'agent', created_at: at },
      ] },
    });
    render(<CommunityMembers viewer={2} channelIds="1" onUnauthorized={onUnauthorized} />);
    fireEvent.click(screen.getByRole('button', { name: 'Community members' }));
    await screen.findByRole('button', { name: 'bot' });

    expect(row('bot').querySelector('.identity-agent .identity-label')?.textContent).toBe('Agent');
    expect(row('bot').querySelector('.avatar[aria-hidden="true"] > .agent-avatar-marker')).not.toBeNull();
    expect(row('avery').querySelector('.identity-agent, .agent-avatar-marker')).toBeNull();
  });

  it('groups presence and badges beside the profile control so they can wrap together', () => {
    draw(props('operator'));
    const person = within(row('avery'));
    const presence = person.getByText('offline');
    const badge = person.getByText('Approver').closest('.identity-mark');
    expect(presence.parentElement).toBe(badge?.parentElement);
    expect(presence.parentElement?.contains(person.getByRole('button', { name: 'avery' }))).toBe(false);
  });

  it.each([
    { name: 'creator who decides', member: { creator: true, can_decide: true }, shown: true },
    { name: 'creator whose deciding was removed', member: { creator: true, can_decide: false }, shown: false },
    { name: 'a member the server did not mark', member: { can_decide: true }, shown: false },
  ])('marks a creator-approver on the members panel: $name', ({ member, shown }) => {
    const ada: ChannelMemberV1 = { principal_id: 2, created_at: at, name: 'ada', kind: 'human', role: 'member', manages: true, ...member };
    draw({ ...props('operator'), members: memberList.map((m) => (m.principal_id === 2 ? ada : m)) });
    const note = within(row('ada')).queryByRole('note', { name: 'approver since they created it' });
    expect(note !== null).toBe(shown);
    expect(within(row('avery')).queryByRole('note', { name: 'approver since they created it' })).toBeNull();
  });

  it('draws MemberRow marks through the shared component in wire order', () => {
    draw({ ...props('operator'), viewer: { id: 1, role: 'operator', guest: false } });
    const olivia = row('olivia');
    expect(Array.from(olivia.querySelectorAll('.identity-mark')).map((mark) => mark.getAttribute('data-identity'))).toEqual(['you', 'operator', 'approver']);
    expect(within(row('ada')).getByText('Manager').classList.contains('identity-label')).toBe(true);
    expect(within(row('bot')).getByText('Agent').classList.contains('identity-label')).toBe(true);
  });

  it('shows no standing a plain-member payload did not carry', () => {
    const plain: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'plain', kind: 'human', manages: false, can_decide: false };
    const controlProps = { ...props('member'), members: [...memberList, plain] };
    render(<Members {...controlProps} people={[...people, entry(plain)]} />);
    const marks = row('plain').querySelectorAll('.identity-mark');
    expect(Array.from(marks).map((mark) => mark.getAttribute('data-identity'))).toEqual([]);
    expect(within(row('plain')).queryByText('Owner')).toBeNull();
    expect(within(row('plain')).queryByText('Operator')).toBeNull();
  });
});

describe('opening a row\'s menu', () => {
  it('opens by right-click on the row, suppressing the native menu there only', () => {
    draw(props('operator'));
    expect(fireEvent.contextMenu(row('ada'))).toBe(false);
    expect(screen.getByRole('menu', { name: 'Actions for ada' })).toBeDefined();
    expect(fireEvent.contextMenu(screen.getByRole('heading', { name: 'People' }))).toBe(true);
  });

  it('opens by a long press', () => {
    vi.useFakeTimers();
    try {
      draw(props('operator'));
      fireEvent.touchStart(row('ada'), { touches: [{ clientX: 5, clientY: 5 }] });
      act(() => {
        vi.advanceTimersByTime(longPressMs);
      });
      expect(screen.getByRole('menu', { name: 'Actions for ada' })).toBeDefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it('opens from the button, focuses the first item, and Escape closes it and focuses the button', () => {
    draw(props('operator'));
    const button = within(row('ada')).getByRole('button', { name: 'Actions for ada' });
    expect(button.getAttribute('aria-haspopup')).toBe('menu');
    expect(button.getAttribute('aria-expanded')).toBe('false');
    // Enter and Space on a button are clicks in a browser.
    fireEvent.click(button);
    const menu = screen.getByRole('menu', { name: 'Actions for ada' });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(document.activeElement).toBe(within(menu).getAllByRole('menuitem')[0]);
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(within(menu).getAllByRole('menuitem')[1]);
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    expect(screen.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it('closes on an outside press', () => {
    draw(props('operator'));
    openMenu('ada');
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole('menu')).toBeNull();
  });
});

describe('add by exact name', () => {
  it('#3938 keeps the exact name and rereads the people after a lost add answer', async () => {
    vi.mocked(api.addChannelMember).mockResolvedValue({ ok: false, failure: 'network' });
    draw(props('operator'));
    const field = screen.getByLabelText<HTMLInputElement>('Exact name');
    fireEvent.change(field, { target: { value: '  new person  ' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    await screen.findByText('No answer from the server. This page cannot tell whether the person was added.');
    expect(field.value).toBe('  new person  ');
    expect(api.addChannelMember).toHaveBeenCalledOnce();
    expect(refreshMembers).toHaveBeenCalledOnce();
  });

  it('adds the exact text and refreshes the list', async () => {
    vi.mocked(api.addChannelMember).mockResolvedValue({ ok: true, value: memberList[1] as ChannelMemberV1 });
    draw(props('member'));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: '  exact <name>  ' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    await waitFor(() => {
      expect(api.addChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, '  exact <name>  ');
    });
    await waitFor(() => {
      expect(refreshMembers).toHaveBeenCalledTimes(1);
    });
    expect(screen.getByLabelText<HTMLInputElement>('Exact name').value).toBe('');
  });

  it.each(['principal_not_found', 'forbidden', 'invalid_request', 'rate_limited', 'internal_error'])('collapses %s to the one refusal text', async (code) => {
    vi.mocked(api.addChannelMember).mockResolvedValue({ ok: false, failure: 'invalid', code, message: 'a server detail that must not be shown' });
    draw(props('operator'));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: 'nobody' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    expect(await screen.findByText('No one by that name can be added here.')).toBeDefined();
    expect(screen.queryByText(/server detail/)).toBeNull();
    expect(refreshMembers).toHaveBeenCalledTimes(1);
  });
});

describe('joining a private channel on operator standing (issue #3160)', () => {
  const needs = { ok: false, failure: 'invalid', code: 'operator_join_needs_confirmation', message: 'confirm' } as const;

  it('opens a dialog on the 409, and confirm retries by name with the flag', async () => {
    vi.mocked(api.addChannelMember).mockResolvedValueOnce(needs).mockResolvedValueOnce({ ok: true, value: memberList[0] as ChannelMemberV1 });
    draw(props('operator'));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: 'olivia' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    const dialog = await screen.findByRole('group', { name: /operator standing/ });
    expect(dialog.textContent).toMatch(/managers will be told/);
    expect(dialog.textContent).toMatch(/audited/);
    expect(refreshMembers).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join anyway' }));
    await waitFor(() => {
      expect(api.addChannelMember).toHaveBeenLastCalledWith({ name: 'general', id: 1 }, 'olivia', true);
    });
    await waitFor(() => {
      expect(refreshMembers).toHaveBeenCalledTimes(1);
    });
    expect(screen.queryByRole('group', { name: /operator standing/ })).toBeNull();
  });

  it('confirms the name the question was raised for, even if the field was emptied, and closes', async () => {
    vi.mocked(api.addChannelMember).mockResolvedValueOnce(needs).mockResolvedValueOnce({ ok: true, value: memberList[0] as ChannelMemberV1 });
    draw(props('operator'));
    const field = screen.getByLabelText<HTMLInputElement>('Exact name');
    fireEvent.change(field, { target: { value: 'olivia' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    const dialog = await screen.findByRole('group', { name: /operator standing/ });
    fireEvent.change(field, { target: { value: '' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Join anyway' }));
    await waitFor(() => {
      expect(api.addChannelMember).toHaveBeenLastCalledWith({ name: 'general', id: 1 }, 'olivia', true);
    });
    await waitFor(() => {
      expect(screen.queryByRole('group', { name: /operator standing/ })).toBeNull();
    });
  });

  it('cancel sends nothing more', async () => {
    vi.mocked(api.addChannelMember).mockResolvedValue(needs);
    draw(props('operator'));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: 'olivia' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    const dialog = await screen.findByRole('group', { name: /operator standing/ });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('group', { name: /operator standing/ })).toBeNull();
    expect(api.addChannelMember).toHaveBeenCalledTimes(1);
    expect(refreshMembers).not.toHaveBeenCalled();
  });

  it('confirms a picker add with the flag in the PUT body', async () => {
    const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human', can_decide: false };
    vi.mocked(api.listMembers).mockResolvedValue({ ok: true, value: [cara] });
    vi.mocked(api.putChannelMember).mockResolvedValueOnce(needs).mockResolvedValueOnce({ ok: true, value: null });
    draw(props('operator'));
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    const form = await screen.findByRole('form', { name: 'Add person from another channel' });
    await within(form).findByRole('option', { name: 'cara' });
    fireEvent.change(within(form).getByLabelText('Person from another channel'), { target: { value: '6' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Add selected person' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Join anyway' }));
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenLastCalledWith({ name: 'general', id: 1 }, 6, { confirm_operator_standing: true });
    });
  });
});

describe('the shared-channel picker', () => {
  it('#3938 keeps the selected person and rereads the people after a lost add answer', async () => {
    const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human', can_decide: false };
    vi.mocked(api.listMembers).mockResolvedValue({ ok: true, value: [cara] });
    vi.mocked(api.putChannelMember).mockResolvedValue({ ok: false, failure: 'network' });
    draw(props('operator'));
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    await screen.findByRole('option', { name: 'cara' });
    const field = screen.getByLabelText<HTMLSelectElement>('Person from another channel');
    fireEvent.change(field, { target: { value: '6' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add selected person' }));
    await screen.findByText('No answer from the server. This page cannot tell whether the person was added.');
    expect(field.value).toBe('6');
    expect(api.putChannelMember).toHaveBeenCalledOnce();
    expect(refreshMembers).toHaveBeenCalledOnce();
  });

  it('reads only other channels, excludes current people, guests and agents, deduplicates and adds by id', async () => {
    const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human', can_decide: false };
    const dan: ChannelMemberV1 = { principal_id: 7, created_at: at, name: 'dan', kind: 'human', can_decide: false };
    const visitor: ChannelMemberV1 = { principal_id: 8, created_at: at, kind: 'human', guest: { handle: 'guest-z7k4m2q9x3h5t8wz', tag: 'z7k4' } };
    vi.mocked(api.listMembers).mockImplementation((target) => {
      const name = nameOf(target);
      if (name === 'ops') return Promise.resolve({ ok: true, value: [memberList[0] as ChannelMemberV1, cara, memberList[1] as ChannelMemberV1, memberList[3] as ChannelMemberV1, visitor] });
      if (name === 'dev') return Promise.resolve({ ok: true, value: [cara, dan] });
      throw new Error(`the current channel must not be read: ${name}`);
    });
    vi.mocked(api.putChannelMember).mockResolvedValue({ ok: true, value: null });
    draw(props('member'));
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    const form = await screen.findByRole('form', { name: 'Add person from another channel' });
    await within(form).findByRole('option', { name: 'cara' });
    expect(api.listMembers).toHaveBeenCalledTimes(2);
    expect(vi.mocked(api.listMembers).mock.calls.map(([target]) => nameOf(target)).sort()).toEqual(['dev', 'ops']);
    expect(within(form).getAllByRole('option').map((option) => option.textContent)).toEqual(['Choose a person', 'cara', 'dan']);
    fireEvent.change(within(form).getByLabelText('Person from another channel'), { target: { value: '6' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Add selected person' }));
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 6, {});
    });
    expect(refreshMembers).toHaveBeenCalledTimes(1);
  });
});

describe('the shared-channel picker offers by permission (issue #1701)', () => {
  const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human', can_decide: false };
  const helper: ChannelMemberV1 = { principal_id: 9, created_at: at, name: 'helper', kind: 'agent' };
  const viewing = (permissions: string[]): MemberControlsProps => ({ ...props('operator'), viewer: { role: 'operator', owner: false, permissions, guest: false } });

  async function options(controls: MemberControlsProps): Promise<(string | null)[]> {
    vi.mocked(api.listMembers).mockImplementation((target) => Promise.resolve({ ok: true, value: nameOf(target) === 'ops' ? [cara, helper] : [] }));
    draw(controls);
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    const form = await screen.findByRole('form', { name: 'Add person from another channel' });
    await within(form).findByRole('option', { name: 'cara' });
    return within(form).getAllByRole('option').map((option) => option.textContent);
  }

  it('offers an agent to an operator who holds manage_channels', async () => {
    expect(await options(viewing(['manage_channels']))).toEqual(['Choose a person', 'cara', 'helper']);
  });

  it('offers only humans to an operator whose manage_channels is off, as the server treats them as a manager', async () => {
    expect(await options(viewing(['manage_members']))).toEqual(['Choose a person', 'cara']);
  });
});

describe('the shared-channel picker follows the directory (issue #993)', () => {
  it('reads again on a directory tick and replaces its candidates: a renamed person shows, a hidden one is not offered, a chosen one that is gone is unchosen', async () => {
    const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human', can_decide: false };
    const dan: ChannelMemberV1 = { principal_id: 7, created_at: at, name: 'dan', kind: 'human', can_decide: false };
    let ops: ChannelMemberV1[] = [cara, dan];
    vi.mocked(api.listMembers).mockImplementation((target) => Promise.resolve({ ok: true, value: nameOf(target) === 'ops' ? ops : [] }));
    const view = draw(props('member'));
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    const form = await screen.findByRole('form', { name: 'Add person from another channel' });
    await within(form).findByRole('option', { name: 'dan' });
    fireEvent.change(within(form).getByLabelText('Person from another channel'), { target: { value: '7' } });
    ops = [{ ...cara, name: 'karen' }];
    view.rerender(controlsView({ ...props('member'), directoryTick: 1 }));
    await within(form).findByRole('option', { name: 'karen' });
    expect(within(form).getAllByRole('option').map((option) => option.textContent)).toEqual(['Choose a person', 'karen']);
    expect(within(form).getByLabelText<HTMLSelectElement>('Person from another channel').value).toBe('');
    expect(within(form).getByRole<HTMLButtonElement>('button', { name: 'Add selected person' }).disabled).toBe(true);
  });

  it('reads nothing on a tick while the picker is closed', async () => {
    const view = draw(props('member'));
    view.rerender(controlsView({ ...props('member'), directoryTick: 1 }));
    await Promise.resolve();
    expect(api.listMembers).not.toHaveBeenCalled();
  });
});

describe('membership writes', () => {
  it.each([
    ['Remove as manager', api.putChannelMember, 'ada’s channel permissions were changed'],
    ['Remove from channel', api.removeChannelMember, 'ada was removed from the channel'],
  ] as const)('#3938 rereads the people after a lost answer to %s', async (action, write, outcome) => {
    vi.mocked(write).mockResolvedValue({ ok: false, failure: 'network' });
    draw(props('operator'));
    choose('ada', action);
    if (action === 'Remove from channel') confirmRemoval('ada');
    await within(row('ada')).findByText(`No answer from the server. This page cannot tell whether ${outcome}.`);
    expect(write).toHaveBeenCalledOnce();
    expect(refreshMembers).toHaveBeenCalledOnce();
  });

  it('sets manages and can_decide independently and removes by principal id', async () => {
    vi.mocked(api.putChannelMember).mockResolvedValue({ ok: true, value: null });
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: true, value: null });
    draw(props('operator'));
    choose('ada', 'Remove as manager');
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 2, { manages: false });
    });
    choose('avery', 'Stop deciding approvals');
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 3, { can_decide: false });
    });
    choose('ada', 'Let decide approvals');
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 2, { can_decide: true });
    });
    choose('avery', 'Make manager');
    await waitFor(() => {
      expect(api.putChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 3, { manages: true });
    });
    choose('bot', 'Remove from channel');
    confirmRemoval('bot');
    await waitFor(() => {
      expect(api.removeChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 4);
    });
    expect(refreshMembers).toHaveBeenCalledTimes(5);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('shows the server message in the row and refreshes after a refusal of an offered action', async () => {
    vi.mocked(api.putChannelMember).mockResolvedValue({ ok: false, failure: 'invalid', code: 'forbidden', message: 'the owner membership is protected' });
    draw(props('operator'));
    choose('olivia', 'Make manager');
    const line = await screen.findByText('the owner membership is protected');
    expect(line.getAttribute('role')).toBe('status');
    expect(row('olivia').contains(line)).toBe(true);
    expect(refreshMembers).toHaveBeenCalledTimes(1);
  });

  it('uses the existing unauthorized path and does not claim a change', async () => {
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: false, failure: 'unauthorized' });
    draw(props('member'));
    choose('ada', 'Remove from channel');
    confirmRemoval('ada');
    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledTimes(1);
    });
    expect(refreshMembers).not.toHaveBeenCalled();
  });
});

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

const laterChannel = { id: 9, name: 'later', created_at: at, manages: true };
const switched = (role: 'operator' | 'member'): MemberControlsProps => ({ ...props(role), channel: laterChannel, channels: [...channels, laterChannel] });

async function refuseLater<T>(pending: { readonly promise: Promise<T>; readonly resolve: (value: T) => void }, result: T) {
  await act(async () => {
    pending.resolve(result);
    await pending.promise;
  });
}

describe('a pending action', () => {
  it('shows every item of the row as disabled, sends nothing for a choice made meanwhile, and is usable again after', async () => {
    const pending = deferred<api.InviteResult<null>>();
    vi.mocked(api.putChannelMember).mockReturnValueOnce(pending.promise);
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: true, value: null });
    draw(props('operator'));
    choose('avery', 'Make manager');
    expect(api.putChannelMember).toHaveBeenCalledTimes(1);

    const menu = openMenu('avery');
    for (const item of within(menu).getAllByRole('menuitem')) expect(item.getAttribute('aria-disabled')).toBe('true');
    fireEvent.click(within(menu).getByRole('menuitem', { name: 'Remove from channel' }));
    expect(api.removeChannelMember).not.toHaveBeenCalled();
    expect(api.putChannelMember).toHaveBeenCalledTimes(1);
    // It stays open: nothing was chosen.
    expect(screen.getByRole('menu', { name: 'Actions for avery' })).toBeDefined();

    await refuseLater(pending, { ok: true, value: null });
    for (const item of within(screen.getByRole('menu', { name: 'Actions for avery' })).getAllByRole('menuitem')) expect(item.getAttribute('aria-disabled')).toBeNull();
    fireEvent.click(within(screen.getByRole('menu', { name: 'Actions for avery' })).getByRole('menuitem', { name: 'Remove from channel' }));
    confirmRemoval('avery');
    await waitFor(() => {
      expect(api.removeChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 3);
    });
  });
});

describe('pending administration actions on a channel switch', () => {
  it('resets add-by-name and ignores the old channel response', async () => {
    const pending = deferred<api.InviteResult<ChannelMemberV1>>();
    vi.mocked(api.addChannelMember).mockReturnValue(pending.promise);
    const view = draw(props('operator'));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: 'old channel name' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add by name' }));
    expect(screen.getByRole('button', { name: 'Add by name' }).hasAttribute('disabled')).toBe(true);

    view.rerender(controlsView(switched('operator')));
    fireEvent.change(screen.getByLabelText('Exact name'), { target: { value: 'new channel name' } });
    expect(screen.getByLabelText<HTMLInputElement>('Exact name').value).toBe('new channel name');
    expect(screen.getByRole('button', { name: 'Add by name' }).hasAttribute('disabled')).toBe(false);
    await refuseLater(pending, { ok: false, failure: 'invalid', code: 'principal_not_found' });
    expect(screen.queryByText('No one by that name can be added here.')).toBeNull();
    expect(screen.getByLabelText<HTMLInputElement>('Exact name').value).toBe('new channel name');
  });

  it('resets add-selected and ignores the old channel response', async () => {
    const cara: ChannelMemberV1 = { principal_id: 6, created_at: at, name: 'cara', kind: 'human' };
    vi.mocked(api.listMembers).mockResolvedValue({ ok: true, value: [cara] });
    const pending = deferred<api.InviteResult<null>>();
    vi.mocked(api.putChannelMember).mockReturnValue(pending.promise);
    const view = draw(props('member'));
    fireEvent.click(screen.getByRole('button', { name: 'Add from another channel' }));
    const option = await screen.findByRole('option', { name: 'cara' });
    fireEvent.change(screen.getByLabelText('Person from another channel'), { target: { value: option.getAttribute('value') } });
    fireEvent.click(screen.getByRole('button', { name: 'Add selected person' }));
    expect(screen.getByRole('button', { name: 'Add selected person' }).hasAttribute('disabled')).toBe(true);

    view.rerender(controlsView(switched('member')));
    expect(screen.getByRole('button', { name: 'Add from another channel' }).getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('form', { name: 'Add person from another channel' })).toBeNull();
    await refuseLater(pending, { ok: false, failure: 'invalid', message: 'old channel add-selected refusal' });
    expect(screen.queryByText('old channel add-selected refusal')).toBeNull();
  });

  it('resets remove and ignores the old channel response', async () => {
    const pending = deferred<api.InviteResult<null>>();
    vi.mocked(api.removeChannelMember).mockReturnValueOnce(pending.promise).mockResolvedValue({ ok: true, value: null });
    const view = draw(props('member'));
    choose('ada', 'Remove from channel');
    confirmRemoval('ada');
    expect(api.removeChannelMember).toHaveBeenCalledTimes(1);

    view.rerender(controlsView(switched('member')));
    choose('ada', 'Remove from channel');
    confirmRemoval('ada');
    expect(api.removeChannelMember).toHaveBeenCalledTimes(2);
    await refuseLater(pending, { ok: false, failure: 'invalid', message: 'old channel remove refusal' });
    expect(screen.queryByText('old channel remove refusal')).toBeNull();
  });

  it('resets manage and decide and ignores the old channel responses', async () => {
    const pending = deferred<api.InviteResult<null>>();
    vi.mocked(api.putChannelMember).mockReturnValueOnce(pending.promise).mockResolvedValue({ ok: true, value: null });
    const view = draw(props('operator'));
    choose('olivia', 'Make manager');
    choose('avery', 'Stop deciding approvals');
    expect(api.putChannelMember).toHaveBeenCalledTimes(2);

    view.rerender(controlsView(switched('operator')));
    choose('olivia', 'Make manager');
    expect(api.putChannelMember).toHaveBeenCalledTimes(3);
    await refuseLater(pending, { ok: false, failure: 'invalid', message: 'old channel refusal' });
    expect(screen.queryByText('old channel refusal')).toBeNull();
  });
});

describe('a person changing presence keeps their open menu and question (issue #1450)', () => {
  const online = (id: number, state: Entry['state']): Entry[] => people.map((p) => (p.id === id ? { ...p, state } : p));

  it('keeps the menu open, with focus in it, and a choice still works', async () => {
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: true, value: null });
    const p = props('operator');
    const view = render(<Members {...p} people={online(3, 'offline')} />);
    openMenu('avery');
    view.rerender(<Members {...p} people={online(3, 'online')} />);
    const menu = screen.getByRole('menu', { name: 'Actions for avery' });
    expect(menu.contains(document.activeElement)).toBe(true);
    fireEvent.click(within(menu).getByRole('menuitem', { name: 'Remove from channel' }));
    confirmRemoval('avery');
    await waitFor(() => {
      expect(api.removeChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 3);
    });
  });

  it('keeps a pending removal question, with focus on Cancel, and Yes still works', async () => {
    vi.mocked(api.removeChannelMember).mockResolvedValue({ ok: true, value: null });
    const p = props('operator');
    const view = render(<Members {...p} people={online(3, 'online')} />);
    choose('avery', 'Remove from channel');
    view.rerender(<Members {...p} people={online(3, 'offline')} />);
    const group = within(row('avery')).getByRole('group');
    expect(document.activeElement).toBe(within(group).getByRole('button', { name: 'Cancel' }));
    confirmRemoval('avery');
    await waitFor(() => {
      expect(api.removeChannelMember).toHaveBeenCalledWith({ name: 'general', id: 1 }, 3);
    });
  });

  it('keeps a pending ban question', () => {
    const p = props('operator');
    const view = render(<Members {...p} people={online(3, 'online')} />);
    choose('avery', 'Ban from channel');
    expect(within(row('avery')).queryByRole('group')).not.toBeNull();
    view.rerender(<Members {...p} people={online(3, 'offline')} />);
    expect(within(row('avery')).queryByRole('group')).not.toBeNull();
  });
});

describe('a removed person does not get their menu or question back (issue #1450)', () => {
  it.each(['Remove from channel', 'Ban from channel'])('%s: closed after the person leaves and returns', (item) => {
    const p = props('operator');
    const without = { ...p, members: memberList.filter((m) => m.principal_id !== 3) };
    const view = render(<Members {...p} people={people} />);
    choose('avery', item);
    view.rerender(<Members {...without} people={people.filter((e) => e.id !== 3)} />);
    view.rerender(<Members {...p} people={people} />);
    expect(within(row('avery')).queryByRole('group')).toBeNull();
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('an open menu is closed after the person leaves and returns', () => {
    const p = props('operator');
    const without = { ...p, members: memberList.filter((m) => m.principal_id !== 3) };
    const view = render(<Members {...p} people={people} />);
    openMenu('avery');
    view.rerender(<Members {...without} people={people.filter((e) => e.id !== 3)} />);
    view.rerender(<Members {...p} people={people} />);
    expect(screen.queryByRole('menu')).toBeNull();
  });
});

describe('a person profile card', () => {
  it('opens from a people row and follows member marks and presence without a reload', () => {
    const p = props('member');
    const view = render(<Members {...p} people={people} />);
    const opener = within(row('ada')).getByRole('button', { name: 'ada' });
    fireEvent.click(opener);
    const card = screen.getByRole('dialog', { name: 'ada' });
    expect(card.querySelector('.avatar')).not.toBeNull();
    expect(within(card).getByText('Person')).toBeDefined();
    expect(within(card).getByText('Manager')).toBeDefined();
    expect(within(card).getByText('offline')).toBeDefined();
    expect(document.activeElement).toBe(within(card).getByRole('button', { name: 'Close' }));

    const demoted = { ...p, members: memberList.map((member) => member.principal_id === 2 ? { ...member, manages: false } : member) };
    view.rerender(<Members {...demoted} people={people} />);
    expect(within(screen.getByRole('dialog', { name: 'ada' })).queryByText('Manager')).toBeNull();
    const changed = people.map((person) => person.id === 2 ? { ...person, state: 'online' as const, live: 2 } : person);
    view.rerender(<Members {...demoted} people={changed} />);
    expect(within(screen.getByRole('dialog', { name: 'ada' })).getByText('online (2 sessions)')).toBeDefined();
    const onlineList = within(screen.getByRole('list', { name: 'Online — 1' }));
    expect(onlineList.getByTitle('(2 sessions)').textContent).toBe('(2 sessions)');
    expect(onlineList.getByRole('button', { name: 'ada' })).toBeDefined();
  });

  it.each(['removed', 'hidden'])('closes and focuses People when the person is %s', () => {
    const p = props('member');
    const view = render(<Members {...p} people={people} />);
    fireEvent.click(within(row('ada')).getByRole('button', { name: 'ada' }));
    expect(screen.getByRole('dialog', { name: 'ada' })).toBeDefined();
    const heading = screen.getByRole('heading', { name: 'People' });
    view.rerender(<Members {...p} members={memberList.filter((member) => member.principal_id !== 2)} people={people.filter((person) => person.id !== 2)} />);
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(heading);
  });
});

// Issue #2196: Members drawn over the page below the wide breakpoint is a
// modal drawer; a profile card opened in it keeps focus there.
describe('Members in the modal drawer', () => {
  it('keeps focus in the drawer through a profile card, which returns it to its name, and Escape returns it to Members', () => {
    windowOf(false);
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{}', { status: 200 }))));
    render(
      <Lobby
        origin="http://127.0.0.1:8080"
        name="ada"
        me={2}
        channels={initialChannels}
        unread={new Map()}
        connection="connected"
        conversation={<p>conversation</p>}
        panel={<Members {...props('member')} people={people} />}
        voice={null}
        invites={null}
        onOpen={() => undefined}
        onRetry={() => undefined}
        onSignOut={() => undefined}
        onSignOutEverywhere={() => undefined}
        signOutProblem={null}
      />,
    );
    const button = screen.getByRole('button', { name: 'Members' });
    fireEvent.click(button);
    const drawer = screen.getByRole('region', { name: 'Members list' });
    const opener = within(row('ada')).getByRole('button', { name: 'ada' });
    fireEvent.click(opener);
    const card = screen.getByRole('dialog', { name: 'ada' });
    expect(card.closest('[inert]')).toBeNull();
    expect(drawer.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).toBe(within(card).getByRole('button', { name: 'Close' }));
    fireEvent.keyDown(card, { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: 'ada' })).toBeNull();
    expect(screen.getByRole('region', { name: 'Members list' })).toBe(drawer);
    expect(document.activeElement).toBe(opener);
    fireEvent.keyDown(drawer, { key: 'Escape' });
    expect(document.activeElement).toBe(button);
    vi.unstubAllGlobals();
  });
});
