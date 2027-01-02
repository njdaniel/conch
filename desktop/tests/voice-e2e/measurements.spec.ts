import { expect, test } from '@playwright/test';

import { absentBound, applicationHz, maxReturnedToneFraction, median, microphoneHz, otherApplicationHz, patternHz, returnedToneFraction, toneAmplitudes, unwantedLevel } from './echo.ts';
import { analysePress, listenerTrace, maxPressTakes, maxSampleGapMs, pressBudgetMs, pressProblem, pressVerdict, quietCheckMs, startListening, takeMeasuredPress, type PressResult, type ToneSample } from './listener.ts';
import { helperTrace, pipeWireTrace, type PressTrace } from './press-trace.ts';
import { screenProgress, type ScreenSample } from './watcher.ts';

const stripeA = 'ccccmmmm....'.repeat(120);
const stripeB = '....ccccmmmm'.repeat(120);

function inbound(at: number, framesDecoded: number, trackId = 'original-screen'): ScreenSample {
  return { at, inbound: {
    id: 'inbound-rtp', trackId, framesDecoded, framesDropped: 0,
    freezeCount: 0, totalFreezesDuration: 0, width: 1920, height: 1080,
  } };
}

test('a frozen stripe image fails even when the RTP frame counter advances', () => {
  const check = screenProgress(inbound(0, 30), stripeA);
  check(inbound(500, 60), stripeB);
  for (let at = 1_000; at <= 3_500; at += 500) {
    // A few noisy pixels in an otherwise static image must not reset motion.
    const noisyFrame = at % 1_000 === 0 ? `c${stripeB.slice(1)}` : stripeB;
    check(inbound(at, 60 + at), noisyFrame);
  }
  expect(() => { check(inbound(4_000, 4_060), stripeB); }).toThrow(/last motion of the captured stripes/);

  const moving = screenProgress(inbound(0, 30), stripeA);
  for (let at = 500; at <= 5_000; at += 500) {
    moving(inbound(at, 30 + at), at % 1_000 === 0 ? stripeA : stripeB);
  }
});

test('continued decoding on a replacement track fails recovery', () => {
  expect(() => screenProgress({ at: 0, inbound: null }, stripeA)).toThrow(/no live inbound screen baseline/);
  const check = screenProgress(inbound(0, 30), stripeA);
  check(inbound(500, 60), stripeB);
  expect(() => { check({ at: 1_000, inbound: null }, ''); }).toThrow(/lost its inbound screen track/);
  expect(() => { check(inbound(1_000, 90, 'replacement-screen'), stripeA); }).toThrow(/same inbound screen track/);
});

function mix(pattern: number, mic: number, phase: number): Float32Array {
  return Float32Array.from({ length: 16_384 }, (_, i) => {
    const t = 2 * Math.PI * i / 48_000;
    return pattern * Math.sin(patternHz * t) + mic * Math.sin(microphoneHz * t + phase);
  });
}

test('playback calibration detects a full leak of a weak returned tone', () => {
  const speakers = toneAmplitudes(mix(0.20, 0.003, 0));
  expect(speakers.mic).toBeGreaterThan(0.002);
  // A 2x gain difference and a phase shift between the sink and share are
  // expected to cancel out. Relative to the playback tone the leak is still full.
  const fullLeak = toneAmplitudes(mix(0.10, 0.0015, 1.5));
  expect(fullLeak.mic / fullLeak.pattern).toBeLessThan(0.05);
  expect(returnedToneFraction({ speakers, share: fullLeak })).toBeCloseTo(1, 2);
  expect(returnedToneFraction({ speakers, share: fullLeak })).toBeGreaterThan(maxReturnedToneFraction);
  expect(returnedToneFraction({ speakers, share: toneAmplitudes(mix(0.10, 0, 1.5)) }))
    .toBeLessThan(maxReturnedToneFraction);
});

test('a loud call tone with a quiet stretch fails the playback floor', () => {
  const continuous = mix(0.2, 0.6, 0);
  const interrupted = continuous.slice();
  const withoutCall = mix(0.2, 0, 0);
  interrupted.set(withoutCall.subarray(4_096, 12_288), 4_096);

  const reading = toneAmplitudes(interrupted);
  expect(toneAmplitudes(continuous).quietestMic).toBeGreaterThan(0.5);
  expect(reading.levels.mic).toBeGreaterThan(0.1);
  expect(reading.quietestMic).toBeLessThan(0.002);
});

