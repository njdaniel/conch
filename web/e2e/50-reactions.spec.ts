// #766: use actual REST responses and event sockets for reaction state.
// The older-server case substitutes the missing endpoint's 404 response.
import type { Locator, Page } from '@playwright/test';
import { createChannelResponseV1 } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse, type CreatePrincipalRequest } from '../src/schema/credential';
import { postMessageResponseV2 } from '../src/schema/message';
import { readStateV1 } from '../src/schema/readstate';
import { listNetsResponseV1 } from '../src/schema/net';
import { reactionSummaryV1, listReactorsResponseV1, reactionSummariesResponseV1 } from '../src/schema/reaction';
import { post, readState, reply } from './api';
import { expect, expectFits, openChannel, phones, signIn, test } from './fixtures';
import { call, ok, type World } from './world';
let serial = 0;
const unique = (label: string) => `r766-${label}-${Date.now().toString(36)}-${String(++serial)}`;
const row = (page: Page, id: number) => page.getByRole('log', { name: 'Messages' }).locator(`[data-message-id="${String(id)}"]`).first();
const chip = (item: Locator, count: number) => item.getByRole('button', { name: `thumbs up: ${String(count)} reaction${count === 1 ? '' : 's'}`, exact: true });
const more = (item: Locator) => item.getByRole('button', { name: /^More actions for / });
const addReaction = (item: Locator) => item.getByRole('menuitem', { name: 'Add reaction', exact: true });
async function pick(page: Page, item: Locator) {
  const opener = more(item);
  await opener.press('Enter');
  const add = addReaction(item);
  await expect(add).toBeEnabled();
  await add.press('Enter');
  const picker = page.getByRole('dialog', { name: 'Emoji', exact: true });
  const search = picker.getByRole('searchbox');
  await expect(search).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(picker).toHaveCount(0);
  await expect(opener).toBeFocused();
  await page.keyboard.press('Enter');
  await add.press('Enter');
  await search.fill('thumbs up');
  await search.press('Enter');
  await expect(opener).toBeFocused();
}
const path = (channel: string, id: number, emoji?: string) => `/v2/channels/${encodeURIComponent(channel)}/messages/${String(id)}/reactions${emoji === undefined ? '' : `/${encodeURIComponent(emoji)}`}`;

// Save handles before app start so both sockets can be interrupted like a
// network loss, using the same approach as the isolation/restart specs.
function trackSockets() {
  const sockets: WebSocket[] = [];
  const Original = window.WebSocket;
  const Wrapped = function (url: string | URL, protocols?: string | string[]) {
    const socket = new Original(url, protocols); sockets.push(socket); return socket;
  } as unknown as typeof WebSocket;
  Wrapped.prototype = Original.prototype;
  window.WebSocket = Wrapped;
  Object.assign(window, { reactionSockets: sockets });
}

