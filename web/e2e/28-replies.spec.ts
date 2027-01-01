import type { Locator, Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { postMessageResponseV2 } from '../src/schema/message';
import { listNetsResponseV1 } from '../src/schema/net';
import { history, makeChannel, memberOf, post, reply } from './api';
import { channelButton, expect, expectFits, openChannel, phoneSizes, phones, signIn, test } from './fixtures';
import { call, ok, principalId, type World } from './world';

let next = 0;
const unique = (label: string) => `r842-${label}-${Date.now().toString(36)}-${String(++next)}`;


const threadName = /^Thread around .+'s message, \d\d:\d\d$/;
const row = (page: Page, root: number) => page.getByRole('log', { name: 'Messages' }).locator(`[data-message-id="${String(root)}"]`).first();
const more = (message: Locator) => message.getByRole('button', { name: /^More actions for / });
const replyAction = (message: Locator) => message.getByRole('menuitem', { name: 'Reply', exact: true });

// A freshly opened channel's log is still settling for a moment (reactions
// and avatars arrive and the log re-follows the bottom), so a press on the
// ⋯ can land as the button moves: the mouse goes down on it and comes up on
// the log, and no click reaches it. The menu then never opens, and waiting
// on its Reply item waits for the test timeout (issue #2964). So open the
// menu until it is open, pressing the button only while it is closed.
async function openThread(page: Page, root: number) {
  const message = row(page, root);
  await expect(async () => {
    if (!(await replyAction(message).isVisible())) await more(message).click({ timeout: 5_000 });
    await expect(replyAction(message)).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 30_000 });
  await replyAction(message).click();
  return page.getByRole('region', { name: threadName });
}

test('desktop reply and history use the same one-level thread', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const root = await post(world, world.tokens.browser, 'general', unique('root'));
  const body = unique('desktop reply');
  const message = row(page, root.id);
  const bodyText = message.locator('.body');
  await bodyText.click({ button: 'right' });
  const menu = message.getByRole('menu');
  await expect(replyAction(message)).toBeVisible();
  await expect(menu.getByRole('menuitem', { name: 'Add reaction', exact: true })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(menu).toHaveCount(0);
  await expect(more(message)).toBeFocused();
  await bodyText.click({ button: 'right' });
  await replyAction(message).click();

  let thread = page.getByRole('region', { name: threadName });
  const composer = thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ });
  await composer.fill(body);
  await composer.press('Enter');
  await expect(thread.getByText(body, { exact: true })).toBeVisible();
  await expect(thread.getByText('Replying to #general; the audience cannot be changed.')).toBeVisible();
  const replyRow = thread.getByRole('listitem').filter({ hasText: body });
  await replyRow.locator('.body').click({ button: 'right' });
  await expect(replyRow.getByRole('menu')).toBeVisible();
  await expect(page.getByRole('menu')).toHaveCount(1);
  await expect(replyAction(replyRow)).toHaveCount(0);

  await page.reload();
  thread = await openThread(page, root.id);
  await expect(thread.getByText(body, { exact: true })).toBeVisible();
  // After a reload the thread holds the reply once. A server restart is not
  // done here: the shared server is restarted only by 09-restart.spec.ts, and
  // a reply surviving a reconnect and refetch once is a unit test
  // (replies.test.tsx).
  await expect(thread.getByText(body, { exact: true })).toHaveCount(1);
});

for (const [size, options] of phones) {
  test(`reply and root view work by touch at ${size}`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const root = await post(world, world.tokens.browser, 'general', unique(`root ${size}`));
    const message = row(page, root.id);
    const bodyText = message.locator('.body');
    await bodyText.dispatchEvent('touchstart', { touches: [{ identifier: 0, clientX: 10, clientY: 10 }] });
    await expect(replyAction(message)).toBeVisible();
    await expect(message.getByRole('menuitem', { name: 'Add reaction', exact: true })).toBeVisible();
    await bodyText.dispatchEvent('touchend', { touches: [] });
    await replyAction(message).tap();
    const thread = page.getByRole('region', { name: threadName });
    const body = unique(`touch ${size}`);
    await thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }).fill(body);
    await thread.getByRole('button', { name: 'Send reply' }).tap();
    await expect(thread.getByText(body, { exact: true })).toBeVisible();
    await expectFits(page, `reply ${size}`);
    await thread.getByRole('button', { name: 'Close thread' }).tap();
    await expect(more(message)).toBeFocused();
  });
}