// The speakers of #3442: both applications at full level throughout, and one
// 256-frame quantum lost in the middle of the window.
function applications(sample: (i: number) => { readonly at: number; readonly on: boolean }): Float32Array {
  return Float32Array.from({ length: 16_384 }, (_, i) => {
    const { at, on } = sample(i);
    const t = 2 * Math.PI * at / 48_000;
    return on ? 0.244 * Math.sin(applicationHz * t) + 0.244 * Math.sin(otherApplicationHz * t) : 0;
  });
}

test('a dropped quantum does not read as a silent application, and silence still does', () => {
  const steady = toneAmplitudes(applications((i) => ({ at: i, on: true })));
  expect(steady.levels.application).toBeCloseTo(0.244, 2);
  expect(steady.levels.otherApplication).toBeCloseTo(0.244, 2);
  expect(steady.levels.mic, 'a tone that is not playing').toBeLessThan(0.001);

  const slipped = toneAmplitudes(applications((i) => ({ at: i < 8_192 ? i : i + 256, on: true })));
  expect(slipped.otherApplication, 'one projection over the window cancels, as in the failed runs').toBeLessThan(0.02);
  expect(slipped.levels.application).toBeGreaterThan(0.15);
  expect(slipped.levels.otherApplication).toBeGreaterThan(0.15);

  // A share that loses a quantum every 85 ms is loud but not steady: its level
  // passes, and the steady-tone check on the median window does not.
  const crackling = toneAmplitudes(applications((i) => ({ at: i + 256 * Math.floor(i / 4_096), on: true })));
  expect(crackling.levels.otherApplication).toBeGreaterThan(0.01);
  expect(median([crackling, crackling, steady].map((reading) => reading.otherApplication))).toBeLessThan(0.01);
  expect(median([slipped, steady, steady].map((reading) => reading.otherApplication))).toBeGreaterThan(0.2);

  const silent = toneAmplitudes(applications((i) => ({ at: i, on: false })));
  expect(silent.levels.otherApplication).toBe(0);
  // A real dropout reads no louder than one projection already makes it.
  for (const from of [2_048, 4_096, 8_192, 12_288]) {
    const dropout = toneAmplitudes(applications((i) => ({ at: i, on: i < from })));
    expect(Math.abs(dropout.levels.otherApplication - dropout.otherApplication)).toBeLessThan(0.01);
  }
});

// A share of one or both applications that breaks up: silent for `length`
// samples at each place in `gaps`, and going on `length` samples further on
// from each place in `slips`. `call` and `otherLeak` add a tone that should not
// be there, while `during` says.
type Breaks = readonly (readonly [at: number, length: number])[];

function shared({ slips = [], gaps = [], other = true, call = 0, otherLeak = 0, during = () => true }: {
  readonly slips?: Breaks;
  readonly gaps?: Breaks;
  readonly other?: boolean;
  readonly call?: number;
  readonly otherLeak?: number;
  readonly during?: (i: number) => boolean;
}): Float32Array {
  return Float32Array.from({ length: 16_384 }, (_, i) => {
    if (gaps.some(([from, length]) => i >= from && i < from + length)) return 0;
    const at = slips.reduce((sum, [from, length]) => (i >= from ? sum + length : sum), i);
    const t = 2 * Math.PI * at / 48_000;
    const leaked = during(i) ? call * Math.sin(microphoneHz * t) + otherLeak * Math.sin(otherApplicationHz * t) : 0;
    return 0.244 * Math.sin(applicationHz * t) + (other ? 0.244 * Math.sin(otherApplicationHz * t) : 0) + leaked;
  });
}

// One lost quantum, and a window like the worst of #3914: gaps and jumps, and
// application A at 0.185 of its 0.244.
const oneBreak = { slips: [[8_192, 256]] } as const;
const manyBreaks = {
  slips: [[6_700, -128], [7_300, -256], [11_300, -256], [13_200, -256]],
  gaps: [[5_300, 128], [9_600, 256], [10_200, 512], [13_000, 512]],
} as const;

