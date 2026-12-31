// The open channel is kept in sight (issue #584): a channel opened from
// elsewhere (the voice strip, the address) may be off screen in a long list,
// and each count still only describes its channel's button (issue #601). The
// sideways row and its overflow cue of #601 are gone: on a phone the list is
// the Channels view, one row a channel (issue #929).
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useMemo } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { ChannelList, useSidebarRoom, voiceName, voiceOrder, type SidebarRoom } from './ChannelList';
import { longPressMs } from './MessageMenu';
import type { ChannelV0 } from './schema/channel';

const channels: ChannelV0[] = ['general', 'book-club', 'game-night'].map((name, i) => ({
  id: i + 1,
  name,
  created_at: '2026-10-18T00:00:00.000Z',
}));

let scrolled: { el: Element; options: unknown }[];
beforeEach(() => {
  scrolled = [];
  // jsdom has no scrollIntoView; the list asks for it only where there is one.
  Element.prototype.scrollIntoView = function (this: Element, options?: boolean | ScrollIntoViewOptions) {
    scrolled.push({ el: this, options });
  };
});
afterEach(() => {
  cleanup();
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
});

const list = (selected: string | null) => <ChannelList channels={channels} selected={selected} unread={new Map()} onOpen={() => undefined} />;

it('keeps single-click browsing and rejects synthetic double-click joins', () => {
  const onOpen = vi.fn();
  const onJoinVoice = vi.fn();
  render(<ChannelList channels={channels} selected="general" unread={new Map()} onOpen={onOpen} onJoinVoice={onJoinVoice} />);
  const club = screen.getByRole('button', { name: 'book-club' });
  fireEvent.click(club);
  expect(onOpen).toHaveBeenCalledExactlyOnceWith('book-club');
  expect(onJoinVoice).not.toHaveBeenCalled();

  fireEvent.pointerDown(club, { pointerType: 'mouse' });
  fireEvent.doubleClick(club);
  expect(onJoinVoice).not.toHaveBeenCalled();
});

describe('the open channel', () => {
  it('is scrolled into view, the least distance, whenever it changes', () => {
    const view = render(list('general'));
    expect(scrolled).toEqual([{ el: screen.getByRole('button', { name: 'general' }), options: { block: 'nearest', inline: 'nearest' } }]);
    view.rerender(list('game-night'));
    expect(scrolled.map((s) => s.el)).toEqual([screen.getByRole('button', { name: 'general' }), screen.getByRole('button', { name: 'game-night' })]);
    expect(scrolled[1]?.options).toEqual({ block: 'nearest', inline: 'nearest' });
  });

  it('is not scrolled to again while it stays the same', () => {
    const view = render(list('book-club'));
    view.rerender(list('book-club'));
    expect(scrolled).toHaveLength(1);
  });

  it('nothing is scrolled while no channel is open', () => {
    render(list(null));
    expect(scrolled).toEqual([]);
  });

  it('works without scrollIntoView, as in jsdom', () => {
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
    const view = render(list('general'));
    view.rerender(list('book-club'));
    expect(screen.getByRole('button', { name: 'book-club' }).getAttribute('aria-current')).toBe('true');
  });
});

// What a screen reader announces as the button's description: the text of the
// elements its aria-describedby names, in order.
function describedBy(button: HTMLElement): string {
  return (button.getAttribute('aria-describedby') ?? '')
    .split(' ')
    .filter((id) => id !== '')
    .map((id) => document.getElementById(id)?.getAttribute('aria-label') ?? document.getElementById(id)?.textContent ?? '')
    .join(' ');
}

describe('a channel topic', () => {
  const draw = (topic?: string) => (
    <ChannelList
      channels={channels.map((channel) => (channel.id === 2 ? { ...channel, topic } : channel))}
      selected="general"
      unread={new Map()}
      onOpen={() => undefined}
    />
  );

  it('is part of the row button tooltip and accessible description only while non-empty', () => {
    const view = render(draw('Books and authors'));
    const button = screen.getByRole('button', { name: 'book-club' });
    expect(button.textContent).toBe('book-club');
    expect(button.getAttribute('title')).toBe('book-club — Books and authors');
    expect(describedBy(button)).toBe('Books and authors');

    view.rerender(draw('Reading together'));
    expect(button.getAttribute('title')).toBe('book-club — Reading together');
    expect(describedBy(button)).toBe('Reading together');

    view.rerender(draw(''));
    expect(button.getAttribute('title')).toBe('book-club');
    expect(describedBy(button)).toBe('');
  });

  it('is still announced beside the badges that describe the row', () => {
    render(
      <ChannelList
        channels={channels.map((channel) => (channel.id === 2 ? { ...channel, topic: 'Books and authors', manages: true } : channel))}
        selected="general"
        unread={new Map([['book-club', 3]])}
        onOpen={() => undefined}
      />,
    );
    const button = screen.getByRole('button', { name: 'book-club' });
    expect((button.getAttribute('aria-describedby') ?? '').split(' ')[0]).toBe('topic-2');
    expect(describedBy(button)).toMatch(/^Books and authors.*manages/);
  });
});

describe('a manages badge', () => {
  it('marks only managed channels and describes the channel button without changing its name', () => {
    const managed = channels.map((channel) => ({ ...channel, manages: channel.id === 2 }));
    render(<ChannelList channels={managed} selected="general" unread={new Map()} onOpen={() => undefined} />);
    const button = screen.getByRole('button', { name: 'book-club' });
    const badge = screen.getByText('manages');
    expect(button.textContent).toBe('book-club');
    expect(button.getAttribute('aria-describedby')).toBe(badge.id);
    expect(badge.closest('button')).toBeNull();
    expect(badge.parentElement).toBe(button.parentElement);
    expect(screen.getByRole('button', { name: 'general' }).getAttribute('aria-describedby')).toBeNull();
  });
});

