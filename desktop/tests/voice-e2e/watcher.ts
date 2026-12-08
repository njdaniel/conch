import { writeFile } from 'node:fs/promises';
import { expect, type Page, type TestInfo } from '@playwright/test';

interface ScreenSample {
  readonly at: number;
  readonly inbound: null | {
    readonly id: string;
    readonly framesDecoded: number;
    readonly framesDropped: number;
    readonly freezeCount: number;
    readonly totalFreezesDuration: number;
    readonly width: number;
    readonly height: number;
  };
}

interface WatcherWindow extends Window {
  voiceTestConnections?: RTCPeerConnection[];
  voiceTestClip?: Blob;
}

// Keep the real LiveKit connections. Looking up the receiver by the <video>'s
// track ID excludes preview tracks and preserves the actual RTP counters.
export function keepConnections(): void {
  const testWindow = window as WatcherWindow;
  const Original = window.RTCPeerConnection;
  window.RTCPeerConnection = class extends Original {
    constructor(config?: RTCConfiguration) {
      super(config);
      (testWindow.voiceTestConnections ??= []).push(this);
    }
  };
}

export async function screenStats(page: Page): Promise<ScreenSample> {
  return page.evaluate(async () => {
    const at = performance.now();
    const video = document.querySelector<HTMLVideoElement>('[aria-label="Shared screen"] video');
    const track = video?.srcObject instanceof MediaStream ? video.srcObject.getVideoTracks()[0] : undefined;
    if (track === undefined) return { at, inbound: null };
    for (const pc of (window as WatcherWindow).voiceTestConnections ?? []) {
      if (pc.connectionState === 'closed') continue;
      const receiver = pc.getReceivers().find((r) => r.track.id === track.id);
      if (receiver === undefined) continue;
      const stats = await receiver.getStats();
      for (const r of stats.values() as Iterable<RTCInboundRtpStreamStats>) {
        if (r.type !== 'inbound-rtp' || r.kind !== 'video' || r.framesDecoded === undefined) continue;
        return { at, inbound: {
          id: r.id, framesDecoded: r.framesDecoded, framesDropped: r.framesDropped ?? 0,
          freezeCount: r.freezeCount ?? 0, totalFreezesDuration: r.totalFreezesDuration ?? 0,
          width: r.frameWidth ?? 0, height: r.frameHeight ?? 0,
        } };
      }
    }
    return { at, inbound: null };
  });
}

// The stats cursor uses the watcher's monotonic clock. Chromium counts even
// subsecond freezes, so totalFreezesDuration is also checked whenever
// freezeCount advances. This catches a stall that ends between two samples.
export async function watchForProgress(
  page: Page, samples: ScreenSample[], until: (elapsed: number) => boolean, signal?: AbortSignal,
): Promise<void> {
  const first = await screenStats(page);
  if (first.inbound === null) throw new Error('the watcher has no inbound screen track');
  samples.push(first);
  let last = first.inbound;
  let progressAt = first.at;
  for (;;) {
    await new Promise((resolve) => setTimeout(resolve, 200));
    if (signal?.aborted === true) return;
    const sample = await screenStats(page);
    samples.push(sample);
    if (sample.inbound !== null) {
      const incoming = sample.inbound;
      expect(incoming.id, 'the watcher keeps the same inbound screen track').toBe(first.inbound.id);
      expect(incoming.framesDecoded, 'decoded frame counter stays monotonic').toBeGreaterThanOrEqual(last.framesDecoded);
      if (incoming.freezeCount > last.freezeCount) {
        expect(incoming.totalFreezesDuration - last.totalFreezesDuration, 'Chromium reported a decoder freeze').toBeLessThanOrEqual(2);
      }
      if (incoming.framesDecoded > last.framesDecoded) progressAt = sample.at;
      last = incoming;
    }
    expect(sample.at - progressAt, 'time since the last advance of framesDecoded').toBeLessThanOrEqual(2_000);
    if (until(sample.at - first.at)) return;
  }
}

// Looking for both colors and a change in their positions verifies that the
// decoded video actually contains the moving fixture on HEADLESS-1.
export async function patternPixels(page: Page): Promise<string> {
  return page.evaluate(() => {
    const video = document.querySelector<HTMLVideoElement>('[aria-label="Shared screen"] video');
    if (video === null || video.readyState < 2) return '';
    const canvas = document.createElement('canvas');
    canvas.width = 96;
    canvas.height = 54;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('No canvas for screen capture validation');
    context.drawImage(video, 0, 0, canvas.width, canvas.height);
    const pixels = context.getImageData(0, 0, canvas.width, canvas.height).data;
    let result = '';
    let cyan = 0;
    let magenta = 0;
    for (let i = 0; i < pixels.length; i += 4) {
      const r = pixels[i] ?? 0;
      const g = pixels[i + 1] ?? 0;
      const b = pixels[i + 2] ?? 0;
      if (b > 110 && g > 130 && r < 65) { cyan++; result += 'c'; }
      else if (b > 130 && r > 140 && g < 80) { magenta++; result += 'm'; }
      else result += '.';
    }
    return cyan > 100 && magenta > 100 ? result : '';
  });
}

// Keep just the most recent self-contained fragment. Resize before recording
// so the diagnostic recorder doesn't also have to encode the full display.
export async function recordScreen(page: Page): Promise<void> {
  await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = 480;
    canvas.height = 270;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('No canvas for screen recording');
    const stream = canvas.captureStream(8);
    const draw = () => {
      const video = document.querySelector<HTMLVideoElement>('[aria-label="Shared screen"] video');
      if (video !== null && video.readyState >= 2) context.drawImage(video, 0, 0, canvas.width, canvas.height);
    };
    draw();
    setInterval(draw, 125);
    const clip = () => {
      const audio = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
      const tracks = audio?.srcObject instanceof MediaStream ? audio.srcObject.getAudioTracks() : [];
      const recorder = new MediaRecorder(new MediaStream([...stream.getVideoTracks(), ...tracks]), { mimeType: 'video/webm' });
      recorder.ondataavailable = (event) => {
        if (event.data.size > 0) (window as WatcherWindow).voiceTestClip = event.data;
      };
      recorder.onstop = clip;
      recorder.start();
      setTimeout(() => { recorder.stop(); }, 3_000);
    };
    clip();
  });
}

export async function saveMedia(info: TestInfo, page: Page, samples: readonly ScreenSample[]): Promise<void> {
  let current: ScreenSample | undefined;
  if (!page.isClosed()) current = await screenStats(page).catch(() => undefined);
  // The workflow uploads outputDir. With the list reporter, in-memory
  // Playwright attachments alone do not create files for that upload.
  await writeFile(info.outputPath('watcher-getStats.json'), JSON.stringify({ samples, current }, null, 2));
  if (page.isClosed()) return;
  const clip = await page.evaluate(async () => {
    const blob = (window as WatcherWindow).voiceTestClip;
    if (blob === undefined) return null;
    return new Promise<string>((resolve, reject) => {
      const loader = new FileReader();
      loader.onload = () => { resolve(typeof loader.result === 'string' ? loader.result.split(',')[1] ?? '' : ''); };
      loader.onerror = () => { reject(new Error('Could not read the watcher recording')); };
      loader.readAsDataURL(blob);
    });
  }).catch(() => null);
  if (clip !== null) await writeFile(info.outputPath('watcher-recording.webm'), Buffer.from(clip, 'base64'));
}

export type Samples = ScreenSample[];
