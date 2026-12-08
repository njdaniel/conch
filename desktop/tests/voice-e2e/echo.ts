import { spawn } from 'node:child_process';
import { closeSync, constants, openSync, writeSync } from 'node:fs';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { setTimeout as delay } from 'node:timers/promises';
import { expect, type Page } from '@playwright/test';

import { needed } from './harness.ts';

export const microphoneHz = 440;
export const patternHz = 997;

export function startMicrophoneInput(): { readonly playTone: () => Promise<void>; readonly stop: () => void } {
  const fifo = openSync(needed('CONCH_CI_MIC_FIFO'), constants.O_RDWR | constants.O_NONBLOCK);
  // Write 10 ms at a time, preserving phase across writes.
  let sample = 0;
  let playing = false;
  const pcm = Buffer.alloc(480 * 2);
  const timer = setInterval(() => {
    if (playing) {
      for (let i = 0; i < 480; i++) {
        pcm.writeInt16LE(Math.round(22_000 * Math.sin(2 * Math.PI * microphoneHz * (sample + i) / 48_000)), i * 2);
      }
    }
    try {
      writeSync(fifo, pcm);
      sample = (sample + 480) % 48_000;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== 'EAGAIN') throw error;
    }
  }, 10);
  return {
    playTone: async () => {
      // After entering open mic the native gate needs to hear quiet for its
      // 800 ms hang before a fresh onset can open it. Keep feeding silent PCM.
      await delay(1_200);
      playing = true;
    },
    stop: () => {
      clearInterval(timer);
      closeSync(fifo);
    },
  };
}

// Feed the real PipeWire sink independently of Chromium's Web Audio startup.
export function startPatternTone(): { readonly check: () => void; readonly stop: () => Promise<void> } {
  const player = spawn('pacat', ['--playback', '--raw', '--device=conch_output', '--format=s16le', '--rate=48000', '--channels=1'], { stdio: ['pipe', 'ignore', 'inherit'] });
  const second = Buffer.alloc(48_000 * 2);
  for (let i = 0; i < 48_000; i++) {
    second.writeInt16LE(Math.round(13_000 * Math.sin(2 * Math.PI * patternHz * i / 48_000)), i * 2);
  }
  const pcm = new Readable({ read() { this.push(second); } });
  let error: Error | undefined;
  player.on('error', (cause) => { error = cause; });
  const closed = new Promise<void>((resolve) => { player.once('close', () => { resolve(); }); });
  const writing = pipeline(pcm, player.stdin).catch((cause: unknown) => {
    error ??= new Error('Could not write PCM to pacat', { cause });
  });
  return {
    check: () => {
      if (error !== undefined) throw new Error('Could not play the test tone on conch_output', { cause: error });
      if (player.exitCode !== null || player.signalCode !== null) throw new Error(`pacat stopped while playing the test tone (${String(player.exitCode ?? player.signalCode)})`);
    },
    stop: async () => {
      player.kill('SIGTERM');
      await Promise.all([closed, writing]);
    },
  };
}

// The browser is both the sharer's listener and the remote participant that
// sends the received mic track back into the call. This makes its tone
// actually play on the sharer's PipeWire sink, where #1999 could leak it.
export async function returnTheMicrophone(page: Page): Promise<void> {
  await expect.poll(() => page.evaluate(async () => {
    const w = window as Window & { voiceTestConnections?: RTCPeerConnection[] };
    const pcs = (w.voiceTestConnections ?? []).filter((pc) => pc.connectionState === 'connected');
    const element = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
    const share = element?.srcObject instanceof MediaStream ? element.srcObject.getAudioTracks()[0] : undefined;
    if (share === undefined) return 'no share audio track attached to the watcher';
    const audio = pcs.flatMap((pc) => pc.getReceivers()).filter((r) =>
      r.track.kind === 'audio' && !r.track.muted && r.track.id !== share.id);
    const sending = pcs.flatMap((pc) => pc.getSenders()).filter((s) => s.track?.kind === 'audio');
    const received = audio[0]?.track;
    const sender = sending[0];
    if (received === undefined || sender === undefined || audio.length !== 1 || sending.length !== 1) {
      return `found ${String(audio.length)} unmuted inbound microphone candidates and ${String(sending.length)} outbound audio senders`;
    }
    await sender.replaceTrack(received);
    return 'returned';
  }), { timeout: 15_000, message: 'the second participant returns the sharer’s microphone track' }).toBe('returned');
}