describe('an unread count', () => {
  it('describes its channel button and leaves the button named for the channel alone', async () => {
    render(<ChannelList channels={channels} selected="general" feedShown unread={new Map([['general', 5], ['book-club', 3]])} onOpen={() => undefined} />);
    // Exact name: the count is not part of it.
    const button = await screen.findByRole('button', { name: 'book-club' });
    expect(button.textContent).toBe('book-club');
    const count = screen.getByRole('img', { name: '3 unread' });
    expect(button.getAttribute('aria-describedby')).toBe(count.id);
    // Beside the button, in the same item: never inside it.
    expect(count.closest('button')).toBeNull();
    expect(count.parentElement).toBe(button.parentElement);
    expect(screen.queryByRole('img', { name: '5 unread' })).toBeNull();
    expect(screen.getByRole('button', { name: 'general' }).getAttribute('aria-describedby')).toBeNull();
  });

  // Issue #2684: with no feed on screen (its history not loaded, or covered),
  // the selected channel's row keeps its count.
  it('stays on the selected channel while its feed is not shown', async () => {
    render(<ChannelList channels={channels} selected="general" unread={new Map([['general', 5]])} onOpen={() => undefined} />);
    expect(await screen.findByRole('img', { name: '5 unread' })).toBeDefined();
  });
});

// Issue #596: how many are in a channel's voice, as text beside its button,
// describing it as the unread count does, never in its name.
// A count alone, as a server from before issue #1103 sends it: no people.
const countsOnly = (occupancy: [number, number][]) => new Map(occupancy.map(([id, count]) => [id, { count, people: null }]));

