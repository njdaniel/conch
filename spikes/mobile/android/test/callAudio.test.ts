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
    setMode: () => undefined,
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

// The mode follows the SDK's audio: the SDK saves the phone's mode when it
// starts and puts it back when it stops (#3743).
test('call mode is asked for after the start, and given back after the stop', async () => {
  const did: string[] = [];
  const later = (what: string) => async () => {
    await new Promise((resolve) => setImmediate(resolve));
    did.push(what);
  };
  const audio = new CallAudio({ start: later('start'), stop: later('stop'), setMode: (call) => did.push(call ? 'call' : 'normal') });
  const [old, next] = [{}, {}];
  await audio.start(old);
  assert.deepEqual(did.splice(0), ['start', 'call']);
  // A move to a new room.
  await audio.letGo(old);
  await audio.start(next);
  assert.deepEqual(did.splice(0), ['stop', 'normal', 'start', 'call']);
  await audio.letGo(next);
  assert.deepEqual(did.splice(0), ['stop', 'normal']);
  // Left while it starts.
  const start = audio.start(old);
  await audio.letGo(old);
  assert.equal(await start, false);
  assert.equal(did.at(-1), 'normal');
});

test('a stop that is slow does not take the call mode from the next connection', async () => {
  let mode = false;
  let stopped = (): void => undefined;
  const audio = new CallAudio({
    start: () => Promise.resolve(),
    stop: () =>
      new Promise((resolve) => {
        stopped = resolve;
      }),
    setMode: (call) => {
      mode = call;
    },
  });
  const [old, next] = [{}, {}];
  await audio.start(old);
  const gone = audio.letGo(old);
  assert.equal(await audio.start(next), true);
  stopped();
  await gone;
  assert.equal(mode, true);
  const left = audio.letGo(next);
  stopped();
  await left;
  assert.equal(mode, false);
});

test('call mode is given back when the SDK cannot stop', async () => {
  let mode = false;
  const audio = new CallAudio({
    start: () => Promise.resolve(),
    stop: () => Promise.reject(new Error('refused')),
    setMode: (call) => {
      mode = call;
    },
  });
  await audio.start(audio);
  assert.equal(mode, true);
  await assert.rejects(audio.letGo(audio));
  assert.equal(mode, false);
});
