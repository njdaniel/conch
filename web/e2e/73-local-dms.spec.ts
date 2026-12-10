// #2035: local password sign-ins, discovery, DM polling and persisted read
// marks. A separate conchd lets us restart on the same SQLite database
// without disturbing the community shared by the other browser specs.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdtempSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { createChannelResponse, listChannelsResponse, redeemInviteResponseV1, whoAmIResponseV1, type CreateChannelRequest, type ListChannelsResponse, type RedeemInviteRequestV2 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, channelButton, drawDesktopStrip, expect, expectFits, mainNav, showView, signIn, signInWithPassword, statusLine, test } from './fixtures';
import { call, ok, repoRoot, safePath } from './world';

const dmInbox = (page: Page) => page.getByRole('navigation', { name: 'Direct messages' });
const dmRow = (page: Page, peer: string) => dmInbox(page).getByRole('button', { name: new RegExp(`^${peer}\\b`) });
const transcript = (page: Page, peer: string) => page.getByRole('region', { name: `Conversation with ${peer}` });
const channel = 'dm-lobby';
const dmPollTimeout = 25_000;
// A frame on the person stream, not the 15 s poll of #2035: faster than one poll interval.
const dmLiveTimeout = 8_000;

async function messageFromMembers(page: Page, peer: string): Promise<void> {
  const members = page.getByRole('button', { name: 'Members', exact: true });
  if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
  await page.getByRole('region', { name: 'Community members', exact: true })
    .getByRole('button', { name: `Message ${peer}`, exact: true }).click();
}

async function sendDM(page: Page, peer: string, body: string): Promise<void> {
  const reply = page.waitForResponse((r) =>
    r.request().method() === 'POST' && /^\/v1\/dms\/\d+\/messages$/.test(new URL(r.url()).pathname));
  const conversation = transcript(page, peer);
  await conversation.getByLabel(`Message to ${peer}`).fill(body);
  await conversation.getByRole('button', { name: 'Send', exact: true }).click();
  expect((await reply).ok(), `send "${body}"`).toBe(true);
}

async function expectUnread(page: Page, peer: string, count: number, timeout = dmPollTimeout): Promise<void> {
  const row = dmRow(page, peer);
  const heading = dmInbox(page).getByRole('heading', { name: /^Direct messages/ });
  if (count === 0) {
    await expect(row).toBeVisible();
    await expect(row).not.toContainText('unread');
    await expect(heading).toHaveText('Direct messages');
  } else {
    const badge = `${String(count)} unread`;
    await expect.poll(() => row.getByText(badge, { exact: true }).isVisible(), {
      message: `${peer}'s inbox row shows ${badge}`,
      timeout,
    }).toBe(true);
    await expect(heading.getByText(badge, { exact: true })).toBeVisible();
  }
}

async function expectHistory(page: Page, peer: string, bodies: readonly string[], timeout = dmPollTimeout): Promise<void> {
  const log = transcript(page, peer).getByRole('log', { name: 'Messages' });
  await expect(log.getByRole('listitem')).toHaveCount(bodies.length, { timeout });
  for (const [index, body] of bodies.entries()) {
    await expect(log.getByRole('listitem').nth(index).getByText(body, { exact: true })).toBeVisible();
  }
}

async function expectComposerLayout(page: Page, peer: string, phone = false): Promise<void> {
  const text = transcript(page, peer).getByRole('textbox', { name: `Message to ${peer}` });
  const box = text.locator('..');
  // The textarea is transparent. Its immediate wrapper supplies the border and focus ring.
  await expect(box).toHaveCSS('border-top-style', 'solid');
  await expect(text).toHaveAttribute('placeholder', /\S/);
  await expect(text).toBeInViewport({ ratio: 1 });
  await expect(box.locator('input[type="file"]')).toHaveCSS('display', 'none');

  const attach = box.getByRole('button', { name: 'Attach', exact: true });
  const send = box.getByRole('button', { name: 'Send', exact: true });
  await expect(attach).toHaveCSS('border-top-style', 'solid');
  await expect(attach).toBeInViewport({ ratio: 1 });
  await expect(send).toBeInViewport({ ratio: 1 });
  const [textRect, attachRect, sendRect] = await Promise.all([text.boundingBox(), attach.boundingBox(), send.boundingBox()]);
  if (textRect === null || attachRect === null || sendRect === null) throw new Error('DM composer controls have no visible bounds');
  expect(textRect.x + textRect.width).toBeLessThanOrEqual(attachRect.x);
  expect(attachRect.x + attachRect.width).toBeLessThanOrEqual(sendRect.x);
  expect(Math.abs(attachRect.y - sendRect.y)).toBeLessThan(1);
  if (phone) {
    expect(textRect.height).toBeGreaterThanOrEqual(44);
    for (const rect of [attachRect, sendRect]) {
      expect(rect.height).toBeGreaterThanOrEqual(44);
      expect(rect.width).toBeGreaterThanOrEqual(44);
    }
  }

  await text.focus();
  await expect(box).toHaveCSS('outline-style', 'solid');
  await expect(box).toHaveCSS('outline-width', '2px');
}

