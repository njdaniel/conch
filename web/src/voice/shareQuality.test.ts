// The sharer's quality choice, its capture and encoding caps, and the live
// readout. jsdom storage, but no network, browser capture or LiveKit server.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { readShareQuality, writeShareQuality } from '../api';
import { defaultShareQuality, provisionalQuality, resolveAuto, settleQuality, type SettledQuality, type ShareQuality, type ShareSample } from './share';
import { askedText, captureOptions, nextShortfall, noShortfall, videoPublishOptions, senderLayers, shareEncodings, shareEstimateMbps, shareReadout, shareSample, shortfallHold, shortfallReason, type ShareStats, type ShortfallState } from './sdk';

afterEach(() => {
  window.localStorage.clear();
  vi.restoreAllMocks();
});

describe('the share quality kept in local preferences', () => {
  it('defaults to Source at 60 fps and reads back the last choice', () => {
    expect(readShareQuality()).toEqual(defaultShareQuality);
    // 1080p at 30 fps: Source at 60 fps was 20 Mbps up and more than most
    // computers could encode (issue #3127).
    expect(defaultShareQuality).toEqual({ resolution: '1080p', frameRate: 30 });
    const chosen: ShareQuality = { resolution: '720p', frameRate: 15 };
    writeShareQuality(chosen);
    expect(readShareQuality()).toEqual(chosen);
  });

  it.each(['not json', 'null', '{"resolution":"4k","frameRate":30}', '{"resolution":"720p","frameRate":24}', '{"resolution":"1080p"}'])('reads an invalid kept value as the default: %s', (kept) => {
    window.localStorage.setItem('conch.web.voice.share-quality.v1', kept);
    expect(readShareQuality()).toEqual(defaultShareQuality);
  });

  it('tolerates refused storage', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('storage is off'); });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('storage is off'); });
    expect(readShareQuality()).toEqual(defaultShareQuality);
    expect(() => { writeShareQuality({ resolution: 'source', frameRate: 60 }); }).not.toThrow();
  });
});

