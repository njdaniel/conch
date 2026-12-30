// The second participant's ear for the Linux push-to-talk test (issue #2638).
// A headless browser in the same room decodes what LiveKit delivered of the
// packaged app's microphone and measures the synthetic 440 Hz tone in it
// every 10 ms, on the audio thread (tone-meter.ts, #3396), with the same clock
// (Date.now) as the virtual keyboard's key times. analysePress, a pure
// function, turns the samples around one press into the two numbers the
// acceptance criteria name.
import { writeFile } from 'node:fs/promises';
import type { Page, TestInfo } from '@playwright/test';

import { microphoneHz, microphoneToneThreshold } from './mic-pacing.ts';
import { dropoutStage, type PressTrace, type ReceiveSample, type TimeRange } from './press-trace.ts';
import { toneMeterModule, toneMeterName, type ToneBlock } from './tone-meter.ts';

// How long the tone may take to arrive after key-down, and to stop after key-up.
export const pressBudgetMs = 300;
// The tone's amplitude counted as audio. The fed tone is about 0.67 of full
// scale; nothing but the tone is near 440 Hz in the room.
export const toneThreshold = microphoneToneThreshold;
// How long after each window's end the measurement looks for audio that should not be there.
export const quietCheckMs = 1_000;
// The listener's sample interval, in audio. A busy runner can stall the audio
// thread too, so a gap of up to maxSampleGapMs between two samples, on the wall
// clock or in the audio, is accepted; a longer one, anywhere from quietCheckMs
// before key-down to quietCheckMs after key-up, fails the press, because
// nothing is known about the audio in it. The onset and release are taken at
// the sample that shows them, so a gap within the limit can only make them
// later, never earlier.
export const sampleIntervalMs = 10;
export const maxSampleGapMs = 50;
const framesPerMs = 48;
// The audio each sample is taken from: 21 ms.
const windowFrames = 1_024;

export interface ToneSample extends ToneBlock {
  // When the page's main thread got the reading. It says only how late that
  // thread was; no timing is taken from it.
  readonly seenAt: number;
}

export interface PressResult {
  readonly down: number;
  readonly up: number;
  // From key-down to the first sample with the tone; null if none came.
  readonly onsetMs: number | null;
  // From key-up to the first sample without the tone after the last sample
  // with it (an upper bound on when it stopped); 0 if it was already gone.
  readonly releaseMs: number;
  // The loudest sample before key-down, within quietCheckMs of it.
  readonly beforeMax: number;
  // The loudest sample from pressBudgetMs to quietCheckMs after key-up.
  readonly afterMax: number;
  // The longest stretch with no sample, from quietCheckMs before key-down to
  // quietCheckMs after key-up, counting the time before the first sample and
  // after the last one in that span: the longer of the wall clock and the audio.
  readonly longestGapMs: number;
  // How much later than its earliest the audio thread stamped a sample of the
  // span, by the audio clock: the error of placing the keys' times in the audio.
  readonly clockErrorMs: number;
  // The longest the page's main thread took to get a sample, which loses none.
  readonly mainThreadLateMs: number;
  // The longest stretch without the tone between its onset and key-up, on the
  // wall clock or in the audio, whichever is longer: the tone must be held as
  // long as the key is.
  readonly longestDropoutMs: number;
  readonly dropouts: readonly TimeRange[];
  readonly trace?: PressTrace;
}

