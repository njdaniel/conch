// Issue #3809: a picture that loads late, a reaction or a longer edit makes a
// message taller after it was placed. A reader at the end of the channel must
// still be at the end afterwards, so that the next message is seen, and one
// who reads further up must keep their place.
//
// The pictures are real files on the server. The browser's request for their
// bytes is held until the test lets it go: by then the message is on screen.
import type { BrowserContextOptions, Locator, Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { attach, makeChannel, memberOf, post, readState, reply, type AttachmentSeed } from './api';
import { expect, messages, openChannel, phones, signIn, test } from './fixtures';
import { call, ok, type World } from './world';

const buffer = (globalThis as unknown as { Buffer: { from(value: Uint8Array): Uint8Array<ArrayBuffer> } }).Buffer;
const stamp = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
let next = 0;
const unique = (label: string) => `p3809${label}${stamp}${String(++next)}`;

const desktop: BrowserContextOptions = { viewport: { width: 1280, height: 800 } };
const phone: BrowserContextOptions = phones[0][1];

interface Room {
  readonly channel: string;
  readonly author: { readonly id: number; readonly token: string };
  readonly reader: { readonly name: string; readonly token: string };
}

async function person(world: World, secrets: string[], channel: string, label: string) {
  const name = unique(label);
  const made = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const issued = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(issued.token);
  await memberOf(world, channel, made.principal.id, true);
  return { id: made.principal.id, name, token: issued.token };
}

async function room(world: World, secrets: string[], lines = 30): Promise<Room> {
  const channel = unique('room');
  await makeChannel(world, channel);
  const author = await person(world, secrets, channel, 'author');
  const reader = await person(world, secrets, channel, 'reader');
  for (let i = 1; i <= lines; i++) await post(world, author.token, channel, `Earlier line ${String(i)}`);
  return { channel, author, reader };
}

async function picture(page: Page, name: string, width = 800, height = 600): Promise<AttachmentSeed> {
  const bytes = await page.evaluate(async ([w, h]) => {
    const canvas = document.createElement('canvas');
    canvas.width = w;
    canvas.height = h;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('no canvas for the picture');
    context.fillStyle = '#168953';
    context.fillRect(0, 0, w, h);
    const png = await new Promise<Blob | null>((resolve) => { canvas.toBlob(resolve, 'image/png'); });
    if (png === null) throw new Error('no picture');
    return Array.from(new Uint8Array(await png.arrayBuffer()));
  }, [width, height] as const);
  return { filename: name, mediaType: 'image/png', bytes: new Uint8Array(bytes) };
}

// holdPictures keeps every request for a file's bytes waiting until release,
// and lets those after it through.
async function holdPictures(page: Page): Promise<{ readonly waiting: () => number; readonly release: () => void }> {
  let waiting = 0;
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route(/\/v2\/files\/\d+$/, async (route) => {
    waiting++;
    await held;
    await route.continue();
  });
  return { waiting: () => waiting, release: () => { release(); } };
}

const gap = (log: Locator) => log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
const cue = (page: Page) => page.getByRole('button', { name: /^Jump to latest/ });
const loaded = (log: Locator) => log.locator('.attachment-thumbnail img').evaluateAll((all) =>
  all.filter((img) => img instanceof HTMLImageElement && img.complete && img.naturalHeight > 1).length);
const rowOf = (log: Locator, id: number) => log.locator(`:scope > .messages > [data-message-id="${String(id)}"]`);
const frames = (page: Page) => page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); }));

async function atEnd(page: Page, what: string): Promise<void> {
  await expect.poll(() => gap(messages(page)), what).toBeLessThanOrEqual(1);
  // Whatever follows a change of size has run by now.
  await frames(page);
  expect(await gap(messages(page)), what).toBeLessThanOrEqual(1);
  await expect(cue(page)).toHaveCount(0);
}

// The next message is on screen, and it alone moves the read mark to itself.
async function nextIsSeen(world: World, page: Page, at: Room, token: string, text = 'And the next message'): Promise<void> {
  const said = await post(world, at.author.token, at.channel, text);
  await expect(messages(page).getByText(said.body, { exact: true })).toBeInViewport({ ratio: 1 });
  await atEnd(page, 'at the end after the next message');
  await expect.poll(async () => {
    const mark = (await readState(world, token)).find((state) => state.channel_id === said.channel_id);
    return mark === undefined ? undefined : [mark.last_read_id, mark.unread];
  }).toEqual([said.id, 0]);
}

