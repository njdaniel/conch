// The channel list's `renamed` (issue #728), and the re-keying of what the page
// holds by channel name: chat, drafts and who the next message goes to.
import { describe, expect, it } from 'vitest';
import type { ChannelV0 } from '../schema/channel';
import { channelsReducer, initialChannels, type ChannelsState } from './channels';
import { draftFor, draftsReducer, initialDrafts, initialTargets, targetFor, targetsReducer } from './drafts';
import { chatFor, chatReducer, initialChat, lastId, rekey } from './messages';

const at = '2026-10-21T00:00:00Z';
const general: ChannelV0 = { id: 1, name: 'general', created_at: at };
const ops: ChannelV0 = { id: 2, name: 'ops', created_at: at };
const dev: ChannelV0 = { id: 3, name: 'dev', created_at: at };

const listed = (selected: string | null, lost?: string): ChannelsState => ({
  channels: [general, ops, dev],
  loaded: true,
  selected,
  ...(lost === undefined ? {} : { lost }),
});

describe('channelsReducer renamed', () => {
  const cases: { name: string; from: ChannelsState; id: number; to: string; want: ChannelsState }[] = [
    {
      name: 'the open channel is renamed in place and stays open',
      from: listed('ops'),
      id: 2,
      to: 'ops-room',
      want: { channels: [general, { ...ops, name: 'ops-room' }, dev], loaded: true, selected: 'ops-room' },
    },
    {
      name: 'another channel is renamed and the open one stays',
      from: listed('general'),
      id: 3,
      to: 'engineering',
      want: { channels: [general, ops, { ...dev, name: 'engineering' }], loaded: true, selected: 'general' },
    },
    {
      name: 'a channel lost earlier is still said lost',
      from: listed('general', 'old'),
      id: 2,
      to: 'ops-room',
      want: { channels: [general, { ...ops, name: 'ops-room' }, dev], loaded: true, selected: 'general', lost: 'old' },
    },
  ];
  for (const c of cases) {
    it(c.name, () => {
      expect(channelsReducer(c.from, { type: 'renamed', names: new Map([[c.id, c.to]]) })).toEqual(c.want);
    });
  }

  it('changes nothing for an id not listed, or a name it already has', () => {
    const from = listed('ops');
    expect(channelsReducer(from, { type: 'renamed', names: new Map([[9, 'elsewhere']]) })).toBe(from);
    expect(channelsReducer(from, { type: 'renamed', names: new Map([[2, 'ops']]) })).toBe(from);
    expect(channelsReducer(initialChannels, { type: 'renamed', names: new Map([[2, 'ops-room']]) })).toBe(initialChannels);
  });

  it('a select of the old name afterwards opens nothing, and of the new name opens it', () => {
    const renamed = channelsReducer(listed('general'), { type: 'renamed', names: new Map([[2, 'ops-room']]) });
    expect(channelsReducer(renamed, { type: 'select', name: 'ops' }).selected).toBe('general');
    expect(channelsReducer(renamed, { type: 'select', name: 'ops-room' }).selected).toBe('ops-room');
  });

  it('a list read later that names the channel by its new name keeps it open', () => {
    const renamed = channelsReducer(listed('ops'), { type: 'renamed', names: new Map([[2, 'ops-room']]) });
    const reloaded = channelsReducer(renamed, {
      type: 'loaded',
      channels: [general, { ...ops, name: 'ops-room' }, dev],
      preferred: 'ops',
      remembered: 'ops-room',
    });
    expect(reloaded.selected).toBe('ops-room');
  });
});

