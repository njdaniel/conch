// "X is typing…" (issue #1829) between real browsers and a real conchd. The
// one rule that matters is that nobody outside a draft's audience learns of
// the draft, so the person left out is watched at the socket, not only on the
// page: no frame of any kind may come to them.
import type { Locator, Page } from '@playwright/test';
import type { TypingRequestV1 } from '../src/schema/generated';
import { makeChannel, memberOf, post } from './api';
import { conversation, expect, expectFits, openChannel, phoneSizes, say, signIn, test } from './fixtures';
import { call, principalId, type World } from './world';

const line = (within: Page | Locator) => within.locator('.log-wrap + .typing-line .typing-words');
const threadLine = (page: Page) => page.locator('.thread-view .typing-line .typing-words');

let next = 0;
// room is a channel of its own with browser-test, jamie-test and nick-test in it.
async function room(world: World): Promise<string> {
  const name = `draft-${Date.now().toString(36)}-${String(++next)}`;
  await makeChannel(world, name);
  for (const token of [world.tokens.browser, world.tokens.guest, world.tokens.nick]) await memberOf(world, name, await principalId(world, token), true);
  return name;
}

// eventFrames collects what the page's events sockets bring from now on.
function eventFrames(page: Page): string[] {
  const frames: string[] = [];
  page.on('websocket', (socket) => {
    if (!socket.url().includes('/v1/events/ws')) return;
    socket.on('framereceived', (frame) => { frames.push(String(frame.payload)); });
  });
  return frames;
}

async function openThread(page: Page, body: string): Promise<Locator> {
  const message = page.getByRole('log', { name: 'Messages' }).getByRole('listitem').filter({ hasText: body }).first();
  const reply = message.getByRole('menuitem', { name: 'Reply', exact: true });
  await expect(async () => {
    if (!(await reply.isVisible())) await message.getByRole('button', { name: /^More actions for / }).click({ timeout: 5_000 });
    await expect(reply).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 30_000 });
  await reply.click();
  const thread = page.locator('.thread-view');
  await expect(thread).toBeVisible();
  return thread;
}

test('the audience of a draft sees who is typing, and nobody else is told', async ({ meet, world }) => {
  test.setTimeout(120_000);
  const channel = await room(world);
  const root = `root ${channel}`;
  await post(world, world.tokens.browser, channel, root);
  const writer = (await meet()).page;
  const reader = (await meet()).page;
  const outsider = (await meet()).page;
  const frames = eventFrames(outsider);
  await signIn(writer, world, world.tokens.browser, 'browser-test');
  await signIn(reader, world, world.tokens.guest, 'jamie-test');
  await signIn(outsider, world, world.tokens.nick, 'nick-test');
  for (const page of [writer, reader, outsider]) {
    await openChannel(page, channel);
    await expect(conversation(page).getByText(root)).toBeVisible();
  }

  // To the channel: both others see it, the writer does not, and the log keeps
  // its height.
  const height = () => reader.getByRole('log', { name: 'Messages' }).evaluate((el) => el.getBoundingClientRect().height);
  const before = await height();
  const box = writer.getByLabel(`Message #${channel}`);
  await expect(box).toBeEnabled();
  await box.pressSequentially('hello');
  for (const page of [reader, outsider]) await expect(line(page)).toHaveText('browser-test is typing…');
  await expect(line(writer)).toHaveCount(0);
  expect(await height()).toBe(before);
  await expect(reader.locator('.log-wrap + .typing-line').getByRole('status')).toHaveText('browser-test is typing…');

  // Emptying the box ends it at once; so does sending.
  await box.fill('');
  for (const page of [reader, outsider]) await expect(line(page)).toHaveCount(0, { timeout: 3_000 });
  await writer.waitForTimeout(3_200);
  await say(writer, channel, `first ${channel}`);
  for (const page of [reader, outsider]) {
    await expect(conversation(page).getByText(`first ${channel}`)).toBeVisible();
    await expect(line(page)).toHaveCount(0, { timeout: 3_000 });
  }

  // A whisper to jamie-test: she sees it, and nothing at all comes to
  // nick-test, not when it starts, not when it goes on and not when it ends.
  await writer.waitForTimeout(3_200);
  await writer.getByLabel('To:').selectOption({ label: 'Whisper to…' });
  await writer.getByRole('group', { name: 'Whisper to' }).getByRole('checkbox', { name: 'jamie-test' }).check();
  // The end of the draft to the channel, and the list of what is here, are in.
  await outsider.waitForTimeout(1_000);
  const had = frames.length;
  expect(frames.filter((frame) => frame.includes('conch.typing.v1')).length).toBeGreaterThan(0);
  const whisper = writer.getByLabel('Whisper to jamie-test');
  await whisper.pressSequentially('psst');
  await expect(line(reader)).toHaveText('browser-test is typing…');
  await writer.waitForTimeout(4_500);
  await whisper.pressSequentially(' again');
  await expect(line(reader)).toHaveText('browser-test is typing…');
  await expect(line(outsider)).toHaveCount(0);
  await whisper.fill('');
  await expect(line(reader)).toHaveCount(0, { timeout: 3_000 });
  await outsider.waitForTimeout(1_000);
  expect(frames.slice(had), 'what the person left out of a whisper was sent').toEqual([]);

  // A reply is said in its thread and not under the log.
  const theirs = await openThread(writer, root);
  await openThread(reader, root);
  await theirs.getByRole('textbox', { name: /^Reply to / }).pressSequentially('in the thread');
  await expect(threadLine(reader)).toHaveText('browser-test is typing…');
  await expect(line(reader)).toHaveCount(0);
  await expect(line(outsider)).toHaveCount(0);
  // Left alone, it ends by itself.
  await expect(threadLine(reader)).toHaveCount(0, { timeout: 12_000 });
});

