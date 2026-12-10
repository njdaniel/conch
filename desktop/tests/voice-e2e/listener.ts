// The second participant's ear for the Linux push-to-talk test (issue #2638).
// A headless browser in the same room decodes what LiveKit delivered of the
// packaged app's microphone and measures the synthetic 440 Hz tone in it
// every 10 ms, with the same clock (Date.now) as the virtual keyboard's key
// times. analysePress, a pure function, turns the samples around one press
// into the two numbers the acceptance criteria name.
import { writeFile } from 'node:fs/promises';
import type { Page, TestInfo } from '@playwright/test';

import { microphoneHz } from './echo.ts';

// How long the tone may take to arrive after key-down, and to stop after key-up.
export const pressBudgetMs = 300;
// The tone's amplitude counted as audio. The fed tone is about 0.67 of full
// scale; nothing but the tone is near 440 Hz in the room.
export const toneThreshold = 0.05;
// How long after each window's end the measurement looks for audio that should not be there.
export const quietCheckMs = 1_000;

export interface ToneSample {
  readonly at: number;
  readonly amplitude: number;
}

export interface PressResult {
  readonly down: number;
  readonly up: number;
  // From key-down to the first sample with the tone; null if none came.
  readonly onsetMs: number | null;
  // From key-up to the last sample with the tone; 0 if it was already gone.
  readonly releaseMs: number;
  // The loudest sample before key-down, within quietCheckMs of it.
  readonly beforeMax: number;
  // The loudest sample from pressBudgetMs to quietCheckMs after key-up.
  readonly afterMax: number;
}

export function analysePress(samples: readonly ToneSample[], down: number, up: number): PressResult {
  const loud = (s: ToneSample) => s.amplitude >= toneThreshold;
  const max = (from: number, to: number) => Math.max(0, ...samples.filter((s) => s.at >= from && s.at < to).map((s) => s.amplitude));
  const onset = samples.find((s) => s.at >= down && s.at <= up && loud(s));
  const lastLoud = samples.filter((s) => s.at >= up && s.at < up + quietCheckMs && loud(s)).at(-1);
  return {
    down,
    up,
    onsetMs: onset === undefined ? null : onset.at - down,
    releaseMs: lastLoud === undefined ? 0 : lastLoud.at - up,
    beforeMax: max(down - quietCheckMs, down),
    afterMax: max(up + pressBudgetMs, up + quietCheckMs),
  };
}

// What is wrong with a press, in words, or null when it meets the budget.
export function pressProblem(press: PressResult): string | null {
  if (press.beforeMax >= toneThreshold) return `the tone reached the listener before the key was pressed (amplitude ${press.beforeMax.toFixed(3)}): the gate was open`;
  if (press.onsetMs === null) return 'the tone never reached the listener while the key was held';
  if (press.onsetMs > pressBudgetMs) return `the tone reached the listener ${String(press.onsetMs)} ms after key-down (budget ${String(pressBudgetMs)} ms)`;
  if (press.releaseMs > pressBudgetMs || press.afterMax >= toneThreshold) {
    return `the tone was still at the listener ${String(press.releaseMs)} ms after key-up (budget ${String(pressBudgetMs)} ms; loudest later ${press.afterMax.toFixed(3)})`;
  }
  return null;
}

interface ListenerWindow extends Window {
  voiceTestConnections?: RTCPeerConnection[];
  pttTone?: {
    readonly samples: ToneSample[];
    readonly stop: () => Promise<string>;
  };
}

// Starts measuring every audio track the listener receives, and recording
// their mix (a short WebM, kept for a failure). keepConnections must have
// been installed before the page loaded.
export async function startListening(page: Page): Promise<void> {
  await page.evaluate(async (hz) => {
    const w = window as ListenerWindow;
    if (w.pttTone !== undefined) throw new Error('the listener is already measuring');
    const context = new AudioContext({ sampleRate: 48_000 });
    await context.resume();
    const mix = context.createMediaStreamDestination();
    const recorder = new MediaRecorder(mix.stream);
    const chunks: Blob[] = [];
    recorder.ondataavailable = (e) => { chunks.push(e.data); };
    recorder.start(1_000);
    const analysers = new Map<string, AnalyserNode>();
    const samples: ToneSample[] = [];
    const pcm = new Float32Array(1_024);
    // The tone's amplitude at hz in the latest 1024 samples (21 ms), Hann windowed.
    const amplitude = (analyser: AnalyserNode): number => {
      analyser.getFloatTimeDomainData(pcm);
      let sin = 0;
      let cos = 0;
      let weights = 0;
      for (let i = 0; i < pcm.length; i++) {
        const weight = 0.5 - 0.5 * Math.cos(2 * Math.PI * i / pcm.length);
        const phase = 2 * Math.PI * i * hz / context.sampleRate;
        sin += (pcm[i] ?? 0) * weight * Math.sin(phase);
        cos += (pcm[i] ?? 0) * weight * Math.cos(phase);
        weights += weight;
      }
      return 2 * Math.hypot(sin, cos) / weights;
    };
    const timer = setInterval(() => {
      for (const pc of w.voiceTestConnections ?? []) {
        if (pc.connectionState !== 'connected') continue;
        for (const receiver of pc.getReceivers()) {
          const track = receiver.track;
          if (track.kind !== 'audio' || track.readyState !== 'live' || analysers.has(track.id)) continue;
          const source = context.createMediaStreamSource(new MediaStream([track]));
          const analyser = context.createAnalyser();
          analyser.fftSize = pcm.length;
          source.connect(analyser);
          source.connect(mix);
          analysers.set(track.id, analyser);
        }
      }
      let loudest = 0;
      for (const analyser of analysers.values()) loudest = Math.max(loudest, amplitude(analyser));
      samples.push({ at: Date.now(), amplitude: loudest });
      // Keep the last minute.
      if (samples.length > 6_000) samples.splice(0, samples.length - 6_000);
    }, 10);
    w.pttTone = {
      samples,
      stop: async () => {
        clearInterval(timer);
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
  }, microphoneHz);
}

export async function toneSamples(page: Page): Promise<ToneSample[]> {
  return page.evaluate(() => {
    const tone = (window as ListenerWindow).pttTone;
    if (tone === undefined) throw new Error('the listener is not measuring');
    return tone.samples.slice();
  });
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