describe('channels that pass a name on (issue #3723)', () => {
  const names = (state: ChannelsState) => state.channels.map((c) => c.name);

  it.each<[string, [number, string][], string[], string]>([
    ['a chain', [[1, 'ops'], [2, 'ops-room']], ['ops', 'ops-room', 'dev'], 'ops-room'],
    ['a swap', [[1, 'ops'], [2, 'general']], ['ops', 'general', 'dev'], 'general'],
    ['three in a ring', [[1, 'ops'], [2, 'dev'], [3, 'general']], ['ops', 'dev', 'general'], 'dev'],
  ])('%s: each keeps its place, and the open one stays open', (_what, now, want, selected) => {
    const renamed = channelsReducer(listed('ops'), { type: 'renamed', names: new Map(now) });
    expect(names(renamed)).toEqual(want);
    expect(renamed.selected).toBe(selected);
    // The same when the list is read again.
    const channels = listed('ops').channels.map((c) => ({ ...c, name: new Map(now).get(c.id) ?? c.name }));
    expect(channelsReducer(listed('ops'), { type: 'refreshed', channels })).toEqual(renamed);
  });

  it('what is kept by name goes along, also where only one of them has anything', () => {
    const swap = new Map([['ops', 'dev'], ['dev', 'ops']]);
    expect(rekey({ ops: 1, dev: 2, general: 3 }, swap)).toEqual({ ops: 2, dev: 1, general: 3 });
    expect(rekey({ ops: 1 }, swap)).toEqual({ dev: 1 });
  });
});

describe('channelsReducer topic', () => {
  it('sets and clears only the named channel’s topic', () => {
    const from: ChannelsState = { ...listed('ops'), channels: [general, { ...ops, topic: 'Old topic' }, dev] };
    const set = channelsReducer(from, { type: 'topic', id: 2, topic: 'Operations and incidents' });
    expect(set.channels.map((channel) => channel.topic)).toEqual([undefined, 'Operations and incidents', undefined]);
    expect(set.selected).toBe('ops');
    const cleared = channelsReducer(set, { type: 'topic', id: 2, topic: undefined });
    expect(cleared.channels[1]?.topic).toBeUndefined();
    expect(channelsReducer(from, { type: 'topic', id: 9, topic: 'Unknown' })).toBe(from);
  });

  it('renamed and settings preserve the topic', () => {
    const from: ChannelsState = { ...listed('ops'), channels: [general, { ...ops, topic: 'Operations and incidents' }, dev] };
    const renamed = channelsReducer(from, { type: 'renamed', names: new Map([[2, 'operations']]) });
    expect(renamed.channels[1]?.topic).toBe('Operations and incidents');
    const settings = channelsReducer(renamed, { type: 'settings', id: 2, visibility: 'private', default: false, archivedAt: undefined });
    expect(settings.channels[1]?.topic).toBe('Operations and incidents');
  });
});

describe('channelsReducer managed', () => {
  it('changes only the named channel and preserves every other standing', () => {
    const from: ChannelsState = { ...listed('general'), channels: [{ ...general, manages: false }, { ...ops, manages: true }, dev] };
    const granted = channelsReducer(from, { type: 'managed', id: 1, manages: true });
    expect(granted.channels).toEqual([{ ...general, manages: true }, { ...ops, manages: true }, dev]);
    expect(granted.selected).toBe('general');
    const revoked = channelsReducer(granted, { type: 'managed', id: 2, manages: false });
    expect(revoked.channels).toEqual([{ ...general, manages: true }, { ...ops, manages: false }, dev]);
  });

  it('returns the same state for an unknown channel or an unchanged grant', () => {
    const from = listed('general');
    expect(channelsReducer(from, { type: 'managed', id: 9, manages: true })).toBe(from);
    expect(channelsReducer(from, { type: 'managed', id: 1, manages: false })).toBe(from);
  });
});

