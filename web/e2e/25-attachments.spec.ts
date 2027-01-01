import { readFileSync } from 'node:fs';
import type { Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { fileAttachmentPayloadSchema, fileAttachmentV1 } from '../src/schema/file';
import type { MessageV2 } from '../src/schema/message';
import { listNetsResponseV1 } from '../src/schema/net';
import { attach, history, makeChannel, memberOf, post } from './api';
import { channelButton, credentialField, expect, expectFits, messages, openChannel, phones, signIn, statusLine, test as base } from './fixtures';
import { call, ok, type World } from './world';

const buffer = (globalThis as unknown as { Buffer: {
  from(value: string, encoding: 'base64'): Uint8Array<ArrayBuffer>;
  from(value: Uint8Array): Uint8Array<ArrayBuffer>;
} }).Buffer;
const png = buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR4nGNgAAIAAAUAAXpeqz8AAAAASUVORK5CYII=',
  'base64',
);
const pickerFile = { name: 'browser-image.png', mimeType: 'image/png', buffer: png };
const unique = (() => {
  let next = 0;
  return (label: string) => `a762-${label}-${Date.now().toString(36)}-${String(++next)}`;
})();

async function done(world: World, method: 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown): Promise<void> {
  const reply = await call(world, world.tokens.operator, method, path, body);
  if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)}`);
}

async function person(world: World, secrets: string[], name: string, channels: readonly string[] = []) {
  const made = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name });
  const issued = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(issued.token);
  for (const channel of channels) await done(world, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(made.principal.id)}`);
  return { id: made.principal.id, name, token: issued.token, credentialId: issued.credential.id };
}

const test = base.extend<{ uploadRoom: { channel: string; author: Awaited<ReturnType<typeof person>> } }>({
  uploadRoom: async ({ world, secrets }, use) => {
    const channel = unique('upload');
    await makeChannel(world, channel);
    const author = await person(world, secrets, unique('author'), [channel]);
    await use({ channel, author });
  },
});

function fileIds(message: MessageV2): number[] {
  if (message.payload?.schema !== fileAttachmentPayloadSchema) throw new Error('message has no file attachment payload');
  const problems = fileAttachmentV1(message.payload.data);
  if (problems.length > 0) throw new Error(problems.join('; '));
  return (message.payload.data as { file_ids: number[] }).file_ids;
}

async function expectDenied(world: World, token: string, id: number, status = 404): Promise<void> {
  expect((await call(world, token, 'GET', `/v2/files/${String(id)}/meta`)).status).toBe(status);
  expect((await call(world, token, 'GET', `/v2/files/${String(id)}`)).status).toBe(status);
}

function fileRequests(page: Page): string[] {
  const seen: string[] = [];
  page.on('request', (request) => {
    if (request.method() === 'GET' && /^\/v2\/files\/\d+(?:\/meta)?$/.test(new URL(request.url()).pathname)) seen.push(request.url());
  });
  return seen;
}

function requestedFileIds(requests: readonly string[]): Set<number> {
  return new Set(requests.map((url) => Number(/^\/v2\/files\/(\d+)(?:\/meta)?$/.exec(new URL(url).pathname)?.[1])));
}

async function trackObjectURLs(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const active = new Set<string>();
    const create = URL.createObjectURL.bind(URL);
    const revoke = URL.revokeObjectURL.bind(URL);
    URL.createObjectURL = (blob: Blob) => {
      const url = create(blob);
      active.add(url);
      return url;
    };
    URL.revokeObjectURL = (url: string) => {
      active.delete(url);
      revoke(url);
    };
    Object.assign(window, { attachmentObjectURLs: active });
  });
}

function activeObjectURLs(page: Page): Promise<number> {
  return page.evaluate(() => (window as unknown as { attachmentObjectURLs: Set<string> }).attachmentObjectURLs.size);
}

function activeDraftObjectURLs(page: Page): Promise<number> {
  return page.evaluate(() => {
    const active = (window as unknown as { attachmentObjectURLs: Set<string> }).attachmentObjectURLs;
    return [...document.querySelectorAll<HTMLImageElement>('li.draft-attachment img')].filter((img) => active.has(img.src)).length;
  });
}