describe('a voice count', () => {
  const occupied = (occupancy: [number, number][], unread = new Map<string, number>()) => (
    <ChannelList channels={channels} selected="general" unread={unread} occupancy={countsOnly(occupancy)} onOpen={() => undefined} />
  );

  it('says how many are in voice, describes its channel button and leaves the name alone', async () => {
    render(occupied([[3, 3]]));
    const button = await screen.findByRole('button', { name: 'game-night' });
    expect(button.textContent).toBe('game-night');
    const mark = screen.getByRole('img', { name: '3 in voice' });
    expect(mark.textContent).toBe('3');
    // A speaker, hidden from a screen reader: the mark's name says it.
    expect(mark.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
    expect(button.getAttribute('aria-describedby')).toBe(mark.id);
    expect(mark.closest('button')).toBeNull();
    expect(mark.parentElement).toBe(button.parentElement);
  });

  it('shows nothing for a channel with nobody in voice', () => {
    render(occupied([[1, 0]]));
    expect(screen.queryByRole('img', { name: /in voice/ })).toBeNull();
    for (const b of screen.getAllByRole('button')) expect(b.getAttribute('aria-describedby')).toBeNull();
  });

  it('sits beside an unread count, and the button is described by both', () => {
    render(occupied([[2, 1]], new Map([['book-club', 4]])));
    const button = screen.getByRole('button', { name: 'book-club' });
    const mark = screen.getByRole('img', { name: '1 in voice' });
    const unread = screen.getByRole('img', { name: '4 unread' });
    expect(button.getAttribute('aria-describedby')).toBe(`${mark.id} ${unread.id}`);
  });

  it('opens the channel when its button is pressed, as any channel does', () => {
    const opened: string[] = [];
    render(<ChannelList channels={channels} selected="general" unread={new Map()} occupancy={countsOnly([[3, 2]])} onOpen={(n) => { opened.push(n); }} />);
    fireEvent.click(screen.getByRole('button', { name: 'game-night' }));
    expect(opened).toEqual(['game-night']);
  });

  it('follows the counts as they change', () => {
    const view = render(occupied([[3, 2]]));
    expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
    view.rerender(occupied([[3, 1], [1, 4]]));
    expect(screen.getByRole('img', { name: '1 in voice' })).toBeTruthy();
    expect(screen.getByRole('img', { name: '4 in voice' })).toBeTruthy();
    view.rerender(occupied([]));
    expect(screen.queryByRole('img', { name: /in voice/ })).toBeNull();
  });
});

// Issue #1103: who is in a channel's voice, by name, nested under the
// channel; the viewer is "You"; someone not yet named is their id; the list
// folds after five; a row opens the channel and nothing more.
describe('who is in voice', () => {
  const names = new Map<number, string>([
    [10, 'alice'],
    [11, 'bob'],
    [12, 'carol'],
    [13, 'dave'],
    [14, 'erin'],
    [15, 'frank'],
    [16, 'grace'],
  ]);
  const listed = (people: Record<number, number[]>, onOpen: (n: string) => void = () => undefined, voiceNames = names) => (
    <ChannelList
      channels={channels}
      selected="general"
      unread={new Map()}
      occupancy={new Map(Object.entries(people).map(([id, ids]) => [Number(id), { count: ids.length, people: ids }]))}
      voiceNames={voiceNames}
      viewer={7}
      onOpen={onOpen}
    />
  );
  const inVoice = (channel: string) => screen.getByRole('list', { name: `In voice in #${channel}` });
  const rows = (channel: string) => within(inVoice(channel)).getAllByRole('listitem').map((li) => li.textContent);
  // A room the voice panel would publish: these people speaking, nothing
  // else said of anyone, no volumes and no menu. Kept while the set is.
  const useSpeakers = (channel: number, speakers: ReadonlySet<number>): SidebarRoom => useMemo(() => ({
    channel,
    viewer: 7,
    marks: new Map([...speakers].map((id) => [id, 'speaking' as const])),
    silences: new Map(),
    cameras: new Set(),
    elsewhere: false,
    volumes: new Map(),
    onVolume: null,
    onMute: null,
    moderate: null,
    serverMuted: new Set(),
    liftsOwn: false,
  }), [channel, speakers]);

  it('names the people under the channel, in the order the server lists them, as text outside the channel button', () => {
    render(listed({ 3: [10, 11] }));
    expect(rows('game-night')).toEqual(['alice', 'bob']);
    const button = screen.getByRole('button', { name: 'game-night' });
    expect(button.textContent).toBe('game-night');
    expect(inVoice('game-night').closest('button')).toBeNull();
    // Under the channel's row, with the count still beside the button.
    expect(inVoice('game-night').parentElement).toBe(button.parentElement);
    expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
    // No list under a channel with nobody.
    expect(screen.queryByRole('list', { name: 'In voice in #general' })).toBeNull();
  });

  it('says You for the viewer and Member N for someone not yet named', () => {
    render(listed({ 2: [7, 99] }));
    expect(rows('book-club')).toEqual(['You', 'Member 99']);
  });

  it('names the viewer by their own name when the page has it, others unchanged (#1481)', () => {
    render(listed({ 2: [10, 7, 99] }, undefined, new Map([...names, [7, 'nick']])));
    expect(rows('book-club')).toEqual(['alice', 'nick', 'Member 99']);
  });

  it('renders a hostile viewer name as text (#1481)', () => {
    const hostile = '<img src=x onerror=alert(1)>';
    render(listed({ 2: [7] }, undefined, new Map([[7, hostile]])));
    expect(rows('book-club')).toEqual([hostile]);
    expect(inVoice('book-club').querySelector('img')).toBeNull();
  });

  it('folds after five with how many more', () => {
    render(listed({ 3: [10, 11, 12, 13, 14, 15, 16] }));
    expect(rows('game-night')).toEqual(['alice', 'bob', 'carol', 'dave', 'erin', '+2 more']);
  });

  it('counts speakers folded into the last row without moving the named rows', () => {
    function Room({ speakers }: { readonly speakers: ReadonlySet<number> }) {
      useSidebarRoom(useSpeakers(3, speakers));
      return listed({ 3: [10, 11, 12, 13, 14, 15, 16] });
    }
    const view = render(<Room speakers={new Set([15])} />);
    const fold = within(inVoice('game-night')).getByRole('button', { name: '+2 more, 1 speaking' });
    // Said in the row's name: the row's text, and so its size, is as it was.
    expect(rows('game-night')).toEqual(['alice', 'bob', 'carol', 'dave', 'erin', '+2 more']);
    view.rerender(<Room speakers={new Set()} />);
    expect(within(inVoice('game-night')).getByRole('button', { name: '+2 more' })).toBe(fold);
  });

  // Issue #2692: a speaker's row in the joined room says so in its name and
  // rings its dot (the li's class); its content, a sharer's LIVE pill
  // included, is as it was, so nothing in the narrow column moves or is
  // covered. A room this page has not joined has no speaker activity.
  it('marks a sharer who speaks without changing the row\'s content', () => {
    function Rooms({ speakers }: { readonly speakers: ReadonlySet<number> }) {
      useSidebarRoom(useSpeakers(3, speakers));
      return (
        <ChannelList
          channels={channels}
          selected="general"
          unread={new Map()}
          occupancy={new Map([[3, { count: 2, people: [10, 11], sharing: [11] }], [2, { count: 1, people: [12] }]])}
          voiceNames={names}
          viewer={7}
          onOpen={() => undefined}
        />
      );
    }
    const view = render(<Rooms speakers={new Set()} />);
    const sharer = within(inVoice('game-night')).getByRole('button', { name: 'bob, sharing their screen' });
    const quiet = sharer.innerHTML;
    expect(sharer.closest('li')?.classList.contains('speaking')).toBe(false);
    view.rerender(<Rooms speakers={new Set([11, 12])} />);
    expect(within(inVoice('game-night')).getByRole('button', { name: 'bob, sharing their screen, speaking' })).toBe(sharer);
    expect(sharer.closest('li')?.classList.contains('speaking')).toBe(true);
    expect(sharer.innerHTML).toBe(quiet);
    expect(within(inVoice('game-night')).getByRole('button', { name: 'alice' }).closest('li')?.classList.contains('speaking')).toBe(false);
    const elsewhere = within(screen.getByRole('list', { name: 'In voice in #book-club' })).getByRole('button', { name: 'carol' });
    expect(elsewhere.closest('li')?.classList.contains('speaking')).toBe(false);
  });

  it('shows all five when there are no more than five', () => {
    render(listed({ 3: [10, 11, 12, 13, 14] }));
    expect(rows('game-night')).toEqual(['alice', 'bob', 'carol', 'dave', 'erin']);
  });

  it('folds the sixth into +1 more', () => {
    render(listed({ 3: [10, 11, 12, 13, 14, 15] }));
    expect(rows('game-night')).toEqual(['alice', 'bob', 'carol', 'dave', 'erin', '+1 more']);
  });

  it('opens the channel from a name or from the fold, and nothing else', () => {
    const opened: string[] = [];
    render(listed({ 3: [10, 11, 12, 13, 14, 15] }, (n) => { opened.push(n); }));
    fireEvent.click(within(inVoice('game-night')).getByRole('button', { name: 'bob' }));
    fireEvent.click(within(inVoice('game-night')).getByRole('button', { name: '+1 more' }));
    expect(opened).toEqual(['game-night', 'game-night']);
  });

  it('keeps the rows out of the tab order: the channel button does what they do', () => {
    render(listed({ 3: [10, 11] }));
    for (const b of within(inVoice('game-night')).getAllByRole('button')) expect(b.tabIndex).toBe(-1);
    expect(screen.getByRole('button', { name: 'general' }).tabIndex).toBe(0);
  });

  it('shows the count alone when the server did not say who', () => {
    render(<ChannelList channels={channels} selected="general" unread={new Map()} occupancy={countsOnly([[3, 2]])} voiceNames={names} viewer={7} onOpen={() => undefined} />);
    expect(screen.getByRole('img', { name: '2 in voice' })).toBeTruthy();
    expect(screen.queryByRole('list', { name: /^In voice in/ })).toBeNull();
  });

  it('follows the people and their names as they change', () => {
    const view = render(listed({ 3: [10, 99] }));
    expect(rows('game-night')).toEqual(['alice', 'Member 99']);
    view.rerender(listed({ 3: [10, 99] }, undefined, new Map([...names, [99, 'zed']])));
    expect(rows('game-night')).toEqual(['alice', 'zed']);
    view.rerender(listed({ 3: [99] }, undefined, new Map([...names, [99, 'zed']])));
    expect(rows('game-night')).toEqual(['zed']);
    view.rerender(listed({}));
    expect(screen.queryByRole('list', { name: /^In voice in/ })).toBeNull();
  });
});

// Issue #3365: where the channel list is beside the voice section, the rows
// of the room it shows are who is in voice. A row says the person's state,
// and opens a small menu: their volume while this page is in the room, and
// for a moderator Remove from voice, with the roster's confirmation and call.
describe('an occupant row\'s menu', () => {
  const names = new Map<number, string>([[7, 'alice'], [11, 'bob'], [12, 'carol']]);
  const room = (over: Partial<SidebarRoom> = {}): SidebarRoom => ({
    channel: 3,
    viewer: 7,
    marks: new Map(),
    silences: new Map(),
    cameras: new Set(),
    elsewhere: false,
    volumes: new Map(),
    onVolume: null,
    onMute: null,
    moderate: null,
    serverMuted: new Set(),
    liftsOwn: false,
    ...over,
  });
  // People null is occupancy with nothing for the channel.
  function Room({ value, onOpen = () => undefined, people = [7, 11, 12], sharing = [] }: { readonly value: SidebarRoom; readonly sharing?: readonly number[]; readonly onOpen?: (name: string) => void; readonly people?: readonly number[] | null }) {
    useSidebarRoom(value);
    return (
      <ChannelList
        channels={channels}
        selected="general"
        unread={new Map()}
        occupancy={people === null ? new Map() : new Map([[3, { count: people.length, people, sharing }]])}
        voiceNames={names}
        viewer={7}
        onOpen={onOpen}
      />
    );
  }
  const people = () => within(screen.getByRole('list', { name: 'In voice in #game-night' }));
  const confirmation = { name: 'Confirm moderation' };
  function askToRemoveBob() {
    fireEvent.click(people().getByRole('button', { name: 'bob' }));
    fireEvent.click(within(screen.getByRole('group', { name: 'bob in voice' })).getByRole('button', { name: 'Remove from voice' }));
    return within(screen.getByRole('group', confirmation));
  }
  function pendingRemovalAnswer() {
    let resolve!: (answer: api.InviteResult<null>) => void;
    const promise = new Promise<api.InviteResult<null>>((done) => { resolve = done; });
    return { promise, resolve };
  }

  it('sets a person\'s volume from their row, and offers no removal to someone who may not moderate', () => {
    const onVolume = vi.fn();
    const opened: string[] = [];
    render(<Room value={room({ onVolume, onMute: vi.fn() })} onOpen={(n) => { opened.push(n); }} />);
    const bob = people().getByRole('button', { name: 'bob' });
    expect(bob.tabIndex).toBe(0);
    expect(bob.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(bob);
    expect(opened).toEqual([]);
    expect(bob.getAttribute('aria-expanded')).toBe('true');
    const menu = screen.getByRole('group', { name: 'bob in voice' });
    const slider = within(menu).getByRole('slider', { name: 'Volume of bob' });
    expect(document.activeElement).toBe(slider);
    fireEvent.change(slider, { target: { value: '40' } });
    expect(onVolume).toHaveBeenCalledExactlyOnceWith(11, 0.4);
    expect(within(menu).queryByRole('button', { name: 'Remove from voice' })).toBeNull();
    // The viewer's own row has nothing to offer: it opens the channel.
    const own = people().getByRole('button', { name: 'alice' });
    expect(own.tabIndex).toBe(-1);
    expect(own.hasAttribute('aria-expanded')).toBe(false);
    // Escape closes the menu and puts focus back on the row.
    fireEvent.keyDown(slider, { key: 'Escape' });
    expect(screen.queryByRole('group', { name: 'bob in voice' })).toBeNull();
    expect(document.activeElement).toBe(bob);
    fireEvent.click(own);
    expect(opened).toEqual(['game-night']);
  });

  it('shows a volume that is not 100% on the row, in its name and as a mark', () => {
    render(<Room value={room({ onVolume: vi.fn(), onMute: vi.fn(), volumes: new Map([[11, 0.4], [12, 1]]) })} />);
    const bob = people().getByRole('button', { name: 'bob, volume 40%' });
    expect(bob.textContent).toBe('bob40%');
    expect(people().getByRole('button', { name: 'carol' }).textContent).toBe('carol');
    fireEvent.click(bob);
    expect(within(screen.getByRole('group', { name: 'bob in voice' })).getByRole('slider', { name: 'Volume of bob' })).toHaveProperty('value', '40');
  });

  // Issue #3575: the viewer's own mute of someone, in words on the row and by
  // an icon that is not the one of the person's own muted microphone.
  it('mutes someone for the viewer from their row, and says so apart from their own mute', () => {
    const onMute = vi.fn();
    const { rerender } = render(<Room value={room({ onVolume: vi.fn(), onMute })} />);
    fireEvent.click(people().getByRole('button', { name: 'bob' }));
    const button = screen.getByRole('button', { name: 'Mute bob for you' });
    expect(button.textContent).toBe('Mute for me');
    fireEvent.click(button);
    expect(onMute).toHaveBeenLastCalledWith(11, true);
    rerender(<Room value={room({ onVolume: vi.fn(), onMute, volumes: new Map([[11, 0]]), silences: new Map([[11, 'muted'], [12, 'muted']]) })} />);
    const bob = people().getByRole('button', { name: 'bob, muted, muted by you' });
    const own = bob.querySelector('.voice-silence svg')?.innerHTML;
    const mine = bob.querySelector('[title="Muted by you"] svg')?.innerHTML;
    expect(mine).toBeTruthy();
    expect(mine).not.toBe(own);
    expect(people().getByRole('button', { name: 'carol, muted' }).querySelector('[title="Muted by you"]')).toBeNull();
    const unmute = screen.getByRole('button', { name: 'Unmute bob' });
    expect(unmute.textContent).toBe('Unmute');
    expect(screen.getByRole('slider', { name: 'Volume of bob' }).getAttribute('aria-valuetext')).toBe('muted by you');
    fireEvent.click(unmute);
    expect(onMute).toHaveBeenLastCalledWith(11, false);
  });

  it('says that a mute is of the voice alone while the person shares a screen', () => {
    const muted = room({ onVolume: vi.fn(), onMute: vi.fn(), volumes: new Map([[11, 0]]) });
    const { rerender } = render(<Room value={muted} sharing={[11]} />);
    fireEvent.click(people().getByRole('button', { name: /^bob/ }));
    expect(screen.getByRole('group', { name: 'bob in voice' }).textContent).toContain('Only their voice. Their stream has its own Mute share.');
    rerender(<Room value={muted} />);
    expect(screen.getByRole('group', { name: 'bob in voice' }).textContent).not.toContain('Mute share');
  });

  it('offers no volume and no mute where the page can set neither, as in the desktop app', () => {
    render(<Room value={room()} />);
    expect(people().getByRole('button', { name: 'bob' }).hasAttribute('aria-expanded')).toBe(false);
    expect(screen.queryByRole('button', { name: /for you$/ })).toBeNull();
  });

  it('offers Remove from voice to a moderator, with the roster\'s confirmation and call', async () => {
    const moderate = vi.spyOn(api, 'moderate').mockResolvedValue({ ok: true, value: null });
    try {
      render(<Room value={room({ moderate: 'game-night' })} />);
      // Without this page in the room there is no volume, but removal is offered,
      // on the viewer's own row too, as on the roster's chips.
      expect(people().getByRole('button', { name: 'alice' }).getAttribute('aria-expanded')).toBe('false');
      fireEvent.click(people().getByRole('button', { name: 'bob' }));
      const menu = within(screen.getByRole('group', { name: 'bob in voice' }));
      expect(menu.queryByRole('slider')).toBeNull();
      fireEvent.click(menu.getByRole('button', { name: 'Remove from voice' }));
      const confirm = within(screen.getByRole('group', { name: 'Confirm moderation' }));
      expect(confirm.getByText('Remove bob from voice in #game-night now. They can rejoin; chat access is unchanged.')).toBeTruthy();
      expect(moderate).not.toHaveBeenCalled();
      fireEvent.click(confirm.getByRole('button', { name: 'Remove from voice' }));
      await act(() => Promise.resolve());
      expect(moderate).toHaveBeenCalledExactlyOnceWith({ name: 'game-night', id: 3 }, 'kickVoice', 11);
      expect(confirm.getByRole('status').textContent).toBe('Removed or already absent/removed.');
    } finally {
      moderate.mockRestore();
    }
  });

  it.each([
    ['the room changes', { channel: 1, moderate: 'general' }],
    ['the viewer leaves voice', { onVolume: null }],
    ['moderation rights are lost', { moderate: null }],
  ] satisfies [string, Partial<SidebarRoom>][])('clears the removal when %s', (_, change) => {
    const value = room({ moderate: 'game-night', onVolume: vi.fn(), onMute: vi.fn() });
    const view = render(<Room value={value} />);
    askToRemoveBob();
    const general = screen.getByRole('button', { name: 'general' });
    general.focus();

    view.rerender(<Room value={{ ...value, ...change }} />);
    expect(screen.queryByRole('group', confirmation)).toBeNull();
    expect(document.activeElement).toBe(general);
    view.rerender(<Room value={value} />);
    expect(screen.queryByRole('group', confirmation)).toBeNull();
  });

  it('moves focus from a hidden removal to the channel button', () => {
    const view = render(<Room value={room({ moderate: 'game-night' })} />);
    const confirm = askToRemoveBob();
    expect(document.activeElement).toBe(confirm.getByRole('button', { name: 'Cancel' }));

    view.rerender(<Room value={room()} />);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'game-night' }));
  });

  it('does not bring back a cleared removal when its answer arrives', async () => {
    const { promise, resolve } = pendingRemovalAnswer();
    const moderate = vi.spyOn(api, 'moderate').mockReturnValue(promise);
    try {
      const value = room({ moderate: 'game-night' });
      const view = render(<Room value={value} />);
      const confirm = askToRemoveBob();
      fireEvent.click(confirm.getByRole('button', { name: 'Remove from voice' }));
      expect(moderate).toHaveBeenCalledExactlyOnceWith({ name: 'game-night', id: 3 }, 'kickVoice', 11);

      view.rerender(<Room value={room({ channel: 1 })} />);
      expect(screen.queryByRole('group', confirmation)).toBeNull();
      await act(() => {
        resolve({ ok: true, value: null });
        return promise;
      });
      view.rerender(<Room value={value} />);
      expect(screen.queryByRole('group', confirmation)).toBeNull();
    } finally {
      moderate.mockRestore();
    }
  });

  // The confirmation is the channel row's: occupancy dropping the channel for
  // a moment, or the last person going, keeps it and its answer, and its
  // Close then hands focus to the channel's button.
  it('keeps a removal\'s confirmation and answer while the channel is out of occupancy, and closes to the channel', async () => {
    const { promise, resolve } = pendingRemovalAnswer();
    const moderate = vi.spyOn(api, 'moderate').mockReturnValue(promise);
    try {
      const value = room({ moderate: 'game-night' });
      const view = render(<Room value={value} people={[11]} />);
      const confirm = askToRemoveBob();
      fireEvent.click(confirm.getByRole('button', { name: 'Remove from voice' }));
      expect(moderate).toHaveBeenCalledExactlyOnceWith({ name: 'game-night', id: 3 }, 'kickVoice', 11);
      view.rerender(<Room value={value} people={null} />);
      expect(people().queryByRole('button', { name: 'bob' })).toBeNull();
      expect(people().getByRole('group', confirmation)).toBeTruthy();
      await act(() => {
        resolve({ ok: true, value: null });
        return promise;
      });
      view.rerender(<Room value={{ ...value }} people={[]} />);
      const answer = within(people().getByRole('group', confirmation));
      expect(answer.getByRole('status').textContent).toBe('Removed or already absent/removed.');
      fireEvent.click(answer.getByRole('button', { name: 'Close' }));
      expect(screen.queryByRole('list', { name: 'In voice in #game-night' })).toBeNull();
      expect(document.activeElement?.querySelector('.channel-name')?.textContent).toBe('game-night');
    } finally {
      moderate.mockRestore();
    }
  });

  it('says speaking, sending, muted and deafened in the row\'s name and its mark, one at a time', () => {
    const view = render(<Room value={room({ marks: new Map([[11, 'speaking'], [12, 'sending']]), silences: new Map([[7, 'deafened']]) })} />);
    expect(people().getByRole('button', { name: 'bob, speaking' }).closest('li')?.className).toBe('speaking');
    expect(people().getByRole('button', { name: 'carol, sending' }).closest('li')?.className).toBe('sending');
    expect(people().getByRole('button', { name: 'alice, deafened' }).closest('li')?.className).toBe('deafened me');
    view.rerender(<Room value={room({ silences: new Map([[11, 'muted']]) })} />);
    expect(people().getByRole('button', { name: 'bob, muted' }).closest('li')?.className).toBe('muted');
    expect(people().getByRole('button', { name: 'carol' }).closest('li')?.className).toBe('');
  });

  // The scope addition to #3365: an avatar beside every name, and the one
  // light, a ring around it, on the row of whoever speaks and on the
  // viewer's own while they send (their push to talk).
  it('puts each person\'s avatar beside their name, ringed while they speak or send', () => {
    render(<Room value={room({ marks: new Map([[11, 'speaking'], [7, 'sending']]) })} />);
    for (const [name, initial] of [['alice, sending', 'A'], ['bob, speaking', 'B'], ['carol', 'C']] as const) {
      const row = people().getByRole('button', { name });
      const avatar = row.querySelector('.voice-person-face > .avatar');
      expect(avatar?.getAttribute('data-initial')).toBe(initial);
      expect(avatar?.getAttribute('aria-hidden')).toBe('true');
      expect(row.firstElementChild?.classList.contains('voice-person-face')).toBe(true);
    }
    expect(people().getByRole('button', { name: 'alice, sending' }).closest('li')?.className).toBe('sending me');
    expect(people().getByRole('button', { name: 'bob, speaking' }).closest('li')?.className).toBe('speaking');
  });

  // A desktop viewer has no roster beside the list (#3365), so the row says
  // what the chip's camera tag did: someone else's camera, in the row's name
  // and as a glyph after it. The viewer's own camera is the voice section's.
  it('says someone else\'s camera in the row\'s name and as a glyph, never the viewer\'s own', () => {
    render(<Room value={room({ cameras: new Set([7, 11]), onVolume: vi.fn(), onMute: vi.fn(), volumes: new Map([[11, 0.4]]) })} />);
    const bob = people().getByRole('button', { name: 'bob, camera, volume 40%' });
    const glyph = bob.querySelector('.voice-person-camera');
    expect(glyph?.getAttribute('aria-hidden')).toBe('true');
    expect(glyph?.querySelector('.icon')).not.toBeNull();
    const alice = people().getByRole('button', { name: 'alice' });
    expect(alice.querySelector('.voice-person-camera')).toBeNull();
    expect(people().getByRole('button', { name: 'carol' }).querySelector('.voice-person-camera')).toBeNull();
  });

  it('names the viewer listed from another device', () => {
    render(<Room value={room({ elsewhere: true })} />);
    expect(people().getByRole('button', { name: 'alice (on another device)' })).toBeTruthy();
  });

  it('shows everyone from +M more where the rows have menus', () => {
    render(<Room value={room({ onVolume: vi.fn(), onMute: vi.fn() })} people={[7, 11, 12, 13, 14, 15, 16]} />);
    const more = people().getByRole('button', { name: '+2 more' });
    fireEvent.click(more);
    expect(people().getAllByRole('listitem')).toHaveLength(8);
    expect(more.textContent).toBe('Show fewer');
    expect(more.getAttribute('aria-expanded')).toBe('true');
  });
});

