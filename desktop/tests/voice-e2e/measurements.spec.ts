import { expect, test } from '@playwright/test';

import { applicationHz, maxReturnedToneFraction, median, microphoneHz, otherApplicationHz, patternHz, returnedToneFraction, toneAmplitudes } from './echo.ts';
import { analysePress, maxPressTakes, maxSampleGapMs, pressBudgetMs, pressProblem, pressVerdict, takeMeasuredPress, type PressResult, type ToneSample } from './listener.ts';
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

// Push-to-talk timing (#2638): the samples around one press, every 10 ms.
function tone(down: number, up: number, onset: number, release: number, leakBefore = 0): ToneSample[] {
  const samples: ToneSample[] = [];
  for (let at = down - 1_000; at < up + 1_200; at += 10) {
    const on = at >= down + onset && at < up + release;
    samples.push({ at, amplitude: on ? 0.6 : at < down ? leakBefore : 0.001 });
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
  const burst = analysePress([{ at: down + 100, amplitude: 0.6 }], down, up);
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