test('a break in the share is not taken for a tone that should be absent', () => {
  for (const breaks of [oneBreak, manyBreaks]) {
    for (const other of [true, false]) {
      const reading = toneAmplitudes(shared({ ...breaks, other }));
      expect(reading.unwanted.mic).toBeLessThan(absentBound);
      expect(reading.levels.application, 'broken, not silent').toBeGreaterThan(0.15);
      if (!other) expect(reading.unwanted.otherApplication).toBeLessThan(absentBound);
    }
  }
  // What the check on the plain level made of it.
  expect(toneAmplitudes(shared(manyBreaks)).levels.mic).toBeGreaterThan(absentBound);
});

test('a tone that should be absent is found at a low level, with breaks and without', () => {
  const windows = (leak: Parameters<typeof shared>[0]) => [shared({}), shared(leak), shared({})].map(toneAmplitudes);
  for (const [what, breaks] of [['whole', {}], ['one break', oneBreak], ['many breaks', manyBreaks]] as const) {
    // Throughout the window, which is one of three.
    const call = Math.max(...windows({ ...breaks, call: 0.0105 }).map(({ unwanted }) => unwanted.mic));
    expect(call, `the call tone, ${what}`).toBeGreaterThanOrEqual(absentBound);
    const application = Math.max(...windows({ ...breaks, other: false, otherLeak: 0.0105 }).map(({ unwanted }) => unwanted.otherApplication));
    expect(application, `the other application, ${what}`).toBeGreaterThanOrEqual(absentBound);
  }
  // In a window without a break the reading is the plain level, so a tone for
  // part of it counts as it did.
  const part = toneAmplitudes(shared({ call: 0.03, during: (i) => i < 8_192 }));
  expect(part.unwanted.mic).toBeCloseTo(part.levels.mic, 10);
  expect(part.unwanted.mic).toBeGreaterThanOrEqual(absentBound);
  // There only while the sound also breaks up.
  const during = (i: number) => i >= 5_000 && i < 14_000;
  expect(toneAmplitudes(shared({ ...manyBreaks, call: 0.04, during })).unwanted.mic).toBeGreaterThanOrEqual(absentBound);
});

// The readings are the windows of the run of #3914: the call tone's frequency
// and the control.
test('the failing run of #3914 passes, and the same reading from a whole share fails', () => {
  const read = (tone: number, control: number) => unwantedLevel([{ weight: 1, tone, control }]);
  expect(read(0.010270, 0.005906)).toBeLessThan(absentBound);
  expect(read(0.010270, 0.000108)).toBeGreaterThanOrEqual(absentBound);
  // A broken block may read only as far above the bound as its control does.
  expect(read(0.018, 0.005906)).toBeGreaterThanOrEqual(absentBound);
  // However broken the share, no break excuses twice the bound.
  expect(read(0.0201, 0.05)).toBeGreaterThanOrEqual(absentBound);
});

// Push-to-talk timing (#2638): the samples around one press, every 10 ms.
function tone(down: number, up: number, onset: number, release: number, leakBefore = 0): ToneSample[] {
  const samples: ToneSample[] = [];
  for (let at = down - 1_000; at < up + 1_200; at += 10) {
    const on = at >= down + onset && at < up + release;
    samples.push({ at, frame: at * 48, seenAt: at, amplitude: on ? 0.6 : at < down ? leakBefore : 0.001 });
  }
  return samples;
}

test('a press within budget passes, and each way of missing it is named', () => {
  const down = 10_000;
  const up = 11_500;
  const good = analysePress(tone(down, up, 150, 120), down, up);
  expect(good.onsetMs).toBe(150);
  expect(good.releaseMs).toBeLessThan(pressBudgetMs);
  expect(pressProblem(good)).toBeNull();
  expect(pressProblem(analysePress(tone(down, up, 400, 120), down, up))).toMatch(/400 ms after key-down/);
  expect(pressProblem(analysePress(tone(down, up, 150, 500), down, up))).toMatch(/after key-up/);
  expect(pressProblem(analysePress(tone(down, up, 150, 120, 0.3), down, up))).toMatch(/before the key was pressed/);
  expect(pressProblem(analysePress(tone(down, up, 5_000, 0), down, up))).toMatch(/never reached/);
});