async function pasteFiles(page: Page, files: readonly { name: string; type: string; bytes: Uint8Array<ArrayBuffer> }[], box: string): Promise<void> {
  const incoming = files.map((file) => ({ ...file, bytes: Array.from(file.bytes) }));
  await page.getByLabel(box).evaluate((textarea, files) => {
    const transfer = new DataTransfer();
    for (const file of files) transfer.items.add(new File([new Uint8Array(file.bytes)], file.name, { type: file.type }));
    textarea.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: transfer }));
  }, incoming);
}

async function dropFiles(page: Page, files: readonly { name: string; type: string; bytes: Uint8Array<ArrayBuffer> }[]): Promise<void> {
  const incoming = files.map((file) => ({ ...file, bytes: Array.from(file.bytes) }));
  await page.locator('form.composer').evaluate((form, files) => {
    const transfer = new DataTransfer();
    for (const file of files) transfer.items.add(new File([new Uint8Array(file.bytes)], file.name, { type: file.type }));
    form.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: transfer }));
  }, incoming);
}

function text(value: string): Uint8Array<ArrayBuffer> {
  return buffer.from(new TextEncoder().encode(value));
}

function pngWithDimensions(width: number, height: number): Uint8Array<ArrayBuffer> {
  const bytes = Uint8Array.from(png);
  const view = new DataView(bytes.buffer);
  view.setUint32(16, width);
  view.setUint32(20, height);
  return buffer.from(bytes);
}

async function jpeg(page: Page): Promise<Uint8Array<ArrayBuffer>> {
  const encoded = await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = 3;
    canvas.height = 2;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('no canvas');
    context.fillStyle = '#2b7';
    context.fillRect(0, 0, 3, 2);
    return canvas.toDataURL('image/jpeg').split(',')[1] ?? '';
  });
  return buffer.from(encoded, 'base64');
}

test('picker previews without uploading, sends a captioned image, and restores it from history', async ({ meet, world, uploadRoom: { channel, author } }) => {
  const { page } = await meet();
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  const composer = page.getByLabel(`Message #${channel}`);
  await expect(composer).toBeEnabled();
  const uploads: string[] = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/files')) uploads.push(request.url());
  });

  await page.getByLabel('Choose files').setInputFiles(pickerFile);
  await expect(page.getByRole('list', { name: 'Files to send' }).getByText('browser-image.png')).toBeVisible();
  expect(uploads).toEqual([]);
  const caption = unique('browser-caption');
  await composer.fill(caption);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(messages(page).getByText(caption)).toHaveCount(1);
  await expect(page.getByRole('button', { name: 'Enlarge browser-image.png' })).toBeVisible();
  expect(uploads).toHaveLength(1);

  const stored = (await history(world, author.token, channel)).filter((message) => message.body === caption);
  expect(stored).toHaveLength(1);
  expect(stored[0]?.payload).toEqual({ schema: 'conch.file_attachment.v1', data: { file_ids: [expect.any(Number)] } });
  await page.reload();
  await expect(messages(page).getByText(caption)).toHaveCount(1);
  await expect(page.getByRole('button', { name: 'Enlarge browser-image.png' })).toBeVisible();
});

test('image and text drafts survive channel and audience switches without uploading', async ({ meet, world, uploadRoom: { channel, author } }) => {
  const other = unique('drafts-other');
  await makeChannel(world, other);
  await memberOf(world, other, author.id, true);
  const { page } = await meet();
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  const composer = page.getByLabel(`Message #${channel}`);
  await expect(composer).toBeEnabled();
  const uploads: string[] = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/files')) uploads.push(request.url());
  });
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'switch.png' });
  await expect(page.getByText('switch.png')).toBeVisible();
  await composer.fill('unsent switch caption');

  await channelButton(page, other).click();
  await expect(page.getByLabel(`Message #${other}`)).toBeVisible();
  await expect(page.getByText('switch.png')).toHaveCount(0);
  await channelButton(page, channel).click();
  await expect(page.getByText('switch.png')).toBeVisible();
  await expect(composer).toHaveValue('unsent switch caption');

  await page.getByLabel('To:').selectOption({ label: 'Whisper to…' });
  await expect(page.getByText('switch.png')).toHaveCount(0);
  await page.getByLabel('To:').selectOption('channel');
  await expect(page.getByText('switch.png')).toBeVisible();
  await expect(composer).toHaveValue('unsent switch caption');
  expect(uploads).toEqual([]);
});