test('net and whisper replies keep their authorized audience', async ({ meet, secrets, world }) => {
  const guest = await principalId(world, world.tokens.guest);
  for (const path of [`/v1/channels/nets-demo/members/${String(guest)}`, `/v1/channels/nets-demo/nets/blue/members/${String(guest)}`]) {
    const restored = await call(world, world.tokens.operator, 'PUT', path, path.includes('/nets/') ? { role: 'member' } : undefined);
    expect(restored.status).toBe(204);
  }
  const tag = unique('scoped');
  const nets = await ok(world, world.tokens.browser, 'GET', '/v1/channels/nets-demo/nets', listNetsResponseV1);
  const blue = nets.nets.find((net) => net.name === 'blue');
  if (blue === undefined) throw new Error('blue net missing');
  const netRoot = (await ok(world, world.tokens.browser, 'POST', '/v2/channels/nets-demo/messages', postMessageResponseV2, {
    body: `${tag} net root`, audience: { kind: 'net', net_id: blue.id },
  })).message;
  const netReply = await reply(world, world.tokens.browser, 'nets-demo', netRoot.id, `${tag} net reply`);
  const whisperRoot = (await ok(world, world.tokens.browser, 'POST', '/v2/channels/nets-demo/messages', postMessageResponseV2, {
    body: `${tag} whisper root`, audience: { kind: 'principals', principal_ids: [guest] },
  })).message;
  const whisperReply = await reply(world, world.tokens.browser, 'nets-demo', whisperRoot.id, `${tag} whisper reply`);

  const { page } = await meet();
  await signIn(page, world, world.tokens.guest, 'jamie-test');
  await channelButton(page, 'nets-demo').click();
  const netThread = await openThread(page, netRoot.id);
  await expect(netThread.getByText(netReply.body, { exact: true })).toBeVisible();
  await expect(netThread.getByText('Replying to → net blue; the audience cannot be changed.')).toBeVisible();
  await netThread.getByRole('button', { name: 'Close thread' }).click();
  const whisperThread = await openThread(page, whisperRoot.id);
  await expect(whisperThread.getByText(whisperReply.body, { exact: true })).toBeVisible();
  await expect(whisperThread.getByText(/Replying to → whisper to 1; the audience cannot be changed/)).toBeVisible();

  // An outsider of a person of its own, a member of the channel but on no
  // net and in no whisper: the fixture people's credentials may have been
  // revoked by the specs before this one.
  const op = world.tokens.operator;
  const name = unique('outsider').toLowerCase();
  const person: CreatePrincipalRequest = { kind: 'human', name };
  const outsiderId = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, person)).principal.id;
  const label: CreateCredentialRequestV1 = { label: name };
  const { token: outsiderToken } = await ok(world, op, 'POST', `/v1/principals/${String(outsiderId)}/credentials`, createCredentialResponseV1, label);
  secrets.push(outsiderToken);
  const joined = await call(world, op, 'PUT', `/v1/channels/nets-demo/members/${String(outsiderId)}`);
  expect(joined.status).toBe(204);
  const outsider = await history(world, outsiderToken, 'nets-demo');
  expect(outsider.some((message) => [netRoot.id, netReply.id, whisperRoot.id, whisperReply.id].includes(message.id))).toBe(false);
});