test('a press is not passed on samples that are missing or on a burst of tone', () => {
  const down = 10_000;
  const up = 11_500;
  const samples = tone(down, up, 150, 120);
  // One loud sample and nothing else: no coverage before, during or after.
  const burst = analysePress([{ at: down + 100, frame: 0, seenAt: down + 100, amplitude: 0.6 }], down, up);
  expect(pressProblem(burst)).toMatch(/no sample for/);
  // A timer stall across the release hides when the tone stopped.
  const stalled = samples.filter((s) => s.at < up || s.at > up + 400);
  expect(analysePress(stalled, down, up).longestGapMs).toBeGreaterThan(maxSampleGapMs);
  expect(pressProblem(analysePress(stalled, down, up))).toMatch(/no sample for/);
  // Nothing before key-down is a gap too.
  expect(pressProblem(analysePress(samples.filter((s) => s.at >= down - 100), down, up))).toMatch(/no sample for/);
  // A gap within the limit passes, and the release is taken at the first quiet sample after it.
  const jitter = samples.filter((s) => !(s.at > up + 100 && s.at < up + 140));
  const jittered = analysePress(jitter, down, up);
  expect(jittered.longestGapMs).toBeLessThanOrEqual(maxSampleGapMs);
  expect(jittered.releaseMs).toBe(140);
  expect(pressProblem(jittered)).toBeNull();
  // A short burst of tone, then quiet, while the key is still held.
  const short = samples.map((s) => (s.at >= down + 300 && s.at < up ? { ...s, amplitude: 0.001 } : s));
  expect(pressProblem(analysePress(short, down, up))).toMatch(/tone stopped for/);
  for (const [length, kind] of [[50, 'ok'], [60, 'failed']] as const) {
    const silence = samples.map((s) => s.at >= down + 500 && s.at < down + 500 + length ? { ...s, amplitude: 0 } : s);
    expect(pressVerdict(analysePress(silence, down, up)).kind).toBe(kind);
  }
});

test('a sampling gap invalidates a press and it is retaken; a measured fault fails at once', async () => {
  const down = 10_000;
  const up = 11_500;
  const make = (samples: ToneSample[]) => analysePress(samples, down, up);
  const good = make(tone(down, up, 150, 120));
  // A stall across the release: no sample to judge by.
  const gapped = make(tone(down, up, 150, 120).filter((s) => s.at < up + 100 || s.at > up + 200));
  // A tone that stopped for 250 ms while held, with samples every 10 ms: the listener heard silence.
  const silent = make(tone(down, up, 150, 120).map((s) => (s.at >= down + 500 && s.at < down + 750 ? { ...s, amplitude: 0.001 } : s)));
  const slow = make(tone(down, up, 400, 120));
  expect(pressVerdict(good).kind).toBe('ok');
  expect(pressVerdict(gapped).kind).toBe('invalid');
  expect(pressVerdict(silent)).toMatchObject({ kind: 'failed', problem: expect.stringMatching(/tone stopped for/) });
  expect(pressVerdict(slow).kind).toBe('failed');

  const run = async (results: PressResult[]) => {
    const logs: string[] = [];
    let taken = 0;
    const out = await takeMeasuredPress(() => Promise.resolve(results[taken++] ?? good), (m) => logs.push(m));
    return { out, logs, taken };
  };
  // Invalid, then good: one retake, logged, and the press passes.
  const retaken = await run([gapped, good]);
  expect(retaken.taken).toBe(2);
  expect(retaken.logs).toHaveLength(1);
  expect(retaken.logs[0]).toMatch(/take 1 of 3 could not be measured, retaking: .*no sample for/);
  expect(retaken.out.verdict.kind).toBe('ok');
  // Always invalid: stops at the fixed number and still reports invalid.
  const stuck = await run([gapped, gapped, gapped, good]);
  expect(stuck.taken).toBe(maxPressTakes);
  expect(stuck.logs).toHaveLength(maxPressTakes - 1);
  expect(stuck.out.verdict.kind).toBe('invalid');
  // A slow press, or sampled silence, fails at once with no retake.
  for (const bad of [slow, silent]) {
    const once = await run([bad, good]);
    expect(once.taken).toBe(1);
    expect(once.logs).toHaveLength(0);
    expect(once.out.verdict.kind).toBe('failed');
  }
  // A gap does not hide what the gap check says first.
  expect(pressProblem(gapped)).toMatch(/no sample for/);
});

