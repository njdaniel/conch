/// <reference types="node" />
// The call audio shared by the voice connections (#3711, src/logic/callAudio.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { CallAudio } from '../src/logic/callAudio';

// A phone whose audio starts only when the test says so; a stop before that
// does nothing, as on Android.
function phone() {
  const starts: (() => void)[] = [];
  const at = { on: false };
  const audio = new CallAudio({
    start: () =>
      new Promise((resolve) => {
        starts.push(() => {
          at.on = true;
          resolve();
        });
      }),
    stop: () => {
      at.on = false;
      return Promise.resolve();
    },
  });
  return { audio, at, started: () => starts.shift()?.() };
}

test('it is on from the start to the leave', async () => {
  const { audio, at, started } = phone();
  const start = audio.start(audio);
  started();
  assert.equal(await start, true);
  assert.equal(at.on, true);
  await audio.letGo(audio);
  assert.equal(at.on, false);
});

test('a leave while it starts: the connection does not go on, and it is off afterwards', async () => {
  const { audio, at, started } = phone();
  const start = audio.start(audio);
  await audio.letGo(audio);
  started();
  assert.equal(await start, false);
  assert.equal(at.on, false);
});

test('a move to a new room: the old connection closing late does not turn it off, the last one does', async () => {
  const { audio, at, started } = phone();
  const [old, next] = [{}, {}];
  const first = audio.start(old);
  started();
  await first;
  const second = audio.start(next);
  started();
  assert.equal(await second, true);
  await audio.letGo(old);
  assert.equal(at.on, true);
  await audio.letGo(next);
  assert.equal(at.on, false);
});

test('a connection left while it starts does not turn it off for the next one', async () => {
  const { audio, at, started } = phone();
  const [left, next] = [{}, {}];
  const first = audio.start(left);
  await audio.letGo(left);
  const second = audio.start(next);
  started();
  started();
  assert.deepEqual(await Promise.all([first, second]), [false, true]);
  assert.equal(at.on, true);
});