test('a reply from a phone shows its root and the root counts it on the desktop', async ({ meet, world }) => {
  const desktop = await meet({ viewport: { width: 1440, height: 900 } });
  await signIn(desktop.page, world, world.tokens.browser, 'browser-test');
  const phone = await meet(phones[0][1]);
  await signIn(phone.page, world, world.tokens.browser, 'browser-test');
  const rootBody = unique('anyone up for game night');
  const root = await post(world, world.tokens.browser, 'general', rootBody);
  const body = unique('I am in');
  const thread = await openThread(phone.page, root.id);
  await thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }).fill(body);
  await thread.getByRole('button', { name: 'Send reply' }).click();
  await expect(thread.getByText(body, { exact: true })).toBeVisible();

  const log = desktop.page.locator('.log');
  const count = log.locator(`[data-message-id="${String(root.id)}"]`).getByRole('button', { name: '1 reply' });
  await expect(count).toBeVisible();
  const context = desktop.page.getByText(new RegExp(`^Replying to .+: ${rootBody}$`));
  const replyRow = log.locator(':scope > .messages > .message').filter({ has: context });
  await expect(replyRow).toBeVisible();
  const opener = replyRow.getByRole('button', { name: /^Open thread for / });
  await expect(opener).toBeVisible();
  await count.click();
  const inlineThread = desktop.page.getByRole('region', { name: threadName });
  await expect(inlineThread.getByText(body, { exact: true })).toBeVisible();
  await expect(desktop.page.getByRole('textbox', { name: 'Message #general (outside the thread)', exact: true })).toBeVisible();
  await expect(replyRow.getByText('Open thread', { exact: true })).toBeHidden();
  await inlineThread.getByRole('button', { name: 'Close thread' }).click();
  await opener.click();
  await inlineThread.getByRole('button', { name: 'Close thread' }).click();
  await expect(opener).toBeFocused();
});

test('a full-page thread preserves phone feed scroll and an inline thread reclaims action space', async ({ meet, world }) => {
  const channel = unique('thread-scroll');
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  const root = await post(world, token, channel, 'Thread with many replies');
  const replyCount = 18;
  const replies = [];
  for (let n = 1; n <= replyCount; n++) replies.push(await reply(world, token, channel, root.id, `Reply ${String(n)}`));
  const nearEnd = replies.at(-3);
  if (nearEnd === undefined) throw new Error('missing reply near the end of the feed');

  const { page } = await meet(phones[0][1]);
  await signIn(page, world, token, 'browser-test');
  await openChannel(page, channel);
  const log = page.locator('.log');
  await expect(log.getByRole('button', { name: /^Open thread for / })).toHaveCount(replyCount);
  const replyRow = log.locator(`:scope > .messages > [data-message-id="${String(nearEnd.id)}"]`);
  const opener = replyRow.getByRole('button', { name: /^Open thread for / });

  // Sit near the end, outside the bottom-follow threshold, where removing
  // the action rows would make the current scroll offset unreachable.
  await log.evaluate((el) => { el.scrollTop = el.scrollHeight - el.clientHeight - 64; });
  await expect(opener).toBeInViewport({ ratio: 1 });
  const { top, height } = await log.evaluate((el) => ({ top: el.scrollTop, height: el.scrollHeight }));
  expect(top).toBeGreaterThan(0);
  await opener.tap();

  const thread = page.getByRole('region', { name: threadName });
  await expect(thread).toBeVisible();
  await expect(log).toBeHidden();
  const coveredHeight = await log.evaluate((el) => el.scrollHeight);
  await thread.getByRole('button', { name: 'Close thread' }).tap();

  await expect(log).toBeVisible();
  await expect.poll(() => log.evaluate((el) => el.scrollTop)).toBe(top);
  expect(coveredHeight).toBe(height);
  await expect(opener).toBeFocused();

  await page.setViewportSize({ width: 900, height: 844 });
  await expect(page.locator('.lobby:not(.phone)')).toBeVisible();
  const replyHeight = () => replyRow.evaluate((el) => el.getBoundingClientRect().height);
  const closedHeight = await replyHeight();
  await opener.click();
  await expect(log.getByRole('region', { name: threadName })).toBeVisible();
  // The thread is attached to the root, so this reply row should shrink
  // by the space reclaimed from its Open thread action.
  expect(await replyHeight(), 'the inline reply row gives up its action space').toBeLessThan(closedHeight);
});

