// P3-09: the server goes away and comes back on the same data and address. The
// page says it is out of date while the server is down, retries by itself, and
// shows the history once when it is back. Last, because it restarts the server
// the other specs share.
import { join } from 'node:path';
import { closeSync, openSync } from 'node:fs';
import { spawn } from 'node:child_process';
import type { Locator } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { history, post } from './api';
import { channelButton, expect, expectStateReadable, messages, phoneSizes, say, signIn, statusLine, test } from './fixtures';
import { call, ok, repoRoot, safePath, type World } from './world';

async function healthy(world: World): Promise<boolean> {
  try {
    return (await fetch(`${world.origin}/healthz`, { signal: AbortSignal.timeout(2000) })).ok;
  } catch {
    return false;
  }
}

// The pid of the server restart() started, so a later stop kills that one.
let restarted: number | undefined;

// restart starts conchd again as the walkthrough's last command does: the same
// binary, address, web client and data directory, in the run's isolated home.
// It keeps the switches global-setup.ts gave the first server: without
// --test-relax-invite-limits the specs after this one would get the production
// per-address limits back (issue #609), and without --push-webpush no
// notifications while Conch is closed.
function restart(world: World): void {
  const log = openSync(join(world.root, 'logs', 'conchd-restart.log'), 'a');
  const home = join(world.root, 'home');
  const server = spawn(
    join(world.root, 'bin', 'conchd'),
    ['serve', '--listen', new URL(world.origin).host, '--web-dir', join(repoRoot, 'web', 'dist'), '--data', join(world.root, 'data'), '--test-relax-invite-limits', '--push-webpush', '--push-webpush-allow-private'],
    {
      cwd: world.root,
      env: { PATH: safePath(), HOME: home, TMPDIR: join(world.root, 'tmp'), XDG_CONFIG_HOME: join(home, 'config'), XDG_DATA_HOME: join(home, 'data'), XDG_STATE_HOME: join(home, 'state'), XDG_CACHE_HOME: join(home, 'cache') },
      stdio: ['ignore', log, log],
      detached: true,
    },
  );
  closeSync(log);
  // The reset at the end stops it with everything else under the root.
  server.unref();
  restarted = server.pid;
}

// done makes an operator's call that must succeed and whose reply is not
// needed.
async function done(world: World, token: string, method: 'POST' | 'PUT', path: string, body?: unknown): Promise<void> {
  const reply = await call(world, token, method, path, body);
  if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)}`);
}

const paused = 'Sending is paused until the server is back. Your draft is kept.';

// Issue #592: a channel with nothing in it says so, until the first message.
// Before P3-09, on a channel and a person of its own made through the API, so
// the fixture people's lists are left as they are.
test('P592 an empty channel says what is not shown until its first message is sent', async ({ meet, secrets, world }) => {
  const channel = `p592-empty-${String(Date.now())}`;
  const op = world.tokens.operator;
  const person: CreatePrincipalRequest = { kind: 'human', name: channel };
  const id = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, person)).principal.id;
  const label: CreateCredentialRequestV1 = { label: channel };
  const { token } = await ok(world, op, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, label);
  secrets.push(token);
  await done(world, op, 'POST', '/v0/channels', { name: channel });
  await done(world, op, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(id)}`);

  const { page } = await meet();
  await signIn(page, world, token, channel);
  await channelButton(page, channel).click();
  const empty = messages(page).getByText('No messages here that you can see yet.');
  await expect(empty).toBeVisible();
  // Added by an operator, this person has no history bound: nothing is hidden.
  await expect(messages(page).getByText('Write a message to start.')).toBeVisible();
  await expect(messages(page).getByText("Messages sent before you joined aren't shown.")).toHaveCount(0);
  await expect(page.getByText(/Say hello|No messages in #/)).toHaveCount(0);
  // Connected is not a pause.
  await expect(page.getByText(paused)).toHaveCount(0);

  const first = 'p592 the first message';
  await say(page, channel, first);
  await expect(messages(page).getByText(first)).toHaveCount(1);
  await expect(empty).toHaveCount(0);
});