describe('the chosen capture and encodings', () => {
  it.each([
    { quality: { resolution: '480p', frameRate: 15 }, width: 854, height: 480, hint: 'detail' },
    { quality: { resolution: '720p', frameRate: 15 }, width: 1280, height: 720, hint: 'detail' },
    { quality: { resolution: '1440p', frameRate: 30 }, width: 2560, height: 1440, hint: 'motion' },
    { quality: { resolution: '1080p', frameRate: 30 }, width: 1920, height: 1080, hint: 'motion' },
    { quality: { resolution: 'source', frameRate: 60 }, width: 3840, height: 2160, hint: 'motion' },
  ] as const)('caps $quality.resolution at $quality.frameRate fps and uses $hint', ({ quality, width, height, hint }) => {
    expect(captureOptions(quality)).toMatchObject({ resolution: { width, height, frameRate: quality.frameRate }, contentHint: hint });
  });

  // The preview layer (issue #2556) is the lowest of every share at least
  // 480 px on its longer side, 320x180 at 5 fps; the 720p layer is above it
  // where the top is larger; LiveKit sends no more than two below the top.
  const preview = { width: 320, height: 180, maxBitrate: 100_000, maxFramerate: 5 };
  const bottom = { width: 1280, height: 720, maxBitrate: 2_000_000, maxFramerate: 30 };
  it.each([
    { quality: { resolution: '480p', frameRate: 15 }, top: { width: 853, height: 480, maxBitrate: 2_000_000, maxFramerate: 15 }, lower: [{ ...preview, width: 319 }] },
    { quality: { resolution: '720p', frameRate: 15 }, top: { width: 1280, height: 720, maxBitrate: 6_000_000, maxFramerate: 15 }, lower: [preview] },
    { quality: { resolution: '1080p', frameRate: 30 }, top: { width: 1920, height: 1080, maxBitrate: 6_000_000, maxFramerate: 30 }, lower: [preview, bottom] },
    { quality: { resolution: '1440p', frameRate: 60 }, top: { width: 2560, height: 1440, maxBitrate: 10_000_000, maxFramerate: 60 }, lower: [preview, bottom] },
    { quality: { resolution: 'source', frameRate: 60 }, top: { width: 3840, height: 2160, maxBitrate: 18_000_000, maxFramerate: 60 }, lower: [preview, bottom] },
  ] as const)('sets the top and bottom layers for $quality.resolution at $quality.frameRate fps', ({ quality, top, lower }) => {
    expect(shareEncodings({ width: 3840, height: 2160, frameRate: 60 }, quality)).toEqual({ top, lower });
  });

  it('fits a 4:3 capture into the 480p cap and keeps the 480p bitrate', () => {
    expect(shareEncodings({ width: 1600, height: 1200 }, { resolution: '480p', frameRate: 30 })).toEqual({
      top: { width: 640, height: 480, maxBitrate: 2_000_000, maxFramerate: 30 },
      lower: [{ ...preview, width: 240 }],
    });
  });

  it('does not upscale a smaller capture and never sends a lower layer faster than the top', () => {
    expect(shareEncodings({ width: 1000, height: 700, frameRate: 15 }, { resolution: '1080p', frameRate: 60 })).toEqual({
      top: { width: 1000, height: 700, maxBitrate: 6_000_000, maxFramerate: 60 },
      lower: [{ ...preview, width: 257 }],
    });
    expect(shareEncodings({ width: 3840, height: 2160, frameRate: 60 }, { resolution: 'source', frameRate: 15 }).lower).toEqual([
      preview,
      { ...bottom, maxFramerate: 15 },
    ]);
  });

  it('sends no lower layer, the preview layer included, below 480 px, where the SDK sends none', () => {
    expect(shareEncodings({ width: 470, height: 300, frameRate: 30 }, { resolution: '1080p', frameRate: 30 }).lower).toEqual([]);
  });

  // Issue #2556: a share published with lower layers keeps them, in place,
  // whatever its capture becomes: the bottom is the preview layer, fitted to
  // the top and never above it, and a middle one 720p's.
  it('keeps a published share in its layers once its capture is smaller', () => {
    const { top } = shareEncodings({ width: 400, height: 300, frameRate: 30 }, { resolution: '1080p', frameRate: 30 });
    expect(senderLayers(top, 1)).toEqual([top]);
    expect(senderLayers(top, 2)).toEqual([{ width: 240, height: 180, maxBitrate: 100_000, maxFramerate: 5 }, top]);
    expect(senderLayers(top, 3)).toEqual([{ width: 240, height: 180, maxBitrate: 100_000, maxFramerate: 5 }, { width: 400, height: 300, maxBitrate: 2_000_000, maxFramerate: 30 }, top]);
    // A tiny capture: the preview is never larger than the top, nor faster.
    const tiny = { width: 160, height: 90, maxBitrate: 50_000, maxFramerate: 2 };
    expect(senderLayers(tiny, 2)).toEqual([{ width: 160, height: 90, maxBitrate: 50_000, maxFramerate: 2 }, tiny]);
  });
});