test('#2687 the desktop layout keeps the reason visible when the DM inbox cannot load', async ({ meet, secrets, world }) => {
  const name = `dm-desktop-${Date.now().toString(36)}`;
  const { code } = await makeMemberLink(world, world.tokens.operator);
  secrets.push(code);
  const { token } = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1,
    { code, name, password: accountPassword } satisfies RedeemInviteRequestV2);
  secrets.push(token);
  const { page } = await meet({ viewport: { width: 1215, height: 900 }, serviceWorkers: 'block' });
  // The live stream also supplies a snapshot. Keep this case on the HTTP path.
  await page.routeWebSocket('**/v1/events/person/ws**', (ws) => ws.close());
  await page.route('**/v1/dms/snapshot', (route) => route.fulfill({ status: 404, body: '404 page not found' }));
  await signIn(page, world, token, name);
  await drawDesktopStrip(page);

  const notice = dmInbox(page).getByRole('status');
  await expect(notice).toHaveText('Direct messages are unavailable here. This server does not support direct messages.');
  await notice.scrollIntoViewIfNeeded();
  await expect(notice).toBeInViewport({ ratio: 1 });
  await expectFits(page, 'desktop layout with an unavailable DM inbox');
});

test('#2687 a crowded phone sidebar keeps the DM access notice and Groups reachable', async ({ meet, world }) => {
  // Like the original Carol capture, this fixture uses an operator-made credential.
  const token = world.tokens.browser;
  const principal = await ok(world, token, 'GET', '/v1/whoami', whoAmIResponseV1);
  expect(principal.capabilities?.dm).toBeUndefined();
  expect(await call(world, token, 'GET', '/v1/dms/snapshot')).toMatchObject({
    status: 403,
    body: {
      code: 'own_sign_in_required',
      message: 'this action requires your own sign-in. Sign in with your password or a device link you made, then try again',
    },
  });
  const { channels } = await ok(world, token, 'GET', '/v1/channels', listChannelsResponse);
  const extra = Array.from({ length: 30 }, (_, index) => ({
    id: 10_000 + index, name: `more-channels-${String(index)}`, created_at: '2026-12-09T00:00:00Z',
  }));
  const { page } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: 'block' });
  await page.route('**/v1/channels', (route) => route.fulfill({ json: { channels: [...channels, ...extra] } satisfies ListChannelsResponse }));
  await signIn(page, world, token, principal.name);
  await showView(page, 'Channels');

  await expect(channelButton(page, 'more-channels-29')).toBeVisible();
  const notice = dmInbox(page).getByRole('status');
  await expect(notice).toHaveText('Direct messages are unavailable here. The server did not grant DM access to this sign-in.');
  await notice.scrollIntoViewIfNeeded();
  await expect(notice).toBeInViewport({ ratio: 1 });
  const groups = page.getByRole('button', { name: 'Edit groups' });
  await groups.tap();
  await expect(groups).toHaveAttribute('aria-expanded', 'true');
  const groupName = page.getByLabel('New group name');
  await groupName.scrollIntoViewIfNeeded();
  await expect(groupName).toBeInViewport({ ratio: 1 });
  await expectFits(page, 'phone Channels view with an unavailable DM inbox');
});

