// #2035: local password sign-ins, discovery, DM polling and persisted read
// marks. A separate conchd lets us restart on the same SQLite database
// without disturbing the community shared by the other browser specs.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdtempSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Locator, Page } from '@playwright/test';
import { createChannelResponse, listChannelsResponse, openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1, whoAmIResponseV1, type CreateChannelRequest, type ListChannelsResponse, type RedeemInviteRequestV2 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, channelButton, drawDesktopStrip, expect, expectFits, mainNav, openChannel, openCommunityMembers, phones, showView, signIn, signInWithPassword, statusLine, test } from './fixtures';
import { call, ok, repoRoot, safePath, type World } from './world';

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
  const directory = await openCommunityMembers(page);
  await directory.getByRole('button', { name: `Message ${peer}`, exact: true }).click();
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
  const heading = dmInbox(page).getByRole('heading', { name: 'Direct messages', exact: true });
  if (count === 0) {
    await expect(row).toBeVisible();
    await expect(row).not.toContainText('unread');
  } else {
    const badge = `${String(count)} unread`;
    await expect.poll(() => row.getByText(badge, { exact: true }).isVisible(), {
      message: `${peer}'s inbox row shows ${badge}`,
      timeout,
    }).toBe(true);
  }
  await expect(heading).toBeVisible();
}

async function expectHistory(page: Page, peer: string, bodies: readonly string[], timeout = dmPollTimeout): Promise<void> {
  const log = transcript(page, peer).getByRole('log', { name: 'Messages' });
  await expect(log.getByRole('listitem')).toHaveCount(bodies.length, { timeout });
  for (const [index, body] of bodies.entries()) {
    await expect(log.getByRole('listitem').nth(index).getByText(body, { exact: true })).toBeVisible();
  }
}

async function seedDm(world: World, secrets: string[], bodies: readonly string[], extraPeer?: string) {
  const room = `dm-top-${Date.now().toString(36)}`;
  await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: room });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: extraPeer === undefined ? 2 : 3, landing_channels: [room] });
  secrets.push(code);
  const aliceName = `${room}-alice`;
  const bobName = `${room}-bob`;
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const alice = await redeem(aliceName);
  const bob = await redeem(bobName);
  secrets.push(alice.token, bob.token);
  if (extraPeer !== undefined) {
    const other = await redeem(`${room}-${extraPeer}`);
    secrets.push(other.token);
    await ok(world, alice.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: other.principal.id });
  }
  const { conversation } = await ok(world, alice.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: bob.principal.id });
  const messagesPath = `/v1/dms/${String(conversation.id)}/messages`;
  for (const [index, body] of bodies.entries()) {
    await ok(world, alice.token, 'POST', messagesPath, postDMMessageResponseV1, { body, client_nonce: `release-notes-${String(index)}` });
  }
  return { room, aliceName, bobName };
}

async function openPhoneDm(page: Page, world: World, secrets: string[], bodies: readonly string[]) {
  const { room, aliceName, bobName } = await seedDm(world, secrets, bodies);
  await page.goto(world.appUrl);
  await signInWithPassword(page, bobName);
  await expect(statusLine(page)).toContainText('Connected');
  await openChannel(page, room);
  await showView(page, 'Channels');
  await dmRow(page, aliceName).tap();

  const dm = transcript(page, aliceName);
  const log = dm.getByRole('log', { name: 'Messages' });
  const rows = log.locator('ol > li[data-message]');
  await expect(rows).toHaveCount(bodies.length);
  return { aliceName, dm, log, rows };
}