test('mobile picker sends an image-only message with a filename fallback', async ({ meet, world, uploadRoom: { channel, author } }) => {
  const { page } = await meet(phones[0][1]);
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  await expect(page.getByLabel(`Message #${channel}`)).toBeEnabled();
  const name = `${unique('mobile')}.png`;
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name });
  await expect(page.getByText(name)).toBeVisible();
  await expectFits(page, phones[0][0]);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(messages(page).getByText(name)).toHaveCount(1);
  await expect(page.getByRole('button', { name: `Enlarge ${name}` })).toBeVisible();
});

test('paste and drop share removable drafts, and a cancelled upload retries without duplicate posts', async ({ meet, world, uploadRoom: { channel, author } }) => {
  const { page } = await meet();
  await trackObjectURLs(page);
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  const composerLabel = `Message #${channel}`;
  const composer = page.getByLabel(composerLabel);
  await expect(composer).toBeEnabled();
  const ordinaryPaste = await composer.evaluate((textarea) => {
    const transfer = new DataTransfer();
    transfer.setData('text/plain', 'ordinary text');
    const event = new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: transfer });
    textarea.dispatchEvent(event);
    return event.defaultPrevented;
  });
  expect(ordinaryPaste).toBe(false);
  await expect(page.getByRole('list', { name: 'Files to send' })).toHaveCount(0);

  const drafts = page.getByRole('list', { name: 'Files to send' });
  await pasteFiles(page, [{ name: 'pasted.png', type: 'image/png', bytes: png }], composerLabel);
  await expect(drafts.getByText('pasted.png')).toBeVisible();
  await dropFiles(page, [{ name: 'dropped.png', type: 'image/png', bytes: png }]);
  await expect(drafts.getByText('dropped.png')).toBeVisible();
  await expect(drafts.locator('li.draft-attachment img')).toHaveCount(2);
  await expect.poll(() => activeDraftObjectURLs(page)).toBe(2);
  await page.locator('li.draft-attachment').filter({ hasText: 'pasted.png' }).getByRole('button', { name: /^Remove / }).click();
  await expect(page.getByText('pasted.png')).toHaveCount(0);
  await expect.poll(() => activeDraftObjectURLs(page)).toBe(1);

  let uploads = 0;
  let release = () => {};
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const files = `**/v2/channels/${channel}/files*`;
  await page.route(files, async (route) => {
    uploads++;
    if (uploads === 1) await gate;
    await route.abort('connectionreset').catch(() => undefined);
  });
  const body = unique('cancel-retry');
  await composer.fill(body);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByLabel('To:')).toBeDisabled();
  await page.getByRole('button', { name: 'Cancel upload of dropped.png' }).click();
  await expect(page.getByText('Upload cancelled.')).toBeVisible();
  await expect(page.getByLabel('To:')).toBeEnabled();
  release();
  await page.unroute(files);
  await page.getByRole('button', { name: 'Retry upload of dropped.png' }).click();
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
  await expect(page.getByRole('progressbar')).toHaveCount(0);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(messages(page).getByRole('listitem').filter({ hasText: body }).filter({ hasText: 'Sent' })).toHaveCount(1);
  expect((await history(world, author.token, channel)).filter((message) => message.body === body)).toHaveLength(1);
  expect(uploads).toBe(1);
});

