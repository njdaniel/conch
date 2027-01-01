/// <reference types="node" />
import test from 'node:test';
import assert from 'node:assert/strict';
import type { Phase } from '../src/app/controller';
import { guardTime, joinButton, TalkPress, TapGuard, type Hold, type JoinAction } from '../src/app/joinButton';

const buttons: readonly { phase: Phase; here: string | null; elsewhere: string | null }[] = [
  { phase: 'idle', here: 'Join voice', elsewhere: 'Join voice' },
  { phase: 'checking', here: 'Leave voice', elsewhere: 'Join voice, off' },
  { phase: 'confirm', here: 'Cancel', elsewhere: null },
  { phase: 'joining', here: 'Leave voice', elsewhere: 'Join voice, off' },
  { phase: 'connected', here: 'Leave voice', elsewhere: null },
  { phase: 'reconnecting', here: 'Leave voice', elsewhere: null },
];

for (const b of buttons) {
  test(`the button while ${b.phase}`, () => {
    const words = (mine: boolean): string | null => {
      const button = joinButton(b.phase, mine);
      return button === null ? null : button.label + (button.enabled ? '' : ', off');
    };
    assert.equal(words(true), b.here);
    assert.equal(words(false), b.elsewhere);
  });
}

// shown: what the button does, from when. Then a touch and its release.
const taps: readonly { name: string; shown: readonly [number, JoinAction][]; touch: number | null; lift: number; does: JoinAction | null }[] = [
  { name: 'a screen just opened takes a tap at once', shown: [[0, 'join']], touch: 1, lift: 50, does: 'join' },
  { name: 'the second tap of a double tap on Join does not leave', shown: [[0, 'join'], [1000, 'leave']], touch: 1200, lift: 1280, does: null },
  { name: 'the second tap on Leave does not join', shown: [[0, 'leave'], [1000, 'join']], touch: 1000 + guardTime - 1, lift: 1600, does: null },
  { name: 'after the guard time it counts', shown: [[0, 'join'], [1000, 'leave']], touch: 1000 + guardTime, lift: 1600, does: 'leave' },
  { name: 'held since before the change, and lifted long after', shown: [[0, 'leave'], [1000, 'join']], touch: 990, lift: 5000, does: null },
  { name: 'a screen reader has no touch: early', shown: [[0, 'join'], [1000, 'leave']], touch: null, lift: 1100, does: null },
  { name: 'a screen reader has no touch: meant', shown: [[0, 'join'], [1000, 'leave']], touch: null, lift: 2000, does: 'leave' },
  { name: 'joining became connected: Leave stays Leave, at once', shown: [[0, 'join'], [1000, 'leave'], [3000, 'leave']], touch: 3010, lift: 3050, does: 'leave' },
  { name: 'the clock was set back', shown: [[0, 'join'], [90_000, 'leave']], touch: 2000, lift: 2050, does: 'leave' },
];

for (const t of taps) {
  test(`a tap: ${t.name}`, () => {
    let now = 0;
    const guard = new TapGuard(() => now);
    const at = [...t.shown.map(([when, action]) => ({ when, run: () => { guard.shows(action); } }))];
    if (t.touch !== null) at.push({ when: t.touch, run: () => { guard.touch(); } });
    // (In the order written for the clock set back, by time otherwise.)
    if (t.name !== 'the clock was set back') at.sort((a, b) => a.when - b.when);
    for (const { when, run } of at) {
      now = when;
      run();
    }
    now = t.lift;
    assert.equal(guard.tap(), t.does);
  });
}

test('an ignored tap does not take the next one with it', () => {
  let now = 0;
  const guard = new TapGuard(() => now);
  guard.shows('join');
  now = 1000;
  guard.shows('leave');
  guard.touch();
  assert.equal(guard.tap(), null);
  now = 2000;
  guard.touch();
  assert.equal(guard.tap(), 'leave');
});

// A finger on Hold to talk. early: in the guard time; then held past its end.
const presses: readonly { name: string; early: boolean; enabled: boolean; lifted?: boolean; then?: boolean; first: Hold; starts: boolean; after: Hold }[] = [
  { name: 'after the guard time it talks at once', early: false, enabled: true, first: 'talk', starts: false, after: 'talk' },
  { name: 'early and held: it waits, and talks from the end of the guard time', early: true, enabled: true, first: 'waiting', starts: true, after: 'talk' },
  { name: 'the second tap of a pair is lifted before that: nothing', early: true, enabled: true, lifted: true, first: 'waiting', starts: false, after: 'off' },
  { name: 'muted while it waited', early: true, enabled: true, then: false, first: 'waiting', starts: false, after: 'off' },
  { name: 'on a closed microphone, and open later: a fresh press is needed', early: true, enabled: false, then: true, first: 'off', starts: false, after: 'off' },
];

for (const p of presses) {
  test(`hold to talk: ${p.name}`, () => {
    const press = new TalkPress();
    assert.equal(press.touch(!p.early, p.enabled), p.first);
    if (p.lifted === true) press.lift();
    assert.equal(press.settle(p.then ?? p.enabled), p.starts);
    assert.equal(press.hold, p.after);
    press.lift();
    assert.equal(press.hold, 'off');
  });
}