// One notch of the wheel up, over the middle of something.
async function turnOver(page: Page, over: Locator): Promise<void> {
  const box = await over.boundingBox();
  if (box === null) throw new Error('nothing to turn the wheel over');
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, -120);
}

test('P3888 Enter on Jump to latest keeps Tab in the channel', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const last = await post(world, at.author.token, at.channel, 'The newest message');
  const { page } = await meet({ ...desktop, hasTouch: true });
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'before scrolling up');
  const log = messages(page);
  const newest = rowOf(log, last.id);
  const jump = cue(page);
  await log.evaluate((el) => { el.scrollTop -= 450; });
  await expect(jump).toBeVisible();
  await jump.focus();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Shift+Tab');
  await expect(jump).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(jump).toHaveCount(0);
  expect.soft(await newest.evaluate((row) => row === document.activeElement ? 'newest row' : document.activeElement?.tagName), 'focus after Enter').toBe('newest row');
  expect.soft(await newest.evaluate((row) => row.matches(':focus-visible')), 'keyboard focus ring').toBe(true);
  await page.keyboard.press('Tab');
  expect.soft(await log.evaluate((el) => el.contains(document.activeElement)
    || document.activeElement === document.querySelector('.composer textarea') ? 'conversation' : document.activeElement?.className), 'focus after Tab').toBe('conversation');
  await atEnd(page, 'after jumping to the newest message');
  await nextIsSeen(world, page, at, at.reader.token);

  for (const press of ['click', 'tap'] as const) {
    if (press === 'tap') await page.setViewportSize({ width: 390, height: 844 });
    await log.evaluate((el) => { el.scrollTop -= 450; });
    await expect(jump).toBeVisible();
    await jump[press]();
    await expect(jump).toHaveCount(0);
    const latest = log.locator(':scope > .messages > li[data-message-id]').last();
    await expect(latest).toBeFocused();
    expect(await latest.evaluate((row) => row.matches(':focus-visible')), `focus ring after ${press}`).toBe(false);
    await atEnd(page, `after ${press}`);
  }
});

for (const [where, options, text] of [
  ['a desktop', desktop, null],
  ['a phone', phone, null],
  ['a phone at 200 % text', phone, '200%'],
  ['a desktop with reduced motion', { ...desktop, reducedMotion: 'reduce' }, null],
] as const) {
  test(`P3809 a reader at the end stays there as a picture loads, on ${where}`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const at = await room(world, secrets);
    const { page } = await meet(options);
    await signIn(page, world, at.reader.token, at.reader.name);
    if (text !== null) {
      await page.evaluate((size) => {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(`html:root { font-size: ${size}; }`);
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      }, text);
    }
    await openChannel(page, at.channel);
    await atEnd(page, 'at the end to begin with');
    const held = await holdPictures(page);
    const sent = await attach(world, at.author.token, at.channel, 'Look at this', [await picture(page, 'late.png', 300, 900)]);
    await expect(rowOf(messages(page), sent.id)).toBeInViewport();
    await expect.poll(held.waiting).toBe(1);
    await atEnd(page, 'at the end before the picture');
    const before = await messages(page).evaluate((el) => el.scrollHeight);
    held.release();
    await expect.poll(() => loaded(messages(page))).toBe(1);
    expect(await messages(page).evaluate((el) => el.scrollHeight), 'the picture made the message taller').toBeGreaterThan(before + 40);
    await atEnd(page, 'at the end with the picture');
    await nextIsSeen(world, page, at, at.reader.token);
  });
}

test('P3809 the sender of a picture stays at the end as it loads', async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const { page } = await meet(desktop);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'at the end to begin with');
  const held = await holdPictures(page);
  const file = await picture(page, 'mine.png');
  await page.getByLabel('Choose files').setInputFiles({ name: file.filename, mimeType: file.mediaType, buffer: buffer.from(file.bytes) });
  await page.getByRole('textbox', { name: `Message #${at.channel}` }).fill('My picture');
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(messages(page).getByText('My picture', { exact: true })).toBeInViewport();
  await expect.poll(held.waiting).toBe(1);
  held.release();
  await expect.poll(() => loaded(messages(page))).toBe(1);
  await atEnd(page, 'at the end with the picture');
  await nextIsSeen(world, page, at, at.reader.token);
});