// Issue #2555: a LIVE pill beside everyone in a channel's voice who is
// sharing a screen, for a viewer who is not in the call as much as one who
// is, coming and going with the occupancy document.
describe('sharers in a channel list', () => {
  const names = new Map([
    [10, 'alice'],
    [11, 'bob'],
    [12, 'carol'],
    [13, 'dave'],
    [14, 'erin'],
    [15, 'frank'],
  ]);
  const shown = (people: number[], sharing?: number[]) => (
    <ChannelList
      channels={channels}
      selected="general"
      unread={new Map()}
      occupancy={new Map([[3, sharing === undefined ? { count: people.length, people } : { count: people.length, people, sharing }]])}
      voiceNames={names}
      viewer={7}
      onOpen={() => undefined}
    />
  );
  const list = () => screen.getByRole('list', { name: 'In voice in #game-night' });
  const pills = () => list().querySelectorAll('.live-badge');

  it.each([
    { name: 'nobody sharing', people: [10, 11], sharing: undefined, live: [] as string[] },
    { name: 'sharers stated as none', people: [10, 11], sharing: [], live: [] },
    { name: 'one sharer', people: [10, 11], sharing: [11], live: ['bob, sharing their screen'] },
    { name: 'several sharers (#1483)', people: [10, 11, 12], sharing: [10, 12], live: ['alice, sharing their screen', 'carol, sharing their screen'] },
  ])('badges the sharers only: $name', ({ people, sharing, live }) => {
    render(shown(people, sharing));
    const named = within(list())
      .getAllByRole('button')
      .map((b) => b.getAttribute('aria-label'))
      .filter((n) => n !== null);
    expect(named).toEqual(live);
    expect(pills()).toHaveLength(live.length);
    for (const pill of pills()) {
      expect(pill.textContent).toBe('LIVE');
      // The row's name says it; the pill is not read twice.
      expect(pill.getAttribute('aria-hidden')).toBe('true');
    }
    // The channel's own button keeps its name.
    expect(screen.getByRole('button', { name: 'game-night' }).textContent).toBe('game-night');
  });

  it('is found by its accessible name, and the row still opens the channel', () => {
    const opened: string[] = [];
    render(
      <ChannelList
        channels={channels}
        selected="general"
        unread={new Map()}
        occupancy={new Map([[3, { count: 2, people: [10, 11], sharing: [11] }]])}
        voiceNames={names}
        viewer={7}
        onOpen={(n) => {
          opened.push(n);
        }}
      />,
    );
    fireEvent.click(within(list()).getByRole('button', { name: 'bob, sharing their screen' }));
    expect(opened).toEqual(['game-night']);
  });

  it('lists sharers first so a share is never folded into +M more', () => {
    render(shown([10, 11, 12, 13, 14, 15], [15]));
    const rows = within(list())
      .getAllByRole('listitem')
      .map((li) => li.textContent);
    expect(rows).toEqual(['frankLIVE', 'alice', 'bob', 'carol', 'dave', '+1 more']);
  });

  it('keeps the server order when nobody is sharing', () => {
    render(shown([10, 11, 12, 13, 14, 15]));
    expect(pills()).toHaveLength(0);
    expect(within(list()).getAllByRole('listitem')[0]?.textContent).toBe('alice');
  });

  it('comes and goes with the document', () => {
    const view = render(shown([10, 11]));
    expect(pills()).toHaveLength(0);
    view.rerender(shown([10, 11], [10]));
    expect(within(list()).getByRole('button', { name: 'alice, sharing their screen' })).toBeTruthy();
    view.rerender(shown([10, 11], [10, 11]));
    expect(pills()).toHaveLength(2);
    view.rerender(shown([10, 11]));
    expect(pills()).toHaveLength(0);
    expect(within(list()).getByRole('button', { name: 'alice' })).toBeTruthy();
  });
});

