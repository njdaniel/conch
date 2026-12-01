// Real conchd, LiveKit, supervisor and helpers under desktop-voice-check.
// The two desktop owners use tone sources and counting sinks.
import { expect, it } from 'vitest';
import { Client } from '../../main/api/client.ts';
import { Feeds } from '../../main/api/feeds.ts';
import { Session } from '../../main/api/session.ts';
import { createNodeConnect } from '../../main/api/socket.ts';
import { GeometricSampler } from '../../main/diagnostics.ts';
import { PrivateCalls } from '../../main/voice/private-calls.ts';
import { openDMResponseV1, type OpenDMResponseV1, type PrivateCallV1 } from '../../../web/src/schema/generated.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import { until } from '../unit/voice-support.ts';
import { inRoom, Owner, world } from './support.ts';

function endpoint(owner: Owner, confirmSwitch: () => Promise<boolean>) {
  const session = new Session();
  session.setOrigin(world.origin);
  session.adopt(owner.o.who.token);
  const client = new Client({ fetch, session });
  const calls = new PrivateCalls({
    voice: owner.service,
    client: () => client,
    confirmSwitch,
    endCompanion: () => Promise.resolve(),
  });
  let ready = false;
  let call: PrivateCallV1 | null = null;
  const feeds = new Feeds({
    session,
    client,
    connect: createNodeConnect(() => undefined),
    log: () => undefined,
    samples: new GeometricSampler(),
    deliver: (document, event) => {
      if (event.type === 'frames') queueMicrotask(() => feeds.ack(document, event.id));
    },
    personFrame: (person) => {
      calls.observe(person);
      if (person.kind !== 'call') return;
      const { frame } = person;
      switch (frame.schema) {
        case 'conch.private_call_snapshot.v1':
          ready = true;
          call = frame.call ?? null;
          break;
        case 'conch.private_call_ringing.v1':
        case 'conch.private_call_state.v1':
          call = frame.call;
          break;
      }
    },
  });
  const off = owner.service.subscribe((view) => { calls.helperState(view); });
  expect(feeds.subscribe(1, 1, { kind: 'person' })).toBe(true);
  return {
    calls, client, ready: () => ready, state: () => call,
    close: () => { off(); feeds.unsubscribe(1, 1); },
  };
}

it('answers through the helper after leaving channel voice and hangs up both endpoints', async () => {
  const a = new Owner({ name: 'call-a', who: world.a });
  const c = new Owner({ name: 'call-c', who: world.c });
  let confirmed = false;
  let prompts = 0;
  const caller = endpoint(a, () => Promise.resolve(false));
  const callee = endpoint(c, () => {
    prompts++;
    return Promise.resolve(confirmed);
  });
  try {
    await until(() => caller.ready() && callee.ready(), 10_000, 'both person feed snapshots');
    const dm = await caller.client.send({ op: 'openDm', body: { peer_id: world.c.id } });
    expect(dm.kind === 'answer' && dm.ok && fromServer(openDMResponseV1)(dm.body).length === 0).toBe(true);
    if (dm.kind !== 'answer') throw new Error('no conversation response');
    const conversation = (dm.body as OpenDMResponseV1).conversation.id;
    await c.join();
    const invited = await caller.calls.act({ action: 'invite', conversation }, () => true);
    expect(invited.ok).toBe(true);
    if (!invited.ok) throw new Error('call invite refused');
    const call = invited.call.id;
    await until(() => callee.state()?.state === 'ringing', 5_000, 'ring on the callee’s desktop');
    expect(a.children).toHaveLength(0);
    expect(c.view.channel).toBe(world.channel);

    const answer = () => callee.calls.act({ action: 'answer', call }, () => true);
    expect(await answer()).toEqual({ ok: false, problem: 'cancelled' });
    expect(c.view.channel).toBe(world.channel);
    confirmed = true;
    expect((await answer()).ok).toBe(true);
    expect(prompts).toBe(2);
    await until(() => [a, c].every((o) => o.view.call === call && o.view.helper?.phase === 'connected'), 15_000, 'both private helpers connected');
    expect(a.helper.version).toBe(4);
    expect(c.helper.version).toBe(4);
    expect(a.view.channel).toBeNull();
    expect(c.view.channel).toBeNull();
    const callerIdentity = `p${String(world.a.id)}`;
    const calleeIdentity = `p${String(world.c.id)}`;
    let matchedRoom: string | undefined;
    // The helpers can report connected before LiveKit finishes negotiating their tracks.
    await expect.poll(async () => {
      const listing = await inRoom();
      const present = listing.participants.filter((p) => p.identity === callerIdentity || p.identity === calleeIdentity);
      const callerParticipant = present.find((p) => p.identity === callerIdentity);
      const calleeParticipant = present.find((p) => p.identity === calleeIdentity);
      if (listing.rooms < 2 || present.length !== 2 || callerParticipant === undefined || callerParticipant.room !== calleeParticipant?.room) return false;
      if (!present.every((p) => p.sources.length === 1 && (p.sources[0] === 'MICROPHONE' || p.sources[0] === '2'))) return false;
      matchedRoom = callerParticipant.room;
      return true;
    }, { timeout: 10_000, message: 'both call participants share a room and each publishes one microphone' }).toBe(true);
    const callRoom = matchedRoom;
    if (callRoom === undefined) throw new Error('no private call room in LiveKit');
    const helpers = [a.children.at(-1), c.children.at(-1)];
    expect(helpers.every((child) => child?.pid !== undefined)).toBe(true);

    expect((await callee.calls.act({ action: 'end', call }, () => true)).ok).toBe(true);
    await until(() => [a, c].every((o) => o.view.call === undefined), 10_000, 'both call views cleared');
    await until(() => helpers.every((child) => child !== undefined && (child.exitCode !== null || child.signalCode !== null)), 10_000, 'both call helper processes exited');
    // Keep room names out of the matcher's failure output.
    const callRoomStillListed = async () => (await inRoom()).room_names.includes(callRoom);
    await expect.poll(callRoomStillListed, { timeout: 10_000, message: 'call room still listed' }).toBe(false);
  } finally {
    caller.close();
    callee.close();
    await Promise.all([a.close(), c.close()]);
  }
});