test('P3-09 after conchd restarts the page shows Reconnecting and out of date, then recovers with the history once', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');

  const before = ['p3-09 seed one', 'p3-09 seed two'];
  for (const body of before) await post(world, world.tokens.nick, 'general', body);
  for (const body of before) await expect(messages(page).getByText(body)).toHaveCount(1);
  const typed = 'p3-09 typed while the server is down';
  await page.getByLabel('Message #general').fill(typed);
  // Issue #585: the voice strip reads its presence from the server's socket,
  // and this server has no LiveKit.
  const voice = page.getByRole('region', { name: 'Voice', exact: true });
  const notSetUp = 'Voice is not set up on this server';
  const unreachable = 'Voice status unavailable: the server cannot be reached.';
  await expect(voice).toContainText(notSetUp);
  await expect(page.getByText(paused)).toHaveCount(0);

  // The server stops.
  const pid = world.serverPid();
  process.kill(restarted ?? pid, 'SIGTERM');
  await expect.poll(() => healthy(world), { message: 'conchd has stopped', timeout: 30_000 }).toBe(false);

  await expect(statusLine(page)).toContainText('Reconnecting', { timeout: 30_000 });
  await expect(page.getByText('This conversation may be out of date')).toBeVisible();
  // What was there stays, and nothing can be sent into the gap: Send is off and
  // the line typed before is still in the box, which can be written in (issue
  // #3811).
  for (const body of before) await expect(messages(page).getByText(body)).toHaveCount(1);
  await expect(page.getByLabel('Message #general')).toBeEditable();
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeDisabled();
  await expect(page.getByLabel('Message #general')).toHaveValue(typed);
  // Issue #592: the composer says why.
  await expect(page.getByText(paused)).toBeVisible();
  await expect(page.getByLabel('Message #general')).toHaveAccessibleDescription(paused);
  // The strip says voice cannot be read, not what it last read, and offers no
  // join.
  await expect(voice).toContainText(unreachable);
  await expect(voice).not.toContainText(notSetUp);
  await expect(voice.getByRole('button', { name: /Join voice/ })).toBeDisabled();
  await expect(voice.getByRole('button', { disabled: false })).toHaveCount(0);

  // It comes back on the same data directory and address.
  restart(world);
  await expect.poll(() => healthy(world), { message: 'conchd is serving again', timeout: 30_000 }).toBe(true);

  await expect(statusLine(page)).toContainText('Connected', { timeout: 60_000 });
  // Within 5 s of Connected, without opening another channel, the strip has
  // read the server again rather than waiting out its own backoff.
  await expect(voice).toContainText(notSetUp, { timeout: 5000 });
  await expect(voice).not.toContainText(unreachable);
  await expect(page.getByText('This conversation may be out of date')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
  await expect(page.getByText(paused)).toHaveCount(0);
  await expect(page.getByLabel('Message #general')).toHaveAccessibleDescription('');
  for (const body of before) await expect(messages(page).getByText(body)).toHaveCount(1);

  // Live again: a message after the restart arrives once, and the line that was
  // typed during the gap was never sent by itself.
  const after = 'p3-09 after the restart';
  await post(world, world.tokens.nick, 'general', after);
  await expect(messages(page).getByText(after)).toHaveCount(1);
  await expect(page.getByLabel('Message #general')).toHaveValue(typed);
  // The replay after the reconnect has landed by now (the new message came
  // through the same socket): the history is still once each.
  for (const body of before) await expect(messages(page).getByText(body)).toHaveCount(1);
  const stored = await history(world, world.tokens.browser, 'general');
  for (const body of [...before, after]) expect(stored.filter((m) => m.body === body)).toHaveLength(1);
  expect(stored.filter((m) => m.body === typed)).toHaveLength(0);
  await say(page, 'general', typed);
  await expect(messages(page).getByText(typed)).toHaveCount(1);
});

// Issue #3811: the server restarts while somebody types, in the channel's box
// and in a thread's. No letter is lost, the focus stays, and an Enter in the
// gap neither sends nor empties the box.
test('P3811 typing goes on through a restart in the channel box and in a reply', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const tag = `p3811-${String(Date.now())}`;
  const root = await post(world, world.tokens.nick, 'general', `${tag} root`);

  const typeThrough = async (box: Locator, first: string, rest: string) => {
    await box.click();
    await page.keyboard.type(first);
    process.kill(restarted ?? world.serverPid(), 'SIGTERM');
    await expect.poll(() => healthy(world), { message: 'conchd has stopped', timeout: 30_000 }).toBe(false);
    await expect(statusLine(page)).toContainText('Reconnecting', { timeout: 30_000 });
    // To whatever has the focus, as a person types.
    await page.keyboard.type(rest);
    await page.keyboard.press('Enter');
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(first + rest);
    await expect(page.getByRole('alert').filter({ hasText: 'Not sent yet.' })).toBeVisible();

    restart(world);
    await expect.poll(() => healthy(world), { message: 'conchd is serving again', timeout: 30_000 }).toBe(true);
    await expect(page.getByRole('alert').filter({ hasText: 'The server is back. Your message is not sent yet' })).toBeVisible({ timeout: 60_000 });
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(first + rest);
    const text = first + rest;
    expect((await history(world, world.tokens.browser, 'general')).filter((m) => m.body === text)).toHaveLength(0);
    await page.keyboard.press('Enter');
    await expect(box).toHaveValue('');
    await expect.poll(async () => (await history(world, world.tokens.browser, 'general')).filter((m) => m.body === text).length).toBe(1);
  };

  await typeThrough(page.getByLabel('Message #general'), `${tag} the quick `, 'brown fox');

  const row = messages(page).locator(`[data-message-id="${String(root.id)}"]`).first();
  await row.hover();
  await row.getByRole('button', { name: /^More actions for / }).click();
  await row.getByRole('menuitem', { name: 'Reply', exact: true }).click();
  await typeThrough(page.getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }), `${tag} a reply `, 'typed through');
});

