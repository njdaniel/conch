// The join time the page reads from livekit-client's own Room (issue #2762):
// the SDK's answer to a join, as LiveKit gives it, and nobody else's.
import type { Room } from 'livekit-client';
import { expect, it, vi } from 'vitest';
import { newLiveKitRoom } from './sdk';

const rooms = vi.hoisted((): Room[] => []);
vi.mock('livekit-client', async (importOriginal) => {
  const real = await importOriginal<typeof import('livekit-client')>();
  return {
    ...real,
    Room: class extends real.Room {
      constructor(...args: ConstructorParameters<typeof real.Room>) {
        super(...args);
        rooms.push(this);
      }
    },
  };
});

type Answer = NonNullable<Room['engine']['latestJoinResponse']>;
type Info = Parameters<Room['localParticipant']['updateInfo']>[0];
const at = 1_792_000_000_400;
const answer = (sid: string, ms: number) => ({
  participant: { sid, joinedAt: BigInt(Math.floor(at / 1000)), joinedAtMs: BigInt(ms), metadata: '', attributes: {}, version: 0, tracks: [] },
}) as unknown as Answer;

it('gives the join in milliseconds from the answer that is this participant\'s', () => {
  const adapter = newLiveKitRoom();
  const room = rooms.at(-1);
  if (room === undefined) throw new Error('no room');
  const joined = () => [adapter.joinedAt?.(), adapter.joinedAtMs?.()];
  // As the SDK does on a join: the answer is kept, then the participant is.
  const take = (a: Answer) => {
    room.engine.latestJoinResponse = a;
    const was = joined();
    room.localParticipant.updateInfo(a.participant as Info);
    return was;
  };
  const second = Math.floor(at / 1000);
  expect(joined()).toEqual([undefined, undefined]);
  expect(take(answer('PA_1', at))).toEqual([undefined, undefined]);
  expect(joined()).toEqual([second, at]);
  // A full reconnect in the same second: the new answer is not the old
  // participant's, and is the new one's.
  expect(take(answer('PA_2', at + 500))).toEqual([second, undefined]);
  expect(joined()).toEqual([second, at + 500]);
  // A LiveKit that does not say it.
  take(answer('PA_3', 0));
  expect(joined()).toEqual([second, undefined]);
});