test('#3873 asks before saving over an edit from another device', async ({ meet, secrets, world }) => {
  const { aliceName, bobName } = await seedDm(world, secrets, ['The first draft']);
  const { page: first } = await meet();
  const { page: second } = await meet();
  for (const page of [first, second]) {
    await page.goto(world.appUrl);
    await signInWithPassword(page, aliceName);
    await dmRow(page, bobName).click();
    const dm = transcript(page, bobName);
    await dm.getByRole('button', { name: /^More actions for your message/ }).click();
    await dm.getByRole('menuitem', { name: 'Edit', exact: true }).click();
  }
  const firstDm = transcript(first, bobName);
  const secondDm = transcript(second, bobName);
  const draft = firstDm.getByRole('textbox', { name: 'Edit message' });
  const save = firstDm.getByRole('button', { name: 'Save', exact: true });
  await draft.fill('My first device draft');
  await secondDm.getByRole('textbox', { name: 'Edit message' }).fill('Saved on my second device');
  await secondDm.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(firstDm.getByText('(edited)', { exact: true })).toBeVisible({ timeout: dmLiveTimeout });
  await expect(draft).toBeFocused();

  await save.click();
  await expect(firstDm.getByRole('status').filter({ hasText: 'This message changed while you were editing' })).toBeVisible();
  await expect(firstDm.getByText('Saved on my second device', { exact: true })).toBeVisible();
  await expect(secondDm.getByText('Saved on my second device', { exact: true })).toBeVisible();
  await expect(draft).toHaveValue('My first device draft');
  await expect(draft).toBeFocused();
  await first.waitForTimeout(600);
  await save.click();
  await expect(secondDm.getByText('My first device draft', { exact: true })).toBeVisible({ timeout: dmLiveTimeout });
});

test('#3880 a DM attachment survives a conversation switch and reaches the recipient', async ({ meet, secrets, world }) => {
  const { room, aliceName, bobName } = await seedDm(world, secrets, ['First message'], 'carol');
  const { page: sender } = await meet();
  const { page: recipient } = await meet();
  await sender.addInitScript(() => {
    const streams: WebSocket[] = [];
    Object.assign(window, { closePersonStreams: () => {
      for (const stream of streams.splice(0)) stream.close();
    } });
    window.WebSocket = class extends WebSocket {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        if (new URL(url).pathname === '/v1/events/person/ws') streams.push(this);
      }
    };
  });
  for (const [page, name] of [[sender, aliceName], [recipient, bobName]] as const) {
    await page.goto(world.appUrl);
    await signInWithPassword(page, name);
    await expect(statusLine(page)).toContainText('Connected');
  }
  const filename = 'agenda.txt';
  const nodeBuffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;
  const contents = nodeBuffer.from('The meeting starts at ten.');
  await dmRow(sender, bobName).click();
  await dmRow(recipient, aliceName).click();
  const dm = transcript(sender, bobName);
  const text = dm.getByRole('textbox', { name: `Message to ${bobName}` });
  const remove = dm.getByRole('button', { name: `Remove ${filename}` });
  await text.fill('Here is the agenda');
  await dm.getByLabel('Attach a file').setInputFiles({ name: filename, mimeType: 'text/plain', buffer: contents });
  await expect(remove).toBeVisible();

  const other = `${room}-carol`;
  await dmRow(sender, other).click();
  const otherDm = transcript(sender, other);
  await expect(otherDm.getByRole('textbox', { name: `Message to ${other}` })).toHaveValue('');
  await expect(otherDm.getByRole('list', { name: 'Attached files' })).toHaveCount(0);

  await dmRow(sender, bobName).click();
  await expect(text).toHaveValue('Here is the agenda');
  await expect(remove).toBeVisible();

  await sender.route('**/v1/dms/snapshot', (route) => route.fulfill({
    status: 404, contentType: 'text/plain', body: '404 page not found',
  }), { times: 1 });
  await sender.evaluate(() => { window.dispatchEvent(new Event('focus')); });
  await expect(dmInbox(sender).getByText('This server does not support direct messages.')).toBeVisible();
  await sender.evaluate(() => { (window as unknown as { closePersonStreams: () => void }).closePersonStreams(); });
  await dmRow(sender, bobName).click();
  await expect(text).toHaveValue('Here is the agenda');
  await expect(remove).toBeVisible();
  await dm.getByRole('button', { name: 'Send', exact: true }).click();

  const log = transcript(recipient, aliceName).getByRole('log', { name: 'Messages' });
  await expect(log.getByText('Here is the agenda')).toBeVisible();
  const [download] = await Promise.all([
    recipient.waitForEvent('download'),
    log.getByRole('button', { name: `Download ${filename}` }).click(),
  ]);
  expect(download.suggestedFilename()).toBe(filename);
  expect(readFileSync(await download.path())).toEqual(contents);
});