test('two clients converge on add/remove/count/list/reload/reconnect without moving read marks', async ({ meet, world, secrets }) => {
  // Earlier specs may revoke shared human credentials. Own both readers here.
  const author = await human(world, secrets, 'general');
  const reader = await human(world, secrets, 'general');
  const first = await meet({ viewport: { width: 1440, height: 1000 } });
  const second = await meet(phones[0][1]);
  await first.page.addInitScript(trackSockets);
  await signIn(first.page, world, author.token, author.principal.name);
  await signIn(second.page, world, reader.token, reader.principal.name);
  const message = await post(world, author.token, 'general', unique('two-clients'));
  const a = row(first.page, message.id); const b = row(second.page, message.id);
  await expect(a.locator('.reactions')).toHaveCount(0);
  await pick(first.page, a);
  await expect(chip(a, 1)).toHaveAttribute('aria-pressed', 'true');
  await expect(chip(b, 1)).toHaveAttribute('aria-pressed', 'false');
  const selectedFill = await chip(a, 1).evaluate((el) => getComputedStyle(el).backgroundColor);
  const regularFill = await chip(b, 1).evaluate((el) => getComputedStyle(el).backgroundColor);
  expect(selectedFill).not.toBe(regularFill);
  // The phone shows only the chip until the reader asks for the reactors.
  await expect(b.getByRole('button', { name: /^Add reaction/ })).toHaveCount(0);
  await expect(b.getByRole('button', { name: 'Who reacted with thumbs up' })).toHaveCSS('opacity', '0');
  const bar = await b.locator('.reactions').boundingBox();
  const pair = await b.locator('.reaction-pair').boundingBox();
  const chipBox = await chip(b, 1).boundingBox();
  if (bar === null || pair === null || chipBox === null) throw new Error('missing reaction row');
  expect(bar.height).toBeLessThanOrEqual(pair.height + 1);
  expect(pair.width - chipBox.width).toBeLessThan(32);
  await ok(world, author.token, 'PUT', '/v1/channels/general/read-state', readStateV1, { last_read_id: message.id });
  const before = await readState(world, author.token);
  await chip(b, 1).tap();
  await expect(chip(a, 2)).toBeVisible(); await expect(chip(b, 2)).toHaveAttribute('aria-pressed', 'true');
  expect(await readState(world, author.token)).toEqual(before);
  // The row's reaction controls start with the chip, then Who reacted.
  await a.focus();
  await first.page.keyboard.press('ArrowRight');
  await expect(chip(a, 2)).toBeFocused();
  await first.page.keyboard.press('ArrowRight');
  const who = a.getByRole('button', { name: 'Who reacted with thumbs up' });
  await expect(who).toBeFocused();
  await expect(who).toHaveCSS('opacity', '1');
  await first.page.keyboard.press('Enter');
  const reactors = first.page.getByRole('dialog', { name: 'Who reacted with thumbs up' });
  await expect(reactors.getByRole('list')).toContainText(author.principal.name);
  await expect(reactors.getByRole('list')).toContainText(reader.principal.name);
  await first.page.keyboard.press('Escape');
  await expect(who).toBeFocused();
  await first.page.keyboard.press('Escape');
  await expect(a).toBeFocused();
  await first.page.reload();
  await expect(chip(a, 2)).toHaveAttribute('aria-pressed', 'true');

  // Drop the first reader, change rows while offline, and require hydration
  // of the missing removal (the server does not replay reaction events).
  await first.context.setOffline(true);
  await first.page.evaluate(() => {
    const sockets = (window as unknown as { reactionSockets: WebSocket[] }).reactionSockets;
    for (const socket of sockets) socket.close();
  });
  await chip(b, 2).tap();
  await expect(chip(b, 1)).toHaveAttribute('aria-pressed', 'false');
  await first.context.setOffline(false);
  await expect(chip(a, 1)).toHaveAttribute('aria-pressed', 'true');
  await a.focus();
  await first.page.keyboard.press('ArrowRight');
  await expect(chip(a, 1)).toBeFocused();
  // Hold a failed removal so focus is checked during the optimistic update
  // as well as after rollback. The server's reaction state stays unchanged.
  let failRemoval!: () => void;
  const removalHeld = new Promise<void>((resolve) => { failRemoval = resolve; });
  await first.page.route(`**${path('general', message.id, '👍')}*`, async (route) => {
    expect(route.request().method()).toBe('DELETE');
    await removalHeld;
    await route.abort('failed');
  }, { times: 1 });
  await first.page.keyboard.press('Enter');
  await expect(a.getByRole('button', { name: /thumbs up:/ })).toHaveCount(0);
  await expect(a).toBeFocused();
  await more(a).press('Enter');
  await expect(addReaction(a)).toBeDisabled();
  await first.page.keyboard.press('Escape');
  await expect(more(a)).toBeFocused();
  await a.focus();
  failRemoval();
  await expect(a.getByText('Reaction could not be saved. Try again.')).toBeVisible();
  await expect(chip(a, 1)).toBeEnabled();
  await expect(a).toBeFocused();
  await first.page.keyboard.press('ArrowRight');
  await expect(chip(a, 1)).toBeFocused();
  await first.page.keyboard.press('Enter');
  await expect(a.getByRole('button', { name: /thumbs up:/ })).toHaveCount(0);
  await expect(b.getByRole('button', { name: /thumbs up:/ })).toHaveCount(0);
  await expect(a).toBeFocused();
  await second.page.reload();
  await more(b).tap();
  await expect(addReaction(b)).toBeEnabled();
  await second.page.keyboard.press('Escape');
  await expect(b.getByRole('button', { name: /thumbs up:/ })).toHaveCount(0);
  await expectFits(second.page, 'reaction controls on a phone');
});