// Auto (issue #1659, Q10 on #1614): up to 1920 px across is Source, larger is
// 1080p, always 30 fps.
describe('Auto share quality', () => {
  it.each([
    { what: '1920x1080', width: 1920, height: 1080, want: 'source' },
    { what: 'just under 1920 across', width: 1919, height: 1080, want: 'source' },
    { what: '1920x1200', width: 1920, height: 1200, want: 'source' },
    { what: 'just over 1920 across', width: 1921, height: 1081, want: '1080p' },
    { what: '2560x1440', width: 2560, height: 1440, want: '1080p' },
    { what: '3840x2160', width: 3840, height: 2160, want: '1080p' },
    { what: 'portrait 1080x1920', width: 1080, height: 1920, want: 'source' },
    { what: 'portrait 1440x2560', width: 1440, height: 2560, want: '1080p' },
    { what: 'a small window', width: 800, height: 600, want: 'source' },
    { what: 'no settings', width: undefined, height: undefined, want: '1080p' },
    { what: 'only a width', width: 1280, height: undefined, want: '1080p' },
    { what: 'a zero size', width: 0, height: 0, want: '1080p' },
    { what: 'a size that is not a number', width: Number.NaN, height: 1080, want: '1080p' },
  ])('resolves $what to $want', ({ width, height, want }) => {
    expect(resolveAuto({ width, height })).toBe(want);
    expect(settleQuality({ resolution: 'auto', frameRate: 30 }, { width, height })).toEqual({ resolution: want, frameRate: 30 });
  });

  it('is 30 fps whatever rate was left on the choice, and leaves other choices as they are', () => {
    expect(settleQuality({ resolution: 'auto', frameRate: 60 }, { width: 1920, height: 1080 })).toEqual({ resolution: 'source', frameRate: 30 });
    expect(settleQuality({ resolution: '720p', frameRate: 15 }, { width: 3840, height: 2160 })).toEqual({ resolution: '720p', frameRate: 15 });
  });

  it('declares 1080p30 before a capture is known, and a concrete choice as itself', () => {
    expect(provisionalQuality({ resolution: 'auto', frameRate: 30 })).toEqual({ resolution: '1080p', frameRate: 30 });
    expect(provisionalQuality({ resolution: 'source', frameRate: 60 })).toEqual({ resolution: 'source', frameRate: 60 });
  });

  it('asks the picker for the most, at 30 fps with the motion hint, and encodes by the capture', () => {
    expect(captureOptions({ resolution: 'auto', frameRate: 30 })).toMatchObject({ resolution: { width: 3840, height: 2160, frameRate: 30 }, contentHint: 'motion' });
    const auto: ShareQuality = { resolution: 'auto', frameRate: 30 };
    expect(shareEncodings({ width: 1920, height: 1080, frameRate: 60 }, auto)).toEqual(shareEncodings({ width: 1920, height: 1080, frameRate: 60 }, { resolution: 'source', frameRate: 30 }));
    expect(shareEncodings({ width: 2560, height: 1440, frameRate: 60 }, auto)).toEqual(shareEncodings({ width: 2560, height: 1440, frameRate: 60 }, { resolution: '1080p', frameRate: 30 }));
  });
});

// The estimates shown beside each choice come from the encodings' bitrate rows.
describe('the estimate beside a choice', () => {
  it.each([
    { resolution: 'auto', frameRate: 30, mbps: 8 },
    { resolution: '480p', frameRate: 30, mbps: 2 },
    { resolution: '720p', frameRate: 30, mbps: 6 },
    { resolution: '1080p', frameRate: 30, mbps: 8 },
    { resolution: '1080p', frameRate: 60, mbps: 8 },
    { resolution: '1440p', frameRate: 60, mbps: 12 },
    { resolution: 'source', frameRate: 30, mbps: 20 },
    { resolution: 'source', frameRate: 60, mbps: 20 },
  ] as const)('$resolution at $frameRate fps is about $mbps Mbps', ({ resolution, frameRate, mbps }) => {
    expect(shareEstimateMbps({ resolution, frameRate })).toBe(mbps);
  });
});