test('#2035 local DMs recover unread and history after going offline, reload and conchd restart', async ({ meet, secrets, world }) => {
  test.setTimeout(120_000);
  const dir = mkdtempSync(join(world.root, 'local-dms-'));
  const data = join(dir, 'data');
  const conchd = join(world.root, 'bin', 'conchd');
  // A clean environment leaves every optional server integration off,
  // including LiveKit, regardless of what the developer has configured.
  const env = { PATH: safePath(), HOME: dir, XDG_CONFIG_HOME: join(dir, 'config'), TMPDIR: join(world.root, 'tmp') };
  const boot = spawnSync(conchd, ['bootstrap-operator', '--data', data, '--name', 'dm-operator'], {
    cwd: dir, env, encoding: 'utf8', timeout: 20_000,
  });
  if (boot.status !== 0) throw new Error(`local DM operator bootstrap failed: ${boot.stderr}`);
  const token = boot.stdout.trim();
  expect(token).toBeTruthy();
  secrets.push(token);

  let child: ChildProcess | undefined;
  async function start(listen: string, logName: string): Promise<string> {
    const logPath = join(dir, logName);
    const log = openSync(logPath, 'a');
    try {
      child = spawn(conchd, ['serve', '--listen', listen, '--data', data, '--web-dir', join(repoRoot, 'web', 'dist')], {
        cwd: dir, env, stdio: ['ignore', log, log],
      });
    } finally {
      closeSync(log);
    }
    let origin = '';
    await expect.poll(async () => {
      const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
      if (address === undefined) return false;
      origin = `http://${address}`;
      const health = await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) }).catch(() => undefined);
      return health?.ok === true;
    }, { message: `conchd is healthy (log: ${logPath})`, timeout: 20_000 }).toBe(true);
    return origin;
  }

  try {
    const origin = await start('127.0.0.1:0', 'conchd.log');
    const local = { ...world, origin, appUrl: `${origin}/app/` };
    const lobby: CreateChannelRequest = { name: channel };
    await ok(local, token, 'POST', '/v0/channels', createChannelResponse, lobby);
    const { code } = await makeMemberLink(local, token, { kind: 'member', max_uses: 2, landing_channels: [channel] });
    secrets.push(code);
    const [aliceName, bobName] = ['dm-alice', 'dm-bob'];
    for (const name of [aliceName, bobName]) {
      const request: RedeemInviteRequestV2 = { code, name, password: accountPassword };
      const joined = await ok(local, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, request);
      secrets.push(joined.token);
    }

    const options = { viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' } as const;
    const alice = await meet(options);
    const bob = await meet(options);
    // Cloud is unreachable from either client. Only this conchd can receive
    // an HTTP request or a WebSocket upgrade from these contexts.
    const socketOrigin = origin.replace('http:', 'ws:');
    for (const person of [alice, bob]) {
      await person.context.route((url) => url.origin !== origin, (route) => route.abort('internetdisconnected'));
      await person.context.routeWebSocket((url) => url.origin !== socketOrigin, (ws) => ws.close());
    }

    const signIn = async (page: Page, name: string) => {
      await page.goto(local.appUrl);
      await signInWithPassword(page, name);
      await expect(statusLine(page)).toContainText(name);
      await expect(statusLine(page)).toContainText('Connected');
      const session = await page.evaluate(() => window.localStorage.getItem('conch.web.token'));
      if (session === null) throw new Error(`${name} has no browser credential`);
      secrets.push(session);
      await expect(page.getByRole('region', { name: 'Voice' })).toContainText('Voice is not set up on this server');
      await expect(dmInbox(page).getByLabel('Who can message me')).toHaveValue('everyone');
    };
    await signIn(alice.page, aliceName);
    await signIn(bob.page, bobName);

    // Alice finds Bob in the community directory. Bob's inbox gets a row
    // when Alice sends. His Message action opens the same conversation.
    await test.step('#2699 the empty DM takes the channel highlight and the members column space', async () => {
      const page = alice.page;
      const channelRow = channelButton(page, channel);
      await channelRow.press('Enter');
      await expect(channelRow).toHaveAttribute('aria-current', 'true');
      await expect(page.getByRole('region', { name: 'Members list' })).toBeVisible();
      const highlight = await channelRow.evaluate((row) => {
        const style = getComputedStyle(row);
        return { background: style.backgroundColor, accent: style.borderLeftColor };
      });
      const main = page.getByRole('main');
      const channelWidth = await main.evaluate((element) => element.getBoundingClientRect().width);

      await messageFromMembers(page, bobName);
      await expect(transcript(page, bobName).getByText(`No messages yet. Say hello to ${bobName}.`)).toBeVisible();
      const direct = dmRow(page, bobName);
      await expect(direct).toHaveAttribute('aria-current', 'true');
      await expect(direct).toHaveCSS('background-color', highlight.background);
      await expect(direct).toHaveCSS('border-left-color', highlight.accent);
      await expect(page.getByRole('navigation', { name: 'Channels' }).locator('[aria-current]')).toHaveCount(0);
      await expect(page.getByRole('complementary', { name: 'Members panel' })).toBeHidden();
      await expect.poll(() => main.evaluate((element) => element.getBoundingClientRect().width)).toBeGreaterThan(channelWidth);
      const rightGap = await main.evaluate((element) => window.innerWidth - element.getBoundingClientRect().right);
      expect(Math.abs(rightGap)).toBeLessThanOrEqual(1);
      await expectFits(page, 'desktop with a DM open');
    });
    await test.step('P2686 the empty desktop DM has a visible composer', async () => {
      await expectComposerLayout(alice.page, bobName);
    });
    await expect(dmRow(bob.page, aliceName)).toHaveCount(0);
    const first = 'Hello from Alice';
    const reply = 'Hello from Bob';
    await sendDM(alice.page, bobName, first);
    await bob.page.bringToFront();
    // No reload and no poll: the stream's frame lands well inside 15 s.
    await expectUnread(bob.page, aliceName, 1, dmLiveTimeout);
    await messageFromMembers(bob.page, aliceName);
    await expectHistory(bob.page, aliceName, [first]);
    await expectUnread(bob.page, aliceName, 0);
    await sendDM(bob.page, aliceName, reply);
    await alice.page.bringToFront();
    await expectHistory(alice.page, bobName, [first, reply], dmLiveTimeout);
    await test.step('P2686 the populated desktop DM keeps its composer visible', async () => {
      await expectComposerLayout(alice.page, bobName);
    });
    // Bob's open transcript takes Alice's next message as it arrives too.
    await bob.page.bringToFront();
    const live = 'Alice while Bob has the conversation open';
    await sendDM(alice.page, bobName, live);
    await expectHistory(bob.page, aliceName, [first, reply, live], dmLiveTimeout);
    await expectUnread(bob.page, aliceName, 0);
    await channelButton(bob.page, channel).click();

    // Alice can keep sending while Bob is offline on the channel page. His
    // person stream drops with the network; the snapshot of its reconnect (or
    // the poll that covers the gap) brings the unread count and history back.
    await bob.context.setOffline(true);
    const missed = ['Alice while Bob is offline', 'Another message while away'];
    for (const body of missed) await sendDM(alice.page, bobName, body);
    await bob.page.bringToFront();
    await expectUnread(bob.page, aliceName, 0);
    await bob.context.setOffline(false);
    await expectUnread(bob.page, aliceName, 2);
    await dmRow(bob.page, aliceName).click();
    const beforeRestart = [first, reply, live, ...missed];
    await expectHistory(bob.page, aliceName, beforeRestart);
    await expectUnread(bob.page, aliceName, 0);

    await bob.page.reload();
    await expectUnread(bob.page, aliceName, 0);
    await dmRow(bob.page, aliceName).click();
    await expectHistory(bob.page, aliceName, beforeRestart);
    await channelButton(bob.page, channel).click();

    // Leave one unread message. After restart the first four must still
    // count as read, and the full history must load once and in order.
    const last = 'Alice just before the server restarts';
    await sendDM(alice.page, bobName, last);
    await bob.page.bringToFront();
    await expectUnread(bob.page, aliceName, 1);
    const served = child;
    if (served === undefined) throw new Error('no running conchd to restart');
    served.kill('SIGTERM');
    await expect.poll(() => served.exitCode !== null || served.signalCode !== null, { message: 'conchd has stopped' }).toBe(true);
    expect(await start(new URL(origin).host, 'conchd-restart.log')).toBe(origin);

    await bob.page.reload();
    await expectUnread(bob.page, aliceName, 1);
    await dmRow(bob.page, aliceName).click();
    await expectHistory(bob.page, aliceName, [...beforeRestart, last]);
    await expectUnread(bob.page, aliceName, 0);
    await test.step('P2686 the populated DM has visible 44 px targets at phone width', async () => {
      await bob.page.setViewportSize({ width: 390, height: 844 });
      await showView(bob.page, 'Chat');
      await expectComposerLayout(bob.page, aliceName, true);
    });

    await test.step('#2699 a phone highlights the selected DM and can open Members outside Chat', async () => {
      const page = bob.page;
      await page.setViewportSize({ width: 390, height: 844 });
      await showView(page, 'Channels');
      const channelRow = channelButton(page, channel);
      await channelRow.click();
      await showView(page, 'Channels');
      await expect(channelRow).toHaveAttribute('aria-current', 'true');
      const highlight = await channelRow.locator('..').evaluate((row) => {
        const style = getComputedStyle(row);
        return { background: style.backgroundColor, accent: style.borderLeftColor };
      });

      const direct = dmRow(page, aliceName);
      const members = page.getByRole('button', { name: 'Members', exact: true });
      const drawer = page.getByRole('region', { name: 'Members list' });
      await direct.click();
      await expect(transcript(page, aliceName)).toBeVisible();
      await expect(members).toBeDisabled();
      await expect(drawer).toBeHidden();

      await showView(page, 'Channels');
      await expect(direct).toHaveAttribute('aria-current', 'true');
      await expect(direct.locator('..')).toHaveCSS('background-color', highlight.background);
      await expect(direct.locator('..')).toHaveCSS('border-left-color', highlight.accent);
      await expect(channelRow).not.toHaveAttribute('aria-current');

      // Members opened outside Chat, then the window widens past 699 px: the
      // selected DM takes the middle, Members collapses as it does for any
      // visible DM, and focus goes to the DM's Back rather than nowhere. Back
      // to a phone, the view chosen is as it was and the drawer is closed.
      const back = page.getByRole('main').getByRole('button', { name: 'Back', exact: true });
      // 800 px is past the phone but below the wide layout, whose own reset
      // on narrowing would hide a drawer left open; 1215 px is wide.
      for (const [tab, width] of [['Channels', 800], ['Voice', 800], ['Channels', 1215]] as const) {
        await showView(page, tab);
        await expect(transcript(page, aliceName)).toBeHidden();
        await members.click();
        await expect(drawer).toBeVisible();
        await expect(members).toHaveAttribute('aria-expanded', 'true');

        await page.setViewportSize({ width, height: 900 });
        await expect(transcript(page, aliceName)).toBeVisible();
        await expect(drawer).toBeHidden();
        await expect(members).toBeDisabled();
        await expect(members).toHaveAttribute('aria-expanded', 'false');
        await expect(back, `${tab} at ${String(width)} px: focus goes to the DM's Back when Members collapses`).toBeFocused();
        await expect(direct).toHaveAttribute('aria-current', 'true');
        await expect(channelRow).not.toHaveAttribute('aria-current');
        await expectFits(page, `${String(width)} px after widening from the phone ${tab} view with Members open`);

        await page.setViewportSize({ width: 390, height: 844 });
        // Enabled once the phone layout is drawn again; then the drawer must
        // not have come back over the view.
        await expect(members).toBeEnabled();
        await expect(members, `${tab} after ${String(width)} px: the drawer stays closed`).toHaveAttribute('aria-expanded', 'false');
        await expect(drawer).toBeHidden();
        await expect(transcript(page, aliceName)).toBeHidden();
        await expect(mainNav(page).getByRole('button', { name: tab, exact: true })).toHaveAttribute('aria-current', 'page');
      }

      await showView(page, 'Chat');
      await expect(transcript(page, aliceName)).toBeVisible();
      await expect(members).toBeDisabled();
      await expectFits(page, 'phone with a DM open');
    });
  } finally {
    child?.kill('SIGKILL');
  }
});