for (const width of [320, 360, 390, 1440]) {
  test(`empty reactions add no message height at ${String(width)}px`, async ({ meet, world, secrets }) => {
    const author = await human(world, secrets, 'general');
    const { page } = await meet({ viewport: { width, height: 740 } });
    await signIn(page, world, author.token, author.principal.name);
    const message = await post(world, author.token, 'general', unique('compact'));
    const item = row(page, message.id);
    await expect(more(item)).toBeAttached();
    await expect(item.getByRole('button', { name: /^Add reaction/ })).toHaveCount(0);
    await expect(item.locator('.reactions')).toHaveCount(0);
    const sizes = await item.evaluate((element) => {
      // Keep the same message and actions menu while measuring the space
      // occupied by its empty reaction controls.
      const original = element.cloneNode(true);
      if (!(original instanceof HTMLElement)) throw new Error('missing original message');
      original.querySelector('.reaction-controls')?.remove();
      element.after(original);
      try {
        return { current: element.getBoundingClientRect().height, original: original.getBoundingClientRect().height };
      } finally { original.remove(); }
    });
    expect(sizes.current).toBeLessThanOrEqual(sizes.original + 1);
    await expectFits(page, 'message actions without reactions');
  });
}

async function human(world: World, secrets: string[], channel: string) {
  const name = unique('reader');
  const request: CreatePrincipalRequest = { kind: 'human', name };
  const principal = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, request)).principal;
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  expect((await call(world, world.tokens.operator, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(principal.id)}`)).status).toBe(204);
  return { principal, token };
}

test('P2711 the reactor shortcut stays beside its chip when reactions wrap in the feed and thread', async ({ meet, world, secrets }) => {
  // Keep the two rows in a fresh channel so feed history cannot bring a
  // Jump to latest row into the hover and wrapping measurements.
  const { channel } = await ok(world, world.tokens.operator, 'POST', '/v1/channels', createChannelResponseV1, { name: unique('wrapped'), visibility: 'private' });
  const author = await human(world, secrets, channel.name);
  const message = await post(world, author.token, channel.name, `${unique('wrapped')} https://example.com/`);
  await reply(world, author.token, channel.name, message.id, unique('reply'));
  const emojis = ['👍', '❤️', '😂', '🔥', '🎉', '🚀', '👀', '👏'];
  for (const emoji of emojis) {
    await ok(world, author.token, 'PUT', path(channel.name, message.id, emoji), reactionSummaryV1);
  }
  // A narrow viewport exercises wrapping with a mouse available for hover.
  const { page } = await meet({ viewport: { width: 390, height: 844 } });
  await signIn(page, world, author.token, author.principal.name);
  await openChannel(page, channel.name);

  async function checkWrapped(item: Locator) {
    const bar = item.locator('.reactions');
    const pairs = bar.locator('.reaction-pair');
    await expect(pairs).toHaveCount(emojis.length);
    const first = pairs.first();
    const last = pairs.last();
    await expect(bar).toBeInViewport({ ratio: 1 });
    const [barBox, firstBox, lastBox] = await Promise.all([bar.boundingBox(), first.boundingBox(), last.boundingBox()]);
    if (barBox === null || firstBox === null || lastBox === null) throw new Error('Missing reaction rows');
    expect(lastBox.y, 'the chips wrap onto another row').toBeGreaterThanOrEqual(firstBox.y + firstBox.height);

    for (const pair of [first, last]) {
      const reaction = pair.locator('.reaction-chip');
      const shortcut = pair.getByRole('button', { name: /^Who reacted with / });
      await reaction.hover();
      await expect(shortcut).toHaveCSS('opacity', '1');
      const [pairBox, reactionBox, shortcutBox] = await Promise.all([pair.boundingBox(), reaction.boundingBox(), shortcut.boundingBox()]);
      if (pairBox === null || reactionBox === null || shortcutBox === null) throw new Error('Missing reactor shortcut');
      expect(shortcutBox.y).toBeGreaterThanOrEqual(pairBox.y);
      expect(shortcutBox.y + shortcutBox.height).toBeLessThanOrEqual(pairBox.y + pairBox.height);
      expect(shortcutBox.x).toBeGreaterThanOrEqual(reactionBox.x + reactionBox.width);
      expect(shortcutBox.x + shortcutBox.width).toBeLessThanOrEqual(pairBox.x + pairBox.width);
      expect(shortcutBox.x + shortcutBox.width).toBeLessThanOrEqual(barBox.x + barBox.width);
      expect((await bar.boundingBox())?.height).toBe(barBox.height);
    }
  }

  const item = row(page, message.id);
  await checkWrapped(item);
  await item.getByRole('button', { name: '1 reply', exact: true }).click();
  await checkWrapped(page.locator(`.thread-view [data-message-id="${String(message.id)}"]`));
});