export function analysePress(samples: readonly ToneSample[], down: number, up: number): PressResult {
  const loud = (s: ToneSample) => s.amplitude >= toneThreshold;
  // After a stall the audio thread can render several samples at once, so
  // neither clock alone shows both a late thread and what is missing in the audio.
  const between = (a: ToneSample, b: ToneSample) => Math.max(b.at - a.at, (b.frame - a.frame) / framesPerMs);
  const from = down - quietCheckMs;
  const to = up + quietCheckMs;
  const span = samples.filter((s) => s.at >= from && s.at <= to);
  const max = (start: number, end: number) => Math.max(0, ...span.filter((s) => s.at >= start && s.at < end).map((s) => s.amplitude));
  let longestGapMs = span.length === 0 ? to - from : Math.max((span[0]?.at ?? from) - from, to - (span.at(-1)?.at ?? to));
  for (const [i, s] of span.entries()) longestGapMs = Math.max(longestGapMs, between(span[i - 1] ?? s, s));
  const lateness = span.map((s) => s.at - s.frame / framesPerMs);
  const onset = span.find((s) => s.at >= down && s.at <= up && loud(s));
  const dropouts: TimeRange[] = [];
  let longestDropoutMs = 0;
  if (onset !== undefined) {
    // From the last sample with the tone to the next one with it (or key-up).
    let lastLoud = onset;
    let previous = onset;
    let quietFrom: number | undefined;
    const endQuiet = (to: number): void => {
      if (quietFrom !== undefined && to - quietFrom > maxSampleGapMs) dropouts.push({ from: quietFrom, to });
      quietFrom = undefined;
    };
    for (const s of span.filter((x) => x.frame > onset.frame && x.at <= up)) {
      const missedSample = s.at - previous.at > maxSampleGapMs;
      if (missedSample) endQuiet(previous.at);
      if (loud(s)) {
        longestDropoutMs = Math.max(longestDropoutMs, between(lastLoud, s) - sampleIntervalMs);
        lastLoud = s;
        endQuiet(s.at);
      } else {
        quietFrom ??= missedSample ? s.at : Math.min(s.at, previous.at + sampleIntervalMs);
      }
      previous = s;
    }
    endQuiet(up - previous.at > maxSampleGapMs ? previous.at : up);
    longestDropoutMs = Math.max(longestDropoutMs, Math.max(up - lastLoud.at, between(lastLoud, previous)) - sampleIntervalMs);
  }
  const lastLoud = span.filter((s) => s.at >= up && s.at < up + quietCheckMs && loud(s)).at(-1);
  const stopped = lastLoud === undefined ? undefined : span.find((s) => s.frame > lastLoud.frame && !loud(s));
  return {
    down,
    up,
    onsetMs: onset === undefined ? null : onset.at - down,
    releaseMs: lastLoud === undefined ? 0 : (stopped ?? lastLoud).at - up,
    beforeMax: max(down - quietCheckMs, down),
    afterMax: max(up + pressBudgetMs, up + quietCheckMs),
    longestGapMs,
    clockErrorMs: span.length === 0 ? 0 : Math.max(...lateness) - Math.min(...lateness),
    mainThreadLateMs: Math.max(0, ...span.map((s) => s.seenAt - s.at)),
    longestDropoutMs: Math.max(0, longestDropoutMs),
    dropouts,
  };
}

// What is wrong with a press, in words, or null when it meets the budget.
export function pressProblem(press: PressResult): string | null {
  if (press.longestGapMs > maxSampleGapMs) return `the listener took no sample for ${String(Math.round(press.longestGapMs))} ms around the press (limit ${String(maxSampleGapMs)} ms): its timing cannot be known (the audio thread gave none; the page's main thread was up to ${String(press.mainThreadLateMs)} ms late)`;
  if (press.beforeMax >= toneThreshold) return `the tone reached the listener before the key was pressed (amplitude ${press.beforeMax.toFixed(3)}): the gate was open`;
  if (press.onsetMs === null) return 'the tone never reached the listener while the key was held';
  if (press.onsetMs > pressBudgetMs) return `the tone reached the listener ${String(press.onsetMs)} ms after key-down (budget ${String(pressBudgetMs)} ms)`;
  if (press.longestDropoutMs > maxSampleGapMs) return `the tone stopped for ${String(Math.round(press.longestDropoutMs))} ms while the key was held (limit ${String(maxSampleGapMs)} ms)`;
  if (press.releaseMs > pressBudgetMs || press.afterMax >= toneThreshold) {
    return `the tone was still at the listener ${String(press.releaseMs)} ms after key-up (budget ${String(pressBudgetMs)} ms; loudest later ${press.afterMax.toFixed(3)})`;
  }
  return null;
}

// How many times one press may be taken (the first take and the retakes).
export const maxPressTakes = 3;

// Only a proven source stall or missing listener samples invalidate a take.
// A measured dropout takes precedence over a sampling gap elsewhere in the press.
export type PressVerdict =
  | { readonly kind: 'ok' }
  | { readonly kind: 'invalid'; readonly problem: string }
  | { readonly kind: 'failed'; readonly problem: string };