// The main thread's stalls are in seenAt alone, the audio thread's in at, and
// audio that is missing in the frames (#3396).
test('a stalled main thread leaves a press measured; missing audio or a late audio thread does not', async () => {
  const down = 10_000;
  const up = 11_500;
  const samples = tone(down, up, 150, 120);
  const stalls = [down + 100, down + 600, up];
  const late = samples.map((s) => {
    const stall = stalls.find((from) => s.at >= from && s.at < from + 300);
    return stall === undefined ? s : { ...s, seenAt: stall + 300 };
  });
  const logs: string[] = [];
  const { result, verdict, takes } = await takeMeasuredPress(() => Promise.resolve(analysePress(late, down, up)), (m) => logs.push(m));
  expect({ verdict: verdict.kind, takes, onset: result.onsetMs, release: result.releaseMs }).toEqual({ verdict: 'ok', takes: 1, onset: 150, release: 120 });
  expect(result.mainThreadLateMs).toBe(300);
  expect(logs).toEqual([expect.stringMatching(/main thread was 300 ms late; the audio thread missed nothing/)]);

  const from = down + 600;
  for (const [what, changed] of [
    // The audio thread ran on time, and 60 ms of audio never came to it.
    ['audio skipped', samples.map((s) => s.at < from ? s : { ...s, frame: s.frame + 60 * 48 })],
    // It stalled for 60 ms, then rendered everything it had missed at once.
    ['audio thread late', samples.map((s) => s.at < from || s.at >= from + 60 ? s : { ...s, at: from + 60 })],
    ['both', samples.filter((s) => s.at < from || s.at >= from + 60)],
  ] as const) {
    expect(pressVerdict(analysePress(changed, down, up)), what).toMatchObject({ kind: 'invalid', problem: expect.stringMatching(/no sample for/) });
  }
  // 80 ms of silence, rendered in two late batches: too short on the wall clock, not in the audio.
  const batched = samples.map((s) => {
    if (s.at < from || s.at >= from + 120) return s;
    return { ...s, at: s.at < from + 40 ? from + 40 : from + 80, amplitude: s.at < from + 80 ? 0.001 : s.amplitude };
  });
  expect(analysePress(batched, down, up).longestGapMs).toBeLessThanOrEqual(maxSampleGapMs);
  expect(pressVerdict(analysePress(batched, down, up))).toMatchObject({ kind: 'failed', problem: expect.stringMatching(/tone stopped for 80 ms/) });
});