test('the message menu omits Add reaction on an older server and closes when the message is removed', async ({ meet, world, secrets }) => {
  const author = await human(world, secrets, 'general');
  const message = await post(world, author.token, 'general', unique('older-server'));
  const { page } = await meet();
  const isReactionsBatch = (url: URL) => url.pathname === '/v2/channels/general/reactions' && url.searchParams.has('messages');
  await page.route(isReactionsBatch, (route) => route.fulfill({ status: 404, body: 'Not found' }));
  const unsupported = page.waitForResponse((response) => isReactionsBatch(new URL(response.url())));
  await signIn(page, world, author.token, author.principal.name);
  await unsupported;
  const item = row(page, message.id);
  await item.locator('.body').click({ button: 'right' });
  await expect(item.getByRole('menuitem', { name: 'Reply', exact: true })).toBeVisible();
  await expect(addReaction(item)).toHaveCount(0);

  const removed = await call(world, world.tokens.operator, 'DELETE', `/v2/channels/general/messages/${String(message.id)}`);
  expect(removed.status).toBe(204);
  await expect(item).toContainText('This message was removed by a moderator.');
  await expect(item.getByRole('menu')).toHaveCount(0);
  await expect(more(item)).toHaveCount(0);
});

test('server-authorized private, net, whisper and disabled guest boundaries', async ({ meet, world, secrets }) => {
  const privateAuthor = await human(world, secrets, 'test-private');
  const privateMessage = await post(world, privateAuthor.token, 'test-private', unique('private'));
  const outsider = await human(world, secrets, 'nets-demo');
  const author = await human(world, secrets, 'nets-demo');
  const recipient = await human(world, secrets, 'nets-demo');
  expect((await call(world, world.tokens.operator, 'PUT', `/v1/channels/nets-demo/nets/blue/members/${String(author.principal.id)}`, { role: 'member' })).status).toBe(204);
  const nets = await ok(world, author.token, 'GET', '/v1/channels/nets-demo/nets', listNetsResponseV1);
  const blue = nets.nets.find((net) => net.name === 'blue');
  if (blue === undefined) throw new Error('blue net missing');
  const net = (await ok(world, author.token, 'POST', '/v2/channels/nets-demo/messages', postMessageResponseV2, { body: unique('net'), audience: { kind: 'net', net_id: blue.id } })).message;
  const whisper = (await ok(world, author.token, 'POST', '/v2/channels/nets-demo/messages', postMessageResponseV2, { body: unique('whisper'), audience: { kind: 'principals', principal_ids: [recipient.principal.id] } })).message;
  for (const message of [net, whisper]) {
    await ok(world, author.token, 'PUT', path('nets-demo', message.id, '👍'), reactionSummaryV1);
    const ghost = 900000000;
    for (const method of ['GET', 'PUT', 'DELETE'] as const) {
      const suffix = method === 'GET' ? undefined : '👍';
      const denied = await call(world, outsider.token, method, path('nets-demo', message.id, suffix));
      expect(denied.status).toBe(404);
      expect(denied.body).toEqual((await call(world, outsider.token, method, path('nets-demo', ghost, suffix))).body);
    }
    const deniedList = await call(world, outsider.token, 'GET', path('nets-demo', message.id, '👍'));
    expect(deniedList.status).toBe(404);
    expect(deniedList.body).toEqual((await call(world, outsider.token, 'GET', path('nets-demo', ghost, '👍'))).body);
    const batch = await ok(world, outsider.token, 'GET', `/v2/channels/nets-demo/reactions?messages=${String(message.id)}`, reactionSummariesResponseV1);
    expect(batch.summaries).toEqual([]);
  }
  for (const suffix of [undefined, '👍']) {
    const denied = await call(world, outsider.token, 'GET', path('test-private', privateMessage.id, suffix));
    expect(denied.status).toBe(404); expect(denied.body).toMatchObject({ code: 'channel_not_found' });
  }
  const { page } = await meet();
  await signIn(page, world, outsider.token, outsider.principal.name);
  await openChannel(page, 'nets-demo');
  await expect(page.getByText(net.body, { exact: true })).toHaveCount(0);
  await expect(page.getByText(whisper.body, { exact: true })).toHaveCount(0);
  await expect(page.getByRole('dialog', { name: /Who reacted/ })).toHaveCount(0);
  // #1005 disables admission of temporary guests in this checkout. Exercise
  // the actual door rather than pretending an ordinary fixture member is a guest.
  const guest = await call(world, world.tokens.operator, 'POST', '/v1/join/guest', {});
  expect(guest.status).toBe(403); expect(guest.body).toMatchObject({ code: 'guests_disabled' });
});