// The phone's keyboard leaves the log less height than the picture has: the
// message no longer fits the view, and the end is still where they were.
test('P3809 a reader at the end stays there as a picture taller than the view loads', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const { page } = await meet({ ...phone, viewport: { width: 390, height: 430 } });
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  const held = await holdPictures(page);
  const sent = await attach(world, at.author.token, at.channel, 'Look at this', [await picture(page, 'tall.png', 300, 900)]);
  await expect(rowOf(messages(page), sent.id)).toBeInViewport();
  await expect.poll(held.waiting).toBe(1);
  await atEnd(page, 'at the end before the picture');
  held.release();
  await expect.poll(() => loaded(messages(page))).toBe(1);
  const [row, view] = await Promise.all([rowOf(messages(page), sent.id).boundingBox(), messages(page).boundingBox()]);
  expect(row?.height ?? 0, 'the message is taller than the view').toBeGreaterThan(view?.height ?? NaN);
  await atEnd(page, 'at the end with the picture');
  await nextIsSeen(world, page, at, at.reader.token);
});

for (const together of [true, false]) {
  test(`P3809 a channel that ends in pictures opens and reloads at its newest message, ${together ? 'the pictures in one frame' : 'one after the other'}`, async ({ meet, secrets, world }) => {
    const at = await room(world, secrets, 12);
    const { page } = await meet(desktop);
    const files = [await picture(page, 'one.png'), await picture(page, 'two.png', 300, 900), await picture(page, 'three.png', 900, 300)];
    await attach(world, at.author.token, at.channel, 'Three at once', files);
    for (const file of files) await attach(world, at.author.token, at.channel, `Alone: ${file.filename}`, [file]);
    const last = await post(world, at.author.token, at.channel, 'The newest message');
    for (const how of ['opened', 'reloaded']) {
      const waiting: (() => void)[] = [];
      await page.route(/\/v2\/files\/\d+$/, async (route) => {
        await new Promise<void>((resolve) => { waiting.push(resolve); });
        await route.continue();
      });
      if (how === 'reloaded') await page.reload();
      else await signIn(page, world, at.reader.token, at.reader.name);
      await openChannel(page, at.channel);
      await expect(rowOf(messages(page), last.id)).toBeInViewport();
      await expect.poll(() => waiting.length).toBe(6);
      // Together: not drawn until the last has loaded, and then all in the
      // same frame.
      if (together) {
        await page.evaluate(() => {
          const sheet = new CSSStyleSheet();
          sheet.replaceSync('.attachment-thumbnail .attachment-frame { display: none; }');
          document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
        });
      }
      for (const [i, go] of waiting.entries()) {
        go();
        if (!together) await expect.poll(() => loaded(messages(page))).toBe(i + 1);
      }
      await expect.poll(() => loaded(messages(page))).toBe(6);
      if (together) {
        await atEnd(page, `at the end before the pictures are drawn, ${how}`);
        await page.evaluate(() => { document.adoptedStyleSheets = document.adoptedStyleSheets.slice(0, -1); });
      }
      await atEnd(page, `at the end, ${how}`);
      await expect(rowOf(messages(page), last.id)).toBeInViewport({ ratio: 1 });
      await page.unroute(/\/v2\/files\/\d+$/);
    }
    await nextIsSeen(world, page, at, at.reader.token);
  });
}

