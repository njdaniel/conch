// Issue #3943: conchd drops an upload that no message carries after a while
// (--pending-upload-ttl) and then refuses the message that names it, with the
// same words as for one whose files a stored message carries already. The page
// says which of the two it is, and the message can go on.
//
// Uploads expire at a start of the server and every ten minutes after, so this
// spec has a conchd of its own, which it starts again with a very short
// lifetime. It is started here and stopped here.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { listDMMessagesResponseV1, openDMResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { history, makeChannel, makeMemberLink } from './api';
import { accountPassword, expect, expectFits, messages, openChannel, showView, signInWithPassword, statusLine, test } from './fixtures';
import { loadWorld, ok, repoRoot, safePath, type World } from './world';

let own: World | undefined;
let conchd: ChildProcess | undefined;
let dir = '';
let logs = 0;

function theWorld(): World {
  if (own === undefined) throw new Error('the expired-upload spec’s conchd did not start');
  return own;
}

async function serve(listen: string, ...flags: string[]): Promise<string> {
  const { root } = loadWorld();
  const logPath = join(dir, `conchd-${String(++logs)}.log`);
  const log = openSync(logPath, 'a');
  const child = spawn(join(root, 'bin', 'conchd'), ['serve', '--listen', listen, '--web-dir', join(repoRoot, 'web', 'dist'), '--data', join(dir, 'data'), ...flags], {
    cwd: dir, env: serverEnv(root), stdio: ['ignore', log, log],
  });
  closeSync(log);
  conchd = child;
  const deadline = Date.now() + 20_000;
  while (Date.now() < deadline && child.exitCode === null) {
    const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
    if (address !== undefined && await fetch(`http://${address}/healthz`, { signal: AbortSignal.timeout(2_000) }).then((res) => res.ok, () => false)) return address;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error(`the expired-upload spec’s conchd did not become healthy:\n${readFileSync(logPath, 'utf8')}`);
}

async function stop() {
  const child = conchd;
  if (child === undefined || child.exitCode !== null || child.signalCode !== null) return;
  const gone = new Promise<void>((resolve) => { child.once('exit', resolve); });
  child.kill('SIGTERM');
  await gone;
}

const serverEnv = (root: string) => ({ PATH: safePath(), HOME: dir, XDG_CONFIG_HOME: join(dir, 'config'), TMPDIR: join(root, 'tmp') });

// expireUploads starts the server again at the same address; it drops every
// pending upload as it starts, and no later one for ten minutes.
async function expireUploads() {
  await stop();
  await serve(new URL(theWorld().origin).host, '--pending-upload-ttl', '1ms');
}

test.beforeAll(async () => {
  const world = loadWorld();
  dir = join(world.root, `expired-upload-${String(Date.now())}`);
  mkdirSync(dir, { recursive: true });
  const boot = spawnSync(join(world.root, 'bin', 'conchd'), ['bootstrap-operator', '--data', join(dir, 'data'), '--name', 'uploads-owner'], {
    cwd: dir, env: serverEnv(world.root), encoding: 'utf8', timeout: 30_000,
  });
  if (boot.status !== 0) throw new Error(`conchd bootstrap-operator failed: ${boot.stderr}`);
  const origin = `http://${await serve('127.0.0.1:0')}`;
  own = { ...world, origin, appUrl: `${origin}/app/`, tokens: { ...world.tokens, operator: boot.stdout.trim() } };
});

test.afterAll(stop);

async function seed(secrets: string[]) {
  const world = theWorld();
  const room = `uploads-${Date.now().toString(36)}`;
  await makeChannel(world, room);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [room] });
  secrets.push(world.tokens.operator, code);
  const redeem = async (suffix: string) => {
    const person = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: `${room}-${suffix}`, password: accountPassword });
    secrets.push(person.token);
    return { name: person.principal.name, id: person.principal.id, token: person.token };
  };
  return { world, room, author: await redeem('author'), peer: await redeem('peer') };
}

const buffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;
const notes = { name: 'notes.txt', mimeType: 'text/plain', buffer: buffer.from('These are my notes.') };
const longNotes = { ...notes, name: `notes-${'x'.repeat(90)}.txt` };
const choose = (page: Page, label: string, file = notes) => page.getByLabel(label, { exact: true }).setInputFiles(file);
const row = (page: Page, text: string) => messages(page).getByRole('listitem').filter({ hasText: text });

test('#3943 a channel message with an expired upload says so, and Retry uploads the file again and sends it once', async ({ meet, secrets }) => {
  const { world, room, author } = await seed(secrets);
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.name);
  await openChannel(page, room);
  const text = 'I need to send these notes.';
  await choose(page, 'Choose files', longNotes);
  await expect(page.getByRole('list', { name: 'Files to send' }).getByText(longNotes.name)).toBeVisible();
  await page.getByLabel(`Message #${room}`).fill(text);
  // The file is uploaded at Send; the message itself is lost on the way.
  const post = new RegExp(`/v2/channels/${room}/messages(\\?|$)`);
  await page.route(post, (route) => route.request().method() === 'POST' ? route.abort('connectionreset') : route.continue());
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(row(page, text)).toContainText('Not confirmed');
  await page.unroute(post);
  await expireUploads();
  await expect(statusLine(page)).toContainText('Connected');
  await row(page, text).getByRole('button', { name: 'Retry', exact: true }).click();

  await expect(row(page, text)).toContainText(`Not sent: ${longNotes.name} is no longer on the server. Retry uploads it again.`);
  expect((await history(world, author.token, room)).filter((message) => message.body === text)).toHaveLength(0);
  // A long file name wraps on a phone.
  await page.setViewportSize({ width: 360, height: 740 });
  const line = row(page, text).locator('.state.failed');
  const box = await line.boundingBox();
  expect(box === null ? null : box.x + box.width).toBeLessThanOrEqual(360);
  await expectFits(page, 'a message whose file has a long name');
  await row(page, text).getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(row(page, text)).toContainText('Sent');
  await expect(row(page, text)).toHaveCount(1);
  const stored = (await history(world, author.token, room)).filter((message) => message.body === text);
  expect(stored).toHaveLength(1);
  expect(stored[0]?.payload?.schema).toBe('conch.file_attachment.v1');
});

for (const how of ['changed', 'deleted'] as const) {
  test(`#3943 Retry asks for the file again when it was ${how} on the disk`, async ({ meet, secrets }) => {
    const { world, room, author } = await seed(secrets);
    const { page } = await meet();
    await page.goto(world.appUrl);
    await signInWithPassword(page, author.name);
    await openChannel(page, room);
    const path = join(dir, `${how}.txt`);
    writeFileSync(path, 'These are my notes.');
    await page.getByLabel('Choose files', { exact: true }).setInputFiles(path);
    const text = `My file will be ${how}.`;
    await page.getByLabel(`Message #${room}`).fill(text);
    const post = new RegExp(`/v2/channels/${room}/messages(\\?|$)`);
    await page.route(post, (route) => route.request().method() === 'POST' ? route.abort('connectionreset') : route.continue());
    await page.getByRole('button', { name: 'Send', exact: true }).click();
    await expect(row(page, text)).toContainText('Not confirmed');
    await page.unroute(post);
    await expireUploads();
    await expect(statusLine(page)).toContainText('Connected');
    await row(page, text).getByRole('button', { name: 'Retry', exact: true }).click();
    await expect(row(page, text)).toContainText('Retry uploads it again.');
    if (how === 'changed') writeFileSync(path, 'These are other notes, and longer.');
    else rmSync(path, { recursive: false, force: false });
    await row(page, text).getByRole('button', { name: 'Retry', exact: true }).click();
    await expect(page.getByText(`${how}.txt can’t be read any more. It may have been changed or deleted. Choose it again.`)).toBeVisible();
    await expect(row(page, text)).toContainText(`This tab no longer has ${how}.txt`);
    await expect(row(page, text).getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0);
  });
}