test('a draft put back sends nothing, nor does anything with the setting on', async ({ meet, world }) => {
  const channel = await room(world);
  const { page } = await meet();
  const sent: string[] = [];
  page.on('request', (request) => {
    if (new URL(request.url()).pathname.endsWith('/typing')) sent.push(request.postData() ?? '');
  });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, channel);
  const box = page.getByLabel(`Message #${channel}`);
  await expect(box).toBeEnabled();
  await box.fill('a line kept');
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toBe('{}');
  await page.reload();
  await openChannel(page, channel);
  await expect(box).toHaveValue('a line kept');
  sent.length = 0;
  await page.waitForTimeout(1_000);
  expect(sent).toEqual([]);

  await page.getByRole('button', { name: 'Settings' }).click();
  await page.getByRole('dialog', { name: 'Settings' }).getByRole('checkbox', { name: 'Don\'t send typing indicators' }).check();
  await page.keyboard.press('Escape');
  await box.pressSequentially(' and more');
  await page.waitForTimeout(1_000);
  expect(sent).toEqual([]);
  // Other people's still show.
  const typing: TypingRequestV1 = {};
  expect((await call(world, world.tokens.guest, 'POST', `/v2/channels/${channel}/typing`, typing)).status).toBe(204);
  await expect(line(page)).toHaveText('jamie-test is typing…');
});

test('a server without the route is asked once, and nothing is shown', async ({ meet, world }) => {
  const channel = await room(world);
  const { page } = await meet();
  let asked = 0;
  await page.route('**/v2/channels/*/typing*', async (route) => {
    asked++;
    await route.fulfill({ status: 404, contentType: 'text/plain; charset=utf-8', body: '404 page not found\n' });
  });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, channel);
  const box = page.getByLabel(`Message #${channel}`);
  await expect(box).toBeEnabled();
  await box.pressSequentially('one');
  await expect.poll(() => asked).toBe(1);
  await page.waitForTimeout(4_500);
  await box.pressSequentially(' two');
  await say(page, channel, 'and sent');
  await expect(conversation(page).getByText('and sent')).toBeVisible();
  expect(asked).toBe(1);
  await expect(page.getByRole('alert')).toHaveCount(0);
});

const [narrow] = phoneSizes;
for (const [size, text] of [['100 %', undefined], ['200 %', '32px']] as const) {
  test(`at ${narrow[0]} and ${size} text the line fits, and moves nothing`, async ({ meet, world }) => {
    const channel = await room(world);
    await post(world, world.tokens.guest, channel, `a message in ${channel}`);
    const { page } = await meet(narrow[1]);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    if (text !== undefined) await page.evaluate((px) => { document.documentElement.style.fontSize = px; }, text);
    await openChannel(page, channel);
    const composer = page.locator('form.composer');
    await expect(composer).toBeVisible();
    const before = await composer.boundingBox();
    for (const token of [world.tokens.guest, world.tokens.nick]) expect((await call(world, token, 'POST', `/v2/channels/${channel}/typing`, {})).status).toBe(204);
    await expect(line(page)).toHaveText('jamie-test and nick-test are typing…');
    expect(await composer.boundingBox()).toEqual(before);
    await expectFits(page, `typing at ${size}`);
    // The names may be cut; the words after them are whole.
    const tail = await page.locator('.log-wrap + .typing-line .typing-tail').evaluate((el) => {
      const box = el.getBoundingClientRect();
      const around = (el.closest('.typing-line') as HTMLElement).getBoundingClientRect();
      return { right: box.right <= around.right + 0.5, bottom: box.bottom <= around.bottom + 0.5, width: box.width };
    });
    expect(tail).toMatchObject({ right: true, bottom: true });
    expect(tail.width).toBeGreaterThan(0);
  });
}
