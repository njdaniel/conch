// Mute for me in the desktop app, live (issue #3576): e2e/desktop-voice starts
// conchd and LiveKit and runs this with its facts in the environment (`make
// desktop-voice-e2e`). Alice and Carol talk from two desktop instances; Bob
// listens from a third, whose helper reports what arrived from each speaker
// and, apart from it, the mix it played (`--sink count`). Everything is
// synthetic: no microphone, PipeWire, keyboard or Electron.
//
// The mix counts every frame of the second before it, so a moment of Alice
// anywhere in it, the first after a join included, is an audible frame.
import { afterEach, expect, it } from 'vitest';

import { until } from '../unit/voice-support.ts';
import { HEAR_MS, SETTLE_MS, closeOwners, note, owner, sleep, world, type Owner } from './support.ts';

afterEach(closeOwners);

const speaker = (o: Owner): string => `p${String(o.o.who.id)}`;
// Whether what bob's helper received of who since then was audible: they talk,
// and it reached this computer.
const arrives = (bob: Owner, who: Owner, since: number): boolean => bob.heard.some((h) => h.at >= since && h.speaker === speaker(who) && h.audible > 50);
const plays = (bob: Owner, since: number) => bob.played.filter((p) => p.at >= since);

it('bob mutes alice: she is not heard for a moment, carol is, and it holds until he unmutes her', async () => {
  const alice = owner({ name: 'desk-a', who: world.a, ceilingSecs: 100 });
  const carol = owner({ name: 'desk-c', who: world.c, ceilingSecs: 100 });
  const bob = owner({ name: 'desk-d', who: world.d, countTone: [world.a.tone, world.c.tone] });
  const muted = new Map([[world.a.id, 0]]);

  // Alice talks before Bob comes, and he muted her before he joined.
  await alice.join();
  alice.press();
  await until(() => alice.view.helper?.transmitting === true, 5_000, 'alice transmitting');
  bob.service.setVolumes(muted);
  const joined = Date.now();
  await bob.join();
  expect(bob.helper.version).toBe(6);
  await until(() => arrives(bob, alice, joined), HEAR_MS, 'alice to reach bob');
  await sleep(1_500);
  // She arrives, and nothing of her was played, from the first frame on.
  expect(plays(bob, joined).length).toBeGreaterThan(0);
  expect(plays(bob, joined).filter((p) => p.audible > 0), 'alice in the first of what bob heard').toEqual([]);
  note(`muted before the join: ${String(plays(bob, joined).reduce((n, p) => n + p.frames, 0))} frames played, none audible`);

  // Carol talks at the same time, and is heard as she sends.
  await carol.join();
  carol.press();
  await until(() => plays(bob, joined).some((p) => p.audible > 90 && p.hz === world.c.tone), HEAR_MS, 'carol to be heard');
  const both = Date.now();
  await sleep(SETTLE_MS);
  expect(arrives(bob, alice, both) && arrives(bob, carol, both), 'both reach bob').toBe(true);
  const alone = plays(bob, both + 1_100).map((p) => p.rms);
  expect(alone.length).toBeGreaterThan(0);

  // Unmuted, Alice is heard beside her: two tones as loud as each other.
  bob.service.setVolumes(new Map());
  await until(() => (bob.played.at(-1)?.rms ?? 0) > 1.3 * Math.max(...alone), HEAR_MS, 'alice to be heard again');

  // Muted in the middle of what she says, she is gone and Carol stays.
  bob.service.setVolumes(muted);
  const again = Date.now();
  await sleep(SETTLE_MS + 1_000);
  const after = plays(bob, again + SETTLE_MS);
  expect(after.length).toBeGreaterThan(0);
  for (const p of after) {
    expect(p.hz).toBe(world.c.tone);
    expect(p.rms).toBeLessThan(1.1 * Math.max(...alone));
  }
  carol.release();

  // She leaves and comes back: another track of hers, and muted still.
  await alice.service.leave();
  await sleep(2_500);
  const back = Date.now();
  alice.children.length = 0;
  await alice.join();
  alice.release();
  const spoke = alice.press();
  await until(() => arrives(bob, alice, spoke), HEAR_MS, 'alice to reach bob again');
  await sleep(1_500);
  expect(plays(bob, back).filter((p) => p.audible > 0), 'alice after she came back').toEqual([]);

  // Bob's own helper goes and another starts: main holds the mute for it.
  await bob.service.leave();
  const rejoined = Date.now();
  await bob.join();
  await until(() => arrives(bob, alice, rejoined), HEAR_MS, 'alice to reach bob’s next helper');
  await sleep(1_500);
  expect(plays(bob, rejoined).filter((p) => p.audible > 0), 'alice at bob’s next join').toEqual([]);

  // Neither who nor how loud is in what main logs.
  expect(bob.logs.filter((l) => /volume/i.test(l.line))).toEqual([]);
});
