import { renderHook } from '@testing-library/react';
import { expect, it } from 'vitest';
import type { ChannelMemberV1 } from './schema/channel';
import { useLiveChannel } from './useLiveChannel';

const member: ChannelMemberV1 = { principal_id: 7, name: 'Ada', kind: 'human', created_at: '2026-12-07T12:00:00Z' };
const noop = () => {};

it('uses each replacement member row for the picture, including the viewer and a removed hash', () => {
  const initialProps: { members: readonly ChannelMemberV1[] } = { members: [{ ...member, avatar_sha256: 'first' }, { ...member, principal_id: 8, name: 'Bea' }] };
  const { result, rerender, unmount } = renderHook(({ members }: { members: readonly ChannelMemberV1[] }) => useLiveChannel({
    channel: null, channelId: null, nameOf: () => null,
    me: { id: 7, name: 'New Ada', kind: 'human' }, members,
    getAfter: () => 0, getOldest: () => null, dispatchChat: noop, dispatchConnection: noop,
    onUnauthorized: noop, onLost: noop, onRenamed: noop, onMissing: noop,
  }), { initialProps });
  expect(result.current.people.get(7)).toMatchObject({ name: 'New Ada', avatar: 'first' });
  expect(result.current.people.get(8)?.avatar).toBeNull();
  rerender({ members: [{ ...member, avatar_sha256: 'second' }, { ...member, principal_id: 8, name: 'Bea', avatar_sha256: 'another' }] });
  expect(result.current.people.get(7)?.avatar).toBe('second');
  expect(result.current.people.get(8)?.avatar).toBe('another');
  rerender({ members: [member] });
  expect(result.current.people.get(7)?.avatar).toBeNull();
  expect(result.current.people.has(8)).toBe(false);
  unmount();
});