// The real listener on a page whose main thread stalls for 300 ms twice in each
// press, around the onset and around the release. The tone is a local track with
// a known schedule in place of a received one, so no server and no sound card is
// needed. The page has conchd's script policy.
test.describe('the real listener', () => {
  test.use({ bypassCSP: true });
  test('the listener times a press through 300 ms stalls of its page, and still fails a late, long or broken tone', async ({ page }) => {
    test.setTimeout(120_000);
    await page.route('http://localhost/tone', (route) => route.fulfill({
      contentType: 'text/html', body: '<!doctype html>', headers: { 'content-security-policy': "default-src 'self'; script-src 'self'" },
    }));
    await page.goto('http://localhost/tone');
    await page.evaluate(async (hz) => {
      const context = new AudioContext({ sampleRate: 48_000 });
      await context.resume();
      const oscillator = new OscillatorNode(context, { frequency: hz });
      const gain = new GainNode(context, { gain: 0 });
      const output = context.createMediaStreamDestination();
      oscillator.connect(gain).connect(output);
      oscillator.start();
      const [track] = output.stream.getAudioTracks();
      const connection = { connectionState: 'connected', getReceivers: () => [{ track, getStats: () => Promise.resolve(new Map()) }] };
      Object.assign(window, { voiceTestConnections: [connection], testTone: { context, gain: gain.gain } });
    }, microphoneHz);
    await startListening(page);

    // Times in ms after key-down; the key is held for a second.
    const take = async (schedule: readonly (readonly [at: number, level: number])[]): Promise<PressResult> => {
      const { down, up } = await page.evaluate(async (schedule) => {
        const { context, gain } = (window as unknown as { testTone: { context: AudioContext; gain: AudioParam } }).testTone;
        const wait = (ms: number) => new Promise((resolve) => { setTimeout(resolve, ms); });
        const down = Date.now();
        const start = context.currentTime;
        for (const [at, level] of schedule) gain.setValueAtTime(level, start + at / 1_000);
        for (const at of [50, 950]) {
          await wait(down + at - Date.now());
          const until = performance.now() + 300;
          while (performance.now() < until);
        }
        return { down, up: down + 1_000 };
      }, schedule);
      await page.waitForTimeout(Math.max(0, up + quietCheckMs + 500 - Date.now()));
      const { samples } = await listenerTrace(page, { from: down - quietCheckMs, to: up + quietCheckMs });
      return analysePress(samples, down, up);
    };
    for (const [what, schedule, verdict] of [
      ['on time', [[100, 0.6], [1_100, 0]], { kind: 'ok' }],
      ['late start', [[400, 0.6], [1_100, 0]], { kind: 'failed', problem: expect.stringMatching(/ ms after key-down/) }],
      ['late stop', [[100, 0.6], [1_400, 0]], { kind: 'failed', problem: expect.stringMatching(/ ms after key-up/) }],
      ['dropout', [[100, 0.6], [500, 0], [600, 0.6], [1_100, 0]], { kind: 'failed', problem: expect.stringMatching(/the tone stopped for/) }],
    ] as const) {
      await test.step(what, async () => {
        const pressed = await takeMeasuredPress(() => take(schedule), (message) => { console.log(`${what}: ${message}`); });
        expect(pressed.verdict).toMatchObject(verdict);
        expect(pressed.result.mainThreadLateMs, 'the page stalled during the press').toBeGreaterThan(200);
      });
    }
  });
});

test('a confirmed PipeWire source stall can be retaken, within the existing limit', async () => {
  const stalled = sourceStall();
  const trace = dropoutTrace();
  expect(pressVerdict(stalled)).toMatchObject({ kind: 'invalid', problem: expect.stringMatching(/tone source into PipeWire stalled/) });
  const silence = trace.witness.map((s) => s.at < 10_350 || s.at > 10_600 ? s : { ...s, level: 0 });
  expect(pressVerdict({ ...stalled, trace: { ...stalled.trace, witness: silence } }).kind).toBe('invalid');

  let taken = 0;
  const messages: string[] = [];
  const result = await takeMeasuredPress(() => {
    taken++;
    return Promise.resolve(stalled);
  }, (message) => messages.push(message));
  expect(taken).toBe(maxPressTakes);
  expect(messages).toHaveLength(maxPressTakes - 1);
  expect(result.verdict.kind).toBe('invalid');

  // A capture outage on its own does not establish a source stall.
  expect(pressVerdict({ ...stalled, trace: { ...stalled.trace, pipeWire: null } }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/helper capture stopped delivering/) });
  // A probe that itself stalled can't say whether capture stopped.
  expect(pressVerdict({
    ...stalled,
    trace: { ...stalled.trace, capture: stalled.trace.capture.filter(({ at }) => at < 10_400 || at > 10_530) },
  }).kind).toBe('failed');
  expect(pressVerdict({ ...stalled, trace: { ...stalled.trace, frames: trace.frames } }).kind).toBe('failed');
  expect(pressVerdict({
    ...stalled,
    trace: { ...stalled.trace, frames: stalled.trace.frames.filter(({ at }) => at < 10_640 || at > 10_730) },
  }).kind).toBe('failed');
});

test('PipeWire reported out of buffers but the witness heard the tone', async () => {
  const stalled = sourceStall();
  const witness = dropoutTrace().witness.filter(({ at }) => at < 10_660 || at > 10_750);
  let taken = 0;
  const result = await takeMeasuredPress(() => {
    taken++;
    return Promise.resolve({ ...stalled, trace: { ...stalled.trace, witness } });
  }, () => { throw new Error('a helper capture dropout must not be retaken'); });
  expect(taken).toBe(1);
  expect(result.verdict).toMatchObject({
    kind: 'failed',
    problem: expect.stringMatching(/helper capture stopped delivering while the PipeWire witness still heard the tone/),
  });
});