describe('what is kept by name moves with a rename', () => {
  const message = (id: number) => ({ schema: 'conch.message.v2' as const, id, channel_id: 2, author_id: 3, created_at: at, body: `m${String(id)}` });

  it('chat: history and pending sends go under the new name, and the old name holds nothing', () => {
    let chat = chatReducer(initialChat, { type: 'historyLoaded', channel: 'ops', messages: [message(1), message(2)], more: false });
    chat = chatReducer(chat, { type: 'sending', channelId: 2, authorId: 3, channel: 'ops', body: 'hello', at: 1 });
    chat = chatReducer(chat, { type: 'historyLoaded', channel: 'general', messages: [message(5)], more: false });
    const renamed = chatReducer(chat, { type: 'renamed', names: new Map([['ops', 'ops-room']]) });
    expect(chatFor(renamed, 'ops-room')).toBe(chatFor(chat, 'ops'));
    expect(lastId(chatFor(renamed, 'ops-room'))).toBe(2);
    expect(chatFor(renamed, 'ops-room').pending.map((p) => p.body)).toEqual(['hello']);
    expect(chatFor(renamed, 'ops').history).toBe('idle');
    expect(chatFor(renamed, 'general')).toBe(chatFor(chat, 'general'));
    // A message after the rename lands with the rest.
    const next = chatReducer(renamed, { type: 'received', channel: 'ops-room', message: message(3) });
    expect(lastId(chatFor(next, 'ops-room'))).toBe(3);
  });

  it('drafts and the next message’s audience go under the new name', () => {
    const drafts = draftsReducer(draftsReducer(initialDrafts, { type: 'edit', channel: 'ops', text: 'half a thought' }), {
      type: 'renamed',
      names: new Map([['ops', 'ops-room']]),
    });
    expect(draftFor(drafts, 'ops-room')).toBe('half a thought');
    expect(draftFor(drafts, 'ops')).toBe('');
    const targets = targetsReducer(targetsReducer(initialTargets, { type: 'net', channel: 'ops', net: 4 }), {
      type: 'renamed',
      names: new Map([['ops', 'ops-room']]),
    });
    expect(targetFor(targets, 'ops-room').net).toBe(4);
    expect(targetFor(targets, 'ops').net).toBeNull();
  });

  it('rekey leaves everything as it is when nothing is held under the old name, or the name is the same', () => {
    const held = { general: 1, ops: 2 };
    expect(rekey(held, new Map([['dev', 'engineering']]))).toBe(held);
    expect(rekey(held, new Map([['ops', 'ops']]))).toBe(held);
    expect(rekey(held, new Map([['ops', 'ops-room']]))).toEqual({ general: 1, 'ops-room': 2 });
  });
});

describe('channelsReducer refreshed', () => {
  const cases: { name: string; from: ChannelsState; channels: ChannelV0[]; want: ChannelsState }[] = [
    {
      name: 'replaces the list, adding a channel and dropping one, and keeps the open one open',
      from: listed('general'),
      channels: [general, dev, { id: 4, name: 'new', created_at: at }],
      want: { channels: [general, dev, { id: 4, name: 'new', created_at: at }], loaded: true, selected: 'general' },
    },
    {
      name: 'leaves the open channel, absent from the answer, with the line and the fallback',
      from: listed('ops'),
      channels: [dev, general],
      want: { channels: [dev, general], loaded: true, selected: 'general', lost: 'ops' },
    },
    {
      name: 'opens the first channel of a person who had none',
      from: { channels: [], loaded: true, selected: null },
      channels: [ops, dev],
      want: { channels: [ops, dev], loaded: true, selected: 'ops' },
    },
    {
      name: 'leaves nothing open when the answer is empty',
      from: listed('ops'),
      channels: [],
      want: { channels: [], loaded: true, selected: null, lost: 'ops' },
    },
  ];
  it.each(cases)('$name', ({ from, channels, want }) => {
    expect(channelsReducer(from, { type: 'refreshed', channels })).toEqual(want);
  });
  it('returns the same state when the answer is the list already held', () => {
    const from = listed('ops');
    expect(channelsReducer(from, { type: 'refreshed', channels: [general, ops, dev] })).toBe(from);
  });
});

describe('channelsReducer select', () => {
  it('keeps the line when the channel already open is selected again (the address bar echoing the fallback)', () => {
    const from = listed('ops', 'general');
    expect(channelsReducer(from, { type: 'select', name: 'ops' })).toBe(from);
  });
  it('clears the line when another channel is chosen', () => {
    expect(channelsReducer(listed('ops', 'general'), { type: 'select', name: 'dev' })).toEqual(listed('dev'));
  });
});
