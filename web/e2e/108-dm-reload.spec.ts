import type { Page, Request } from '@playwright/test';
import { listDMMessagesResponseV1, openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1, type DMFileV1, type PostDMMessageRequestV1 } from '../src/schema/generated';
import { makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, openCommunityMembers, showView, signInWithPassword, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

const personStream = /\/v1\/events\/person\/ws(\?|$)/;
const storageKey = 'conch.web.drafts';
const storedText = (page: Page) => page.evaluate((key) => sessionStorage.getItem(key), storageKey);

async function seed(world: World, secrets: string[]) {
  const room = `dm-reload-${Date.now().toString(36)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(code);
  const redeem = async (suffix: string) => {
    const person = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: `${room}-${suffix}`, password: accountPassword });
    secrets.push(person.token);
    return person;
  };
  const author = await redeem('author');
  const peer = await redeem('peer');
  const { conversation } = await ok(world, author.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  return { author, peer, path: `/v1/dms/${String(conversation.id)}/messages`, conversation: conversation.id };
}

async function openDm(page: Page, peer: string) {
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer}\\b`) }).click();
  return page.getByRole('region', { name: `Conversation with ${peer}` });
}

async function signOut(page: Page) {
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  await page.getByRole('button', { name: 'Sign out', exact: true }).click();
  await page.getByRole('group', { name: /^Sign out of this browser\?/ }).getByRole('button', { name: 'Yes, sign out', exact: true }).click();
}

test('#3920 two quick direct messages are stored in the order they were sent', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer, path } = await seed(world, secrets);
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const dm = await openDm(page, peer.principal.name);
  const first = 'First line';
  const second = 'Second line';
  const replies: string[] = [];

  await page.route((url) => url.pathname === path, async (route) => {
    if (route.request().method() !== 'POST') return route.continue();
    const { body } = route.request().postDataJSON() as PostDMMessageRequestV1;
    if (body === first) await new Promise((resolve) => setTimeout(resolve, 1000));
    const response = await route.fetch();
    replies.push(body);
    await route.fulfill({ response });
  });

  const box = dm.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  for (const body of [first, second]) {
    await box.fill(body);
    await box.press('Enter');
  }
  await expect.poll(() => replies.length).toBe(2);
  const { messages } = await ok(world, peer.token, 'GET', `${path}?order=asc`, listDMMessagesResponseV1);
  expect(messages.map((message) => message.body)).toEqual([first, second]);
  expect(replies).toEqual([first, second]);
});

test('#3919 typing in a DM through a real break keeps the draft until Send', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer, path } = await seed(world, secrets);
  const { page, context } = await meet();
  await page.addInitScript(() => {
    const sockets: WebSocket[] = [];
    window.WebSocket = class extends WebSocket {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        sockets.push(this);
      }
    };
    Object.assign(window, { closeStreams: () => {
      for (const socket of sockets.splice(0)) socket.close();
    } });
  });
  const personOpen = page.waitForEvent('websocket', { predicate: (ws) => personStream.test(ws.url()) });
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const dm = await openDm(page, peer.principal.name);
  const box = dm.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  const send = dm.getByRole('button', { name: 'Send', exact: true });
  const first = 'Will you be ';
  const rest = 'here tomorrow?';
  let posts = 0;
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === path) posts++;
  });
  await box.click();
  await page.keyboard.type(first);
  await expect(send).toBeEnabled();
  const personClosed = (await personOpen).waitForEvent('close');
  await context.setOffline(true);
  await page.evaluate(() => { (window as unknown as { closeStreams: () => void }).closeStreams(); });
  await personClosed;
  await expect(statusLine(page)).toContainText('Reconnecting');
  await page.keyboard.type(rest);
  await expect(box).toBeFocused();
  await expect(box).toHaveValue(first + rest);
  await page.keyboard.press('Enter');
  await expect(box).toBeFocused();
  await expect(box).toHaveValue(first + rest);
  await expect(send).toBeDisabled();
  await expect(dm.getByRole('alert')).toHaveText('Not sent yet. Sending is paused until the server is back. Your draft is kept.');
  expect(posts).toBe(0);

  await context.setOffline(false);
  await expect(dm.getByRole('alert')).toHaveText('The server is back. Your message is not sent yet: send it again.');
  await expect(box).toBeFocused();
  await expect(box).toHaveValue(first + rest);
  const history = async () => (await ok(world, author.token, 'GET', path, listDMMessagesResponseV1)).messages.map(({ body }) => body);
  expect(await history()).toEqual([]);
  expect(posts).toBe(0);
  await send.click();
  await expect(box).toHaveValue('');
  await expect.poll(history).toEqual([first + rest]);
  expect(posts).toBe(1);
});

