// The agent mark in voice on a phone (issue #3245), against the conchd and
// pinned LiveKit of voice-world.ts. Agents cannot join voice yet, so the
// member list the viewer's page reads says one of the people is an agent, as
// the API would send it.
//
// What it shows, at 390×844 and 320×640: the marked chip holds its name and
// mark whole, with the same space above as below, alone, with the camera icon
// and with LIVE, and the chips of a row are one height; the mark's words stay
// clear of both edges of the screen, at the normal weight and size, wherever
// the mark is. Without Docker the test fails when CI is set and is skipped
// otherwise, as in 10-voice.
import type { Browser, BrowserContextOptions, Locator, Page } from '@playwright/test';
import { closeAll, expect, openChannel, phoneSizes, rememberPushToTalk, showView, signIn, test } from './fixtures';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';

const tip = 'This agent can hear and see this room, including screen shares';
const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

test.describe('the agent mark in voice on a phone', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the agent mark suite needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the agent mark suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    const { revision } = JSON.parse(read.text) as { revision: number };
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', {
      revision,
      changes: [
        { permission: 'use_camera', role: 'operator', granted: true },
        { permission: 'use_camera', role: 'member', granted: true },
      ],
    });
    expect(put.status, put.text).toBe(200);
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  async function person(browser: Browser, member: Member, options: BrowserContextOptions, agent?: number) {
    const context = await browser.newContext(options);
    await rememberPushToTalk(context);
    const page = await context.newPage();
    if (agent !== undefined) {
      await page.route(/\/v1\/channels\/[^/]+\/members(\?.*)?$/, async (route) => {
        const response = await route.fetch();
        const body = (await response.json()) as { members: { principal_id: number; kind?: string }[] };
        for (const m of body.members) if (m.principal_id === agent) m.kind = 'agent';
        await route.fulfill({ response, json: body });
      });
    }
    await signIn(page, vw, member.token, member.name);
    await openChannel(page, vw.channel);
    return { page, close: () => closeAll(context) };
  }

  // The marked chip, measured in one read so that nothing moves between.
  async function expectChip(page: Page, extras: readonly string[], what: string): Promise<void> {
    const chips = page.locator('.voice-roster > li:not([aria-hidden])');
    const chip = chips.filter({ has: page.locator('.agent-voice-mark') });
    await chip.scrollIntoViewIfNeeded();
    for (const extra of extras) await expect(chip.locator(extra), `${what}: ${extra}`).toBeVisible();
    const m = await chip.evaluate((li, parts) => {
      const outer = li.getBoundingClientRect();
      const top = outer.top + li.clientTop;
      const bottom = top + li.clientHeight;
      const rect = (selector: string) => (li.querySelector(selector) as Element).getBoundingClientRect();
      const name = rect('.who');
      const mark = rect('.agent-voice-mark .identity-mark');
      const inside = ['.who', '.agent-voice-mark .identity-mark', ...parts].filter((selector) => {
        const r = rect(selector);
        return r.top < top - 0.5 || r.bottom > bottom + 0.5 || r.left < outer.left - 0.5 || r.right > outer.right + 0.5;
      });
      // How tall the run of points is that a press on the mark takes.
      let reach = 0;
      for (let y = Math.floor(top); y < bottom; y++) {
        const at = document.elementFromPoint(mark.left + mark.width / 2, y + 0.5);
        if (at?.closest('.agent-voice-mark') !== null && at !== null) reach++;
      }
      return { above: name.top - top, below: bottom - mark.bottom, outside: inside, reach };
    }, [...extras]);
    const said = `${what}: ${JSON.stringify(m)}`;
    console.log(said);
    expect(m.outside, said).toEqual([]);
    expect(m.above, said).toBeGreaterThanOrEqual(1);
    expect(Math.abs(m.above - m.below), said).toBeLessThanOrEqual(1);
    expect(m.reach, said).toBeGreaterThanOrEqual(24);
    const heights = await chips.evaluateAll((all) => all.map((li) => li.getBoundingClientRect().height));
    expect(Math.max(...heights) - Math.min(...heights), `${what}: chip heights ${heights.join(', ')}`).toBeLessThanOrEqual(0.5);
  }

  async function expectWords(page: Page, mark: Locator, what: string): Promise<void> {
    await mark.tap();
    const words = page.getByText(tip).filter({ visible: true });
    await expect(words).toBeVisible();
    const m = await words.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const style = getComputedStyle(el);
      return { left: r.left, right: window.innerWidth - r.right, weight: style.fontWeight, size: style.fontSize };
    });
    const said = `${what}: ${JSON.stringify(m)}`;
    console.log(said);
    // --s3 is 12px.
    expect(m.left, said).toBeGreaterThanOrEqual(11.5);
    expect(m.right, said).toBeGreaterThanOrEqual(11.5);
    expect(m.weight, said).toBe('400');
    expect(m.size, said).toBe('15px');
    await page.keyboard.press('Escape');
    await expect(words).toBeHidden();
  }

  for (const [size, options] of phoneSizes.filter(([, { viewport }]) => viewport.width === 390 || viewport.width === 320)) {
    test(`at ${size} the marked chip is whole and the mark's words stay on screen`, async ({ browser }) => {
      const bot = await person(browser, vw.bob, {});
      const viewer = await person(browser, vw.alice, options, vw.bob.id);
      const page = viewer.page;
      const chipMark = page.locator('.voice-roster > li:not([aria-hidden]) .agent-voice-mark > button');
      try {
        await voice(bot.page).getByRole('button', { name: 'Join voice' }).click();
        await expect(voice(bot.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
        await showView(page, 'Voice');
        await voice(page).getByRole('button', { name: 'Join voice' }).click();
        await expect(voice(page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
        await expect(page.getByRole('heading', { name: '2 in voice' })).toBeVisible();
        await expectChip(page, [], `${size} chip`);
        await expectWords(page, chipMark, `${size} chip words`);

        await voice(bot.page).getByRole('button', { name: 'Camera', exact: true }).click();
        await page.getByRole('button', { name: /Show video/ }).click();
        await expect(page.getByLabel(`${vw.bob.name}'s camera`)).toBeVisible({ timeout: 30_000 });
        await expectChip(page, ['.tag-camera'], `${size} chip with camera`);
        await expectWords(page, page.locator('.call-tile .agent-voice-mark > button'), `${size} camera tile words`);

        await voice(bot.page).getByRole('button', { name: 'Share screen' }).click();
        await page.getByRole('button', { name: 'Watch stream' }).click();
        const shared = page.getByRole('region', { name: 'Shared screen' });
        await expect(shared).toBeVisible({ timeout: 30_000 });
        await expectChip(page, ['.tag-camera', '.live-badge'], `${size} chip with camera and LIVE`);
        await expectWords(page, shared.locator('.agent-voice-mark > button'), `${size} watched stream words`);
      } finally {
        await viewer.close();
        await bot.close();
      }
    });
  }
});