test('a source retake needs witness data on both sides of the gap and a running reader', () => {
  const stalled = sourceStall();
  for (const witness of [[], stalled.trace.witness.filter(({ at }) => at < 10_350)]) {
    expect(pressVerdict({ ...stalled, trace: { ...stalled.trace, witness } }))
      .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/helper capture stopped delivering; the PipeWire witness did not confirm/) });
  }
  const witnessTicks = (stalled.trace.witnessTicks ?? []).filter(({ at }) => at < 10_400 || at > 10_480);
  expect(pressVerdict({ ...stalled, trace: { ...stalled.trace, witnessTicks } })).toMatchObject({
    kind: 'failed', problem: expect.stringMatching(/the PipeWire witness did not confirm/),
  });
});

test('a pause in both helper capture timing and handoff fails on the first take', async () => {
  const stalled = sourceStall();
  let taken = 0;
  const result = await takeMeasuredPress(() => {
    taken++;
    return Promise.resolve({
      ...stalled,
      trace: {
        ...stalled.trace,
        capture: stalled.trace.capture.filter(({ at }) => at < 10_350 || at > 10_600),
      },
    });
  }, () => { throw new Error('a helper pause must not be retaken'); });
  expect(taken).toBe(1);
  expect(result.verdict).toMatchObject({
    kind: 'failed', problem: expect.stringMatching(/helper capture timing and track handoff stopped/),
  });
});

test('continuous capture with a gap at the gate or track fails immediately', async () => {
  // The sampling gap after release must not hide the measured gap mid-hold.
  const press = dropoutPress(true);
  const trace = {
    ...dropoutTrace(),
    feed: [{ at: 10_600, fedBytes: 5_760, skippedChunks: 25 }],
    pipeWire: [{ at: 10_450, report: 'underrun' }],
  };
  const gate = trace.frames.map((s) => ({ ...s, passedGate: false, sentAt: null }));
  const handoff = trace.frames.map((s) => ({ ...s, sentAt: null }));
  // Even coincident feed and PipeWire reports can't excuse a fault while
  // capture keeps delivering.
  expect(pressVerdict({ ...press, trace: { ...trace, frames: gate } }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/helper gate was closed/) });

  let taken = 0;
  const result = await takeMeasuredPress(() => {
    taken++;
    return Promise.resolve({ ...press, trace: { ...trace, frames: handoff } });
  }, () => { throw new Error('a measured fault must not be retaken'); });
  expect(taken).toBe(1);
  expect(result.verdict).toMatchObject({ kind: 'failed', problem: expect.stringMatching(/track handoff stopped/) });
  expect(pressVerdict({ ...press, trace }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/source underrun.*capture still delivered frames/) });
});

test('a late FIFO tick needs independently sampled silence before it can be retaken', async () => {
  const press = dropoutPress();
  const continuous = dropoutTrace();
  const feed = [
    { at: 10_300, fedBytes: 28_800, skippedChunks: 0 },
    { at: 10_600, fedBytes: 28_800, skippedChunks: 0 },
    { at: 10_605, fedBytes: 33_600, skippedChunks: 25 },
  ];
  const trace: PressTrace = {
    ...continuous,
    feed,
    pipeWire: [{ at: 10_605, report: 'underrun' }],
    witness: continuous.witness.map((s) => s.at >= 10_350 && s.at < 10_600 ? { ...s, level: 0 } : s),
  };
  const measured = { ...press, trace };
  expect(pressVerdict(measured)).toMatchObject({
    kind: 'invalid', problem: expect.stringMatching(/FIFO feeder stalled and the PipeWire witness heard silence/),
  });
  for (const unproven of [
    { ...trace, witness: [] },
    { ...trace, witness: continuous.witness },
    { ...trace, witness: trace.witness.filter(({ at }) => at < 10_400 || at > 10_500) },
    { ...trace, feed: feed.slice(1) },
    { ...trace, feed: feed.slice(0, -1) },
    { ...trace, feed: continuous.feed },
    { ...trace, pipeWire: null },
    { ...trace, frames: continuous.frames.map((s) => ({ ...s, passedGate: false, sentAt: null })) },
  ]) {
    const result = await takeMeasuredPress(
      () => Promise.resolve({ ...press, trace: unproven }),
      () => { throw new Error('an unproven feed stall must not be retaken'); },
    );
    expect(result.takes).toBe(1);
    expect(result.verdict.kind).toBe('failed');
  }
});