// An empty list says who can change that (issue #695): by default an
// operator, and for someone who may make a channel, less, since the control
// to do it is beside the list.
describe('an empty list', () => {
  it('says an operator needs to add the person, by default', () => {
    render(<ChannelList channels={[]} selected={null} unread={new Map()} onOpen={() => undefined} />);
    expect(screen.getByText('No channels yet: an operator needs to add you to one')).toBeTruthy();
    expect(screen.queryByRole('list')).toBeNull();
  });

  it('says what it is given instead', () => {
    render(<ChannelList channels={[]} selected={null} unread={new Map()} empty="No channels yet" onOpen={() => undefined} />);
    expect(screen.getByText('No channels yet')).toBeTruthy();
    expect(screen.queryByText(/an operator needs to add you/)).toBeNull();
  });
});

// A channel renamed keeps its place, count and focus stop by id (issue #728).
describe('a rename', () => {
  it('a channel renamed keeps its place, stays the open one and is opened by its new name', () => {
    const opened: string[] = [];
    const renamed = channels.map((c) => (c.id === 2 ? { ...c, name: 'readers' } : c));
    const props = {
      unread: new Map([['readers', 2]]),
      onOpen: (name: string) => {
        opened.push(name);
      },
    };
    const view = render(<ChannelList channels={channels} selected="book-club" {...props} />);
    const before = screen.getByRole('button', { name: 'book-club' });
    view.rerender(<ChannelList channels={renamed} selected="readers" {...props} />);
    const after = screen.getByRole('button', { name: 'readers' });
    // The same element, in the same place: the list follows the channel by id.
    expect(after).toBe(before);
    expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(['general', 'readers2', 'game-night']);
    expect(after.getAttribute('aria-current')).toBe('true');
    expect(after.tabIndex).toBe(0);
    expect(screen.getByRole('img', { name: '2 unread' })).toBeTruthy();
    fireEvent.click(after);
    expect(opened).toEqual(['readers']);
  });
});