test('content that fails the image check goes as a file with no preview', async ({ meet, world, uploadRoom: { channel, author } }) => {
  const { page } = await meet();
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  const composer = page.getByLabel(`Message #${channel}`);
  await expect(composer).toBeEnabled();
  const picker = page.getByLabel('Choose files');
  const alert = page.locator('form.composer').getByRole('alert');
  const rejected = [
    { name: 'script.svg', mimeType: 'image/png', buffer: text('<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>') },
    { name: 'page.html', mimeType: 'image/jpeg', buffer: text('<html><img src=x onerror=alert(1)></html>') },
    { name: 'moving.gif', mimeType: 'image/gif', buffer: text('GIF89a') },
    { name: 'modern.webp', mimeType: 'image/webp', buffer: text('RIFF0000WEBPVP8 ') },
    { name: 'short.png', mimeType: 'image/png', buffer: png.slice(0, 20) },
    { name: 'axis.png', mimeType: 'image/png', buffer: pngWithDimensions(8193, 1) },
    { name: 'pixels.png', mimeType: 'image/png', buffer: pngWithDimensions(5000, 5001) },
    { name: 'decoder.png', mimeType: 'image/png', buffer: png.slice(0, 33) },
  ];
  for (const file of rejected) {
    await picker.setInputFiles(file);
    const item = page.getByRole('list', { name: 'Files to send' }).getByRole('listitem').filter({ hasText: file.name });
    await expect(item).toBeVisible();
    await expect(item.locator('img')).toHaveCount(0);
    await expect(alert).toHaveCount(0);
    await item.getByRole('button', { name: `Remove ${file.name}` }).click();
    await expect(page.getByRole('list', { name: 'Files to send' })).toHaveCount(0);
  }

  const uploadTypes: (string | null)[] = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/files')) uploadTypes.push(request.headers()['content-type'] ?? null);
  });
  const spoofed = `${unique('spoofed')}.svg`;
  await picker.setInputFiles({ name: spoofed, mimeType: 'text/html', buffer: png });
  await expect(page.getByText(spoofed)).toBeVisible();
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByRole('button', { name: `Enlarge ${spoofed}` })).toBeVisible();
  expect(uploadTypes).toEqual(['image/png']);

  const oversized = new Uint8Array(10 * 1024 * 1024 + 1);
  oversized.set(png);
  const largeName = `${unique('server-large')}.png`;
  await picker.setInputFiles({ name: largeName, mimeType: 'image/png', buffer: buffer.from(oversized) });
  await expect(page.getByText(largeName)).toBeVisible();
  const largeCaption = unique('large-caption');
  await composer.fill(largeCaption);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByRole('alert', { name: '' }).filter({ hasText: `${largeName} is too large: this server takes files up to 10 MB.` })).toBeVisible();
  await expect(composer).toHaveValue(largeCaption);
  await expect(page.getByText(largeName, { exact: true })).toBeVisible();
  await page.getByRole('button', { name: `Remove ${largeName}` }).click();

  await page.route(`**/v2/channels/${channel}/files*`, async (route) => {
    await route.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ code: 'uploads_disabled', message: 'file uploads are disabled on this server' }) });
  });
  const disabledName = `${unique('disabled')}.png`;
  await picker.setInputFiles({ name: disabledName, mimeType: 'image/png', buffer: png });
  const disabledCaption = unique('disabled-caption');
  await composer.fill(disabledCaption);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByText(`${disabledName}: File uploads are disabled on this server.`)).toBeVisible();
  await expect(composer).toHaveValue(disabledCaption);
  await expect(page.getByText(disabledName, { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: `Retry upload of ${disabledName}` })).toBeVisible();
});