export function pressVerdict(press: PressResult): PressVerdict {
  if (press.dropouts.length > 0 && press.onsetMs !== null) {
    const onset = press.onsetMs;
    const gaps = press.dropouts.map((gap) => ({ ...gap, ...dropoutStage(press.trace, gap, onset, maxSampleGapMs, pressBudgetMs) }));
    const gap = gaps.find(({ retry }) => !retry) ?? gaps[0];
    if (gap !== undefined) {
      const otherProblem = pressProblem({ ...press, longestDropoutMs: 0 });
      if (gap.retry && press.longestGapMs <= maxSampleGapMs && otherProblem !== null) {
        return { kind: 'failed', problem: otherProblem };
      }
      return {
        kind: gap.retry && gaps.length === 1 ? 'invalid' : 'failed',
        problem: `the tone stopped for ${String(gap.to - gap.from)} ms while the key was held (limit ${String(maxSampleGapMs)} ms): ${gap.stage}`,
      };
    }
  }
  const problem = pressProblem(press);
  if (problem === null) return { kind: 'ok' };
  if (press.longestGapMs > maxSampleGapMs) return { kind: 'invalid', problem };
  if (press.onsetMs === null) {
    const { stage } = dropoutStage(press.trace, { from: press.down + pressBudgetMs, to: press.up }, 0, maxSampleGapMs, pressBudgetMs);
    return { kind: 'failed', problem: `${problem}: ${stage}` };
  }
  return { kind: 'failed', problem };
}

// Takes a press until it is measurable, at most maxPressTakes times, and
// returns the last take's result and verdict. Each invalid take is reported
// to log, and so is a measured one during which the page's main thread stalled;
// a failed take returns at once.
export async function takeMeasuredPress(
  take: () => Promise<PressResult>,
  log: (message: string) => void,
): Promise<{ readonly result: PressResult; readonly verdict: PressVerdict; readonly takes: number }> {
  for (let n = 1; ; n++) {
    const result = await take();
    const verdict = pressVerdict(result);
    if (result.longestGapMs <= maxSampleGapMs && result.mainThreadLateMs > maxSampleGapMs) {
      log(`take ${String(n)}: the page's main thread was ${String(result.mainThreadLateMs)} ms late; the audio thread missed nothing (clock error ${result.clockErrorMs.toFixed(1)} ms)`);
    }
    if (verdict.kind !== 'invalid' || n >= maxPressTakes) return { result, verdict, takes: n };
    log(`take ${String(n)} of ${String(maxPressTakes)} could not be measured, retaking: ${verdict.problem}`);
  }
}

interface ListenerWindow extends Window {
  voiceTestConnections?: RTCPeerConnection[];
  pttTone?: {
    readonly samples: ToneSample[];
    readonly receive: ReceiveSample[];
    readonly stop: () => Promise<string>;
  };
}