test('#3896 restores a DM draft and unconfirmed sends without posting again', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer, path } = await seed(world, secrets);
  const { page } = await meet();
  await page.routeWebSocket(personStream, () => undefined);
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const dm = await openDm(page, peer.principal.name);
  const composer = dm.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  const send = dm.getByRole('button', { name: 'Send', exact: true });
  const row = (text: string, transcript = dm) => transcript.getByRole('listitem').filter({ hasText: text });
  const history = async () => (await ok(world, author.token, 'GET', path, listDMMessagesResponseV1)).messages.map((message) => message.body);
  await expect(dm.getByText('No messages yet.')).toBeVisible();

  const arrived = 'The answer was lost after delivery.';
  const undelivered = 'The answer was lost before delivery.';
  const failed = 'The server refused this send.';
  const nonces = new Map<string, string>();
  await page.route((url) => url.pathname === path.replace(/\/messages$/, '/changes'), (route) => route.abort());
  await page.route((url) => url.pathname === path, async (route) => {
    if (route.request().method() !== 'POST') return route.abort();
    const data = route.request().postDataJSON() as PostDMMessageRequestV1;
    nonces.set(data.body, data.client_nonce);
    if (data.body === failed) return route.fulfill({ status: 429 });
    if (data.body === arrived) await route.fetch();
    await route.abort();
  });
  for (const body of [arrived, undelivered]) {
    await composer.fill(body);
    await send.click();
    await expect(row(body)).toContainText('Not confirmed');
  }
  await composer.fill(failed);
  await send.click();
  await expect(row(failed)).toContainText('Not sent');
  expect(await history()).toEqual([arrived]);
  await composer.fill('Still writing this one.');

  await page.unrouteAll({ behavior: 'wait' });
  await page.routeWebSocket(personStream, (ws) => { ws.connectToServer(); });
  await page.reload();
  await openDm(page, peer.principal.name);
  await expect(composer).toHaveValue('Still writing this one.');
  await expect(row(arrived)).toHaveCount(1);
  await expect(row(arrived)).not.toContainText('Not confirmed');
  await expect(row(undelivered)).toContainText('Not confirmed');
  await expect(row(failed)).toContainText('Failed');
  expect(await history()).toEqual([arrived]);

  // Opening with an opener copies sessionStorage, as duplicating a tab does.
  const opened = page.waitForEvent('popup');
  await page.evaluate((url) => { window.open(url, '_blank'); }, world.appUrl);
  const copy = await opened;
  const copied = await openDm(copy, peer.principal.name);
  await expect(copied.getByRole('textbox')).toHaveValue('Still writing this one.');
  await expect(row(undelivered, copied)).toContainText('Not confirmed');

  // Hold both POSTs until each tab has clicked Retry, before either can see
  // the other's delivery. Both requests still reach the real server.
  let release = () => {};
  const both = new Promise<void>((resolve) => { release = resolve; });
  const retries: string[] = [];
  const match = (url: URL) => url.pathname === path;
  for (const tab of [page, copy]) {
    await tab.route(match, async (route) => {
      if (route.request().method() !== 'POST') return route.continue();
      const data = route.request().postDataJSON() as PostDMMessageRequestV1;
      retries.push(data.client_nonce);
      if (retries.length === 2) release();
      await both;
      await route.continue();
    });
  }
  const replies = [page, copy].map((tab) => tab.waitForResponse((response) =>
    response.request().method() === 'POST' && match(new URL(response.url()))));
  try {
    await row(undelivered).getByRole('button', { name: 'Retry', exact: true }).click();
    await row(undelivered, copied).getByRole('button', { name: 'Retry', exact: true }).click();
  } finally {
    release();
  }
  expect((await Promise.all(replies)).map((response) => response.status()).sort()).toEqual([200, 201]);
  expect(retries).toEqual([nonces.get(undelivered), nonces.get(undelivered)]);
  expect((await history()).sort()).toEqual([arrived, undelivered].sort());

  await page.unroute(match);
  const resumed = page.waitForRequest((request) => request.method() === 'POST' && match(new URL(request.url())));
  await row(failed).getByRole('button', { name: 'Retry', exact: true }).click();
  const request = await resumed;
  expect((request.postDataJSON() as PostDMMessageRequestV1).client_nonce).toBe(nonces.get(failed));
  expect((await request.response())?.status()).toBe(201);
});