test('P3809 a reaction on the last message and a longer edit keep a reader at the end', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const last = await post(world, at.author.token, at.channel, 'The last message');
  const { page } = await meet(desktop);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'at the end to begin with');
  const base = `/v2/channels/${encodeURIComponent(at.channel)}/messages/${String(last.id)}`;
  const row = rowOf(messages(page), last.id);

  expect((await call(world, at.author.token, 'PUT', `${base}/reactions/${encodeURIComponent('👍')}`)).status).toBeLessThan(300);
  await expect(row.getByRole('button', { name: /^thumbs up: 1 reaction/ })).toBeVisible();
  await atEnd(page, 'at the end with the reaction');

  const longer = Array.from({ length: 8 }, (_, i) => `Edited line ${String(i + 1)}`).join('\n');
  expect((await call(world, at.author.token, 'PUT', `${base}/body`, { body: longer })).status).toBe(200);
  await expect(row).toContainText('Edited line 8');
  await atEnd(page, 'at the end with the longer text');

  expect((await call(world, at.author.token, 'DELETE', `${base}/reactions/${encodeURIComponent('👍')}`)).status).toBeLessThan(300);
  await expect(row.getByRole('button', { name: /^thumbs up: 1 reaction/ })).toHaveCount(0);
  await atEnd(page, 'at the end without the reaction');
  await nextIsSeen(world, page, at, at.reader.token);
});

test('P3848 following survives a brief clamp before a row grows again', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const long = Array.from({ length: 12 }, (_, i) => `Long line ${String(i + 1)}`).join('\n');
  const last = await post(world, at.author.token, at.channel, long);
  const { page } = await meet(desktop);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'at the end before the row changes');

  // Set the timing by hand, but let the browser clamp the scroll on its own.
  // The row grows again before the resize observer can see it shorter.
  const change = await rowOf(messages(page), last.id).locator(':scope > .body').evaluate(async (body) => {
    const log = body.closest('.log');
    if (log === null) throw new Error('no log for the message');
    const nodes = Array.from(body.childNodes);
    const before = log.scrollTop;
    body.replaceChildren();
    const clamped = log.scrollTop;
    const shortEnd = log.scrollHeight - log.clientHeight;
    await Promise.resolve();
    body.append(...nodes, '\nOne more line');
    return { before, clamped, shortEnd, end: log.scrollHeight - log.clientHeight };
  });
  expect(change.clamped, 'the browser moved the scroll up').toBeLessThan(change.before - 24);
  expect(change.clamped, 'the scroll was at the short end').toBeCloseTo(change.shortEnd, 0);
  expect(change.end, 'the row grew again').toBeGreaterThan(change.before + 1);
  await atEnd(page, 'at the end after the row grew again');
  await nextIsSeen(world, page, at, at.reader.token);
});

test('P3809 a reader further up keeps their place as pictures above and below load', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets, 4);
  const { page } = await meet(desktop);
  const file = await picture(page, 'around.png');
  const above = await attach(world, at.author.token, at.channel, 'A picture above', [file]);
  for (let i = 1; i <= 50; i++) await post(world, at.author.token, at.channel, `Between, line ${String(i)}`);
  const below = await attach(world, at.author.token, at.channel, 'A picture below', [file]);
  const newest = await post(world, at.author.token, at.channel, 'The newest message');
  const held = await holdPictures(page);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'at the end to begin with');
  await expect.poll(held.waiting).toBe(2);
  const log = messages(page);
  await log.hover();
  await expect(async () => {
    await page.mouse.wheel(0, -150);
    await expect(log.getByText('Between, line 25', { exact: true })).toBeInViewport({ timeout: 300 });
  }).toPass();
  await expect(cue(page)).toBeVisible();
  // The scroll has come to rest.
  let from = NaN;
  await expect.poll(async () => { const was = from; from = await gap(log); return from === was; }).toBe(true);
  const line = log.getByText('Between, line 25', { exact: true });
  const before = await line.boundingBox();
  await expect(rowOf(log, above.id)).not.toBeInViewport();
  await expect(rowOf(log, below.id)).not.toBeInViewport();
  held.release();
  await expect.poll(() => loaded(log)).toBe(2);
  await frames(page);
  const after = await line.boundingBox();
  expect(Math.abs((after?.y ?? NaN) - (before?.y ?? NaN)), 'the line being read has not moved').toBeLessThanOrEqual(1);
  await expect(cue(page)).toBeVisible();

  // What comes in below is not taken as read, and does not move them.
  const said = await post(world, at.author.token, at.channel, 'Said below');
  await expect(rowOf(log, said.id)).toBeAttached();
  await frames(page);
  expect(Math.abs(((await line.boundingBox())?.y ?? NaN) - (before?.y ?? NaN))).toBeLessThanOrEqual(1);
  const mark = (await readState(world, at.reader.token)).find((state) => state.channel_id === said.channel_id);
  expect(mark?.last_read_id ?? 0).toBeLessThanOrEqual(newest.id);
  expect(mark?.unread ?? 0).toBeGreaterThanOrEqual(1);
});