test('#3943 after a reload, a message that arrived is found and one that did not names the file to choose again', async ({ meet, secrets }) => {
  const { world, room, author } = await seed(secrets);
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.name);
  await openChannel(page, room);
  const posts: string[] = [];
  const arrived = 'The answer to this one was lost.';
  const undelivered = 'This one never left.';
  let cut = true;
  await page.route(new RegExp(`/v2/channels/${room}/messages(\\?|$)`), async (route) => {
    if (route.request().method() !== 'POST') return route.continue();
    const { body } = route.request().postDataJSON() as { body: string };
    posts.push(body);
    if (!cut) return route.continue();
    if (body === arrived) await route.fetch();
    return route.abort('connectionreset');
  });
  for (const text of [arrived, undelivered]) {
    await choose(page, 'Choose files');
    await expect(page.getByRole('list', { name: 'Files to send' }).getByText(notes.name)).toBeVisible();
    await page.getByLabel(`Message #${room}`).fill(text);
    await page.getByRole('button', { name: 'Send', exact: true }).click();
    await expect(row(page, text)).toHaveCount(1);
  }
  await expect(row(page, undelivered)).toContainText('Not confirmed');
  cut = false;

  const named = page.waitForResponse((res) => /\/v2\/files\/\d+\/meta$/.test(new URL(res.url()).pathname) && res.ok());
  await page.reload();
  await named;
  await expect(row(page, undelivered)).toContainText('Not confirmed');
  await expect(row(page, arrived)).toHaveCount(1);
  await expect(row(page, arrived)).not.toContainText('Not confirmed');
  await expireUploads();
  await expect(statusLine(page)).toContainText('Connected');
  await row(page, undelivered).getByRole('button', { name: 'Retry', exact: true }).click();

  await expect(row(page, undelivered)).toContainText('This tab no longer has notes.txt, and the server no longer has its upload. If the message is not in the conversation, choose the file again in a new message.');
  await expect(row(page, undelivered).getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0);
  expect((await history(world, author.token, room)).map((message) => message.body).filter((body) => body === arrived || body === undelivered)).toEqual([arrived]);
  expect(posts).toEqual([arrived, undelivered, undelivered]);
});

test('#3943 a direct message with an expired upload comes back to the composer, and its file can be uploaded again', async ({ meet, secrets }) => {
  const { world, author, peer } = await seed(secrets);
  const { conversation } = await ok(world, author.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.id });
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, author.name);
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.name}\\b`) }).click();
  const dm = page.getByRole('region', { name: `Conversation with ${peer.name}` });
  const box = dm.getByRole('textbox', { name: `Message to ${peer.name}` });
  const text = 'These notes are for you.';
  await choose(page, 'Attach a file');
  await expect(dm.getByRole('button', { name: 'Remove notes.txt' })).toBeVisible();
  await box.fill(text);
  await expireUploads();
  await expect(statusLine(page)).toContainText('Connected');
  await dm.getByRole('button', { name: 'Send', exact: true }).click();

  await expect(dm.getByRole('alert')).toHaveText('notes.txt is no longer on the server. Retry uploads it again.');
  await expect(box).toHaveValue(text);
  await dm.getByRole('button', { name: 'Retry upload of notes.txt' }).click();
  await expect(dm.getByRole('alert')).toHaveCount(0);
  await dm.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(box).toHaveValue('');
  await expect.poll(async () => (await ok(world, peer.token, 'GET', `/v1/dms/${String(conversation.id)}/messages?order=asc`, listDMMessagesResponseV1))
    .messages.map((message) => [message.body, message.file_ids?.length])).toEqual([[text, 1]]);
});
