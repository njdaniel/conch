// Live stream previews (issue #2556, voice-multi-share.md §7.6), with fake
// devices and the pinned LiveKit of voice-world.ts: two people share, a third
// watches only. Before any Watch the third sees two stream tiles, each with a
// small moving preview at the preview layer and no sound; Watch stream puts
// one on the stage, and the other's preview goes on. The bitrate each preview
// costs is measured here, against the budget §7.6 writes down.
import type { Browser, Locator, Page } from '@playwright/test';
import { expect, test } from './fixtures';
import { enter, inbound, joinVoice, leave, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';

const voice = (page: Page) => page.getByRole('region', { name: 'Voice' });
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

// expectMoving is a video element showing frames that keep coming.
async function expectMoving(video: Locator): Promise<void> {
  await expect.poll(async () => (await shownFrames(video)).width, { timeout: 30_000 }).toBeGreaterThan(0);
  const shown = (await shownFrames(video)).frames;
  await expect.poll(async () => (await shownFrames(video)).frames, { timeout: 15_000 }).toBeGreaterThan(shown);
}

// previewKbps is the received bitrate of each small inbound picture (the
// previews: at most 320 px wide), over a few seconds.
async function previewKbps(page: Page, seconds = 5): Promise<number[]> {
  const read = async () => ((await inbound(page, { perTrack: true })).tracks ?? []).filter((t) => t.kind === 'video' && t.width > 0 && t.width <= 320);
  const before = new Map((await read()).map((t) => [t.id, t.bytes]));
  await page.waitForTimeout(seconds * 1000);
  return (await read()).filter((t) => before.has(t.id)).map((t) => ((t.bytes - (before.get(t.id) ?? 0)) * 8) / 1000 / seconds);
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
      await share(a);
      await share(b);

      // Two stream tiles, each a moving preview at the preview layer, with
      // Watch stream, and no sound anywhere in them.
      for (const name of ['alice', 'bob']) {
        await expect(tile(c.page, name).getByRole('button', { name: 'Watch stream' })).toBeVisible({ timeout: 30_000 });
        const preview = tile(c.page, name).getByLabel(`Preview of ${name}'s screen`);
        await expectMoving(preview);
        const { width, height } = await shownFrames(preview);
        expect(Math.max(width, height), `${name}'s preview is the preview layer`).toBeLessThanOrEqual(320);
        await expect(preview).toHaveJSProperty('muted', true);
      }
      await expect(c.page.locator('.call-share audio')).toHaveCount(0);
      // The page receives two sounds, alice's and bob's microphones, and no
      // share sound besides.
      const sounds = ((await inbound(c.page, { perTrack: true })).tracks ?? []).filter((t) => t.kind === 'audio');
      expect(sounds.length, 'no share sound before Watch').toBeLessThanOrEqual(2);

      // Measured: each preview within its budget.
      const rates = await previewKbps(c.page);
      test.info().annotations.push({ type: 'preview kbps', description: rates.map((r) => r.toFixed(0)).join(', ') });
      expect(rates).toHaveLength(2);
      for (const rate of rates) expect(rate).toBeLessThanOrEqual(previewBudgetKbps);

      // Watch stream: bob is on the stage, his tile marked as watched, with
      // his sound; alice's preview goes on.
      await tile(c.page, 'bob').getByRole('button', { name: 'Watch stream' }).click();
      const call = c.page.getByRole('region', { name: 'Video call' });
      await expect(call).toContainText("Watching bob's screen");
      await expect(tile(c.page, 'bob')).toHaveClass(/main/);
      await expect(tile(c.page, 'bob')).toContainText('Watching');
      await expect(tile(c.page, 'bob').locator('audio')).toHaveCount(1);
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