for (const [size, options] of phoneSizes.filter(([size]) => size === '390×844' || size === '320×640')) {
  test(`the reply form and buttons fit at ${size}`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const root = await post(world, world.tokens.browser, 'general', unique(`fit ${size}`));
    const message = row(page, root.id);
    await more(message).tap();
    for (const control of [more(message), replyAction(message)]) {
      const target = await control.boundingBox();
      expect(target?.width ?? 0).toBeGreaterThanOrEqual(44);
      expect(target?.height ?? 0).toBeGreaterThanOrEqual(44);
    }
    await replyAction(message).tap();
    const thread = page.getByRole('region', { name: threadName });
    const box = await thread.boundingBox();
    for (const control of [thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }), thread.getByRole('button', { name: 'Send reply' })]) {
      const rect = await control.boundingBox();
      expect((rect?.x ?? 0) + (rect?.width ?? 0)).toBeLessThanOrEqual((box?.x ?? 0) + (box?.width ?? 0));
    }
  });
}

const kept = [
  ['1440×900', { viewport: { width: 1440, height: 900 } }],
  ['390×844', phones[0][1]],
] as const;

test('a reply hides its quote until the reader shows or unblocks the author', async ({ meet, secrets, world }) => {
  const channel = unique('blocked-quote');
  const author = unique('author');
  const reader = unique('reader');
  const operator = world.tokens.operator;
  const { principal: writer } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: author } satisfies CreatePrincipalRequest);
  const { principal: viewer } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: reader } satisfies CreatePrincipalRequest);
  const { token: writerToken } = await ok(world, operator, 'POST', `/v1/principals/${String(writer.id)}/credentials`, createCredentialResponseV1, { label: author } satisfies CreateCredentialRequestV1);
  const { token: viewerToken } = await ok(world, operator, 'POST', `/v1/principals/${String(viewer.id)}/credentials`, createCredentialResponseV1, { label: reader } satisfies CreateCredentialRequestV1);
  secrets.push(writerToken, viewerToken);
  await makeChannel(world, channel);
  await memberOf(world, channel, writer.id, true);
  await memberOf(world, channel, viewer.id, true);
  const root = await post(world, writerToken, channel, 'First message from the author');
  const answer = await reply(world, viewerToken, channel, root.id, 'Reply from the reader');

  const { page } = await meet(kept[0][1]);
  await signIn(page, world, viewerToken, reader);
  await openChannel(page, channel);
  const rootRow = row(page, root.id);
  const replyRow = row(page, answer.id);
  const context = replyRow.locator('.reply-context');
  const quote = `Replying to ${author}: ${root.body}`;
  const blockedQuote = 'Replying to a blocked message';
  await expect(context).toHaveText(quote);

  const blockPath = `/v1/blocks/${String(writer.id)}`;
  expect((await call(world, viewerToken, 'PUT', blockPath)).status).toBe(200);
  const show = rootRow.getByRole('button', { name: 'Show' });
  await expect(show).toBeVisible();
  await expect(context).toHaveText(blockedQuote);
  await expect(replyRow).toHaveAccessibleDescription(blockedQuote);
  await show.click();
  await expect(context).toHaveText(quote);
  await expect(replyRow).toHaveAccessibleDescription(quote);

  await page.reload();
  await openChannel(page, channel);
  await expect(show).toBeVisible();
  await expect(context).toHaveText(blockedQuote);
  expect((await call(world, viewerToken, 'DELETE', blockPath)).status).toBe(204);
  await expect(context).toHaveText(quote);
  await expect(replyRow).toHaveAccessibleDescription(quote);
});