// Issue #1030: on a phone the top bar is the only quick sign of an outage, and
// the conversation says it is out of date as on a desktop.
test('P1030 at 320×640 an outage shows Reconnecting whole and the stale banner, and Connected is whole again after the restart', async ({ meet, world }) => {
  const { page } = await meet(phoneSizes[0][1]);
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await expectStateReadable(page, 'Connected');
  await expect(statusLine(page).locator('.status-who')).toBeVisible();

  process.kill(restarted ?? world.serverPid(), 'SIGTERM');
  await expect.poll(() => healthy(world), { message: 'conchd has stopped', timeout: 30_000 }).toBe(false);

  await expect(statusLine(page)).toContainText('Reconnecting', { timeout: 30_000 });
  await expectStateReadable(page, 'Reconnecting');
  await expect(statusLine(page).locator('.status-who')).toBeVisible();
  await expect(page.getByText('This conversation may be out of date')).toBeVisible();

  restart(world);
  await expect.poll(() => healthy(world), { message: 'conchd is serving again', timeout: 30_000 }).toBe(true);
  await expect(statusLine(page)).toContainText('Connected', { timeout: 60_000 });
  await expectStateReadable(page, 'Connected');
  await expect(page.getByText('This conversation may be out of date')).toHaveCount(0);
});

// Issue #3810: the server restarts and the person opens another channel
// meanwhile. Nothing is clicked after that: the channel loads by itself, and
// the page is live again.
test('P3810 a channel opened while the server is away loads by itself once it is back', async ({ meet, secrets, world }) => {
  // A person and channels of its own: what stays unread here is nobody else's.
  const other = `p3810-${String(Date.now())}`;
  const op = world.tokens.operator;
  const person: CreatePrincipalRequest = { kind: 'human', name: other };
  const id = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, person)).principal.id;
  const label: CreateCredentialRequestV1 = { label: other };
  const { token } = await ok(world, op, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, label);
  secrets.push(token);
  for (const name of [`${other}-home`, other]) {
    await done(world, op, 'POST', '/v0/channels', { name });
    await done(world, op, 'PUT', `/v1/channels/${encodeURIComponent(name)}/members/${String(id)}`);
  }
  await post(world, token, other, 'p3810 before the restart');
  const { page } = await meet();
  // Signed in after the channel was made: how a page learns of a new one is
  // not what this is about.
  await signIn(page, world, token, other);
  await channelButton(page, `${other}-home`).click();
  await expect(channelButton(page, other)).toBeVisible();

  process.kill(restarted ?? world.serverPid(), 'SIGTERM');
  await expect.poll(() => healthy(world), { message: 'conchd has stopped', timeout: 30_000 }).toBe(false);
  await channelButton(page, other).click();
  await expect(page.getByText('Cannot load the messages')).toBeVisible();
  await expect(statusLine(page)).toContainText('Reconnecting');

  restart(world);
  await expect.poll(() => healthy(world), { message: 'conchd is serving again', timeout: 30_000 }).toBe(true);
  await expect(messages(page).getByText('p3810 before the restart')).toBeVisible({ timeout: 40_000 });
  await expect(page.getByText('Cannot load the messages')).toHaveCount(0);
  await expect(statusLine(page)).toContainText('Connected');
  await post(world, token, other, 'p3810 after the restart');
  await expect(messages(page).getByText('p3810 after the restart')).toBeVisible();
  await say(page, other, 'p3810 an answer');
  await expect(messages(page).getByText('p3810 an answer')).toHaveCount(1);
});

// The same for the page itself: a proxy in front of a server that restarts
// answers 502, which says nothing about the person's sign-in.
test('P3810 a reload while the server fails keeps the sign-in and goes on by itself', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  let failures = 0;
  await page.route(/\/v1\/whoami$/, async (route) => {
    failures++;
    await route.fulfill({ status: 502, body: 'bad gateway' });
  }, { times: 2 });
  await page.reload();
  await expect(page.getByText('Cannot reach the server. Trying again…')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Use another sign-in' })).toBeVisible();
  await expect(statusLine(page)).toContainText('Connected');
  expect(failures).toBe(2);
});