test('#3880 editing a refused draft and removing files returns focus to the composer', async ({ meet, secrets, world }) => {
  const { aliceName, bobName } = await seedDm(world, secrets, ['First message']);
  const { page } = await meet();
  await page.goto(world.appUrl);
  await signInWithPassword(page, aliceName);
  await dmRow(page, bobName).click();
  const dm = transcript(page, bobName);
  const text = dm.getByRole('textbox', { name: `Message to ${bobName}` });
  const first = dm.getByRole('button', { name: 'Remove first.txt' });
  const next = dm.getByRole('button', { name: 'Remove next.txt' });
  const nodeBuffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;
  await text.fill('My first draft');
  await dm.getByLabel('Attach a file').setInputFiles(['first.txt', 'next.txt'].map((name) => ({
    name, mimeType: 'text/plain', buffer: nodeBuffer.from(name),
  })));
  await expect(first).toBeVisible();
  await expect(next).toBeVisible();

  let release = () => {};
  const newerDraft = new Promise<void>((resolve) => { release = resolve; });
  await page.route(/\/v1\/dms\/\d+\/messages$/, async (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    await newerDraft;
    await route.fulfill({ status: 409, json: { code: 'dm_file_not_attachable', message: 'The server refused an attachment.' } });
  });
  try {
    await dm.getByRole('button', { name: 'Send', exact: true }).click();
    await expect(text).toHaveValue('');
    await text.fill('Newer draft');
  } finally {
    release();
  }
  const edit = dm.getByRole('button', { name: 'Edit draft' });
  await expect(edit).toBeDisabled();
  await expect(text).toHaveValue('Newer draft');
  await text.clear();
  await edit.click();
  await expect.soft(text).toBeFocused({ timeout: dmLiveTimeout });
  await expect(text).toHaveValue('My first draft');
  await first.click();
  await expect.soft(next).toBeFocused({ timeout: dmLiveTimeout });
  await next.click();
  await expect(text).toBeFocused({ timeout: dmLiveTimeout });
});

function authorClearance(author: Locator): Promise<number> {
  return author.evaluate((element) => {
    const log = element.closest<HTMLElement>('.dm-log');
    const header = element.closest('.dm-transcript')?.querySelector('.dm-header');
    if (!log || !header) throw new Error('DM log or header missing');
    const logTop = log.getBoundingClientRect().top + log.clientTop;
    const visibleTop = Math.max(header.getBoundingClientRect().bottom, logTop, 0);
    const visibleBottom = Math.min(logTop + log.clientHeight, window.innerHeight);
    const { top, bottom } = element.getBoundingClientRect();
    return Math.min(top - visibleTop, visibleBottom - bottom);
  });
}

test('P2712 the first DM author clears the phone header in a short transcript', async ({ meet, secrets, world }) => {
  const { page } = await meet(phones[0][1]);
  const { aliceName, log, rows } = await openPhoneDm(page, world, secrets, [
    'Can you look at the release notes?',
    'The draft is ready.',
  ]);
  const author = rows.first().locator('.author');
  await expect(author).toHaveText(aliceName);
  await expect.poll(() => log.evaluate((el) => el.scrollHeight - el.clientHeight)).toBe(0);
  await expect.poll(() => authorClearance(author)).toBeGreaterThanOrEqual(0);
  await expect(author).toBeInViewport({ ratio: 1 });
});