describe('the stats readout', () => {
  const received = (overrides: Partial<ShareStats> = {}): ShareStats => ({
    type: 'inbound-rtp',
    kind: 'video',
    frameWidth: 1920,
    frameHeight: 1080,
    framesPerSecond: 30,
    bytesReceived: 1_000_000,
    timestamp: 1000,
    ...overrides,
  });

  it('reads resolution and fps at once, then bitrate from bytes over time', () => {
    const first = shareSample([received()], 'received');
    expect(first).toEqual({ width: 1920, height: 1080, fps: 30, bytes: 1_000_000, timestamp: 1000 });
    expect(shareReadout(first)).toBe('1920×1080 · 30 fps');
    const next = shareSample([received({ bytesReceived: 1_475_000, timestamp: 2000 })], 'received');
    expect(shareReadout(next, first)).toBe('1920×1080 · 30 fps · 3.8 Mbps');
  });

  it('shows zero fps and a zero bitrate, rather than treating zero as missing', () => {
    const first = shareSample([received({ framesPerSecond: 0 })], 'received');
    const next = shareSample([received({ framesPerSecond: 0, timestamp: 2000 })], 'received');
    expect(shareReadout(next, first)).toBe('1920×1080 · 0 fps · 0.0 Mbps');
  });

  it.each([
    { what: 'no video', stats: [] },
    { what: 'audio only', stats: [received({ kind: 'audio' })] },
    { what: 'no width', stats: [received({ frameWidth: undefined })] },
    { what: 'zero height', stats: [received({ frameHeight: 0 })] },
    { what: 'no fps', stats: [received({ framesPerSecond: undefined })] },
  ])('shows nothing for $what', ({ stats }) => {
    expect(shareSample(stats, 'received')).toBeNull();
  });

  it('omits bitrate without a usable earlier sample, and ignores audio and other RTP directions', () => {
    const stats = [received({ bytesReceived: undefined }), received({ type: 'outbound-rtp', bytesSent: 9_000_000 }), received({ kind: 'audio' })];
    const sample = shareSample(stats, 'received');
    expect(sample).toEqual({ width: 1920, height: 1080, fps: 30, timestamp: 1000 });
    expect(shareReadout(sample, { width: 1920, height: 1080, fps: 30, bytes: 0, timestamp: 0 })).toBe('1920×1080 · 30 fps');
  });

  it('keeps the stream and publication, and takes bitrate only within one of each', () => {
    const a = shareSample([received({ id: 'RTCInboundRTPVideoStream_1', ssrc: 11 })], 'received', 'TR_a');
    expect(a).toMatchObject({ stream: 'RTCInboundRTPVideoStream_1/11', publication: 'TR_a' });
    const same = shareSample([received({ id: 'RTCInboundRTPVideoStream_1', ssrc: 11, bytesReceived: 1_475_000, timestamp: 2000 })], 'received', 'TR_a');
    expect(shareReadout(same, a)).toBe('1920×1080 · 30 fps · 3.8 Mbps');
    const replaced = shareSample([received({ id: 'RTCInboundRTPVideoStream_2', ssrc: 22, bytesReceived: 1_475_000, timestamp: 2000 })], 'received', 'TR_a');
    expect(shareReadout(replaced, a)).toBe('1920×1080 · 30 fps');
    const renewed = shareSample([received({ id: 'RTCInboundRTPVideoStream_1', ssrc: 11, bytesReceived: 1_475_000, timestamp: 2000 })], 'received', 'TR_b');
    expect(shareReadout(renewed, a)).toBe('1920×1080 · 30 fps');
  });

  it('follows the largest sent layer, so a switch of layer resets the bitrate', () => {
    const layer = (ssrc: number, frameWidth: number, frameHeight: number, bytesSent: number, timestamp: number): ShareStats => ({ type: 'outbound-rtp', kind: 'video', id: `out${String(ssrc)}`, ssrc, frameWidth, frameHeight, framesPerSecond: 30, bytesSent, timestamp });
    const both = (bigBytes: number, timestamp: number, bigActive = true): ShareStats[] => [layer(1, 1280, 720, 500_000, timestamp), ...(bigActive ? [layer(2, 1920, 1080, bigBytes, timestamp)] : [])];
    const first = shareSample(both(1_000_000, 1000), 'sent');
    expect(first).toMatchObject({ width: 1920, height: 1080, stream: 'out2/2' });
    const dropped = shareSample(both(0, 2000, false), 'sent');
    expect(dropped).toMatchObject({ width: 1280, height: 720, stream: 'out1/1' });
    expect(shareReadout(dropped, first)).toBe('1280×720 · 30 fps');
  });

  it('omits bitrate when the counter goes back or time does not advance, and shows a zero reading', () => {
    const first = shareSample([received({ id: 's', ssrc: 1, bytesReceived: 5_000_000 })], 'received');
    const reset = shareSample([received({ id: 's', ssrc: 1, bytesReceived: 100, timestamp: 2000 })], 'received');
    expect(shareReadout(reset, first)).toBe('1920×1080 · 30 fps');
    const still = shareSample([received({ id: 's', ssrc: 1, bytesReceived: 5_000_000, timestamp: 1000 })], 'received');
    expect(shareReadout(still, first)).toBe('1920×1080 · 30 fps');
    const zero = shareSample([received({ id: 's', ssrc: 1, bytesReceived: 5_000_000, timestamp: 2000 })], 'received');
    expect(shareReadout(zero, first)).toBe('1920×1080 · 30 fps · 0.0 Mbps');
  });

  it('shows no readout for a missing sample and no bitrate against a missing previous one', () => {
    expect(shareReadout(null, shareSample([received()], 'received'))).toBeNull();
    expect(shareReadout(shareSample([received()], 'received'), null)).toBe('1920×1080 · 30 fps');
  });
});