test('uncertain sends reconcile across complete history walks and never duplicate a post or upload', async ({ meet, secrets, world, uploadRoom: { channel, author } }) => {
  const peer = await person(world, secrets, unique('peer'), [channel]);
  const { page } = await meet();
  await signIn(page, world, author.token, author.name);
  await openChannel(page, channel);
  const composer = page.getByLabel(`Message #${channel}`);
  const log = messages(page);
  const rows = log.getByRole('listitem');
  await expect(composer).toBeEnabled();
  let uploads = 0;
  await page.route(`**/v2/channels/${channel}/files*`, async (route) => {
    uploads++;
    await route.continue();
  });
  const first = unique('lost-before-post');
  const posts = `**/v2/channels/${channel}/messages*`;
  await page.route(posts, async (route) => {
    if (route.request().method() === 'POST' && route.request().postData()?.includes(first) === true) await route.abort('connectionreset');
    else await route.continue();
  });
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'uncertain.png' });
  await composer.fill(first);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  const firstRow = rows.filter({ has: page.getByText(first, { exact: true }) });
  await expect(firstRow).toContainText('Not confirmed: check the conversation before retrying');
  expect((await history(world, author.token, channel)).filter((message) => message.body === first)).toHaveLength(0);
  // More than one page of history must arrive while the send is unconfirmed.
  const peerHistory = unique('peer-history');
  const historyCount = 105;
  for (let n = 1; n <= historyCount; n++) await post(world, peer.token, channel, `${peerHistory}-${String(n)}`);
  await expect(log.getByText(`${peerHistory}-${String(historyCount)}`, { exact: true })).toBeVisible();

  await page.unroute(posts);
  const retry = firstRow.getByRole('button', { name: 'Retry', exact: true });
  await expect(retry).toBeVisible();
  await retry.click();
  await expect(firstRow).toHaveCount(1);
  await expect(firstRow.getByText('Sent', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Enlarge uncertain.png' })).toBeVisible();
  expect((await history(world, author.token, channel)).filter((message) => message.body === first)).toHaveLength(1);
  await expect.poll(() => uploads).toBe(1);

  const second = unique('lost-after-post');
  let answered = 0;
  await page.route(posts, async (route) => {
    if (route.request().method() === 'POST' && route.request().postData()?.includes(second) === true) {
      answered++;
      await route.fetch();
      await route.abort('connectionreset');
    } else await route.continue();
  });
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'uncertain-after.png' });
  await composer.fill(second);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  const secondRow = rows.filter({ has: page.getByText(second, { exact: true }) });
  await expect(secondRow).toHaveCount(1);
  await expect(secondRow.getByText('Sent', { exact: true })).toBeVisible();
  await page.unroute(posts);
  expect(answered).toBe(1);
  expect((await history(world, author.token, channel)).filter((message) => message.body === second)).toHaveLength(1);
  await expect.poll(() => uploads).toBe(2);
});