test('P3809 a reader who has just scrolled away is not pulled back by a picture', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const { page } = await meet(desktop);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  await atEnd(page, 'at the end to begin with');
  const held = await holdPictures(page);
  await attach(world, at.author.token, at.channel, 'Look at this', [await picture(page, 'late.png')]);
  await expect.poll(held.waiting).toBe(1);
  await atEnd(page, 'at the end before the picture');
  const log = messages(page);
  const box = await log.boundingBox();
  if (box === null) throw new Error('no log');
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  const start = await log.evaluate((el) => el.scrollTop);
  // One notch of the wheel, and the picture comes while the page still moves.
  await page.mouse.wheel(0, -120);
  held.release();
  await expect.poll(() => loaded(log)).toBe(1);
  await expect(cue(page)).toBeVisible();
  let rest = NaN;
  await expect.poll(async () => { const was = rest; rest = await log.evaluate((el) => el.scrollTop); return rest === was; }).toBe(true);
  expect(rest, 'still where the wheel took them').toBeLessThan(start - 60);

  // The same without wheel, touch or key: a screen reader puts the focus on an
  // early message in the very frame in which the last one grows.
  await cue(page).click();
  await atEnd(page, 'at the end again');
  await log.evaluate((el) => {
    const rows = el.querySelectorAll<HTMLElement>(':scope > .messages > li[data-message-id]');
    const [early, last] = [rows[2], rows[rows.length - 1]];
    if (early === undefined || last === undefined) throw new Error('no rows');
    last.style.minHeight = `${String(last.offsetHeight + 300)}px`;
    early.focus();
  });
  await frames(page);
  await expect(log.getByText('Earlier line 3', { exact: true })).toBeInViewport();
  await expect(cue(page)).toBeVisible();
});

// The wheel over something that covers the log, or keeps the scroll to itself,
// moves nothing: the reader is still at the end when the next message comes.
test('P3863 the wheel over a picture or a menu leaves the reader at the end', { tag: '@cross' }, async ({ browserName, meet, secrets, world }) => {
  const at = await room(world, secrets);
  const { page } = await meet(desktop);
  const sent = await attach(world, at.author.token, at.channel, 'Look at this', [await picture(page, 'shown.png')]);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  const log = messages(page);
  await expect.poll(() => loaded(log)).toBe(1);
  await atEnd(page, 'at the end to begin with');

  await log.getByRole('button', { name: 'Enlarge shown.png' }).click();
  const viewer = page.getByRole('dialog', { name: 'shown.png' });
  await turnOver(page, viewer);
  await page.keyboard.press('Escape');
  await expect(viewer).toHaveCount(0);
  await nextIsSeen(world, page, at, at.reader.token, 'After the viewer');

  // Chromium leaves the log alone under an open menu; Firefox scrolls it.
  if (browserName === 'chromium') {
    const row = rowOf(log, sent.id);
    await row.hover();
    await row.getByRole('button', { name: /^More actions for / }).click();
    const menu = log.getByRole('menu');
    await turnOver(page, menu);
    await page.keyboard.press('Escape');
    await expect(menu).toHaveCount(0);
    await nextIsSeen(world, page, at, at.reader.token, 'After the menu');
  }

  // Firefox goes through the history with it, and not through the log.
  if (browserName === 'firefox') {
    await page.keyboard.down('Alt');
    await turnOver(page, log);
    await page.keyboard.up('Alt');
    await nextIsSeen(world, page, at, at.reader.token, 'After Alt');
  }
});