test('a receive gap or concealment after handoff still fails', () => {
  const press = dropoutPress();
  const trace = dropoutTrace();
  const receive = Array.from({ length: 15 }, (_, i) => ({
    at: 10_480 + i * 20, id: 'audio', packetsReceived: 50, packetsLost: 0,
  }));
  expect(pressVerdict({ ...press, trace: { ...trace, receive } }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/listener RTP reception stopped/) });
  const concealed = receive.map((s, i) => ({ ...s, packetsReceived: s.packetsReceived + i, concealedSamples: i * 480 }));
  expect(pressVerdict({ ...press, trace: { ...trace, receive: concealed } }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/listener jitter buffer reported concealment/) });
  const arrived = receive.map((s, i) => ({ ...s, packetsReceived: s.packetsReceived + i }));
  expect(pressVerdict({ ...press, trace: { ...trace, receive: arrived } }))
    .toMatchObject({ kind: 'failed', problem: expect.stringMatching(/RTP packets arrived/) });
  expect(pressVerdict(press)).toMatchObject({ kind: 'failed', problem: expect.stringMatching(/unconfirmed/) });
});

test('the helper and PipeWire readings use the press clock', () => {
  const from = new Date(2026, 0, 15, 23, 59, 59, 900).getTime();
  const span = { from, to: from + 500 };
  expect(pipeWireTrace('[W][00:00:00.015543] mod.pipe-tunnel | [module-pipe-tunn: 409 capture_stream_process()] underrun 0 < 512', span))
    .toEqual([{ at: from + 115, report: 'underrun' }]);
  const at = from + 12;
  expect(helperTrace(`capture ${String(at)} 2 480 0 true\nframe ${String(at)} true ${String(at + 3)}\ngate ${String(at)} open`, span)).toEqual({
    capture: [{ at, stream: 2, pushed: 480, dropped: 0, streaming: true }],
    frames: [{ at, passedGate: true, sentAt: at + 3 }],
    gate: [{ at, open: true }],
  });
});

function dropoutPress(missingRelease = false): PressResult {
  const samples = tone(10_000, 11_500, 150, 120)
    .filter(({ at }) => !missingRelease || at < 11_600 || at > 11_800)
    .map((s) => s.at >= 10_500 && s.at < 10_750 ? { ...s, amplitude: 0 } : s);
  return analysePress(samples, 10_000, 11_500);
}

function dropoutTrace(): PressTrace {
  const capture = Array.from({ length: 151 }, (_, i) => ({
    at: 10_000 + i * 10, stream: 0, pushed: i * 480, dropped: 0, streaming: true,
  }));
  return {
    capture,
    feed: capture.map(({ at, pushed }) => ({ at, fedBytes: pushed * 2, skippedChunks: 0 })),
    pipeWire: [],
    witness: capture.map(({ at }) => ({ at, frames: 480, level: 0.47 })),
    witnessTicks: capture.map(({ at }) => ({ at })),
    frames: capture.map(({ at }) => ({ at, passedGate: true, sentAt: at + 1 })),
    gate: [{ at: 10_000, open: true }],
    receive: [],
  };
}

function sourceStall(): PressResult & { readonly trace: PressTrace } {
  const trace = dropoutTrace();
  const outside = ({ at }: { readonly at: number }) => at < 10_350 || at > 10_600;
  return {
    ...dropoutPress(),
    trace: {
      ...trace,
      capture: trace.capture.map((s) => outside(s) ? s : { ...s, pushed: 16_320 }),
      pipeWire: [{ at: 10_605, report: 'out of buffers' }],
      frames: trace.frames.filter(outside),
      witness: trace.witness.filter(outside),
    },
  };
}