describe('the sent readout: reasons, loss and the capture', () => {
  const sent = (overrides: Partial<ShareStats> = {}): ShareStats => ({
    type: 'outbound-rtp',
    kind: 'video',
    id: 'OT1',
    ssrc: 7,
    frameWidth: 1920,
    frameHeight: 1080,
    framesPerSecond: 30,
    bytesSent: 1_000_000,
    timestamp: 1000,
    ...overrides,
  });
  const remote = (overrides: Partial<ShareStats> = {}): ShareStats => ({ type: 'remote-inbound-rtp', kind: 'video', localId: 'OT1', ssrc: 7, fractionLost: 0.004, ...overrides });

  it.each([
    { reason: 'none', want: 'none' },
    { reason: 'cpu', want: 'cpu' },
    { reason: 'bandwidth', want: 'bandwidth' },
    { reason: 'other', want: 'other' },
  ])('keeps the encoder reason $reason', ({ reason, want }) => {
    expect(shareSample([sent({ qualityLimitationReason: reason })], 'sent')?.limitation).toBe(want);
  });

  it('ignores the last CPU reason when the encoder layer is inactive', () => {
    expect(shareSample([sent({ active: false, qualityLimitationReason: 'cpu' })], 'sent')).not.toHaveProperty('limitation');
  });

  it('leaves an absent or unknown reason out rather than guessing', () => {
    expect(shareSample([sent()], 'sent')).not.toHaveProperty('limitation');
    expect(shareSample([sent({ qualityLimitationReason: 'sunspots' })], 'sent')).not.toHaveProperty('limitation');
  });

  it('reads the sender loss from the remote report of the same stream, and says nothing without one', () => {
    const first = shareSample([sent(), remote()], 'sent');
    expect(first?.lost).toBe(0.004);
    expect(shareReadout(first)).toBe('1920×1080 · 30 fps · 0.4% lost');
    const next = shareSample([sent({ bytesSent: 1_725_000, timestamp: 2000 }), remote({ fractionLost: 0 })], 'sent');
    expect(shareReadout(next, first)).toBe('1920×1080 · 30 fps · 5.8 Mbps · 0.0% lost');
    expect(shareReadout(shareSample([sent()], 'sent'))).toBe('1920×1080 · 30 fps');
    // Another stream's report, an audio report and a nonsense fraction are not this one's.
    expect(shareSample([sent(), remote({ localId: 'OT2', ssrc: 8 }), remote({ kind: 'audio' }), remote({ fractionLost: 7 })], 'sent')).not.toHaveProperty('lost');
  });

  it('reads the viewer loss over the interval between two samples of one stream', () => {
    const inbound = (overrides: Partial<ShareStats> = {}): ShareStats => ({ type: 'inbound-rtp', kind: 'video', id: 'IT1', ssrc: 3, frameWidth: 1280, frameHeight: 720, framesPerSecond: 15, packetsReceived: 1000, packetsLost: 100, ...overrides });
    const first = shareSample([inbound()], 'received');
    // The first sample has no interval, whatever the lifetime counters hold.
    expect(shareReadout(first)).toBe('1280×720 · 15 fps');
    const next = shareSample([inbound({ packetsReceived: 1995, packetsLost: 105 })], 'received');
    expect(shareReadout(next, first)).toBe('1280×720 · 15 fps · 0.5% lost');
    const clean = shareSample([inbound({ packetsReceived: 2995, packetsLost: 105 })], 'received');
    expect(shareReadout(clean, next)).toBe('1280×720 · 15 fps · 0.0% lost');
    // Another stream, counters gone back, no packets in the interval, or counters absent: nothing.
    expect(shareReadout(shareSample([inbound({ id: 'IT2', packetsReceived: 2000 })], 'received'), first)).toBe('1280×720 · 15 fps');
    expect(shareReadout(shareSample([inbound({ packetsReceived: 10 })], 'received'), first)).toBe('1280×720 · 15 fps');
    expect(shareReadout(shareSample([inbound()], 'received'), first)).toBe('1280×720 · 15 fps');
    expect(shareReadout(shareSample([inbound({ packetsReceived: undefined })], 'received'), first)).toBe('1280×720 · 15 fps');
    // A viewer has no encoder reason, whatever the stat holds.
    expect(shareSample([inbound({ qualityLimitationReason: 'cpu' })], 'received')).not.toHaveProperty('limitation');
  });

  it('marks a sent sample whose simulcast layer is not being sent', () => {
    const layer = (overrides: Partial<ShareStats>): ShareStats => ({ type: 'outbound-rtp', kind: 'video', frameWidth: 1280, frameHeight: 720, framesPerSecond: 15, ...overrides });
    expect(shareSample([layer({ id: 'a' }), layer({ id: 'b', frameWidth: 1920, frameHeight: 1080, active: false })], 'sent')?.paused).toBe(true);
    expect(shareSample([layer({ id: 'a', active: true })], 'sent')).not.toHaveProperty('paused');
    expect(shareSample([layer({ id: 'a' })], 'sent')).not.toHaveProperty('paused');
  });

  it('counts a pause only when the layer off is above the one sent', () => {
    const layer = (overrides: Partial<ShareStats>): ShareStats => ({ type: 'outbound-rtp', kind: 'video', frameWidth: 1920, frameHeight: 1080, framesPerSecond: 31, ...overrides });
    const small = (overrides: Partial<ShareStats>): ShareStats => layer({ frameWidth: 1280, frameHeight: 720, framesPerSecond: 15, ...overrides });
    // The 720p layer nobody takes is off, the top is sent: not paused.
    const lower = shareSample([layer({ id: 'f', rid: 'f' }), small({ id: 'h', rid: 'h', active: false })], 'sent');
    expect(lower).toMatchObject({ width: 1920, height: 1080 });
    expect(lower).not.toHaveProperty('paused');
    expect(lower).not.toHaveProperty('layerOff');
    // Ranked by rid when there are no sizes on the off layer.
    expect(shareSample([layer({ id: 'f', rid: 'f' }), { type: 'outbound-rtp', kind: 'video', id: 'q', rid: 'q', active: false }], 'sent')).not.toHaveProperty('paused');
    expect(shareSample([small({ id: 'h', rid: 'h' }), { type: 'outbound-rtp', kind: 'video', id: 'f', rid: 'f', active: false }], 'sent')?.paused).toBe(true);
    // The top off with a stale size: the sent layer is the largest that is sending.
    const stale = shareSample([layer({ id: 'f', rid: 'f', active: false }), small({ id: 'h', rid: 'h' })], 'sent');
    expect(stale).toMatchObject({ width: 1280, height: 720, paused: true });
    // Nothing to rank by: noted, not called a pause.
    const unknown = shareSample([layer({ id: 'x' }), { type: 'outbound-rtp', kind: 'video', id: 'y', active: false }], 'sent');
    expect(unknown).toMatchObject({ layerOff: true });
    expect(unknown).not.toHaveProperty('paused');
  });

  it('keeps only the capture settings the browser gave', () => {
    expect(shareSample([sent()], 'sent', 'TR', { width: 1280, height: 720, fps: 30 })?.captured).toEqual({ width: 1280, height: 720, fps: 30 });
    expect(shareSample([sent()], 'sent', 'TR', { width: 0, height: undefined, fps: undefined })).not.toHaveProperty('captured');
    expect(shareSample([{ ...sent(), type: 'inbound-rtp' }], 'received', 'TR', { width: 1280, height: 720 })).not.toHaveProperty('captured');
  });

  it('says what was asked, labelled as asked', () => {
    expect(askedText({ resolution: '1080p', frameRate: 60 })).toBe('Asked 1080p · 60 fps');
    expect(askedText({ resolution: '720p', frameRate: 15 })).toBe('Asked 720p · 15 fps');
    expect(askedText({ resolution: 'source', frameRate: 30 })).toBe('Asked source size · 30 fps');
  });
});

