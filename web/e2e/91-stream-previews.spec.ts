// Live stream previews (issue #2556, voice-multi-share.md §7.6), with fake
// devices and the pinned LiveKit of voice-world.ts: two people share, a third
// watches only. Before any Watch the third sees two stream tiles, each with a
// small moving preview at the preview layer and no sound; Watch stream puts
// one on the stage, and the other's preview goes on. The bitrate each preview
// costs is measured here, against the budget §7.6 writes down.
import type { Browser, Locator, Page } from '@playwright/test';
import { expect, test } from './fixtures';
import { enter, joinVoice, leave, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';

const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const tile = (page: Page, name: string): Locator => page.locator('.call-share').filter({ hasText: `${name} · LIVE` });

// The per-preview budget (§7.6): the preview layer's 100 kbps cap, with room
// for RTP and the keyframes a new subscription asks for.
const previewBudgetKbps = 150;

// shownFrames is how many frames one video element has shown, and its
// picture's size.
const shownFrames = (video: Locator) =>
  video.evaluate((el) => {
    const v = el as HTMLVideoElement;
    return { frames: v.getVideoPlaybackQuality().totalVideoFrames, width: v.videoWidth, height: v.videoHeight };
  });

// The preview layer's longer side, and how long a new preview may take to
// reach it. LiveKit may start a new subscription on a larger layer, though the
// page asked for the lowest before that, until the lowest layer's next
// keyframe (issue #3439: 1920 for up to 0.55 s). Longer than this is a fault.
const previewSide = 320;
const previewSettlesMs = 2_000;

const longerSide = async (video: Locator) => {
  const { width, height } = await shownFrames(video);
  return Math.max(width, height);
};

// keepSides notes the longer side of the picture, now and at every change of
// its size from here on: a preview that grows again, however briefly, shows.
const keepSides = (video: Locator) =>
  video.evaluateHandle((el) => {
    const v = el as HTMLVideoElement;
    const sides = [Math.max(v.videoWidth, v.videoHeight)];
    v.addEventListener('resize', () => sides.push(Math.max(v.videoWidth, v.videoHeight)));
    return sides;
  });

// expectMoving is a video element showing frames that keep coming.
async function expectMoving(video: Locator): Promise<void> {
  await expect.poll(async () => (await shownFrames(video)).width, { timeout: 30_000 }).toBeGreaterThan(0);
  const shown = (await shownFrames(video)).frames;
  await expect.poll(async () => (await shownFrames(video)).frames, { timeout: 15_000 }).toBeGreaterThan(shown);
}

// Received is what the page takes in, track by track (each inbound RTP
// stream under the id of the track it plays), and which of those tracks are
// whose: the voices the SDK plays from elements of its own under <body>, the
// previews' pictures, each in its tile's element.
interface Received {
  readonly voices: string[];
  readonly previews: string[];
  readonly tracks: { readonly id: string; readonly kind: string; readonly bytes: number; readonly width: number }[];
}
function received(page: Page): Promise<Received> {
  return page.evaluate(async () => {
    const ids = (els: Iterable<HTMLMediaElement>) => [...els].flatMap((el) => (el.srcObject instanceof MediaStream ? el.srcObject.getTracks().map((t) => t.id) : []));
    const tracks: { id: string; kind: string; bytes: number; width: number }[] = [];
    for (const pc of (window as unknown as { __pcs?: RTCPeerConnection[] }).__pcs ?? []) {
      if (pc.signalingState === 'closed') continue;
      (await pc.getStats()).forEach((r: { type: string; kind?: string; trackIdentifier?: string; bytesReceived?: number; frameWidth?: number }) => {
        if (r.type !== 'inbound-rtp' || r.trackIdentifier === undefined) return;
        tracks.push({ id: r.trackIdentifier, kind: r.kind ?? '?', bytes: r.bytesReceived ?? 0, width: r.frameWidth ?? 0 });
      });
    }
    return {
      voices: ids(document.querySelectorAll<HTMLAudioElement>('body > audio')),
      previews: ids(document.querySelectorAll<HTMLVideoElement>('video[aria-label^="Preview of "]')),
      tracks,
    };
  });
}

// expectVoicesAlone is the page receiving the two voices (alice's and bob's
// microphones, each played) and no other sound: no share's.
async function expectVoicesAlone(page: Page): Promise<string[]> {
  await expect.poll(async () => (await received(page)).voices.length, { timeout: 30_000, message: "alice's and bob's microphones are played" }).toBe(2);
  const now = await received(page);
  const others = now.tracks.filter((t) => t.kind === 'audio' && !now.voices.includes(t.id));
  expect(others, 'no sound received but the two voices: no share sound before Watch').toEqual([]);
  return now.voices;
}

// previewKbps is each preview's received bitrate over a few seconds, read
// from the RTP stream of the very track its tile plays.
async function previewKbps(page: Page, seconds = 5): Promise<{ readonly kbps: number; readonly width: number }[]> {
  const before = await received(page);
  await page.waitForTimeout(seconds * 1000);
  const after = await received(page);
  return before.previews.map((id) => {
    const was = before.tracks.find((t) => t.id === id);
    const now = after.tracks.find((t) => t.id === id);
    if (was === undefined || now === undefined) throw new Error(`no RTP stream for the preview track ${id}`);
    return { kbps: ((now.bytes - was.bytes) * 8) / 1000 / seconds, width: now.width };
  });
}

// expectSounding is a watched stream's sound arriving: its element playing,
// its clock moving, and the page receiving a sound that is neither voice.
async function expectSounding(page: Page, stream: Locator, voices: readonly string[]): Promise<void> {
  const audio = stream.locator('audio');
  await expect(audio).toHaveCount(1);
  await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => !a.paused && a.readyState >= 2 && a.srcObject instanceof MediaStream && a.srcObject.getAudioTracks().length > 0), { timeout: 20_000 }).toBe(true);
  const clock = await audio.evaluate((a: HTMLAudioElement) => a.currentTime);
  await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => a.currentTime), { timeout: 15_000, message: "the share sound's clock advances" }).toBeGreaterThan(clock);
  const share = async () => (await received(page)).tracks.filter((t) => t.kind === 'audio' && !voices.includes(t.id)).reduce((sum, t) => sum + t.bytes, 0);
  const bytes = await share();
  await expect.poll(share, { timeout: 15_000, message: 'share sound is received' }).toBeGreaterThan(bytes);
}