// Issue #1135: a channel's ⋯ menu, with Invite people and Rename channel…, by
// viewer and by channel. The list is given what the viewer may do; a row with
// nothing to do has no ⋯.
describe('a channel row\'s menu', () => {
  const managed = channels.map((c) => ({ ...c, manages: c.id === 2 }));
  const row = (name: string) => screen.getByRole('button', { name }).closest('li') as HTMLElement;
  const more = (name: string) => within(row(name)).getByRole('button', { name: `Actions for ${name}` });
  const labels = (name: string) => within(screen.getByRole('menu', { name: `Actions for ${name}` })).getAllByRole('menuitem').map((i) => i.textContent);
  const rename = (channel: ChannelV0, close: () => void) => (
    <form aria-label={`Rename ${channel.name}`}>
      <button type="button" onClick={close}>
        Cancel
      </button>
    </form>
  );
  const draw = (extra: Partial<Parameters<typeof ChannelList>[0]> = {}, list: readonly ChannelV0[] = managed) =>
    render(<ChannelList channels={list} selected="general" unread={new Map()} onOpen={() => undefined} {...extra} />);

  it('gives a plain member without may_invite no ⋯ at all, and leaves the native menu alone', () => {
    draw({ canRename: () => false, renderRename: rename });
    expect(screen.queryByRole('button', { name: /^Actions for/ })).toBeNull();
    expect(fireEvent.contextMenu(row('general'))).toBe(true);
  });

  it('offers Invite people alone to a member who may invite, on every channel', () => {
    draw({ onInvite: () => undefined, canRename: () => false, renderRename: rename });
    for (const name of ['general', 'book-club', 'game-night']) {
      fireEvent.click(more(name));
      expect(labels(name)).toEqual(['Invite people']);
      fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    }
  });

  it('offers a manager Rename on the channel they manage only', () => {
    draw({ canRename: (c) => c.manages === true, renderRename: rename });
    expect(within(row('general')).queryByRole('button', { name: /^Actions for/ })).toBeNull();
    expect(within(row('game-night')).queryByRole('button', { name: /^Actions for/ })).toBeNull();
    fireEvent.click(more('book-club'));
    expect(labels('book-club')).toEqual(['Rename channel…']);
  });

  it('offers an operator who may invite both items on every channel', () => {
    draw({ onInvite: () => undefined, canRename: () => true, renderRename: rename });
    for (const name of ['general', 'book-club', 'game-night']) {
      fireEvent.click(more(name));
      expect(labels(name)).toEqual(['Invite people', 'Rename channel…']);
      fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    }
  });

  it('offers Set topic beside Rename only where its caller allows it, and opens that row’s form', () => {
    const setTopic = (channel: ChannelV0, close: () => void) => (
      <form aria-label={`Set topic for ${channel.name}`}>
        <button type="button" onClick={close}>Cancel</button>
      </form>
    );
    draw({ canRename: (c) => c.manages === true, renderRename: rename, canSetTopic: (c) => c.manages === true, renderTopic: setTopic });
    expect(within(row('general')).queryByRole('button', { name: /^Actions for/ })).toBeNull();
    fireEvent.click(more('book-club'));
    expect(labels('book-club')).toEqual(['Rename channel…', 'Set topic']);
    fireEvent.click(screen.getByRole('menuitem', { name: 'Set topic' }));
    expect(within(row('book-club')).getByRole('form', { name: 'Set topic for book-club' })).toBeDefined();
  });

  it('keeps the ⋯ outside the channel button, which keeps its name and still opens the channel', () => {
    const opened: string[] = [];
    draw({ onInvite: () => undefined, onOpen: (n: string) => opened.push(n) });
    const button = screen.getByRole('button', { name: 'book-club' });
    expect(button.querySelector('button')).toBeNull();
    expect(button.textContent).toBe('book-club');
    expect(more('book-club').closest('button:not([aria-haspopup])')).toBeNull();
    fireEvent.click(button);
    expect(opened).toEqual(['book-club']);
  });

  it('Invite people hands the row\'s channel (not the open one) to the opener and closes the menu', () => {
    const asked: string[] = [];
    draw({ onInvite: (c: ChannelV0) => asked.push(c.name) });
    fireEvent.click(more('game-night'));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Invite people' }));
    expect(asked).toEqual(['game-night']);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('Rename shows the form under that row, not the open channel\'s, and Cancel returns focus to its ⋯', () => {
    draw({ canRename: () => true, renderRename: rename });
    fireEvent.click(more('book-club'));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Rename channel…' }));
    expect(screen.queryByRole('menu')).toBeNull();
    expect(within(row('book-club')).getByRole('form', { name: 'Rename book-club' })).toBeDefined();
    expect(screen.queryByRole('form', { name: 'Rename general' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('form')).toBeNull();
    expect(document.activeElement).toBe(more('book-club'));
  });

  it('opens by right-click on the row only, and by a long press', () => {
    vi.useFakeTimers();
    try {
      draw({ onInvite: () => undefined });
      expect(fireEvent.contextMenu(row('general'))).toBe(false);
      expect(screen.getByRole('menu', { name: 'Actions for general' })).toBeDefined();
      expect(fireEvent.contextMenu(screen.getByRole('list'))).toBe(true);
      fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
      fireEvent.touchStart(row('book-club'), { touches: [{ clientX: 5, clientY: 5 }] });
      act(() => {
        vi.advanceTimersByTime(longPressMs);
      });
      expect(screen.getByRole('menu', { name: 'Actions for book-club' })).toBeDefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it('opens from the button with focus on the first item; Escape closes it and focuses the button; an outside press closes it', () => {
    draw({ onInvite: () => undefined });
    const button = more('general');
    expect(button.getAttribute('aria-haspopup')).toBe('menu');
    fireEvent.click(button);
    expect(document.activeElement).toBe(screen.getByRole('menuitem', { name: 'Invite people' }));
    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' });
    expect(screen.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(button);
    fireEvent.click(button);
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('leaves the arrow keys moving between channel buttons only', () => {
    draw({ onInvite: () => undefined });
    screen.getByRole('button', { name: 'general' }).focus();
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'book-club' }));
    fireEvent.keyDown(document.activeElement as Element, { key: 'End' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'game-night' }));
  });
});

describe('voiceName (#1481)', () => {
  const names = new Map([[10, 'alice']]);
  it.each([
    ['the viewer, name known', 7, new Map([[7, 'nick']]), 'nick'],
    ['the viewer, name not known yet', 7, names, 'You'],
    ['the viewer, empty name', 7, new Map([[7, '']]), 'You'],
    ['someone named', 10, names, 'alice'],
    ['someone not named', 99, names, 'Member 99'],
  ])('%s', (_what, id, known, want) => {
    expect(voiceName(id, 7, known)).toBe(want);
  });
});

describe('voiceOrder', () => {
  it.each([
    { people: [1, 2, 3], sharing: [], want: [1, 2, 3] },
    { people: [1, 2, 3], sharing: [3], want: [3, 1, 2] },
    { people: [1, 2, 3, 4], sharing: [2, 4], want: [2, 4, 1, 3] },
    { people: [1, 2], sharing: [1, 2], want: [1, 2] },
  ])('puts sharers $sharing of $people first, each group ascending', ({ people, sharing, want }) => {
    expect(voiceOrder(people, sharing)).toEqual(want);
  });
});