// The same turn, and the log gets taller before the page has given up on it.
test('P3863 a log that gets taller right after the wheel still follows', { tag: '@cross' }, async ({ browserName, meet, secrets, world }) => {
  const at = await room(world, secrets);
  const { page } = await meet(desktop);
  const sent = await attach(world, at.author.token, at.channel, 'Look at this', [await picture(page, 'shown.png')]);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  const log = messages(page);
  await expect.poll(() => loaded(log)).toBe(1);
  await atEnd(page, 'at the end to begin with');

  await log.getByRole('button', { name: 'Enlarge shown.png' }).click();
  const viewer = page.getByRole('dialog', { name: 'shown.png' });
  await turnOver(page, viewer);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.keyboard.press('Escape');
  await expect(viewer).toHaveCount(0);
  await atEnd(page, 'at the end in the larger window');
  await nextIsSeen(world, page, at, at.reader.token, 'After the larger window');

  // Firefox scrolls the log under an open menu.
  if (browserName !== 'chromium') return;
  const draft = page.getByRole('textbox', { name: /^Message / });
  await draft.fill('one\ntwo\nthree\nfour\nfive');
  await atEnd(page, 'at the end over a long draft');
  const row = rowOf(log, sent.id);
  await row.hover();
  await row.getByRole('button', { name: /^More actions for / }).click();
  await turnOver(page, log.getByRole('menu'));
  await draft.fill('');
  await atEnd(page, 'at the end over an empty draft');
  await nextIsSeen(world, page, at, at.reader.token, 'After the draft');
});

test('P3809 nothing moves under a reader who writes in the log', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const mine = await post(world, at.reader.token, at.channel, 'My message further up');
  await reply(world, at.author.token, at.channel, mine.id, 'An answer to it');
  await post(world, at.author.token, at.channel, 'A line after it');
  const { page } = await meet({ viewport: { width: 1280, height: 960 } });
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  const log = messages(page);
  const row = rowOf(log, mine.id);
  const thread = log.getByRole('region', { name: /^Thread around / });
  const file = await picture(page, 'late.png', 400, 150);
  for (const where of ['a reply box', 'an editor']) {
    let box: Locator;
    if (where === 'a reply box') {
      await row.getByRole('button', { name: '1 reply', exact: true }).click();
      box = thread.getByRole('textbox', { name: /^Reply to / });
    } else {
      await thread.getByRole('button', { name: /^Close/ }).click();
      await row.hover();
      await row.getByRole('button', { name: /^More actions for / }).first().click();
      await page.getByRole('menu').getByRole('menuitem', { name: 'Edit' }).click();
      box = row.getByRole('textbox', { name: /^Edit / });
    }
    await box.fill('Half a thought');
    const held = await holdPictures(page);
    const before = await loaded(log);
    await attach(world, at.author.token, at.channel, `A picture under ${where}`, [file]);
    await expect.poll(held.waiting).toBe(1);
    await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
    await atEnd(page, `at the end, writing in ${where}`);
    await expect(box).toBeFocused();
    await expect(box).toBeInViewport({ ratio: 0.95 });
    const from = await box.boundingBox();
    held.release();
    await expect.poll(() => loaded(log)).toBe(before + 1);
    await frames(page);
    const to = await box.boundingBox();
    // The note of a picture that loads can go a frame before the picture is
    // there, and the end of the log with it: that much and no more.
    expect(Math.abs((to?.y ?? NaN) - (from?.y ?? NaN)), `${where} has not moved`).toBeLessThanOrEqual(24);
    await expect(cue(page)).toBeVisible();
    await page.unroute(/\/v2\/files\/\d+$/);
  }
});

test('P3809 a tall blocked message is read from its start when it is shown at the end', async ({ meet, secrets, world }) => {
  const at = await room(world, secrets);
  const blocked = await person(world, secrets, at.channel, 'blocked');
  expect((await call(world, at.reader.token, 'PUT', `/v1/blocks/${String(blocked.id)}`)).status).toBeLessThan(300);
  const tall = await post(world, blocked.token, at.channel, Array.from({ length: 60 }, (_, i) => `Tall line ${String(i + 1)}`).join('\n'));
  const { page } = await meet(desktop);
  await signIn(page, world, at.reader.token, at.reader.name);
  await openChannel(page, at.channel);
  const row = rowOf(messages(page), tall.id);
  const show = row.getByRole('button', { name: 'Show', exact: true });
  await expect(show).toBeVisible();
  await atEnd(page, 'at the end to begin with');
  const from = await row.boundingBox();
  await show.click();
  await expect(row).toContainText('Tall line 60');
  await expect(cue(page)).toBeVisible();
  expect(Math.abs(((await row.boundingBox())?.y ?? NaN) - (from?.y ?? NaN)), 'its start has not moved').toBeLessThanOrEqual(1);
});