test.describe('live stream previews', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('stream previews need Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the stream preview suite needs it');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  const person = (browser: Browser, member: Member): Promise<Someone> => enter(browser, vw, member, { context: { viewport: { width: 1440, height: 900 } } });

  async function share(p: Someone): Promise<void> {
    await voice(p.page).getByRole('button', { name: 'Share screen' }).click();
    await expect(voice(p.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
  }

  test('P2556 two sharers show two live previews, without sound, and Watch stream switches the stage', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Someone[] = [];
    try {
      const a = await person(browser, vw.alice);
      const b = await person(browser, vw.bob);
      const c = await person(browser, vw.carol);
      people.push(a, b, c);
      await joinVoice(a, 'Join voice');
      await joinVoice(b, 'Join voice');
      await joinVoice(c, 'Watch only');
      // The two voices, and nothing else, before anyone shares.
      const voices = await expectVoicesAlone(c.page);
      await share(a);
      await share(b);

      // Two stream tiles, each a moving preview at the preview layer, with
      // Watch stream, and no sound anywhere in them.
      const kept: { readonly name: string; readonly sides: Awaited<ReturnType<typeof keepSides>> }[] = [];
      for (const name of ['alice', 'bob']) {
        await expect(tile(c.page, name).getByRole('button', { name: 'Watch stream' })).toBeVisible({ timeout: 30_000 });
        const preview = tile(c.page, name).getByLabel(`Preview of ${name}'s screen`);
        await expectMoving(preview);
        await expect.poll(() => longerSide(preview), { timeout: previewSettlesMs, message: `${name}'s preview is the preview layer` }).toBeLessThanOrEqual(previewSide);
        kept.push({ name, sides: await keepSides(preview) });
        await expect(preview).toHaveJSProperty('muted', true);
      }
      await expect(c.page.locator('.call-share audio')).toHaveCount(0);
      // Both shares carry sound: the page still receives the same two voices
      // and no other sound.
      expect(await expectVoicesAlone(c.page)).toEqual(voices);

      // Measured: each preview, on its own track, flowing and within its
      // budget, at the preview layer's size.
      const rates = await previewKbps(c.page);
      test.info().annotations.push({ type: 'preview kbps', description: rates.map((r) => r.kbps.toFixed(0)).join(', ') });
      expect(rates).toHaveLength(2);
      for (const { kbps, width } of rates) {
        expect(kbps, 'the preview is received').toBeGreaterThan(0);
        expect(kbps).toBeLessThanOrEqual(previewBudgetKbps);
        expect(width).toBeLessThanOrEqual(previewSide);
      }
      // And each stayed there from the moment it got there.
      for (const { name, sides } of kept) {
        expect(Math.max(...(await sides.jsonValue())), `${name}'s preview stays the preview layer`).toBeLessThanOrEqual(previewSide);
      }
      // Still no share sound after the measurement.
      expect(await expectVoicesAlone(c.page)).toEqual(voices);

      // Watch stream: bob is on the stage, his tile marked as watched, with
      // his sound; alice's preview goes on.
      await tile(c.page, 'bob').getByRole('button', { name: 'Watch stream' }).click();
      const call = c.page.getByRole('region', { name: 'Video call' });
      await expect(call).toContainText("Watching bob's screen");
      await expect(tile(c.page, 'bob')).toHaveClass(/main/);
      await expect(tile(c.page, 'bob')).toContainText('Watching');
      await expectSounding(c.page, tile(c.page, 'bob'), voices);
      await expectMoving(tile(c.page, 'bob').getByLabel("bob's screen", { exact: true }));
      await expect(tile(c.page, 'alice')).toHaveClass(/in-strip/);
      await expectMoving(tile(c.page, 'alice').getByLabel("Preview of alice's screen"));

      // Watch stream on alice switches the stage again.
      await tile(c.page, 'alice').getByRole('button', { name: 'Watch stream' }).click();
      await expect(call).toContainText("Watching alice's screen");
      await expect(tile(c.page, 'alice')).toHaveClass(/main/);
      await expect(tile(c.page, 'bob')).toHaveClass(/in-strip/);
    } finally {
      for (const p of people) await leave(p);
    }
  });
});