for (const [size, options] of kept) {
  test(`blocking a thread author keeps the reply box reachable at ${size}`, async ({ meet, secrets, world }) => {
    const channel = unique('blocked-root');
    const author = unique('author');
    const operator = world.tokens.operator;
    const viewer = world.tokens.browser;
    const { principal } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: author } satisfies CreatePrincipalRequest);
    const { token } = await ok(world, operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: author } satisfies CreateCredentialRequestV1);
    secrets.push(token);
    await makeChannel(world, channel);
    await memberOf(world, channel, principal.id, true);
    await memberOf(world, channel, await principalId(world, viewer), true);
    const root = await post(world, token, channel, 'First message from the author');
    const blockedReply = await reply(world, token, channel, root.id, 'Another message from the author');
    const visibleReply = await reply(world, viewer, channel, root.id, 'Reply from the reader');

    const { page } = await meet(options);
    await signIn(page, world, viewer, 'browser-test');
    await openChannel(page, channel);
    await openThread(page, root.id);
    const thread = page.locator('.thread-view');
    const composer = thread.getByRole('textbox');
    await composer.fill('A reply I am still writing');
    await thread.getByRole('button', { name: author, exact: true }).first().click();
    const card = page.getByRole('dialog', { name: author, exact: true });
    await card.getByRole('button', { name: 'Block…', exact: true }).click();
    await card.getByRole('button', { name: 'Yes, block', exact: true }).click();
    await expect(card).toHaveCount(0);

    await expect(thread).toBeVisible();
    if (options.viewport.width < 700) {
      await expect(page.locator('.thread-page .thread-view')).toBeVisible();
      await expect(page.locator('.log')).toBeHidden();
    }
    await expect(thread.getByRole('list', { name: 'Root and replies' }).getByRole('note')).toHaveCount(2);
    await expect(page.getByText(root.body, { exact: true })).toHaveCount(0);
    await expect(page.getByText(blockedReply.body, { exact: true })).toHaveCount(0);
    await expect(thread.getByText(visibleReply.body, { exact: true })).toBeVisible();
    await expect(thread).toHaveAccessibleName('Thread');
    await expect(composer).toHaveAccessibleName('Reply in thread');
    await expect(composer).toHaveValue('A reply I am still writing');
    const blockedRoot = thread.locator(`[data-message-id="${String(root.id)}"]`);
    await expect(blockedRoot).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(blockedRoot.getByRole('button', { name: 'Show', exact: true })).toBeFocused();
  });
}

async function threadToRead(world: World, secrets: string[], readingBack: boolean, ownAbove = true) {
  const channel = unique('block-scroll');
  const name = unique('author');
  const operator = world.tokens.operator;
  const viewerId = await principalId(world, world.tokens.browser);
  // Block list reads share a limit with notification reads for each credential.
  const { token: viewer } = await ok(world, operator, 'POST', `/v1/principals/${String(viewerId)}/credentials`, createCredentialResponseV1, { label: channel } satisfies CreateCredentialRequestV1);
  const { principal } = await ok(world, operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name } satisfies CreatePrincipalRequest);
  const { token } = await ok(world, operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name } satisfies CreateCredentialRequestV1);
  secrets.push(token, viewer);
  await makeChannel(world, channel);
  await memberOf(world, channel, principal.id, true);
  await memberOf(world, channel, viewerId, true);
  const lines = (label: string, count: number) => Array.from({ length: count }, (_, i) => `${label} ${String(i + 1)}`).join('\n');
  const before = readingBack ? null : await post(world, viewer, channel, lines('Before the thread line', 16));
  const root = await post(world, token, channel, lines('First message line', 24));
  if (readingBack) {
    await reply(world, token, channel, root.id, lines('Reply from the first author', 14));
    if (ownAbove) await reply(world, viewer, channel, root.id, lines('Earlier reply line', 12));
  } else {
    await reply(world, viewer, channel, root.id, 'An earlier reply');
  }
  const answer = await reply(world, viewer, channel, root.id, 'The reply being read');
  if (readingBack) await reply(world, viewer, channel, root.id, lines('Later reply line', 24));
  await post(world, viewer, channel, 'A message after the thread');
  return { channel, before, root, answer, viewer, blockPath: `/v1/blocks/${String(principal.id)}` };
}

test('a refused block list is read again without reloading', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { channel, root, answer, viewer, blockPath } = await threadToRead(world, secrets, false);
  expect((await call(world, viewer, 'PUT', blockPath)).status).toBe(200);
  const { page } = await meet();
  let limited = true;
  let refused = 0;
  let retried = 0;
  await page.route('**/v1/blocks', async (route) => {
    if (limited) {
      refused++;
      await route.fulfill({ status: 429, headers: { 'Retry-After': '1' }, body: 'Try again later' });
    } else {
      retried++;
      await route.continue();
    }
  });

  await signIn(page, world, viewer, 'browser-test');
  await openChannel(page, channel);
  await expect(row(page, answer.id)).toBeVisible();
  await expect.poll(() => refused).toBeGreaterThan(0);
  limited = false;
  await expect.poll(() => retried, { message: 'the page asks again' }).toBeGreaterThan(0);
  await expect(row(page, root.id).getByText('Blocked message', { exact: true })).toBeVisible();
  await expect(row(page, root.id).locator('.body')).toHaveCount(0);
});