describe('the shortfall reason', () => {
  const ask: SettledQuality = { resolution: '1080p', frameRate: 60 };
  const sample = (overrides: Partial<ShareSample> = {}): ShareSample => ({ width: 1920, height: 1080, fps: 60, ...overrides });

  it.each([
    { what: 'on target', s: sample(), q: ask, want: null },
    { what: 'a little under the rate is on target', s: sample({ fps: 49 }), q: ask, want: null },
    { what: 'slow, the encoder says CPU', s: sample({ fps: 31, limitation: 'cpu' }), q: ask, want: 'Limited by CPU' },
    { what: 'slow, the encoder says bandwidth', s: sample({ fps: 31, limitation: 'bandwidth' }), q: ask, want: 'Limited by bandwidth' },
    { what: 'slow, the encoder says other', s: sample({ fps: 31, limitation: 'other' }), q: ask, want: "Your browser doesn't say why" },
    { what: 'slow, no limitation reported (Firefox): no reason', s: sample({ fps: 31 }), q: ask, want: null },
    { what: 'no limitation reported, a smaller sent picture with a full-size capture (Firefox top layer shrunk)', s: sample({ width: 1280, height: 720, fps: 15, captured: { width: 1920, height: 1080 } }), q: ask, want: null },
    { what: 'no limitation reported, a capture smaller than asked', s: sample({ width: 1280, height: 720, captured: { width: 1280, height: 720 } }), q: ask, want: "What you're sharing is smaller than 1080p" },
    { what: 'none and slow stays no reason', s: sample({ fps: 15, limitation: 'none' }), q: ask, want: null },
    { what: 'slow but the encoder says none (a still screen)', s: sample({ fps: 2, limitation: 'none' }), q: ask, want: null },
    { what: 'scaled down by bandwidth', s: sample({ width: 1280, height: 720, limitation: 'bandwidth', captured: { width: 1920, height: 1080 } }), q: ask, want: 'Limited by bandwidth' },
    { what: 'a capture smaller than asked', s: sample({ width: 1280, height: 720, captured: { width: 1280, height: 720 } }), q: ask, want: "What you're sharing is smaller than 1080p" },
    { what: 'a capture smaller than asked beats a reason', s: sample({ width: 1280, height: 720, limitation: 'cpu', captured: { width: 1280, height: 720 } }), q: ask, want: "What you're sharing is smaller than 1080p" },
    { what: 'a smaller picture with no capture settings is not blamed on the window', s: sample({ width: 1280, height: 720, limitation: 'cpu' }), q: ask, want: 'Limited by CPU' },
    { what: 'a taller capture fitted to the box is on target', s: sample({ width: 1728, height: 1080, captured: { width: 1920, height: 1200 } }), q: ask, want: null },
    { what: 'the top layer paused (nobody takes it): not a shortfall', s: sample({ width: 1280, height: 720, fps: 15, limitation: 'none', paused: true, captured: { width: 1920, height: 1080 } }), q: ask, want: null },
    { what: 'the top layer paused, whatever the limitation says', s: sample({ width: 1280, height: 720, fps: 15, limitation: 'cpu', paused: true, captured: { width: 1920, height: 1080 } }), q: ask, want: null },
    { what: 'the top layer paused and no reason in the stats', s: sample({ width: 1280, height: 720, fps: 15, paused: true }), q: ask, want: null },
    { what: 'a whole layer short with limitation none and a big capture (paused, unflagged)', s: sample({ width: 1280, height: 720, fps: 15, limitation: 'none', captured: { width: 1920, height: 1080 } }), q: ask, want: null },
    { what: 'a smaller capture still shows while the top layer is paused', s: sample({ width: 1280, height: 720, limitation: 'none', paused: true, captured: { width: 1280, height: 720 } }), q: ask, want: "What you're sharing is smaller than 1080p" },
    { what: 'a lower layer off (nobody takes it), the top slow on CPU', s: sample({ fps: 31, limitation: 'cpu', layerOff: true, captured: { width: 1920, height: 1080 } }), q: ask, want: 'Limited by CPU' },
    { what: 'a lower layer off, the top slow on bandwidth', s: sample({ fps: 31, limitation: 'bandwidth', layerOff: true, captured: { width: 1920, height: 1080 } }), q: ask, want: 'Limited by bandwidth' },
    { what: 'a layer off of unknown rank, the picture smaller than the capture fitted', s: sample({ width: 1280, height: 720, fps: 15, limitation: 'cpu', layerOff: true, captured: { width: 1920, height: 1080 } }), q: ask, want: null },
    { what: '720p asked and delivered', s: sample({ width: 1280, height: 720 }), q: { resolution: '720p', frameRate: 60 }, want: null },
    { what: 'a small window at 720p', s: sample({ width: 800, height: 600, captured: { width: 800, height: 600 } }), q: { resolution: '720p', frameRate: 60 }, want: "What you're sharing is smaller than 720p" },
    { what: 'source asks no size', s: sample({ width: 800, height: 600 }), q: { resolution: 'source', frameRate: 60 }, want: null },
  ] satisfies { what: string; s: ShareSample; q: SettledQuality; want: string | null }[])('$what', ({ s, q, want }) => {
    expect(shortfallReason(s, q)).toBe(want);
  });

  const slow = sample({ fps: 31, limitation: 'cpu' });
  const step = (state: ShortfallState, s: ShareSample | null, now: number) => nextShortfall(state, s, ask, now);

  it('shows the reason only after the shortfall has held, and clears it only after recovery has held', () => {
    let state = noShortfall;
    state = step(state, slow, 0);
    expect(state.reason).toBeNull();
    state = step(state, slow, shortfallHold - 1);
    expect(state.reason).toBeNull();
    state = step(state, slow, shortfallHold);
    expect(state.reason).toBe('Limited by CPU');
    // Back on target: the reason stays until the hold has passed.
    state = step(state, sample(), 6000);
    expect(state.reason).toBe('Limited by CPU');
    state = step(state, sample(), 6000 + shortfallHold - 1);
    expect(state.reason).toBe('Limited by CPU');
    state = step(state, sample(), 6000 + shortfallHold);
    expect(state.reason).toBeNull();
  });

  it('a blip shorter than the hold never shows, and a relapse restarts the hold', () => {
    let state = step(noShortfall, slow, 0);
    state = step(state, sample(), 3000);
    state = step(state, slow, 4000);
    state = step(state, slow, 4000 + shortfallHold - 1);
    expect(state.reason).toBeNull();
    state = step(state, slow, 4000 + shortfallHold);
    expect(state.reason).toBe('Limited by CPU');
    // A relapse while the reason shows keeps it, and cancels the clearing.
    state = step(state, sample(), 10_000);
    state = step(state, slow, 12_000);
    state = step(state, sample(), 14_000);
    expect(state.reason).toBe('Limited by CPU');
  });

  it('follows the latest reason while short, and starts over on no sample or another publication', () => {
    let state = step(noShortfall, { ...slow, publication: 'A' }, 0);
    state = step(state, { ...slow, publication: 'A' }, shortfallHold);
    expect(state.reason).toBe('Limited by CPU');
    state = step(state, { ...slow, publication: 'A', limitation: 'bandwidth' }, 6000);
    expect(state.reason).toBe('Limited by bandwidth');
    expect(step(state, { ...slow, publication: 'B' }, 7000).reason).toBeNull();
    expect(step(state, null, 7000)).toEqual(noShortfall);
  });
});

it.each([
  [15, 'balanced'],
  [30, 'maintain-framerate'],
  [60, 'maintain-framerate'],
] as const)('publishes %i fps with %s', (frameRate, preference) => {
  expect(videoPublishOptions({ width: 1920, height: 1080 }, { resolution: '1080p', frameRate }).degradationPreference).toBe(preference);
});