test('#3896 restores uploaded files and the original edit text, and keeps a retry the server refuses', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer, path, conversation } = await seed(world, secrets);
  const original = await ok(world, author.token, 'POST', path, postDMMessageResponseV1, { body: 'The first version.', client_nonce: crypto.randomUUID() });
  const editPath = `${path}/${String(original.message.id)}`;
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const dm = await openDm(page, peer.principal.name);
  const composer = dm.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  const send = dm.getByRole('button', { name: 'Send', exact: true });
  const filePath = `/v1/dms/${String(conversation)}/files`;
  const buffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;
  const upload = async (name: string) => {
    const response = page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === filePath);
    await dm.getByLabel('Attach a file').setInputFiles({ name, mimeType: 'text/plain', buffer: buffer.from('Private file contents.') });
    await expect(dm.getByRole('button', { name: `Remove ${name}` })).toBeVisible();
    const result = await response;
    expect(result.ok()).toBe(true);
    return await result.json() as DMFileV1;
  };
  const first = await upload('first-upload.txt');
  const second = await upload('second-upload.txt');
  const lostPost = (url: URL) => url.pathname === path;
  await page.route(lostPost, (route) => route.request().method() === 'POST' ? route.abort() : route.continue());
  const firstPost = page.waitForRequest((request) => request.method() === 'POST' && lostPost(new URL(request.url())));
  await send.click();
  const body = 'first-upload.txt, second-upload.txt';
  const sent = (await firstPost).postDataJSON() as PostDMMessageRequestV1;
  expect(sent).toEqual({ body, file_ids: [first.id, second.id], client_nonce: expect.any(String) });
  const pending = dm.getByRole('listitem').filter({ hasText: body });
  await expect(pending).toContainText('Not confirmed');

  await composer.fill('A different message in progress.');
  await upload('kept-upload.txt');
  const row = dm.getByRole('listitem').filter({ hasText: 'The first version.' });
  await row.getByRole('button', { name: /^More actions for/ }).click();
  await page.getByRole('menuitem', { name: 'Edit', exact: true }).click();
  const editor = dm.getByRole('textbox', { name: 'Edit message' });
  await editor.fill('My unsaved edit.');
  const stored = await storedText(page);
  expect(stored).toContain(body);
  expect(stored).not.toMatch(/kept-upload\.txt|Private file contents/);

  // Using the upload in another message makes it unattachable, the same
  // refusal the server returns for an expired upload.
  await ok(world, author.token, 'POST', path, postDMMessageResponseV1, {
    body: 'The upload was used elsewhere.', client_nonce: crypto.randomUUID(), file_ids: [first.id],
  });
  expect((await call(world, author.token, 'PATCH', editPath, { body: 'A newer version.' })).status).toBe(200);
  await page.unroute(lostPost);
  let automaticPosts = 0;
  const countPosts = (request: Request) => {
    if (request.method() === 'POST' && [path, filePath].includes(new URL(request.url()).pathname)) automaticPosts++;
  };
  page.on('request', countPosts);
  await page.reload();
  await openDm(page, peer.principal.name);
  await expect(composer).toHaveValue('A different message in progress.');
  await expect(dm.getByRole('button', { name: 'Remove kept-upload.txt' })).toBeVisible();
  await expect(editor).toHaveValue('My unsaved edit.');
  await dm.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(dm.getByRole('region', { name: 'Newer message text' })).toHaveText('A newer version.');
  expect(automaticPosts).toBe(0);
  page.off('request', countPosts);

  const refused = page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === path);
  await pending.getByRole('button', { name: 'Retry', exact: true }).click();
  const response = await refused;
  expect(response.request().postDataJSON()).toEqual(sent);
  expect(response.status()).toBe(409);
  expect(await response.json()).toMatchObject({ code: 'dm_file_not_attachable' });
  await expect(pending.getByRole('alert')).toHaveText('The server refused an attachment. Check first-upload.txt, second-upload.txt.');
  await expect(pending.getByText(body, { exact: true })).toBeVisible();
  await expect(composer).toHaveValue('A different message in progress.');
});