const afterLayout = (page: Page) => page.evaluate(() => new Promise<void>((done) => {
  requestAnimationFrame(() => { requestAnimationFrame(() => { done(); }); });
}));

// The row at the top of the view is the reader's own, or one that the block
// draws anew.
for (const [change, method, ownAbove] of [
  ['blocking elsewhere', 'PUT', true],
  ['blocking elsewhere, under a reply of theirs,', 'PUT', false],
  ['unblocking with the reply box focused', 'DELETE', true],
  ['unblocking with the reply box focused, under a reply of theirs,', 'DELETE', false],
] as const) {
  test(`${change} keeps the reply being read in place`, async ({ meet, secrets, world }) => {
    const { channel, answer, viewer, blockPath } = await threadToRead(world, secrets, true, ownAbove);
    const unblocking = method === 'DELETE';
    if (unblocking) expect((await call(world, viewer, 'PUT', blockPath)).status).toBe(200);
    const { page } = await meet(kept[0][1]);
    await signIn(page, world, viewer, 'browser-test');
    await openChannel(page, channel);
    const log = page.getByRole('log', { name: 'Messages' });
    await row(page, answer.id).getByRole('button', { name: /^Open thread for / }).press('Enter');
    const thread = log.locator('.thread-view');
    const replyRow = thread.locator(`[data-message-id="${String(answer.id)}"]`);
    const composer = thread.getByRole('textbox');
    await expect(replyRow).toBeVisible();
    await expect(thread).toHaveAccessibleName(unblocking ? 'Thread' : threadName);
    if (unblocking) {
      await composer.evaluate((el) => { el.focus({ preventScroll: true }); });
      await expect(composer).toBeFocused();
    }
    await replyRow.evaluate((el) => {
      const scroller = el.closest('.log');
      if (scroller === null) throw new Error('log missing');
      scroller.scrollTop += el.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 180;
    });
    await expect(log).not.toHaveAttribute('data-following');
    await afterLayout(page);
    await expect(replyRow).toBeInViewport({ ratio: 1 });
    const offset = () => replyRow.evaluate((el) => el.getBoundingClientRect().top);
    const before = await offset();

    expect((await call(world, viewer, method, blockPath)).status).toBe(unblocking ? 204 : 200);

    await expect(thread).toHaveAccessibleName(unblocking ? threadName : 'Thread');
    await afterLayout(page);
    const after = await offset();
    expect(Math.abs(after - before), `reply moved from ${String(before)} px to ${String(after)} px`).toBeLessThanOrEqual(8);
    await expect(replyRow).toBeInViewport({ ratio: 1 });
    if (unblocking) await expect(composer).toBeFocused();
  });
}

test('a block leaves a reader above the open thread where they are', async ({ meet, secrets, world }) => {
  const { channel, before, answer, viewer, blockPath } = await threadToRead(world, secrets, false);
  if (before === null) throw new Error('no message above the thread');
  const { page } = await meet(kept[0][1]);
  await signIn(page, world, viewer, 'browser-test');
  await openChannel(page, channel);
  await row(page, answer.id).getByRole('button', { name: /^Open thread for / }).press('Enter');
  const log = page.getByRole('log', { name: 'Messages' });
  const thread = log.locator('.thread-view');
  const above = row(page, before.id);
  const offset = () => above.evaluate((el) => el.getBoundingClientRect().bottom - (el.closest('.log')?.getBoundingClientRect().top ?? NaN));
  for (const [method, status, name] of [['PUT', 200, 'Thread'], ['DELETE', 204, threadName]] as const) {
    // Its last lines are at the top of the view, the thread is below.
    await above.evaluate((el) => {
      const scroller = el.closest('.log');
      if (scroller === null) throw new Error('log missing');
      scroller.scrollTop += el.getBoundingClientRect().bottom - scroller.getBoundingClientRect().top - 100;
    });
    await expect(log).not.toHaveAttribute('data-following');
    await afterLayout(page);
    const at = await offset();
    expect((await call(world, viewer, method, blockPath)).status).toBe(status);
    await expect(thread).toHaveAccessibleName(name);
    await afterLayout(page);
    expect(Math.abs(await offset() - at), `${method}: the message moved from ${String(at)} px`).toBeLessThanOrEqual(1);
  }
});