test('reactor pages are bounded, moderator removals require confirmation, and revocation clears controls', async ({ meet, world, secrets }) => {
  const name = unique('pages');
  const made = await ok(world, world.tokens.operator, 'POST', '/v1/channels', createChannelResponseV1, { name, visibility: 'private' });
  const channel = made.channel.name;
  const reader = await human(world, secrets, channel);
  const message = await post(world, reader.token, channel, unique('pagination'));
  // Two rows suffice to exercise a real cursor with a one-row page, without
  // creating fifty identities or exhausting the reaction write bucket.
  const other = await human(world, secrets, channel);
  for (const token of [reader.token, other.token]) await ok(world, token, 'PUT', path(channel, message.id, '👍'), reactionSummaryV1);
  const first = await ok(world, reader.token, 'GET', `${path(channel, message.id, '👍')}?limit=1`, listReactorsResponseV1);
  expect(first.reactors).toHaveLength(1); expect(first.next_after).toBeGreaterThan(0);
  const second = await ok(world, reader.token, 'GET', `${path(channel, message.id, '👍')}?limit=1&after=${String(first.next_after ?? 0)}`, listReactorsResponseV1);
  expect(second.reactors).toHaveLength(1); expect(second.reactors[0]?.principal_id).not.toBe(first.reactors[0]?.principal_id);
  // Give the reader the manager class, then exercise the browser's confirmation.
  expect((await call(world, world.tokens.operator, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(reader.principal.id)}`, { manages: true })).status).toBe(204);
  const { page } = await meet(); await signIn(page, world, reader.token, reader.principal.name); await openChannel(page, channel);
  const item = row(page, message.id);
  const who = item.getByRole('button', { name: 'Who reacted with thumbs up' });
  await expect(who).toHaveCSS('opacity', '0');
  await chip(item, 2).hover();
  await expect(who).toHaveCSS('opacity', '1');
  await who.click();
  await page.getByRole('button', { name: 'Remove this reaction', exact: true }).first().click();
  await expect(page.getByText(/the person may react again/)).toBeVisible();
  await page.getByRole('button', { name: 'Confirm removal' }).click();
  await expect(chip(item, 1)).toBeVisible();
  expect((await call(world, world.tokens.operator, 'DELETE', `/v1/channels/${encodeURIComponent(channel)}/members/${String(reader.principal.id)}`)).status).toBe(204);
  await expect(page.getByRole('dialog', { name: 'Who reacted with thumbs up' })).toHaveCount(0);
  await expect(more(item)).toHaveCount(0);
});