// Verify that the microphone tone really reached the sharer's playback sink.
// Read just the last second so the positive control can be polled during setup.
export function monitorSpeakers(): { readonly amplitude: () => number; readonly stop: () => void } {
  const child = spawn('parec', ['--raw', '--device=conch_output.monitor', '--format=s16le', '--rate=48000', '--channels=1'], { stdio: ['ignore', 'pipe', 'inherit'] });
  let recent = Buffer.alloc(0);
  let error: Error | undefined;
  child.on('error', (cause) => { error = cause; });
  child.stdout.on('data', (chunk: Buffer) => {
    recent = Buffer.concat([recent, chunk]).subarray(-96_000);
  });
  return {
    amplitude: () => {
      if (error !== undefined) throw error;
      if (child.exitCode !== null) throw new Error(`Speaker monitor exited with status ${String(child.exitCode)}`);
      const count = Math.floor(recent.length / 2);
      let sin = 0;
      let cos = 0;
      for (let i = 0; i < count; i++) {
        const x = recent.readInt16LE(i * 2) / 32768;
        const phase = 2 * Math.PI * i * microphoneHz / 48_000;
        sin += x * Math.sin(phase);
        cos += x * Math.cos(phase);
      }
      return count === 0 ? 0 : 2 * Math.hypot(sin, cos) / count;
    },
    stop: () => { child.kill('SIGTERM'); },
  };
}

// Project the actual decoded share audio on sine and cosine at each known
// frequency (independent of the codec's phase delay). Take the peak over the
// window so a brief leak cannot hide in an average. Share-tone magnitude is
// the positive control. The microphone projection is normalized by signal
// power to bound its correlation independently of gain.
export async function readShareTones(page: Page, duration: number): Promise<{ readonly pattern: number; readonly micCorrelation: number }> {
  return page.evaluate(async ({ duration, mic, pattern }) => {
    const audio = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
    const track = audio?.srcObject instanceof MediaStream ? audio.srcObject.getAudioTracks()[0] : undefined;
    if (track === undefined) throw new Error('The watcher has no decoded share audio track');
    const context = new AudioContext();
    try {
      await context.resume();
      const analyser = context.createAnalyser();
      analyser.fftSize = 8192;
      context.createMediaStreamSource(new MediaStream([track])).connect(analyser);
      const pcm = new Float32Array(analyser.fftSize);
      const projection = (hz: number) => {
        let sin = 0;
        let cos = 0;
        for (let i = 0; i < pcm.length; i++) {
          const phase = 2 * Math.PI * i * hz / context.sampleRate;
          const sample = pcm[i] ?? 0;
          sin += sample * Math.sin(phase);
          cos += sample * Math.cos(phase);
        }
        return 2 * Math.hypot(sin, cos) / pcm.length;
      };
      let peakPattern = 0;
      let peakMic = 0;
      const end = performance.now() + duration;
      do {
        await new Promise((resolve) => setTimeout(resolve, 100));
        analyser.getFloatTimeDomainData(pcm);
        const rms = Math.sqrt(pcm.reduce((total, x) => total + x * x, 0) / pcm.length);
        peakPattern = Math.max(peakPattern, projection(pattern));
        if (rms > 0.001) peakMic = Math.max(peakMic, projection(mic) / (rms * Math.SQRT2));
      } while (performance.now() < end);
      return { pattern: peakPattern, micCorrelation: peakMic };
    } finally {
      await context.close();
    }
  }, { duration, mic: microphoneHz, pattern: patternHz });
}