test('unblocking with a thread open keeps the reader at the end', async ({ meet, secrets, world }) => {
  const { channel, answer, viewer, blockPath } = await threadToRead(world, secrets, false);
  expect((await call(world, viewer, 'PUT', blockPath)).status).toBe(200);
  const { page } = await meet(kept[0][1]);
  await signIn(page, world, viewer, 'browser-test');
  await openChannel(page, channel);
  await row(page, answer.id).getByRole('button', { name: /^Open thread for / }).press('Enter');
  const log = page.getByRole('log', { name: 'Messages' });
  const thread = log.locator('.thread-view');
  await expect(thread.getByText(answer.body, { exact: true })).toBeVisible();
  await expect(thread).toHaveAccessibleName('Thread');
  await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await expect(log).toHaveAttribute('data-following');
  await afterLayout(page);
  const distanceFromEnd = () => log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
  const before = await distanceFromEnd();
  expect(before).toBeLessThanOrEqual(1);

  expect((await call(world, viewer, 'DELETE', blockPath)).status).toBe(204);

  await expect(thread).toHaveAccessibleName(threadName);
  await afterLayout(page);
  const after = await distanceFromEnd();
  expect(Math.abs(after - before), `distance from the end changed from ${String(before)} px to ${String(after)} px`).toBeLessThanOrEqual(1);
});

// A half-typed reply is kept across a reload, by thread root (issue #1080).
for (const [size, options] of kept) {
  test(`a half-typed reply comes back after a reload, and is gone once sent at ${size}`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const root = await post(world, world.tokens.browser, 'general', unique(`kept ${size}`));
    const body = unique(`half-typed reply ${size}`);
    let thread = await openThread(page, root.id);
    await thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }).fill(body);

    // The sign-in comes back slowly, as it can on a busy runner: the lobby is not
    // drawn when the page has loaded, and the steps below must wait for it (#1214).
    await page.route('**/v1/whoami', async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 1500));
      await route.continue();
    }, { times: 1 });
    await page.reload();
    await openChannel(page, 'general');
    thread = page.getByRole('region', { name: threadName });
    await expect(thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ })).toHaveValue(body);
    await thread.getByRole('button', { name: 'Send reply' }).click();
    await expect(thread.getByText(body, { exact: true })).toBeVisible();

    await page.reload();
    await openChannel(page, 'general');
    await expect(page.getByRole('region', { name: threadName })).toHaveCount(0);
    thread = await openThread(page, root.id);
    await expect(thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ })).toHaveValue('');
  });
}

test('a kept reply to a whisper root goes out with the root audience', async ({ meet, world }) => {
  const guest = await principalId(world, world.tokens.guest);
  const restored = await call(world, world.tokens.operator, 'PUT', `/v1/channels/nets-demo/members/${String(guest)}`);
  expect(restored.status).toBe(204);
  const whisperRoot = (await ok(world, world.tokens.browser, 'POST', '/v2/channels/nets-demo/messages', postMessageResponseV2, {
    body: `${unique('kept whisper')} root`, audience: { kind: 'principals', principal_ids: [guest] },
  })).message;
  const body = unique('kept whisper reply');
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, 'nets-demo');
  let thread = await openThread(page, whisperRoot.id);
  await thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }).fill(body);

  await page.reload();
  await openChannel(page, 'nets-demo');
  thread = page.getByRole('region', { name: threadName });
  await expect(thread.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ })).toHaveValue(body);
  await expect(thread.getByText(/Replying to → whisper to 1; the audience cannot be changed/)).toBeVisible();
  await thread.getByRole('button', { name: 'Send reply' }).click();
  await expect(thread.getByText(body, { exact: true })).toBeVisible();
  const sent = (await history(world, world.tokens.browser, 'nets-demo')).find((message) => message.body === body);
  expect(sent?.thread_root_id).toBe(whisperRoot.id);
  expect(sent?.audience).toEqual(whisperRoot.audience);
});