// Starts measuring every audio track the listener receives, and recording
// their mix (a short WebM, kept for a failure). keepConnections must have
// been installed before the page loaded, in a context with bypassCSP: conchd's
// script-src 'self' blocks the meter's module, which is a blob (Playwright
// cannot answer a worklet's request in its place).
export async function startListening(page: Page): Promise<void> {
  await page.evaluate(async ({ module, name, sampleRate }) => {
    const w = window as ListenerWindow;
    if (w.pttTone !== undefined) throw new Error('the listener is already measuring');
    const context = new AudioContext({ sampleRate });
    await context.resume();
    const url = URL.createObjectURL(new Blob([module], { type: 'text/javascript' }));
    await context.audioWorklet.addModule(url);
    URL.revokeObjectURL(url);
    const mix = context.createMediaStreamDestination();
    const recorder = new MediaRecorder(mix.stream);
    const chunks: Blob[] = [];
    recorder.ondataavailable = (e) => { chunks.push(e.data); };
    recorder.start(1_000);
    const samples: ToneSample[] = [];
    const receive: ReceiveSample[] = [];
    // One input, which adds up the tracks connected to it. A stalled page only
    // gets the readings later: they wait in the port.
    const meter = new AudioWorkletNode(context, name, { numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit' });
    meter.port.onmessage = ({ data }: MessageEvent<ToneBlock>) => {
      samples.push({ ...data, seenAt: Date.now() });
      // Keep the last minute.
      if (samples.length > 6_000) samples.splice(0, samples.length - 6_000);
    };
    const sources = new Map<string, MediaStreamAudioSourceNode>();
    const timer = setInterval(() => {
      for (const pc of w.voiceTestConnections ?? []) {
        if (pc.connectionState !== 'connected') continue;
        for (const receiver of pc.getReceivers()) {
          const track = receiver.track;
          if (track.kind !== 'audio' || track.readyState !== 'live' || sources.has(track.id)) continue;
          const source = context.createMediaStreamSource(new MediaStream([track]));
          source.connect(meter);
          source.connect(mix);
          sources.set(track.id, source);
        }
      }
    }, 10);
    let readingStats = false;
    const readStats = async (): Promise<void> => {
      if (readingStats) return;
      readingStats = true;
      try {
        for (const pc of w.voiceTestConnections ?? []) {
          if (pc.connectionState !== 'connected') continue;
          for (const receiver of pc.getReceivers()) {
            if (receiver.track.kind !== 'audio' || receiver.track.readyState !== 'live') continue;
            const stats = await receiver.getStats();
            for (const r of stats.values() as Iterable<RTCInboundRtpStreamStats>) {
              if (r.type !== 'inbound-rtp' || r.kind !== 'audio' || r.packetsReceived === undefined || r.packetsLost === undefined) continue;
              receive.push({
                at: r.timestamp, id: r.id, packetsReceived: r.packetsReceived, packetsLost: r.packetsLost,
                concealedSamples: r.concealedSamples, silentConcealedSamples: r.silentConcealedSamples,
                jitterBufferEmittedCount: r.jitterBufferEmittedCount, jitterBufferDelay: r.jitterBufferDelay,
                totalSamplesReceived: r.totalSamplesReceived, totalAudioEnergy: r.totalAudioEnergy,
              });
            }
          }
        }
        if (receive.length > 3_000) receive.splice(0, 500);
      } catch {
        // A receiver can disappear while leaving the room. Missing stats are
        // left missing and cannot support a diagnosis.
      } finally {
        readingStats = false;
      }
    };
    const statsTimer = setInterval(() => { void readStats(); }, 20);
    w.pttTone = {
      samples,
      receive,
      stop: async () => {
        clearInterval(timer);
        clearInterval(statsTimer);
        const stopped = new Promise((done) => { recorder.onstop = done; });
        recorder.stop();
        await stopped;
        await context.close();
        const bytes = new Uint8Array(await new Blob(chunks, { type: recorder.mimeType }).arrayBuffer());
        let text = '';
        for (const byte of bytes) text += String.fromCharCode(byte);
        return btoa(text);
      },
    };
  }, {
    module: toneMeterModule({ hz: microphoneHz, windowFrames, hopFrames: sampleIntervalMs * framesPerMs }),
    name: toneMeterName, sampleRate: framesPerMs * 1_000,
  });
  // A fast join can otherwise start the first press before the listener has
  // covered the full pre-press window.
  await page.waitForFunction((lookback) => {
    const samples = (window as ListenerWindow).pttTone?.samples;
    const first = samples?.[0];
    const last = samples?.at(-1);
    return first !== undefined && last !== undefined && last.at - first.at >= lookback;
  }, quietCheckMs, { polling: 50, timeout: 5_000 });
}

export async function toneSamples(page: Page): Promise<ToneSample[]> {
  return page.evaluate(() => {
    const tone = (window as ListenerWindow).pttTone;
    if (tone === undefined) throw new Error('the listener is not measuring');
    return tone.samples.slice();
  });
}

export async function listenerTrace(page: Page, span: TimeRange): Promise<{ samples: ToneSample[]; receive: ReceiveSample[] }> {
  return page.evaluate(({ from, to }) => {
    const tone = (window as ListenerWindow).pttTone;
    if (tone === undefined) throw new Error('the listener is not measuring');
    return {
      samples: tone.samples.filter(({ at }) => at >= from && at <= to),
      receive: tone.receive.filter(({ at }) => at >= from && at <= to).sort((a, b) => a.at - b.at),
    };
  }, span);
}

// Stops measuring; on a failure, keeps the recording and the samples.
export async function stopListening(page: Page, info: TestInfo, label: string, keep: boolean): Promise<void> {
  if (page.isClosed()) return;
  const samples = keep ? await toneSamples(page).catch(() => []) : [];
  const recording = await page.evaluate(() => (window as ListenerWindow).pttTone?.stop() ?? Promise.resolve(''));
  if (!keep) return;
  await writeFile(info.outputPath(`${label}-listener-tone.json`), JSON.stringify(samples));
  if (recording !== '') await writeFile(info.outputPath(`${label}-listener.webm`), Buffer.from(recording, 'base64'));
}