test('two clients deliver only authorized previews to members, nets and whispers', async ({ meet, secrets, world }) => {
  const channel = unique('private');
  await done(world, 'POST', '/v0/channels', { name: channel });
  const sender = await person(world, secrets, unique('sender'), [channel]);
  const member = await person(world, secrets, unique('member'), [channel]);
  const wrong = await person(world, secrets, unique('wrong'), [channel]);
  const outsider = await person(world, secrets, unique('outsider'));
  await done(world, 'POST', `/v1/channels/${encodeURIComponent(channel)}/nets`, { name: 'blue' });
  const nets = await ok(world, world.tokens.operator, 'GET', `/v1/channels/${encodeURIComponent(channel)}/nets`, listNetsResponseV1);
  const net = nets.nets.find((candidate) => candidate.name === 'blue');
  if (net === undefined) throw new Error('the private net was not created');
  for (const id of [sender.id, member.id]) await done(world, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/nets/blue/members/${String(id)}`, { role: 'member' });

  const wide = await attach(world, sender.token, channel, unique('wide-before'), [{ filename: 'wide.png', mediaType: 'image/png', bytes: png }]);
  const netMessage = await attach(world, sender.token, channel, unique('net-before'), [{ filename: 'net.png', mediaType: 'image/png', bytes: png }], { kind: 'net', net_id: net.id });
  const whisper = await attach(world, sender.token, channel, unique('whisper-before'), [{ filename: 'whisper.png', mediaType: 'image/png', bytes: png }], { kind: 'principals', principal_ids: [member.id] });

  const senderPage = (await meet()).page;
  const memberPage = (await meet()).page;
  const wrongPage = (await meet()).page;
  const outsiderPage = (await meet()).page;
  const wrongReads = fileRequests(wrongPage);
  const outsiderReads = fileRequests(outsiderPage);
  await Promise.all([
    signIn(senderPage, world, sender.token, sender.name),
    signIn(memberPage, world, member.token, member.name),
    signIn(wrongPage, world, wrong.token, wrong.name),
    signIn(outsiderPage, world, outsider.token, outsider.name),
  ]);
  for (const page of [senderPage, memberPage, wrongPage]) await channelButton(page, channel).click();

  for (const body of [wide.body, netMessage.body, whisper.body]) {
    await expect(messages(memberPage).getByText(body)).toBeVisible();
    await expect(messages(wrongPage).getByText(body)).toHaveCount(wide.body === body ? 1 : 0);
  }
  await expect(memberPage.getByRole('button', { name: 'Enlarge wide.png' })).toBeVisible();
  await expect(memberPage.getByRole('button', { name: 'Enlarge net.png' })).toBeVisible();
  await expect(memberPage.getByRole('button', { name: 'Enlarge whisper.png' })).toBeVisible();
  await expect(wrongPage.getByRole('button', { name: 'Enlarge wide.png' })).toBeVisible();
  await expect(wrongPage.getByRole('button', { name: /Enlarge (net|whisper)\.png/ })).toHaveCount(0);
  await expect(channelButton(outsiderPage, channel)).toHaveCount(0);

  for (const id of fileIds(wide)) await expectDenied(world, outsider.token, id);
  for (const message of [netMessage, whisper]) {
    for (const id of fileIds(message)) await expectDenied(world, wrong.token, id);
  }
  for (const message of [wide, netMessage, whisper]) {
    for (const id of fileIds(message)) await expectDenied(world, outsider.token, id);
  }

  const after = unique('wide-after');
  await senderPage.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'after.png' });
  await senderPage.getByLabel(`Message #${channel}`).fill(after);
  await senderPage.getByRole('button', { name: 'Send', exact: true }).click();
  for (const page of [memberPage, wrongPage]) {
    await expect(messages(page).getByText(after)).toBeVisible();
    await expect(page.getByRole('button', { name: 'Enlarge after.png' })).toBeVisible();
  }
  const stored = (await history(world, sender.token, channel)).find((message) => message.body === after);
  if (stored === undefined) throw new Error('the after-watermark message was not stored');
  for (const id of fileIds(stored)) await expectDenied(world, outsider.token, id);
  const wrongIds = requestedFileIds(wrongReads);
  expect(fileIds(netMessage).concat(fileIds(whisper)).some((id) => wrongIds.has(id))).toBe(false);
  const outsiderIds = requestedFileIds(outsiderReads);
  expect([wide, netMessage, whisper, stored].flatMap(fileIds).some((id) => outsiderIds.has(id))).toBe(false);
});

test('revocation clears cached previews and a second credential restores the complete interrupted draft', async ({ meet, secrets, world }) => {
  const channel = unique('revoked');
  await done(world, 'POST', '/v0/channels', { name: channel });
  const first = await person(world, secrets, unique('revoked-person'), [channel]);
  const second = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(first.id)}/credentials`, createCredentialResponseV1, { label: 'second' });
  secrets.push(second.token);
  await attach(world, first.token, channel, unique('existing'), [{ filename: 'existing.png', mediaType: 'image/png', bytes: png }]);

  const { page } = await meet();
  await trackObjectURLs(page);
  await signIn(page, world, first.token, first.name);
  await channelButton(page, channel).click();
  await expect(page.getByRole('button', { name: 'Enlarge existing.png' })).toBeVisible();
  await expect.poll(() => activeObjectURLs(page)).toBe(1);
  const caption = unique('restore-caption');
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'restored.png' });
  await page.getByLabel(`Message #${channel}`).fill(caption);
  let release = () => {};
  const gate = new Promise<void>((resolve) => { release = resolve; });
  await page.route(`**/v2/channels/${channel}/files*`, async (route) => {
    await gate;
    await route.abort('connectionreset').catch(() => undefined);
  });
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Cancel upload of restored.png' })).toBeVisible();

  await page.getByRole('button', { name: 'Enlarge existing.png' }).click();
  await done(world, 'DELETE', `/v1/credentials/${String(first.credentialId)}`);
  await expect((await credentialField(page))).toBeVisible({ timeout: 45_000 });
  await expect.poll(() => activeObjectURLs(page)).toBe(0);
  const historyMessage = (await history(world, second.token, channel)).find((message) => message.payload !== undefined);
  if (historyMessage === undefined) throw new Error('the history attachment was not stored');
  for (const id of fileIds(historyMessage)) await expectDenied(world, first.token, id, 401);
  release();
  await page.unroute(`**/v2/channels/${channel}/files*`);

  await (await credentialField(page)).fill(second.token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await expect(statusLine(page)).toContainText(first.name);
  await expect(statusLine(page)).toContainText('Connected');
  await channelButton(page, channel).click();
  await expect(page.getByLabel(`Message #${channel}`)).toHaveValue(caption);
  await expect(page.getByText('restored.png')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Cancel upload of restored.png' })).toHaveCount(0);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(messages(page).getByRole('listitem').filter({ hasText: caption }).filter({ hasText: 'Sent' })).toHaveCount(1);
  expect((await history(world, second.token, channel)).filter((message) => message.body === caption)).toHaveLength(1);
});

test('changing server origin invalidates an in-flight upload without retargeting or leaking the draft', async ({ meet, secrets, world }) => {
  const channel = unique('origin');
  await done(world, 'POST', '/v0/channels', { name: channel });
  const author = await person(world, secrets, unique('origin-person'), [channel]);
  const { page } = await meet();
  await signIn(page, world, author.token, author.name);
  await channelButton(page, channel).click();
  const caption = unique('origin-caption');
  // The picker takes files once the box is open; until then its button is off.
  await expect(page.getByLabel(`Message #${channel}`)).toBeEnabled();
  await page.getByLabel('Choose files').setInputFiles({ ...pickerFile, name: 'origin.png' });
  await page.getByLabel(`Message #${channel}`).fill(caption);
  let release = () => {};
  const gate = new Promise<void>((resolve) => { release = resolve; });
  await page.route(`**/v2/channels/${channel}/files*`, async (route) => {
    await gate;
    await route.abort('connectionreset').catch(() => undefined);
  });
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Cancel upload of origin.png' })).toBeVisible();
  const elsewhere = world.appUrl.replace('127.0.0.1', 'localhost');
  expect(elsewhere).not.toBe(world.appUrl);
  await page.goto(elsewhere);
  await expect((await credentialField(page))).toBeVisible();
  release();
  await page.unroute(`**/v2/channels/${channel}/files*`);
  await signIn(page, { appUrl: elsewhere }, author.token, author.name);
  await channelButton(page, channel).click();
  await expect(page.getByLabel(`Message #${channel}`)).toHaveValue('');
  await expect(page.getByText('origin.png')).toHaveCount(0);
  expect((await history(world, author.token, channel)).filter((message) => message.body === caption)).toHaveLength(0);
});

test('history decodes JPEG, rejects spoofed active content, revokes URLs and supports keyboard dialog operation', async ({ meet, secrets, world }) => {
  const channel = unique('decode');
  const other = unique('decode-other');
  for (const name of [channel, other]) await done(world, 'POST', '/v0/channels', { name });
  const author = await person(world, secrets, unique('decode-author'), [channel]);
  const reader = await person(world, secrets, unique('decode-reader'), [channel, other]);
  const { page } = await meet();
  await trackObjectURLs(page);
  await signIn(page, world, reader.token, reader.name);
  const jpegBytes = await jpeg(page);
  const jpgName = `${unique('decoded')}.jpg`;
  const svgName = `${unique('active-svg')}.png`;
  const htmlName = `${unique('active-html')}.jpg`;
  const hugeName = `${unique('huge-history')}.png`;
  await attach(world, author.token, channel, unique('jpeg-history'), [{ filename: jpgName, mediaType: 'image/png', bytes: jpegBytes }]);
  await attach(world, author.token, channel, unique('svg-history'), [{ filename: svgName, mediaType: 'image/png', bytes: text('<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>') }]);
  await attach(world, author.token, channel, unique('html-history'), [{ filename: htmlName, mediaType: 'image/jpeg', bytes: text('<html><script>alert(1)</script></html>') }]);
  await attach(world, author.token, channel, unique('dimensions-history'), [{ filename: hugeName, mediaType: 'image/png', bytes: pngWithDimensions(5000, 5001) }]);
  await channelButton(page, channel).click();
  const trigger = page.getByRole('button', { name: `Enlarge ${jpgName}` });
  await expect(trigger).toBeVisible();
  const decoded = page.locator('figure.attachment').filter({ hasText: jpgName }).locator('img[src^="blob:"]');
  await expect(decoded).toHaveJSProperty('naturalWidth', 3);
  await expect(decoded).toHaveJSProperty('naturalHeight', 2);
  for (const name of [svgName, htmlName, hugeName]) {
    const figure = page.locator('figure.attachment').filter({ hasText: name });
    await expect(figure).toContainText(name);
    await expect(figure.locator('.attachment-size')).toBeVisible();
    await expect(figure).not.toContainText('not supported');
    await expect(figure.getByRole('button', { name: 'Download' })).toBeVisible();
    await expect(figure.getByRole('button', { name: /Enlarge/ })).toHaveCount(0);
  }
  await expect.poll(() => activeObjectURLs(page)).toBe(1);

  await trigger.focus();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog', { name: jpgName });
  const close = dialog.getByRole('button', { name: 'Close' });
  const download = dialog.getByRole('button', { name: 'Download' });
  await expect(close).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(download).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(close).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(download).toBeFocused();
  const downloaded = page.waitForEvent('download');
  await page.keyboard.press('Enter');
  expect((await downloaded).suggestedFilename()).toBe(jpgName);
  await download.focus();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  await expect(trigger).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(close).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(dialog).toHaveCount(0);
  await expect(trigger).toBeFocused();
  await expect.poll(() => activeObjectURLs(page)).toBe(1);

  await channelButton(page, other).click();
  await expect.poll(() => activeObjectURLs(page)).toBe(0);
  await channelButton(page, channel).click();
  await expect(page.getByRole('button', { name: `Enlarge ${jpgName}` })).toBeVisible();
  await expect.poll(() => activeObjectURLs(page)).toBe(1);
  await page.reload();
  await expect(page.getByRole('button', { name: `Enlarge ${jpgName}` })).toBeVisible();
  await expect.poll(() => activeObjectURLs(page)).toBe(1);
});

test('any file is attached by picker, paste and drop, shows as a chip to others, and downloads byte for byte', async ({ meet, secrets, world }) => {
  const channel = unique('files');
  await done(world, 'POST', '/v0/channels', { name: channel });
  const sender = await person(world, secrets, unique('sender'), [channel]);
  const member = await person(world, secrets, unique('member'), [channel]);
  const senderPage = (await meet()).page;
  const memberPage = (await meet()).page;
  await Promise.all([signIn(senderPage, world, sender.token, sender.name), signIn(memberPage, world, member.token, member.name)]);
  await channelButton(senderPage, channel).click();
  await channelButton(memberPage, channel).click();

  const pdf = buffer.from(new TextEncoder().encode('%PDF-1.4\n% notes\n'.repeat(40)));
  const zip = buffer.from(Uint8Array.from([0x50, 0x4b, 0x03, 0x04, 0, 1, 2, 3, 250, 251, 252, 253]));
  const note = buffer.from(new TextEncoder().encode('plain text file\n'));
  const sha = async (bytes: Uint8Array<ArrayBuffer>) => Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)), (byte) => byte.toString(16).padStart(2, '0')).join('');

  await expect(senderPage.getByRole('button', { name: 'Attach', exact: true })).toBeVisible();
  await senderPage.getByLabel('Choose files').setInputFiles({ name: 'notes.pdf', mimeType: 'application/pdf', buffer: pdf });
  await pasteFiles(senderPage, [{ name: 'bundle.zip', type: 'application/zip', bytes: zip }], `Message #${channel}`);
  await dropFiles(senderPage, [{ name: 'readme.txt', type: 'text/plain', bytes: note }]);
  const drafts = senderPage.getByRole('list', { name: 'Files to send' });
  for (const name of ['notes.pdf', 'bundle.zip', 'readme.txt']) await expect(drafts.getByText(name)).toBeVisible();
  await expect(drafts.locator('img')).toHaveCount(0);
  await expect(senderPage.locator('form.composer').getByRole('alert')).toHaveCount(0);

  const body = unique('files-caption');
  await senderPage.getByLabel(`Message #${channel}`).fill(body);
  await senderPage.getByRole('button', { name: 'Send', exact: true }).click();

  const expected = new Map([['notes.pdf', await sha(pdf)], ['bundle.zip', await sha(zip)], ['readme.txt', await sha(note)]]);
  for (const page of [senderPage, memberPage]) {
    await expect(messages(page).getByText(body)).toBeVisible();
    for (const [name, digest] of expected) {
      const chip = page.locator('figure.attachment-file').filter({ hasText: name });
      await expect(chip).toBeVisible();
      await expect(chip.locator('.attachment-size')).toBeVisible();
      await expect(chip).not.toContainText('not supported');
      const [download] = await Promise.all([page.waitForEvent('download'), chip.getByRole('button', { name: 'Download' }).click()]);
      expect(download.suggestedFilename()).toBe(name);
      expect(await sha(buffer.from(readFileSync(await download.path())))).toBe(digest);
    }
  }
});
