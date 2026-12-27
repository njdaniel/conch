import { writeFile } from 'node:fs/promises';
import { setTimeout as delay } from 'node:timers/promises';
import { expect, type Page, type TestInfo } from '@playwright/test';

export interface ScreenSample {
  readonly at: number;
  readonly inbound: null | {
    readonly id: string;
    readonly trackId: string;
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
  // How often each remote track has arrived (shareSoundArrived).
  voiceTestArrivals?: WeakMap<MediaStreamTrack, number>;
  voiceTestClip?: Blob;
  voiceTestPublisher?: {
    readonly constraintCalls: WeakMap<MediaStreamTrack, number>;
    readonly senderUpdates: WeakMap<RTCRtpSender, number>;
  };
}

// Keep the real LiveKit connections. Looking up the receiver by the <video>'s
// track ID excludes preview tracks and preserves the actual RTP counters.
export function keepConnections(observePublisher = false): void {
  const testWindow = window as WatcherWindow;
  const Original = window.RTCPeerConnection;
  const arrivals = testWindow.voiceTestArrivals ??= new WeakMap<MediaStreamTrack, number>();
  window.RTCPeerConnection = class extends Original {
    constructor(config?: RTCConfiguration) {
      super(config);
      (testWindow.voiceTestConnections ??= []).push(this);
      this.addEventListener('track', ({ track }) => { arrivals.set(track, (arrivals.get(track) ?? 0) + 1); });
    }
  };
  if (!observePublisher) return;
  const constraintCalls = new WeakMap<MediaStreamTrack, number>();
  const senderUpdates = new WeakMap<RTCRtpSender, number>();
  testWindow.voiceTestPublisher = { constraintCalls, senderUpdates };
  // Observe the real Chromium calls so a redundant applyConstraints remains
  // detectable even on a runner whose portal capture happens to survive it.
  // eslint-disable-next-line @typescript-eslint/unbound-method -- the wrapper calls the method on the original track.
  const apply = MediaStreamTrack.prototype.applyConstraints;
  MediaStreamTrack.prototype.applyConstraints = function (this: MediaStreamTrack, constraints) {
    constraintCalls.set(this, (constraintCalls.get(this) ?? 0) + 1);
    return apply.call(this, constraints);
  };
  // eslint-disable-next-line @typescript-eslint/unbound-method -- the wrapper calls the method on the original sender.
  const set = RTCRtpSender.prototype.setParameters;
  RTCRtpSender.prototype.setParameters = async function (this: RTCRtpSender, parameters, options) {
    await set.call(this, parameters, options);
    senderUpdates.set(this, (senderUpdates.get(this) ?? 0) + 1);
  };
}

export async function screenPublisher(page: Page) {
  return page.evaluate(() => {
    const w = window as WatcherWindow;
    const senders = (w.voiceTestConnections ?? [])
      .filter((pc) => pc.connectionState === 'connected')
      .flatMap((pc) => pc.getSenders())
      .filter((s) => s.track?.kind === 'video' && s.track.readyState === 'live');
    // The sharer only publishes one video track in these tests.
    const sender = senders[0];
    const track = sender?.track;
    if (senders.length !== 1 || sender === undefined || track == null || w.voiceTestPublisher === undefined) return null;
    const { width, height } = track.getSettings();
    const constraint = track.getConstraints().frameRate;
    return {
      trackId: track.id, width, height,
      captureCap: typeof constraint === 'object' ? constraint.max : undefined,
      senderCap: sender.getParameters().encodings.at(-1)?.maxFramerate,
      constraintCalls: w.voiceTestPublisher.constraintCalls.get(track) ?? 0,
      senderUpdates: w.voiceTestPublisher.senderUpdates.get(sender) ?? 0,
    };
  });
}

export interface PublisherLayer {
  readonly rid: 'q' | 'h' | 'f' | 'other';
  readonly active: boolean | null;
  readonly width: number;
  readonly height: number;
  readonly framesPerSecond: number;
  readonly framesEncoded: number;
  readonly keyFramesEncoded: number;
  readonly qualityLimitationReason: string;
  readonly qualityLimitationResolutionChanges: number;
}

// The sharer's screen sender, one entry per layer label, for failure
// artifacts only: it shows which layer a watcher's stall followed (#2752).
// Nothing here is asserted on, and a missing sender is an empty list.
export async function publisherLayers(page: Page): Promise<PublisherLayer[]> {
  return page.evaluate(async () => {
    const senders = ((window as WatcherWindow).voiceTestConnections ?? [])
      .filter((pc) => pc.connectionState === 'connected')
      .flatMap((pc) => pc.getSenders())
      .filter((s) => s.track?.kind === 'video' && s.track.readyState === 'live');
    const sender = senders[0];
    if (senders.length !== 1 || sender === undefined) return [];
    const encodings = sender.getParameters().encodings;
    const layers: PublisherLayer[] = [];
    type Outbound = RTCOutboundRtpStreamStats & { qualityLimitationReason?: string; qualityLimitationResolutionChanges?: number };
    for (const r of (await sender.getStats()).values() as Iterable<Outbound>) {
      if (r.type !== 'outbound-rtp' || r.kind !== 'video') continue;
      const rid = r.rid ?? '';
      const layer = rid === 'q' || rid === 'h' || rid === 'f' ? rid : 'other';
      if (layers.some((entry) => entry.rid === layer)) continue;
      layers.push({
        rid: layer,
        active: encodings.find((e) => (e.rid ?? '') === rid)?.active ?? null,
        width: r.frameWidth ?? 0,
        height: r.frameHeight ?? 0,
        framesPerSecond: r.framesPerSecond ?? 0,
        framesEncoded: r.framesEncoded ?? 0,
        keyFramesEncoded: r.keyFramesEncoded ?? 0,
        qualityLimitationReason: r.qualityLimitationReason ?? '',
        qualityLimitationResolutionChanges: r.qualityLimitationResolutionChanges ?? 0,
      });
    }
    return layers.sort((a, b) => a.rid.localeCompare(b.rid));
  });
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
          id: r.id, trackId: track.id, framesDecoded: r.framesDecoded, framesDropped: r.framesDropped ?? 0,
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
export function screenProgress(first: ScreenSample, firstPixels: string) {
  const original = first.inbound;
  if (original === null || original.framesDecoded === 0) throw new Error('the watcher has no live inbound screen baseline');
  if (firstPixels === '') throw new Error('the decoded screen baseline has no moving fixture');
  let last = original;
  let progressAt = first.at;
  let pixels = firstPixels;
  let motionAt = first.at;
  return (sample: ScreenSample, nextPixels: string): void => {
    const incoming = sample.inbound;
    if (incoming === null) throw new Error('the watcher lost its inbound screen track');
    expect([incoming.trackId, incoming.id], 'the watcher keeps the same inbound screen track and RTP stream')
      .toEqual([original.trackId, original.id]);
    expect(incoming.framesDecoded, 'decoded frame counter stays monotonic').toBeGreaterThanOrEqual(last.framesDecoded);
    if (incoming.freezeCount > last.freezeCount) {
      expect(incoming.totalFreezesDuration - last.totalFreezesDuration, 'Chromium reported a decoder freeze').toBeLessThanOrEqual(2);
    }
    if (incoming.framesDecoded > last.framesDecoded) progressAt = sample.at;
    last = incoming;
    expect(sample.at - progressAt, 'time since the last advance of framesDecoded').toBeLessThanOrEqual(2_000);

    if (patternMoved(pixels, nextPixels)) {
      pixels = nextPixels;
      motionAt = sample.at;
    }
    expect(sample.at - motionAt, 'time since the last motion of the captured stripes').toBeLessThanOrEqual(3_000);
  };
}

export async function watchForProgress(
  page: Page, samples: ScreenSample[], until: (elapsed: number, sample: ScreenSample) => boolean, signal?: AbortSignal,
): Promise<void> {
  const first = await screenStats(page);
  samples.push(first);
  const check = screenProgress(first, await patternPixels(page));
  while (!signal?.aborted) {
    await delay(200);
    if (signal?.aborted) return;
    const sample = await screenStats(page);
    samples.push(sample);
    check(sample, await patternPixels(page));
    if (until(sample.at - first.at, sample)) return;
  }
}

// Looking for both colors and a change in their positions verifies that the
// decoded video actually contains the moving fixture on HEADLESS-1.
export function patternMoved(previous: string, next: string): boolean {
  if (previous === '' || next === '') return false;
  let changedCyan = 0;
  let changedMagenta = 0;
  for (let i = 0; i < previous.length; i++) {
    if (previous[i] === next[i]) continue;
    if (previous[i] === 'c') changedCyan++;
    if (previous[i] === 'm') changedMagenta++;
  }
  // A few threshold crossings at the edges of a static compressed stripe
  // aren't motion. Require both colors to vacate a meaningful number of pixels.
  return changedCyan >= 60 && changedMagenta >= 60;
}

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