test('#3896 sign-out clears DM text, but turning DMs off or hiding the conversation keeps it', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer, path } = await seed(world, secrets);
  await ok(world, author.token, 'POST', path, postDMMessageResponseV1, { body: 'A shared message.', client_nonce: crypto.randomUUID() });
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const first = await openDm(page, peer.principal.name);
  const box = first.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  const lostPost = (url: URL) => url.pathname === path;
  await page.route(lostPost, (route) => route.request().method() === 'POST' ? route.abort() : route.continue());
  await box.fill('Private pending message.');
  await first.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(first.getByRole('alert')).toContainText('Not confirmed');
  await box.fill('Private draft.');
  await expect.poll(() => page.evaluate((key) => sessionStorage.getItem(key), storageKey)).toContain('Private draft.');
  await signOut(page);
  await expect.poll(() => page.evaluate((key) => sessionStorage.getItem(key), storageKey)).toBeNull();
  await page.unroute(lostPost);

  await signInWithPassword(page, peer.principal.name);
  const other = await openDm(page, author.principal.name);
  const otherBox = other.getByRole('textbox', { name: `Message to ${author.principal.name}` });
  await expect(otherBox).toHaveValue('');
  await expect(other.getByRole('listitem')).toHaveText(/A shared message\./);
  await page.route(lostPost, (route) => route.request().method() === 'POST' ? route.abort() : route.continue());
  await otherBox.fill('My unconfirmed message.');
  await other.getByRole('button', { name: 'Send', exact: true }).click();
  const pending = other.getByRole('listitem').filter({ hasText: 'My unconfirmed message.' });
  await expect(pending).toContainText('Not confirmed');
  await page.unroute(lostPost);
  await otherBox.fill('My own draft.');

  // Keep the real inbox rows and turn off sending in the snapshot.
  const snapshot = (url: URL) => url.pathname === '/v1/dms/snapshot';
  await page.routeWebSocket(personStream, () => undefined);
  await page.route(snapshot, async (route) => {
    const response = await route.fetch();
    const inbox = await response.json() as { readonly dms_enabled: boolean };
    await route.fulfill({ response, json: { ...inbox, dms_enabled: false } });
  });
  await page.reload();
  await expect(page.getByRole('navigation', { name: 'Direct messages' }).getByText('Direct messages are off.')).toBeVisible();
  await expect.poll(() => page.evaluate((key) => sessionStorage.getItem(key), storageKey)).toContain('My own draft.');
  await page.unroute(snapshot);
  await page.routeWebSocket(personStream, (ws) => { ws.connectToServer(); });
  await page.reload();
  await openDm(page, author.principal.name);
  await expect(otherBox).toHaveValue('My own draft.');
  await expect(other.getByRole('listitem').filter({ hasText: 'A shared message.' })).toBeVisible();

  const hide = page.getByRole('button', { name: `Hide the conversation with ${author.principal.name}` });
  const hideDm = async () => {
    await hide.click();
    await expect(hide).toHaveCount(0);
    await expect(page.getByRole('navigation', { name: 'Direct messages' })).toContainText('No direct messages yet.');
  };
  const reopen = async () => {
    const members = page.getByRole('button', { name: 'Members', exact: true });
    if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
    const directory = await openCommunityMembers(page);
    await directory.getByRole('button', { name: `Message ${author.principal.name}`, exact: true }).click();
    await expect(otherBox).toHaveValue('My own draft.');
    await expect(pending).toContainText('Not confirmed');
  };
  await hideDm();
  await reopen();
  await hideDm();
  await page.reload();
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await expect(page.getByRole('navigation', { name: 'Direct messages' })).toContainText('No direct messages yet.');
  await reopen();
});

test('#3896 keeps DM text while sign-in is checked and when whoami omits the DM capability', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const { author, peer } = await seed(world, secrets);
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.principal.name);
  const dm = await openDm(page, peer.principal.name);
  const composer = dm.getByRole('textbox', { name: `Message to ${peer.principal.name}` });
  await composer.fill('Keep this while signing in.');
  const before = await storedText(page);
  expect(before).toContain('Keep this while signing in.');

  const whoami = (url: URL) => url.pathname === '/v1/whoami';
  let release = () => {};
  const checked = new Promise<void>((resolve) => { release = resolve; });
  await page.route(whoami, async (route) => {
    const response = await route.fetch();
    const principal = await response.json() as { capabilities?: unknown };
    delete principal.capabilities;
    await checked;
    await route.fulfill({ response, json: principal });
  });
  try {
    const request = page.waitForRequest((request) => whoami(new URL(request.url())));
    await page.reload();
    await request;
    expect(await storedText(page)).toBe(before);
  } finally {
    release();
  }
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await expect(page.getByRole('navigation', { name: 'Direct messages' })).toContainText('Direct messages are unavailable here.');
  expect(await storedText(page)).toContain('Keep this while signing in.');
  // The page asks whoami more than once: let a held answer finish first.
  await page.unrouteAll({ behavior: 'wait' });
  await page.reload();
  await openDm(page, peer.principal.name);
  await expect(composer).toHaveValue('Keep this while signing in.');
});