test('P2712 the first visible DM author clears the phone header at the bottom of an overflowing transcript', async ({ meet, secrets, world }) => {
  const [size, options] = phones[0];
  const { page } = await meet(options);
  const bodies = [
    'Earlier release notes\n'.repeat(48).trimEnd(),
    'More release notes\n'.repeat(48).trimEnd(),
    'Can you look at the release notes?\n'.repeat(28).trimEnd(),
    'The draft is ready.',
  ];
  const { aliceName, dm, log, rows } = await openPhoneDm(page, world, secrets, bodies);
  const author = rows.nth(bodies.length - 2).locator('.author');
  await expect(author).toHaveText(aliceName);
  await expect.poll(() => log.evaluate((el) => el.scrollHeight - el.clientHeight), {
    message: `the seeded transcript overflows at ${size}`,
  }).toBeGreaterThan(0);

  // Size the visible log so bottom-scrolling would bisect this name line
  // in normal flow. With older history, it is the first row still on screen.
  const { viewportHeight, nameTop } = await author.evaluate((element) => {
    const log = element.closest<HTMLElement>('.dm-log');
    if (log === null) throw new Error('DM log missing');
    log.scrollTop = 0;
    const { top, height } = element.getBoundingClientRect();
    const nameTop = top - log.getBoundingClientRect().top - log.clientTop;
    const nameMiddle = nameTop + height / 2;
    return {
      viewportHeight: window.innerHeight + Math.round(log.scrollHeight - nameMiddle - log.clientHeight),
      nameTop,
    };
  });
  await dm.getByRole('button', { name: 'Back', exact: true }).tap();
  await page.setViewportSize({ width: options.viewport.width, height: viewportHeight });
  await dmRow(page, aliceName).tap();
  await expect(rows).toHaveCount(bodies.length);
  await expect.poll(() => log.evaluate((el) => el.scrollTop), {
    message: 'the log scrolls past the author’s normal position',
  }).toBeGreaterThan(Math.max(0, nameTop));
  await expect.poll(() => log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(1);
  await expect.poll(() => authorClearance(author), {
    message: 'the full author name is inside the visible log at the bottom',
  }).toBeGreaterThanOrEqual(0);
  await expect(author).toBeInViewport({ ratio: 1 });
  await expect.poll(() => author.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
});

test('#2702 the Message button fits in both member lists at the audit sizes without changing row height', async ({ meet, secrets, world }) => {
  const room = `member-dm-${Date.now().toString(36)}`;
  const name = `${room}-viewer`;
  const peer = `${room}-${'w'.repeat(60)}`;
  // A short name, as the audit's bob: its presence keeps its own line
  // when Message arrives, just as on the row with the long name.
  const short = `s${Date.now().toString(36).slice(-3)}`;
  await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: room });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 3, landing_channels: [room] });
  secrets.push(code);
  const redeem = (person: string) =>
    ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1,
      { code, name: person, password: accountPassword } satisfies RedeemInviteRequestV2);
  const viewer = await redeem(name);
  const target = await redeem(peer);
  const brief = await redeem(short);
  secrets.push(viewer.token, target.token, brief.token);
  const managed = await call(world, world.tokens.operator, 'PUT', `/v1/channels/${room}/members/${String(target.principal.id)}`, { manages: true });
  expect(managed.status, `making ${peer} a channel manager`).toBe(204);

  for (const [size, options, desktop] of [
    ['1440×900 browser', { viewport: { width: 1440, height: 900 } }, false],
    ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }, true],
    [...phones[0], false],
  ] as const) {
    const { page } = await meet({ ...options, serviceWorkers: 'block' });
    // Hold inbox readiness until the presence and badge positions are measured,
    // then fail the inbox's reads until recovered: it tries again after a
    // while. The live stream also supplies a snapshot, so keep this on the
    // HTTP path: the stream is held open and silent. Closing it would have it
    // reconnect, each time with a ticket from the address bucket every page
    // of this test shares.
    await page.routeWebSocket('**/v1/events/person/ws**', () => undefined);
    let releaseSnapshot = (): void => undefined;
    const heldSnapshot = new Promise<void>((resolve) => { releaseSnapshot = resolve; });
    let failing = true;
    await page.route('**/v1/dms/snapshot', async (route) => {
      await heldSnapshot;
      if (failing) await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ code: 'unavailable', message: 'failed for the test' }) });
      else await route.continue();
    });
    await signIn(page, world, viewer.token, name);
    if (desktop) await drawDesktopStrip(page);
    await openChannel(page, room);
    const members = page.getByRole('button', { name: 'Members', exact: true });
    if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
    const panel = page.getByRole('region', { name: 'Members list' });
    const channelPeople = panel.getByRole('list', { name: /^(Online|Offline) — / });
    const communityPeople = await openCommunityMembers(panel);
    const profileButton = page.getByRole('button', { name: peer, exact: true });
    const row = channelPeople.getByRole('listitem').filter({ has: profileButton });
    const message = row.getByRole('button', { name: `Message ${peer}`, exact: true });
    await expect(row.locator('.ag-status')).toHaveText('offline');
    await expect(row.locator('[data-identity="manager"]')).toBeVisible();
    await expect(message).toHaveCount(0);
    const detailPositions = () => row.evaluate((element) => {
      const rowBox = element.getBoundingClientRect();
      return [...element.querySelectorAll(':scope > .member-details > *')].map((item) => {
        const { left, top } = item.getBoundingClientRect();
        // Measure from the row so scrolling the panel leaves these distances unchanged.
        return { top: Math.round(top - rowBox.top), left: Math.round(left - rowBox.left) };
      });
    });
    // Where things sit up and down (issue #2702): each member row's top and
    // height in both lists, the row's presence and badges, and the person's
    // profile card, open beside the row. The arrival of Message moves none.
    const card = page.getByRole('dialog', { name: peer });
    const vertical = () => panel.evaluate((element) => {
      const panelTop = element.getBoundingClientRect().top;
      const box = (item: Element) => {
        const { top, left, height } = item.getBoundingClientRect();
        return { top: Math.round(top - panelTop), left: Math.round(left), height: Math.round(height) };
      };
      const cardShown = element.querySelector('.profile-card');
      return {
        rows: [...element.querySelectorAll('li.ag-person, li.community-member')].map(box),
        marks: [...element.querySelectorAll('li.ag-person > .member-details > :is(.ag-status, .identity-mark)')].map(box),
        card: cardShown === null ? null : box(cardShown),
      };
    });
    await row.getByRole('button', { name: peer, exact: true }).click();
    await expect(card).toBeVisible();
    // The snapshot below is compared with later ones, so what loads by itself
    // (issue #2806) has to be in it: the community directory's rows, and the
    // card's Block button, which waits for the list of blocked people.
    await expect(communityPeople.getByRole('button', { name: peer, exact: true })).toBeVisible();
    await expect(card.getByRole('button', { name: 'Block…', exact: true })).toBeVisible();
    // The short-named row's presence keeps a line below the name.
    const shortRow = channelPeople.getByRole('listitem').filter({ has: page.getByRole('button', { name: short, exact: true }) });
    const detailBelowName = () => shortRow.evaluate((element) => {
      const name = element.querySelector('.ag-name > button');
      const details = element.querySelector(':scope > .member-details');
      if (name === null || details === null) throw new Error('the short-named row has no name or details');
      return details.getBoundingClientRect().top >= name.getBoundingClientRect().bottom;
    });
    const before = await detailPositions();
    const verticalBefore = await vertical();
    expect(verticalBefore.card, `${size}: the profile card is open`).not.toBeNull();
    expect(await detailBelowName(), `${size}: the short-named row has a detail line while the inbox loads`).toBe(true);
    const failed = page.waitForResponse((response) => response.url().includes('/v1/dms/snapshot') && response.status() === 503);
    releaseSnapshot();
    await failed;
    await expect(message).toHaveCount(0);
    expect(await vertical(), `${size}: rows, presence, badges and the open card keep their place when the inbox read fails`).toEqual(verticalBefore);
    failing = false;
    // The inbox tries again after five seconds.
    await expect(row.getByRole('button', { name: `Message ${peer}`, exact: true }).first()).toBeVisible({ timeout: 15_000 });
    await expect(communityPeople.getByRole('button', { name: `Message ${peer}`, exact: true })).toBeVisible();
    expect(await vertical(), `${size}: rows, presence, badges and the open card keep their place when the inbox is ready`).toEqual(verticalBefore);
    await card.getByRole('button', { name: 'Close', exact: true }).click();
    await expect(card).toHaveCount(0);
    for (const list of [channelPeople, communityPeople]) {
      const button = list.getByRole('button', { name: `Message ${peer}`, exact: true });
      await expect(button).toHaveAttribute('title', `Message ${peer}`);
      await button.scrollIntoViewIfNeeded();
      // Within a pixel's fraction: a scrolled panel can leave one.
      await expect(button).toBeInViewport({ ratio: 0.99 });
      await button.click({ trial: true });
    }
    expect(await detailPositions(), `${size}: presence and badges keep their position within the row`).toEqual(before);
    expect(await detailBelowName(), `${size}: the short-named row still has a detail line with Message`).toBe(true);
    // Message's fixed width holds its icon in either font.
    for (const button of await channelPeople.getByRole('button', { name: /^Message / }).all()) {
      const clipped = await button.evaluate((element) => element.scrollWidth - element.clientWidth);
      expect(clipped, `${size}: the Message icon fits its button`).toBeLessThanOrEqual(0);
    }
    if ('isMobile' in options) {
      const profile = row.getByRole('button', { name: peer, exact: true });
      const menu = row.getByRole('button', { name: `Actions for ${peer}`, exact: true });
      await expect(menu).toBeVisible();
      const [rowBox, profileBox, messageBox, menuBox] = await Promise.all([
        row.boundingBox(), profile.boundingBox(), message.boundingBox(), menu.boundingBox(),
      ]);
      if (rowBox === null || profileBox === null || messageBox === null || menuBox === null) {
        throw new Error(`${size}: the channel member row or one of its buttons has no layout box`);
      }
      expect(menuBox.width, 'menu touch target').toBeGreaterThanOrEqual(44);
      expect(menuBox.x + menuBox.width, 'menu is flush with the right edge of the row').toBeCloseTo(rowBox.x + rowBox.width, 1);
      for (const [first, second, label] of [
        [profileBox, menuBox, 'profile and menu'],
        [profileBox, messageBox, 'profile and Message'],
        [messageBox, menuBox, 'Message and menu'],
      ] as const) {
        const overlap = first.x < second.x + second.width && second.x < first.x + first.width
          && first.y < second.y + second.height && second.y < first.y + first.height;
        expect(overlap, `${size}: ${label} overlap`).toBe(false);
      }
    }
    const panelOverflow = await page.getByRole('complementary', { name: 'Members panel' })
      .evaluate((element) => element.scrollWidth - element.clientWidth);
    expect(panelOverflow, `${size}: the members panel fits without horizontal scrolling`).toBeLessThanOrEqual(0);
    await expectFits(page, `${size} with the members panel open`);
    // Each page stays open for the fixture's leak scan at teardown.
  }
});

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
    const [aliceName, bobName] = [`dm-alice-${'w'.repeat(60)}`, 'dm-bob'];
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
      await expect(page.getByRole('region', { name: 'Voice', exact: true })).toContainText('Voice is not set up on this server');
      await expect(dmInbox(page).getByRole('button', { name: 'DM contact preferences' })).toBeVisible();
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

    await test.step('P2700 the whole phone header fits on one row with a long peer name', async () => {
      const page = bob.page;
      const header = transcript(page, aliceName).locator('header.dm-header');
      const back = header.getByRole('button', { name: 'Back', exact: true });
      const peer = header.getByRole('heading', { name: aliceName, exact: true });
      const callButton = header.getByRole('button', { name: `Call ${aliceName}`, exact: true });
      for (const element of [header, back, peer, callButton]) await expect(element).toBeInViewport({ ratio: 1 });
      const [headerBox, backBox, peerBox, callBox] = await Promise.all([header.boundingBox(), back.boundingBox(), peer.boundingBox(), callButton.boundingBox()]);
      if (headerBox === null || backBox === null || peerBox === null || callBox === null) throw new Error('Missing the DM header or one of its controls');
      expect(headerBox.height, 'the full DM header fits within one row').toBeLessThan(56);
      expect(backBox.x + backBox.width).toBeLessThanOrEqual(peerBox.x);
      expect(peerBox.x + peerBox.width).toBeLessThanOrEqual(callBox.x);
      for (const box of [backBox, callBox]) expect(box.height).toBeGreaterThanOrEqual(44);
      await expect(callButton).toHaveText(`Call ${aliceName}`);
      await expect(callButton).toBeEnabled();
      const backFill = await back.evaluate((element) => getComputedStyle(element).backgroundColor);
      await expect(callButton).not.toHaveCSS('background-color', backFill);
      await expect(peer).toHaveCSS('text-overflow', 'ellipsis');
      expect(await peer.evaluate((element) => element.scrollWidth > element.clientWidth)).toBe(true);
      expect(await header.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
      await expectFits(page, 'phone DM transcript');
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

    await test.step('P2700 both actions fit above a short final phone message', async () => {
      const page = bob.page;
      await sendDM(page, aliceName, 'Earlier in the transcript\n'.repeat(40).trim());
      await sendDM(page, aliceName, 'OK');
      const dm = transcript(page, aliceName);
      const log = dm.getByRole('log', { name: 'Messages' });
      const peerRow = log.getByRole('listitem').filter({ hasText: last });
      const hiddenPunctuation = peerRow.locator('.msg-head .vh');
      expect(await hiddenPunctuation.evaluate((element) => element instanceof HTMLElement && element.closest('.dm-log')?.contains(element.offsetParent))).toBe(true);
      const row = log.getByRole('listitem').last();
      await expect(row.getByText('OK', { exact: true })).toBeVisible();
      await expect(row.locator('.avatar')).toBeVisible();
      await expect(row.locator('.msg-head .author')).toHaveText(bobName);
      await expect(row.locator('.msg-head time')).toBeVisible();
      const more = row.getByRole('button', { name: /^More actions for your message/ });
      await expect(more).toBeInViewport({ ratio: 1 });
      await expect(row.getByText('Edit', { exact: true })).toHaveCount(0);
      await expect(row.getByText('Remove', { exact: true })).toHaveCount(0);
      await expect.poll(() => log.evaluate((element) => element.scrollHeight - element.clientHeight - element.scrollTop)).toBeLessThanOrEqual(1);
      await more.press('Enter');
      const edit = row.getByRole('menuitem', { name: 'Edit', exact: true });
      const remove = row.getByRole('menuitem', { name: 'Remove', exact: true });
      await expect(edit).toBeFocused();
      for (const action of [edit, remove]) {
        await expect(action).toBeInViewport({ ratio: 1 });
        const [logBox, actionBox, moreBox] = await Promise.all([log.boundingBox(), action.boundingBox(), more.boundingBox()]);
        if (logBox === null || actionBox === null || moreBox === null) throw new Error('Missing DM menu geometry');
        expect(actionBox.y).toBeGreaterThanOrEqual(logBox.y);
        expect(actionBox.y + actionBox.height).toBeLessThanOrEqual(moreBox.y);
      }
      await edit.press('ArrowDown');
      await expect(remove).toBeFocused();
      await remove.press('Escape');
      await expect(more).toBeFocused();
      await expectComposerLayout(page, aliceName, true);
      await expectFits(page, 'phone DM after closing the last message menu');
    });
  } finally {
    child?.kill('SIGKILL');
  }
});
