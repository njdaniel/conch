// Issue #3123 (UI pass, 18 Dec 2026): the Jump to latest cue and the thread's
// reply box in a real browser, where the layout is real.
//
// - Opening the editor on the newest message makes the row taller. That is
//   not a newer message: no cue shows, and Save is in view.
// - In an open thread the cue never covers the rows the log is showing, and
//   the reply box has the composer's text tools.
import type { Locator, Page } from '@playwright/test';
import { makeChannel, memberOf, post, reply } from './api';
import { expect, messages, openChannel, signIn, test } from './fixtures';
import { principalId, type World } from './world';

const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
let next = 0;
const unique = (label: string) => `p3123${label}${stamp}${String(++next)}`;

const filler = 'The release checklist covers browser sign-in, channel history, pinned messages, screen sharing and voice recovery. ';

// A channel with enough long messages that its log scrolls, alice (the browser
// person) as its newest author.
async function seed(world: World, label: string): Promise<{ channel: string; alice: number; bob: string }> {
  const channel = unique(label);
  await makeChannel(world, channel);
  const alice = await principalId(world, world.tokens.browser);
  await memberOf(world, channel, alice, true);
  await memberOf(world, channel, await principalId(world, world.tokens.nick), true);
  for (let i = 0; i < 8; i++) await post(world, world.tokens.nick, channel, `${filler.repeat(2)}${String(i)}`);
  return { channel, alice, bob: world.tokens.nick };
}

const cue = (page: Page) => page.getByRole('button', { name: /^Jump to latest/ });

async function inside(inner: Locator, outer: Locator): Promise<boolean> {
  const a = await inner.boundingBox();
  const b = await outer.boundingBox();
  if (a === null || b === null) return false;
  return a.y >= b.y - 1 && a.y + a.height <= b.y + b.height + 1;
}

test('P3123 editing the newest message shows no Jump to latest and keeps Save in view', async ({ meet, world }) => {
  const { channel } = await seed(world, 'edit');
  const mine = await post(world, world.tokens.browser, channel, `${filler}${unique('mine')}`);
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, channel);
  const row = messages(page).locator(`[data-message-id="${String(mine.id)}"]`);
  await expect(row).toBeVisible();
  await row.hover();
  await row.getByRole('button', { name: /^More actions for / }).click();
  await page.getByRole('menu').getByRole('menuitem', { name: 'Edit' }).click();
  const box = row.getByRole('textbox', { name: /^Edit / });
  await expect(box).toBeFocused();
  // Let a late layout settle: the cue would show by now.
  await page.waitForTimeout(500);
  await expect(cue(page)).toHaveCount(0);
  const save = row.getByRole('button', { name: 'Save', exact: true });
  const cancel = row.getByRole('button', { name: 'Cancel', exact: true });
  expect(await inside(save, messages(page))).toBe(true);
  expect(await inside(cancel, messages(page))).toBe(true);
  // A longer text makes the box taller: still no cue, Save still in view.
  await box.fill(Array.from({ length: 6 }, (_, i) => `line ${String(i)}`).join('\n'));
  await page.waitForTimeout(300);
  await expect(cue(page)).toHaveCount(0);
  expect(await inside(save, messages(page))).toBe(true);
});

test('P3123 the thread cue never covers the log and the reply box has the composer tools', async ({ meet, world }) => {
  const { channel, bob } = await seed(world, 'thread');
  const root = await post(world, world.tokens.browser, channel, `${filler}${unique('root')}`);
  await reply(world, bob, channel, root.id, unique('reply'));
  const { page } = await meet({ viewport: { width: 1440, height: 620 } });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, channel);
  const row = messages(page).locator(`[data-message-id="${String(root.id)}"]`).first();
  await expect(row).toBeVisible();
  await row.getByRole('button', { name: '1 reply', exact: true }).click();
  const thread = page.getByRole('region', { name: /^Thread around / });
  await expect(thread).toBeVisible();
  await page.waitForTimeout(500);

  // The cue shows (the reply's own row is below the log's view) and takes its
  // own space under the log, clear of the row the log's edge cuts: a gap of
  // at least half a rem (8px), not the 4px that left the row touching it.
  const log = messages(page);
  const pill = cue(page);
  await expect(pill).toBeVisible();
  const l = await log.boundingBox();
  const p = await pill.boundingBox();
  expect(l).not.toBeNull();
  expect(p).not.toBeNull();
  if (l !== null && p !== null) {
    expect(p.y, 'the cue starts below the log').toBeGreaterThanOrEqual(l.y + l.height);
    expect(p.y - (l.y + l.height), 'space between the log and the cue').toBeGreaterThanOrEqual(8);
  }

  // The reply box offers formatting and emoji, as the channel composer does.
  const box = thread.getByRole('textbox', { name: /^Reply to / });
  await box.fill('hello');
  await box.selectText();
  await expect(thread.getByRole('toolbar', { name: 'Reply formatting' })).toBeVisible();
  await thread.getByRole('button', { name: 'Bold', exact: true }).click();
  await expect(box).toHaveValue('**hello**');
  await box.press('End');
  await thread.getByRole('button', { name: 'Add emoji to reply' }).click();
  const picker = page.getByRole('dialog', { name: /emoji/i });
  await expect(picker).toBeVisible();
  await picker.getByRole('searchbox').fill('thumbs up');
  await picker.getByRole('searchbox').press('Enter');
  await expect(box).toHaveValue(/hello.*👍/u);
});
