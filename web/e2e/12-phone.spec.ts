// Issue #467: the lobby fits a phone. At each phone size the lobby, a
// conversation and the panels beside it are no wider than the window, and a
// flow driven by taps alone lands where it is aimed. The voice panel, which
// needs LiveKit to show its controls, is tried at phone size in 10-voice; the
// operator's invite panel in 11-invites. This spec runs after both, so the
// person it adds to the fixture channels touches no other spec.
import type { Locator, Page } from '@playwright/test';
import { makeMemberLink, post, withDefaultChannels } from './api';
import { accountPassword, channelButton, conversation, credentialField, expect, expectFits, expectStateReadable, mainNav, messages, phones, phoneSizes, showView, signIn, statusLine, test } from './fixtures';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import type { InvitePermissionRequestV1 } from '../src/schema/generated';
import type { ListAccountNoticesResponseV1 } from '../src/schema/signin';
import { enter, inbound, joinVoice, type Someone } from './people';
import { dockerAvailable, startVoiceWorld } from './voice-world';
import { call, inviteUrl, ok, type World } from './world';

// Things a phone's width finds first: a word with no place to break, an
// address, and a line long enough to wrap many times. Each size posts its own.
const longWord = (size: string) => `p467-${size}-${'w'.repeat(160)}`;
const longAddress = (size: string) => `https://example.com/p467/${size}/${'segment/'.repeat(20)}end`;
const longLine = (size: string) => `p467 ${size} ${'a line that goes on for a while, '.repeat(12)}and ends`;

const unique = (label: string) => `p467-${label}-${String(Date.now())}`;

test('P2711 the collapsed password notice leaves more room for the feed on the 390×844 audit phone', async ({ meet, world }, info) => {
  const prefix = unique('p2711');
  for (let i = 1; i <= 28; i += 1) {
    await post(world, world.tokens.nick, 'general', `${prefix} ${String(i)}`);
  }
  const { page } = await meet(phoneSizes[2][1]);
  const notices: ListAccountNoticesResponseV1 = {
    notices: [{ id: 1, kind: 'password_set_by_link', by_name: 'the community operator', at: '2026-12-09T09:00:00Z' }],
  };
  await page.route('**/v1/notices/mine', (route) => route.fulfill({ json: notices }));
  await signIn(page, world, world.tokens.browser, 'browser-test');

  const chat = conversation(page);
  const notice = chat.locator('.account-notice');
  const header = chat.locator('.conv-head');
  const log = messages(page);
  const details = notice.getByRole('button', { name: 'Details' });
  const fullText = notice.getByText(/Your password was set through a link/);
  await expect(log.getByText(`${prefix} 28`, { exact: true })).toBeVisible();
  await expect(notice).toBeVisible();
  await frames(page);

  const [noticeBox, headerBox] = await Promise.all([notice.boundingBox(), header.boundingBox()]);
  const height = await page.evaluate(() => window.innerHeight);
  if (noticeBox === null || headerBox === null) throw new Error('The notice or channel header has no box');

  const collapsed = await log.evaluate((el, label) => {
    const bounds = el.getBoundingClientRect();
    const rows = [...el.querySelectorAll(':scope > .messages > li[data-message-id]')];
    const visible = rows.filter((row) => {
      const box = row.getBoundingClientRect();
      return row.textContent.includes(label) && box.top >= bounds.top - 1 && box.bottom <= bounds.bottom + 1;
    }).length;
    return { height: el.clientHeight, visible };
  }, prefix);
  // At 390×844 the top bar, channel header, composer and bottom nav use about
  // 312 px. The one-line notice uses 62 px with its margin. Budget 96 px for
  // the notice to allow 34 px of layout slack. On main, the full paragraph takes
  // at least three 21.75 px lines plus the separate 44 px Dismiss row, its gap,
  // padding, borders and margin (143 px or more).
  const minFeedHeight = 844 - 312 - 96;
  await info.attach('phone chat feed space', {
    contentType: 'application/json',
    body: JSON.stringify({ viewportHeight: height, noticeHeight: noticeBox.height, headerHeight: headerBox.height, minFeedHeight, collapsed }),
  });
  expect(collapsed.height, 'chat feed height on the 390×844 audit phone').toBeGreaterThanOrEqual(minFeedHeight);
  expect((headerBox.y + headerBox.height - noticeBox.y) / height).toBeLessThan(0.15);
  await expect(details).toHaveAttribute('aria-expanded', 'false');
  await expect(fullText).toBeHidden();
  await expect(notice.getByText('Password set by link', { exact: true })).toBeVisible();

  await details.tap();
  await expect(details).toHaveAttribute('aria-expanded', 'true');
  await expect(fullText).toBeVisible();
  await expect(notice.getByRole('button', { name: 'Dismiss' })).toBeVisible();
  await details.tap();
  await expect(fullText).toBeHidden();
  await expectFits(page, 'the collapsed account notice');
});

test('P2711 a long operator name wraps in the expanded notice at 320 px', async ({ meet, world }) => {
  const { page } = await meet(phoneSizes[0][1]);
  const operator = 'W'.repeat(80);
  const notices: ListAccountNoticesResponseV1 = {
    notices: [{ id: 1, kind: 'password_set_by_link', by_name: operator, at: '2026-12-09T09:00:00Z' }],
  };
  await page.route('**/v1/notices/mine', (route) => route.fulfill({ json: notices }));
  await signIn(page, world, world.tokens.browser, 'browser-test');

  const notice = conversation(page).locator('.account-notice');
  await notice.getByRole('button', { name: 'Details' }).tap();
  await expect(notice.getByText(operator)).toBeVisible();
  const body = notice.locator('.account-notice-body');
  const { scrollWidth, clientWidth } = await body.evaluate((el) => ({ scrollWidth: el.scrollWidth, clientWidth: el.clientWidth }));
  expect(scrollWidth).toBeLessThanOrEqual(clientWidth);
  await expectFits(page, 'the expanded account notice');
});

for (const [size, options] of phoneSizes) {
  test(`P2705 at ${size} the Aa button is a 44 px touch target matching the other composer buttons`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const chat = conversation(page);
    const formatting = chat.getByRole('button', { name: 'Formatting', exact: true });
    await expect(formatting).toBeVisible();
    const { width = 0, height = 0 } = (await formatting.boundingBox()) ?? {};
    expect(width, 'Aa width').toBeGreaterThanOrEqual(44);
    expect(height, 'Aa height').toBeGreaterThanOrEqual(44);

    for (const name of ['Attach', 'Add emoji', 'Send']) {
      const button = chat.getByRole('button', { name, exact: true });
      const rect = await button.boundingBox();
      expect(rect?.width, `${name} width matches Aa`).toBe(width);
      expect(rect?.height, `${name} height matches Aa`).toBe(height);
    }
    await expectFits(page, 'the lobby with the phone composer');
  });
}

// Issue #2171: parked Chat keeps its height and scroll position even if the
// viewport shrinks on Voice. On return Chat uses its usual height there.
for (const [width, height, voiceStartHeight = height] of [[640, 360], [690, 540], [390, 560], [390, 640, 844]] as const) {
  const size = `${String(width)}×${String(height)}`;
  const where = voiceStartHeight === height ? `at ${size}` : `after shrinking to ${size} on Voice`;
  test(`P2171 ${where} hidden Chat adds no document scroll`, async ({ meet, world }) => {
    // Unique per run, so the test can repeat against one community.
    const prefix = unique(`p2171-${String(width)}x${String(height)}-${String(voiceStartHeight)}`);
    for (let i = 1; i <= 8; i += 1) {
      await post(world, world.tokens.nick, 'general', `${prefix} ${String(i)} ${'words that wrap around the line, '.repeat(12)}end`);
    }
    const viewport = { width, height };
    const { page } = await meet({ ...phoneSizes[2][1], viewport });
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const chat = page.locator('.conversation');
    const log = chat.locator('.log');
    const composer = page.getByLabel('Message #general');
    await expect(composer).toBeVisible();
    await expect(log.getByText(`${prefix} 8`)).toBeVisible();
    await frames(page);
    const chatHeight = await chat.evaluate((el) => el.getBoundingClientRect().height);

    if (voiceStartHeight !== height) {
      await page.setViewportSize({ width, height: voiceStartHeight });
      await frames(page);
    }
    const parkedHeight = await chat.evaluate((el) => el.getBoundingClientRect().height);
    const placed = await log.evaluate((el) => {
      el.scrollTop = el.scrollHeight - el.clientHeight - 40;
      return el.scrollTop;
    });
    expect(placed, 'the reader is scrolled up from the end').toBeGreaterThan(0);
    await frames(page);
    await showView(page, 'Voice');
    await expect(composer).toBeHidden();
    if (voiceStartHeight !== height) await page.setViewportSize(viewport);
    await frames(page);
    const { scroll, inner } = await page.evaluate(() => ({ scroll: document.documentElement.scrollHeight, inner: window.innerHeight }));
    expect(scroll, `document height ${where}`).toBeLessThanOrEqual(inner);
    expect(await chat.evaluate((el) => el.getBoundingClientRect().height), `parked Chat height ${where}`).toBe(parkedHeight);
    expect(await log.evaluate((el) => el.scrollTop), `parked log scrollTop ${where}`).toBe(placed);

    await showView(page, 'Chat');
    await expect(composer).toBeVisible();
    await frames(page);
    expect(await chat.evaluate((el) => el.getBoundingClientRect().height), `Chat height on return ${where}`).toBe(chatHeight);
    expect(await log.evaluate((el) => el.scrollTop), `log scrollTop on return ${where}`).toBe(placed);
  });
}

test('P2696 the phone Voice controls clear the navigation while watching a share', async ({ browser, world }, info) => {
  if (!dockerAvailable()) {
    if (process.env['CI'] !== undefined) throw new Error('the phone share layout test needs Docker for the pinned LiveKit image');
    info.skip(true, 'the phone share layout test needs Docker for the pinned LiveKit image');
    return;
  }

  const vw = await startVoiceWorld(world);
  const people: Someone[] = [];
  try {
    const bob = await enter(browser, vw, vw.bob, { context: { ...phoneSizes[2][1], deviceScaleFactor: 2 } });
    people.push(bob);
    const { page } = bob;
    await showView(page, 'Voice');
    const lobby = page.locator('.lobby.phone.view-voice');
    const dock = lobby.locator('> .dock');
    const nav = mainNav(page);
    const voice = dock.getByRole('region', { name: 'Voice', exact: true });

    const alice = await enter(browser, vw, vw.alice);
    people.push(alice);
    const carol = await enter(browser, vw, vw.carol);
    people.push(carol);
    for (const person of [alice, bob, carol]) await joinVoice(person, 'Join voice');
    await expect(voice.getByRole('heading', { name: '3 in voice' })).toBeVisible();
    await alice.page.getByRole('button', { name: 'Share screen', exact: true }).click();
    await page.getByRole('button', { name: 'Watch stream', exact: true }).click({ timeout: 30_000 });
    const share = page.getByRole('region', { name: 'Shared screen' });
    await expect(share).toBeVisible();
    await expect.poll(async () => (await inbound(page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);

    const leave = voice.getByRole('button', { name: 'Leave voice' });
    const options = voice.getByRole('button', { name: 'Voice options' });
    const optionsPanel = page.locator('#voice-options');
    const diagnostics = optionsPanel.getByRole('button', { name: 'Voice diagnostics' });
    const readout = optionsPanel.locator('.voice-diagnostics');
    const scrollToEnd = async () => {
      // Exercise the page, dock and options sheet, which scroll separately.
      await lobby.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await dock.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await optionsPanel.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await frames(page);
    };
    const expectAboveNav = async (control: Locator, label: string) => {
      const [box, navBox] = await Promise.all([control.boundingBox(), nav.boundingBox()]);
      if (box === null || navBox === null) throw new Error(`${label} or the navigation has no box`);
      expect(box.y + box.height, `${label} ends above the navigation`).toBeLessThanOrEqual(navBox.y);
      await expect(control, `${label} is fully visible`).toBeInViewport({ ratio: 1 });
    };

    await scrollToEnd();
    await expect(nav).toBeInViewport({ ratio: 1 });
    await expectAboveNav(leave, 'Leave voice at the end of the 390×844 Voice view');
    await expect(diagnostics).toHaveCount(0);
    await options.tap();
    await diagnostics.scrollIntoViewIfNeeded();
    await expectAboveNav(diagnostics, 'Voice diagnostics in Voice options at 390×844');
    await optionsPanel.getByRole('button', { name: 'Close', exact: true }).tap();

    await page.setViewportSize({ width: 360, height: 640 });
    await lobby.evaluate((el) => { el.scrollTop = 0; });
    await frames(page);
    const stage = lobby.locator('.stage');
    const call = stage.locator('> .call-view');
    expect(await call.evaluate((el) => el.scrollHeight - el.clientHeight), 'the 360×640 player needs no internal scroll').toBeLessThanOrEqual(1);
    const stageBottom = await stage.evaluate((el) => el.getBoundingClientRect().bottom);
    const dockTop = await dock.evaluate((el) => el.getBoundingClientRect().top);
    expect(stageBottom, 'the stage ends before the dock').toBeLessThanOrEqual(dockTop);
    await expectAboveNav(share.locator('.share-controls'), 'The share controls at 360×640');

    await scrollToEnd();
    await options.tap();
    await diagnostics.tap();
    await expect(diagnostics).toHaveAttribute('aria-expanded', 'true');
    await expect(readout.getByRole('heading', { name: 'Screen-share quality' })).toBeVisible();

    // With the readout open in Voice options, its controls and stats clear the
    // navigation. Close the sheet before trying Leave in the dock beneath it.
    await scrollToEnd();
    await expect(nav).toBeInViewport({ ratio: 1 });
    await expectAboveNav(diagnostics, 'Voice diagnostics in the sheet with diagnostics open');
    await expectAboveNav(readout, 'The diagnostics readout');

    await diagnostics.tap();
    await expect(readout).toBeHidden();
    await optionsPanel.getByRole('button', { name: 'Close', exact: true }).tap();
    await leave.tap({ trial: true });
    // Keep the share open and use the first viewport in 16px steps that fits
    // the shorter dock. That leaves at most one step of spare viewport height.
    const step = 16;
    for (let height = 640; height <= 1072; height += step) {
      await page.setViewportSize({ width: 390, height });
      await frames(page);
      if (await lobby.evaluate((el) => el.scrollHeight <= el.clientHeight)) break;
    }
    expect(await lobby.evaluate((el) => el.scrollHeight - el.clientHeight), 'short controls fit alongside the watched share').toBe(0);
    await expect(nav).toBeInViewport({ ratio: 1 });
    await expect(diagnostics).toHaveCount(0);
    await expectAboveNav(leave, 'Leave voice with short controls and diagnostics in Voice options');
    const lastBottom = await leave.evaluate((el) => el.getBoundingClientRect().bottom);
    const navTop = await nav.evaluate((el) => el.getBoundingClientRect().top);
    const padding = await dock.evaluate((el) => Number.parseFloat(getComputedStyle(el).paddingTop));
    expect(navTop - lastBottom, 'only normal dock padding and spare viewport space follow the last control').toBeLessThanOrEqual(padding + step + 1);
  } finally {
    try {
      await Promise.all(people.map((person) => person.close()));
    } finally {
      vw.stop();
    }
  }
});

const classicScrollbarTest = test.extend({
  launchOptions: async ({ launchOptions }, use) => {
    await use({ ...launchOptions, ignoreDefaultArgs: ['--hide-scrollbars'] });
  },
});

classicScrollbarTest('P2173 the log keeps following when its width changes across Voice', async ({ meet, world }) => {
  const prefix = unique('p2173-classic-scrollbar');
  for (let i = 1; i <= 12; i += 1) {
    await post(world, world.tokens.nick, 'general', `${prefix} ${String(i)} ${'words that wrap around the line, '.repeat(4)}end`);
  }
  const { page } = await meet({ viewport: { width: 320, height: 480 } });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const composer = page.getByLabel('Message #general');
  const log = page.locator('.conversation .log');
  await expect(log.getByText(`${prefix} 12`)).toBeVisible();
  await frames(page);
  // Scroll anchoring stays on, as in a real browser: its scroll arrives
  // before the resize observer, so this exercises the onScroll guard as well
  // as the observer (both halves of #2173's fix).
  const chatWidth = await log.evaluate((el) => {
    el.scrollTop = el.scrollHeight;
    return el.clientWidth;
  });
  await frames(page);

  await showView(page, 'Voice');
  await expect(composer).toBeHidden();
  await frames(page);
  expect(await log.evaluate((el) => el.clientWidth), 'the log widens when Voice loses the document scrollbar').toBeGreaterThan(chatWidth);

  await showView(page, 'Chat');
  await expect(composer).toBeVisible();
  await frames(page);
  expect(await log.evaluate((el) => el.clientWidth), 'the document scrollbar returns with Chat').toBe(chatWidth);
  expect(await log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop), 'the log is still at the end').toBeLessThanOrEqual(1);

  const body = unique('p2173-after-voice');
  await post(world, world.tokens.nick, 'general', body);
  await expect(log.getByText(body)).toBeVisible();
  await expectInside(page, log.getByRole('listitem').filter({ hasText: body }), log, 'the first message after returning from Voice');
});

for (const [size, options] of phones) {
  test(`P467 at ${size} the lobby, a conversation, the account form, the report panel and the members panel fit the screen`, async ({ meet, world }) => {
    for (const body of [longWord(size), longAddress(size), longLine(size)]) await post(world, world.tokens.nick, 'general', body);
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(messages(page).getByText(longWord(size))).toBeVisible();
    await expect(messages(page).getByText(longAddress(size))).toBeVisible();
    await expect(statusLine(page).getByText(new URL(world.origin).host, { exact: true })).toBeVisible();
    await expectFits(page, 'the lobby with general open');
    // On the shared server the voice section says voice is not set up. It is
    // the Voice view's; not in voice, the strip is not under Chat.
    await expect(page.getByRole('region', { name: 'Voice', exact: true })).toBeHidden();
    await showView(page, 'Voice');
    await expect(page.getByRole('region', { name: 'Voice', exact: true })).toContainText('Voice is not set up on this server');
    await expectFits(page, 'the Voice view');
    await showView(page, 'Channels');
    await expectFits(page, 'the Channels view');
    // The channel directory and the creation form fit too (issue #991).
    const channelsNav = page.getByRole('navigation', { name: 'Channels' });
    await channelsNav.getByRole('button', { name: 'Browse channels' }).tap();
    await expect(channelsNav.getByRole('list', { name: 'All channels' })).toBeVisible();
    await expectFits(page, 'the Channels view with the directory open');
    await channelsNav.getByRole('button', { name: 'Browse channels' }).tap();
    await channelsNav.getByRole('button', { name: 'New channel' }).tap();
    await expect(page.getByRole('form', { name: 'New channel' }).getByRole('radio', { name: /^Private/ })).toBeVisible();
    await expectFits(page, 'the Channels view with the New channel form open');
    await channelsNav.getByRole('button', { name: 'New channel' }).tap();
    await showView(page, 'Chat');

    // The whisper picker lays its people out in the composer.
    await page.getByLabel('To:').selectOption({ label: 'Whisper to…' });
    await expect(conversation(page).getByRole('group', { name: 'Whisper to' })).toBeVisible();
    await expectFits(page, 'the composer with the whisper picker open');
    await page.getByLabel('To:').selectOption({ label: '#general' });

    // The account form and Report a problem are in Settings (issue #536).
    const settings = page.getByRole('button', { name: 'Settings' });
    await settings.tap();
    await expect(page.getByRole('dialog', { name: 'Settings' })).toBeVisible();
    await expectFits(page, 'the lobby with Settings open');
    await page.getByRole('button', { name: 'Change your name' }).tap();
    await expect(page.getByLabel('New name')).toBeVisible();
    await expectFits(page, 'the lobby with the account form open');
    await page.getByRole('button', { name: 'Change your name' }).tap();

    // The Report a problem panel (issue #511) stays on the screen.
    const report = page.getByRole('button', { name: 'Report a problem' });
    await report.tap();
    await expect(report).toHaveAttribute('aria-expanded', 'true');
    await expect(page.getByRole('form', { name: 'Report a problem' })).toBeVisible();
    await expectFits(page, 'the lobby with the report panel open');
    await expectOnScreen(page, page.locator(`[id="${(await report.getAttribute('aria-controls')) ?? ''}"]`), 'the report panel');
    await report.tap();
    await expect(page.getByRole('form', { name: 'Report a problem' })).toBeHidden();
    await page.getByRole('dialog', { name: 'Settings' }).getByRole('button', { name: 'Close', exact: true }).tap();
    await expect(settings).toBeFocused();

    // The members panel starts closed on a narrow screen.
    const members = page.getByRole('button', { name: 'Members', exact: true });
    await expect(members).toHaveAttribute('aria-expanded', 'false');
    await members.tap();
    await expect(page.getByRole('region', { name: 'Members list' })).toBeVisible();
    await expect(page.getByRole('region', { name: 'Community members' })).toBeVisible();
    await expectFits(page, 'the lobby with the members panel open');
  });

  // Issue #589: the whisper picker takes height from the log. A reader at the
  // newest message stays there; one who has scrolled up is not moved.
  test(`P589 at ${size} the newest message stays in view when the whisper picker opens and closes`, async ({ meet, world }) => {
    const bodies = Array.from({ length: 40 }, (_, i) => `p589 ${size} line ${String(i + 1)}`);
    for (const body of bodies) await post(world, world.tokens.nick, 'general', body);
    const last = bodies[bodies.length - 1] ?? '';
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const log = messages(page);
    const newest = log.getByRole('listitem').filter({ hasText: last });
    await expect(newest).toBeVisible();
    const scrolls = await log.evaluate((el) => el.scrollHeight > el.clientHeight);
    expect(scrolls, 'the conversation is longer than the log').toBe(true);
    await expectInside(page, newest, log, 'the newest message on opening the channel');

    const to = page.getByLabel('To:');
    const picker = conversation(page).getByRole('group', { name: 'Whisper to' });
    await to.selectOption({ label: 'Whisper to…' });
    await expect(picker).toBeVisible();
    await expectInside(page, newest, log, 'the newest message with the whisper picker open');
    await to.selectOption({ label: '#general' });
    await expect(picker).toBeHidden();
    await expectInside(page, newest, log, 'the newest message with the whisper picker closed');

    // Scrolled up by more than the 24px that still counts as the end.
    await log.evaluate((el) => {
      el.scrollTop = el.scrollHeight - el.clientHeight - 200;
    });
    await frames(page);
    const before = await firstVisible(log);
    await to.selectOption({ label: 'Whisper to…' });
    await expect(picker).toBeVisible();
    await frames(page);
    expect(Math.abs((await firstVisible(log)).top - before.top), `${before.text} moved with the picker open`).toBeLessThanOrEqual(1);
    await to.selectOption({ label: '#general' });
    await expect(picker).toBeHidden();
    await frames(page);
    const after = await firstVisible(log);
    expect(after.text, 'the first message in view').toBe(before.text);
    expect(Math.abs(after.top - before.top), `${before.text} moved with the picker closed`).toBeLessThanOrEqual(1);
  });

  test(`P467 at ${size} a member opens a channel, posts and makes a member link, all by tapping`, async ({ meet, secrets, world }) => {
    await withDefaultChannels(world, ['general', 'nets-demo'], async () => {
      const made = await makeMemberLink(world, world.tokens.operator);
      const name = unique(size.slice(0, 3));
      const { page } = await meet(options);
      await page.goto(inviteUrl(world, made.code));
      await expectFits(page, 'the invite landing page');
      await page.getByRole('button', { name: 'Create an account', exact: true }).tap();
      // An invite makes an account with a password (issue #713).
      await page.getByLabel('Your name').tap();
      await page.getByLabel('Your name').fill(name);
      await page.getByLabel('Choose a password').fill(accountPassword);
      await page.getByLabel('Type the password again').fill(accountPassword);
      await page.getByRole('button', { name: 'Create account', exact: true }).tap();
      await expect(statusLine(page)).toContainText(name);
      await expect(statusLine(page)).toContainText('Connected');
      await keepToken(page, secrets);
      await expectFits(page, 'the lobby of a new member');

      // Open a channel and back again, then post in it: each channel is chosen
      // in Channels, which returns to Chat.
      await tapChannel(page, 'nets-demo');
      await expect(page.getByRole('heading', { name: 'nets-demo' })).toBeVisible();
      await tapChannel(page, 'general');
      await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
      const body = `${name} posted by tapping`;
      const box = page.getByLabel('Message #general');
      await box.tap();
      await expect(box).toBeFocused();
      await box.fill(body);
      await page.getByRole('button', { name: 'Send' }).tap();
      await expect(messages(page).getByRole('listitem').filter({ hasText: body })).toHaveCount(1);
      await expect(messages(page).getByRole('listitem').filter({ hasText: body })).not.toContainText('Sending');
      await expectFits(page, 'a conversation after a post');

      // F18: a touch screen has no Enter or Esc, so the editor names the
      // buttons, and nothing names a keyboard key.
      const mine = messages(page).getByRole('listitem').filter({ hasText: body });
      await mine.getByRole('button', { name: /^More actions for / }).tap();
      await page.getByRole('menuitem', { name: 'Edit' }).tap();
      await expect(page.getByText('Editing. Save or Cancel.')).toBeVisible();
      await expect(page.getByText(/Enter to save/)).toHaveCount(0);
      await page.getByRole('button', { name: 'Cancel' }).tap();

      // The link panel (issue #990): open it, choose a use limit, make a link,
      // and see it listed, all by tapping.
      const panel = page.getByRole('region', { name: 'Invites' });
      await panel.getByRole('button', { name: 'Invite someone' }).tap();
      await expect(panel.getByRole('button', { name: 'Make link' })).toBeVisible();
      const limit = panel.getByRole('checkbox', { name: 'Limit the number of people' });
      await limit.tap();
      await expect(limit).toBeChecked();
      await expect(panel.getByRole('spinbutton')).toBeVisible();
      await expectFits(page, 'the link form with a use limit');
      await panel.getByRole('button', { name: 'Make link' }).tap();
      await expect(panel.getByRole('textbox', { name: 'Invite link' })).toBeVisible();
      await expect(panel.getByRole('list', { name: 'Your links' }).getByRole('listitem')).toHaveCount(1);
      await expectFits(page, 'the link panel with a new link');
      await panel.getByRole('button', { name: 'Done' }).tap();
      await expect(panel.getByRole('textbox', { name: 'Invite link' })).toHaveCount(0);
    });
  });

  // Issue #990: the bare address of a server that is invite-only is a sign-in
  // page and one line, and fits the screen; no account and no guest visit is
  // offered.
  test(`P990 at ${size} the sign-in-only front door fits and offers nothing to join`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    await expect(page.getByText('You need an invite link or an account to join.')).toBeVisible();
    await expect(page.getByRole('button', { name: /create an account|guest/i })).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
    await expectFits(page, 'the sign-in-only front door');
  });

  // Issue #601: the channel row shows there are more channels than fit, and
  // the buttons that are only an icon, and the audience select, are big
  // enough for a finger. A new person, made through the API rather than by an
  // invite (redeeming counts against the network's tries, which 13-sign-in-
  // link needs), in channels of their own, so the shared fixture people's
  // lists are left as they are. They may invite, so Invite someone is shown.
  test(`P601 at ${size} the navigation, the top bar's buttons and the audience select are finger-sized, and more channels than fit are a column to scroll`, async ({ meet, secrets, world }) => {
    const tag = `p601-${size.slice(0, 3)}-${String(Date.now())}`;
    const op = world.tokens.operator;
    const person: CreatePrincipalRequest = { kind: 'human', name: tag };
    const id = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, person)).principal.id;
    const label: CreateCredentialRequestV1 = { label: tag };
    const { token } = await ok(world, op, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, label);
    secrets.push(token);
    const mayInvite: InvitePermissionRequestV1 = { may_invite: true };
    await done(world, op, 'PUT', `/v1/principals/${String(id)}/invite-permission`, mayInvite);
    const names = Array.from({ length: 8 }, (_, i) => `${tag}-${String(i + 1)}`);
    for (const channel of names) {
      await done(world, op, 'POST', '/v0/channels', { name: channel });
      await done(world, op, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(id)}`);
    }
    const { page } = await meet(options);
    await signIn(page, world, token, tag);
    await expect(page.getByLabel('To:')).toBeVisible();

    for (const [what, target] of [
      ['Members', page.getByRole('button', { name: 'Members', exact: true })],
      ['Settings', page.getByRole('button', { name: 'Settings' })],
      ['Invite someone', page.getByRole('region', { name: 'Invites' }).getByRole('button', { name: 'Invite someone' })],
      ['the audience select', page.getByLabel('To:')],
    ] as const) {
      const box = await target.boundingBox();
      if (box === null) throw new Error(`${what} has no box on the screen`);
      const where = `${what} is ${String(box.width)}×${String(box.height)}`;
      expect(box.width, where).toBeGreaterThanOrEqual(44);
      expect(box.height, where).toBeGreaterThanOrEqual(44);
    }
    await expectFits(page, 'the lobby with more channels than fit');

    // The navigation's three buttons are finger-sized too, and the channels
    // are the Channels view: a column of full-width rows (issue #929, which
    // replaced the sideways row and its fade), none beyond the screen's edge,
    // each reachable by scrolling the view.
    for (const view of ['Chat', 'Channels', 'Voice'] as const) {
      const box = await mainNav(page).getByRole('button', { name: view, exact: true }).boundingBox();
      if (box === null) throw new Error(`${view} has no box on the screen`);
      expect(box.width, `${view} is ${String(box.width)}×${String(box.height)}`).toBeGreaterThanOrEqual(44);
      expect(box.height, `${view} is ${String(box.width)}×${String(box.height)}`).toBeGreaterThanOrEqual(44);
    }
    await showView(page, 'Channels');
    const screen = page.viewportSize()?.width ?? 0;
    let left: number | null = null;
    for (const name of names) {
      const row = channelButton(page, name);
      await row.scrollIntoViewIfNeeded();
      await expect(row).toBeInViewport();
      const box = await row.boundingBox();
      if (box === null) throw new Error(`${name} has no box on the screen`);
      const where = `${name} is at x ${String(box.x)}, ${String(box.width)}×${String(box.height)}`;
      expect(box.height, where).toBeGreaterThanOrEqual(44);
      expect(box.x + box.width, where).toBeLessThanOrEqual(screen);
      left ??= box.x;
      expect(Math.abs(box.x - left), `${where}: the rows are one column`).toBeLessThanOrEqual(1);
    }
    await expectFits(page, 'the Channels view with more channels than fit');
  });
}

// tapChannel opens a channel with touch, as a phone does: Channels, the
// channel, and Chat is back.
async function tapChannel(page: Page, name: string): Promise<void> {
  await mainNav(page).getByRole('button', { name: 'Channels', exact: true }).tap();
  await channelButton(page, name).tap();
  await expect(mainNav(page).getByRole('button', { name: 'Chat', exact: true })).toHaveAttribute('aria-current', 'page');
}

// expectOnScreen checks that an element, scrolled into view, lies wholly
// inside the window. A box that starts left of the window's edge cannot be
// scrolled to, so expectFits alone does not see it.
async function expectOnScreen(page: Page, element: Locator, what: string): Promise<void> {
  await element.scrollIntoViewIfNeeded();
  const box = await element.boundingBox();
  const screen = page.viewportSize();
  if (box === null || screen === null) throw new Error(`${what} has no box on the screen`);
  const where = `${what} is at x ${String(box.x)}, y ${String(box.y)}, ${String(box.width)}×${String(box.height)} on a ${String(screen.width)}×${String(screen.height)} screen`;
  expect(box.x, where).toBeGreaterThanOrEqual(0);
  expect(box.y, where).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width, where).toBeLessThanOrEqual(screen.width);
  expect(box.y + box.height, where).toBeLessThanOrEqual(screen.height);
}

// expectInside checks that an element lies wholly inside the visible box of
// the log that scrolls it, once the page has settled.
async function expectInside(page: Page, element: Locator, log: Locator, what: string): Promise<void> {
  await frames(page);
  const box = await element.boundingBox();
  const frame = await log.boundingBox();
  if (box === null || frame === null) throw new Error(`${what} has no box on the screen`);
  const where = `${what} is at y ${String(box.y)}, ${String(box.height)} high, in a log from y ${String(frame.y)}, ${String(frame.height)} high`;
  expect(box.y, where).toBeGreaterThanOrEqual(frame.y - 1);
  expect(box.y + box.height, where).toBeLessThanOrEqual(frame.y + frame.height + 1);
}

// firstVisible is the first message whose bottom is below the log's top: its
// text and where its top is on the screen.
async function firstVisible(log: Locator): Promise<{ readonly text: string; readonly top: number }> {
  return log.evaluate((el) => {
    const top = el.getBoundingClientRect().top;
    for (const li of el.querySelectorAll('li')) {
      const box = li.getBoundingClientRect();
      if (box.bottom > top) return { text: li.textContent, top: box.top };
    }
    throw new Error('no message is in view');
  });
}

// frames waits for two animation frames: a resize and the scroll it causes
// are both drawn by then.
async function frames(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise<void>((done) => {
        requestAnimationFrame(() => {
          requestAnimationFrame(() => {
            done();
          });
        });
      }),
  );
}

// done makes an operator's call that must succeed and whose reply is not
// needed.
async function done(world: World, token: string, method: 'POST' | 'PUT', path: string, body?: unknown): Promise<void> {
  const reply = await call(world, token, method, path, body);
  if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)}`);
}

// keepToken hands the credential the invite gave this page to the fixture's
// end-of-test scan, as 11-invites does.
async function keepToken(page: Page, secrets: string[]): Promise<void> {
  const token = await page.evaluate(() => window.localStorage.getItem('conch.web.token'));
  if (token === null) throw new Error('no credential was kept');
  secrets.push(token);
}

// Issues #1030 and #2704: on a phone the top bar fits the whole connection
// state, voice state and server host (from 360 px; under it the host may be
// capped, and Settings shows it) for a member and for someone with four
// buttons (the notifications bell, Invite someone, Members and Settings).
// Who they are is also in the Settings button's name.
for (const [size, options] of phoneSizes) {
  for (const inviter of [false, true]) {
    test(`P1030 P2704 at ${size} the top bar of ${inviter ? 'someone who invites' : 'a member'} fits the lobby status`, async ({ meet, secrets, world }) => {
      const tag = `p1030-${size.slice(0, 3)}-${inviter ? 'op' : 'mem'}-${String(Date.now())}`;
      const op = world.tokens.operator;
      let token = world.tokens.browser;
      let name = 'browser-test';
      if (inviter) {
        const person: CreatePrincipalRequest = { kind: 'human', name: tag };
        const id = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, person)).principal.id;
        const label: CreateCredentialRequestV1 = { label: tag };
        token = (await ok(world, op, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, label)).token;
        secrets.push(token);
        const mayInvite: InvitePermissionRequestV1 = { may_invite: true };
        await done(world, op, 'PUT', `/v1/principals/${String(id)}/invite-permission`, mayInvite);
        await done(world, op, 'POST', '/v0/channels', { name: tag });
        await done(world, op, 'PUT', `/v1/channels/${encodeURIComponent(tag)}/members/${String(id)}`);
        name = tag;
      }
      const { page } = await meet(options);
      await signIn(page, world, token, name);
      await expect(page.getByLabel('To:')).toBeVisible();
      await expect(page.getByRole('button', { name: `Settings, signed in as ${name}` })).toBeVisible();
      await expectStateReadable(page, 'Connected');
      const host = new URL(world.origin).host;
      // Under 360 px a wide font (DejaVu Sans) leaves the host less room than
      // even 127.0.0.1 and a port: it is capped with an ellipsis by design and
      // its full address is in Settings, checked below (#2704). From 360 px
      // it is whole.
      const narrow = options.viewport.width < 360;
      for (const label of [host, 'Not in voice']) {
        const status = statusLine(page).getByText(label, { exact: true });
        await expect(status).toBeInViewport({ ratio: 1 });
        if (label === host && narrow) {
          const cap = await status.evaluate((el) => ({ overflow: getComputedStyle(el).textOverflow, client: el.clientWidth, scroll: el.scrollWidth }));
          if (cap.scroll > cap.client) expect(cap.overflow, `${host} is cut with an ellipsis`).toBe('ellipsis');
          expect(cap.client, `${host} keeps a readable start`).toBeGreaterThanOrEqual(40);
        } else {
          await expectStateReadable(page, label, status);
        }
      }
      const overflow = await page.locator('header.topbar').evaluate((el) => ({
        horizontal: el.scrollWidth - el.clientWidth,
        vertical: el.scrollHeight - el.clientHeight,
      }));
      expect(overflow.horizontal, 'the top bar has no horizontal overflow').toBeLessThanOrEqual(1);
      expect(overflow.vertical, 'the top bar has no vertical overflow').toBeLessThanOrEqual(1);
      await expectFits(page, 'the lobby with the server host and voice state');
      if (narrow) {
        await page.getByRole('button', { name: `Settings, signed in as ${name}` }).click();
        await expect(page.getByRole('dialog', { name: 'Settings' }).getByLabel('Account', { exact: true }).getByText(new URL(world.origin).origin, { exact: true })).toBeVisible();
      }
    });
  }
}

test('P2704 at 360×740 a long server address leaves the signed-in name readable and can be revealed in Settings', async ({ meet, world }) => {
  const { page } = await meet(phones[1][1]);
  const url = new URL(world.appUrl);
  const name = 'browser-test';
  // Chromium resolves .localhost subdomains to loopback, so this is the same server.
  url.hostname = `${'a'.repeat(63)}.${'b'.repeat(63)}.localhost`;
  await signIn(page, { appUrl: url.href }, world.tokens.browser, name);
  const identity = statusLine(page).getByText(name, { exact: true });
  await expect(identity).toBeInViewport({ ratio: 1 });
  expect(await identity.evaluate((el) => el.clientWidth), 'the name has room for a visible prefix').toBeGreaterThanOrEqual(32);
  const host = statusLine(page).getByText(url.host, { exact: true });
  await expect(host).toBeInViewport({ ratio: 1 });
  expect(await host.evaluate((el) => el.scrollWidth - el.clientWidth), 'the address is truncated in the top bar').toBeGreaterThan(0);
  await expectFits(page, 'the lobby with a long server address');

  await page.getByRole('button', { name: `Settings, signed in as ${name}` }).tap();
  const address = page.getByRole('dialog', { name: 'Settings' }).getByLabel('Account', { exact: true }).getByText(url.origin, { exact: true });
  await expect(address).toBeInViewport({ ratio: 1 });
  expect(await address.evaluate((el) => el.getClientRects().length), 'the full address wraps in Settings').toBeGreaterThan(1);
  await expectFits(page, 'Settings with the full server address');
});

// Issue #2707: each sound checkbox and its text fit on a separate, tappable row.
for (const [size, options] of phoneSizes) {
  test(`P2707 at ${size} sound checkboxes have separate 44 px rows`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await page.getByRole('button', { name: 'Settings' }).tap();
    const sounds = page.getByRole('dialog', { name: 'Settings' }).getByRole('group', { name: 'Sounds', exact: true });
    await expect(sounds.getByRole('checkbox')).toHaveCount(4);

    let previousBottom = -Infinity;
    for (const name of ['Message sound', 'Call join sound', 'Call leave sound', 'Share start sound']) {
      const checkbox = sounds.getByRole('checkbox', { name, exact: true });
      const label = sounds.getByText(name, { exact: true });
      // Centre the row: scrollIntoViewIfNeeded can stop a fraction of a pixel
      // short at the drawer's edge (a 0.997 ratio at 320x640).
      await label.evaluate((element) => { element.scrollIntoView({ block: 'center' }); });
      await expect(label).toBeInViewport({ ratio: 1 });

      const row = await checkbox.evaluate((checkbox) => {
        const label = checkbox.closest('label');
        if (label === null) throw new Error('the checkbox has no clickable label');
        const fieldset = checkbox.closest('fieldset');
        if (fieldset === null) throw new Error('the checkbox is outside the Sounds fieldset');
        const fieldsetTop = fieldset.getBoundingClientRect().top;
        const row = label.getBoundingClientRect();
        const box = checkbox.getBoundingClientRect();
        const text = document.createRange();
        text.setStartAfter(checkbox);
        text.setEnd(label, label.childNodes.length);
        const words = text.getBoundingClientRect();
        const boxCenter = box.top + box.height / 2;
        return {
          top: row.top - fieldsetTop,
          bottom: row.bottom - fieldsetTop,
          height: row.height,
          lines: text.getClientRects().length,
          beside: box.right <= words.left && words.top <= boxCenter && boxCenter <= words.bottom,
          textPosition: {
            x: words.left - row.left - label.clientLeft + words.width / 2,
            y: words.top - row.top - label.clientTop + words.height / 2,
          },
        };
      });
      expect(row.lines, `${name} stays on one line`).toBe(1);
      expect(row.beside, `${name} is beside its checkbox`).toBe(true);
      expect(row.top, `${name} starts on its own row`).toBeGreaterThanOrEqual(previousBottom);
      expect(row.height, `${name} has a 44 px tap target`).toBeGreaterThanOrEqual(44);
      previousBottom = row.bottom;

      await expect(checkbox).not.toBeChecked();
      await label.tap({ position: row.textPosition });
      await expect(checkbox).toBeChecked();
    }
  });
}

// Issue #1018, #1019: an operator's Settings, on a phone, lists the administration
// sections that exist (Requests, Server, Roles and permissions, Who can and why, Members, Channels, Temporary voice rooms, Recovery requests, Reports, Permission history; issue #3258 added Temporary voice rooms, there once the server has LiveKit, #3256 added Requests and Permission history, #3255 Who can and why); each opens as its own page with a
// Back control, nothing scrolls sideways, and every target is at least 44 px
// high. One case for each built section.
for (const [size, options] of phones) {
  for (const section of ['Server', 'Roles and permissions', 'Who can, and why', 'Members', 'Channels', 'Recovery requests', 'Reports'] as const) {
    test(`P1018 at ${size} the ${section} section opens as a page with Back, fits the screen and has 44 px targets`, async ({ meet, world }) => {
      const { page } = await meet(options);
      await page.goto(world.appUrl);
      await (await credentialField(page)).fill(world.tokens.operator);
      await page.getByRole('button', { name: 'Use credential' }).click();
      await page.getByRole('button', { name: 'Continue anyway' }).click();
      await expect(statusLine(page)).toContainText('Connected');
      await page.getByRole('button', { name: 'Settings' }).tap();
      const dialog = page.getByRole('dialog', { name: 'Settings' });
      // The sections that exist are a list; the page of one is not drawn yet.
      const list = dialog.getByRole('list', { name: 'Server administration' });
      await expect(list.getByRole('button')).toHaveText(['Requests', 'Server', 'Roles and permissions', 'Who can, and why', 'Members', 'Channels', 'Temporary voice rooms', 'Recovery requests', 'Reports', 'Permission history']);
      await expect(dialog.getByRole('group', { name: 'Server settings' })).toHaveCount(0);
      await expectFits(page, `${size}: the list of administration sections`);
      await expectTargets(dialog, `${size}: the list of administration sections`);

      await list.getByRole('button', { name: section, exact: true }).tap();
      await expect(dialog.getByRole('heading', { name: section, exact: true })).toBeFocused();
      await expect(dialog.getByRole('list', { name: 'Server administration' })).toHaveCount(0);
      if (section === 'Server') {
        await expect(dialog.getByRole('group', { name: 'Server settings' })).toBeVisible();
        await dialog.getByRole('button', { name: 'Joining' }).tap();
        await expect(dialog.getByRole('region', { name: 'Joining' })).toBeVisible();
      } else if (section === 'Roles and permissions') {
        const region = dialog.getByRole('region', { name: 'Roles and permissions' });
        await expect(region.getByRole('switch').first()).toBeVisible();
        await region.getByRole('button', { name: 'Operators', exact: true }).tap();
        await expect(region.getByRole('list', { name: 'Operators permissions' })).toBeVisible();
      } else if (section === 'Members') {
        // Every person's actions are a sheet from the ⋯ button (issue #1020).
        const region = dialog.getByRole('region', { name: 'Members' });
        const more = region.getByRole('button', { name: /^Actions for / }).first();
        await expect(more).toBeVisible();
        await more.tap();
        const sheet = region.getByRole('menu').first();
        await expect(sheet).toBeVisible();
        await expectTargets(dialog, `${size}: the Members sheet`);
        const box = await sheet.boundingBox();
        const height = page.viewportSize()?.height ?? 0;
        expect(box === null ? 0 : box.y + box.height, `${size}: the sheet rests on the bottom of the screen`).toBeGreaterThanOrEqual(height - 1);
        await page.keyboard.press('Escape');
      } else if (section === 'Channels') {
        // Every row's actions are a sheet from its ⋯ button (issue #1021).
        const region = dialog.getByRole('region', { name: 'Channels' });
        const more = region.getByRole('button', { name: /^Actions for / }).first();
        await expect(more).toBeVisible();
        await more.tap();
        const sheet = region.getByRole('menu').first();
        await expect(sheet).toBeVisible();
        await expectTargets(dialog, `${size}: the Channels sheet`);
        const box = await sheet.boundingBox();
        const height = page.viewportSize()?.height ?? 0;
        expect(box === null ? 0 : box.y + box.height, `${size}: the sheet rests on the bottom of the screen`).toBeGreaterThanOrEqual(height - 1);
        await page.keyboard.press('Escape');
      } else if (section === 'Recovery requests') {
        // The queue (issue #2264); the fixture has no requests, so it settles
        // on its empty state with no load failure.
        const queue = dialog.getByRole('group', { name: 'Pending recovery requests' });
        await expect(queue).toBeVisible();
        await expect(queue.getByRole('status').filter({ hasText: 'Loading recovery requests' })).toHaveCount(0);
        await expect(queue.getByRole('alert')).toHaveCount(0);
      } else if (section === 'Who can, and why') {
        // The question form (issue #3255): its pickers fit and are big enough
        // to tap; asking is covered by 100-who-can.
        const form = dialog.getByRole('form', { name: 'Who can, and why' });
        await expect(form).toBeVisible();
        await expect(form.getByRole('combobox').first()).toBeVisible();
      } else {
        await dialog.getByRole('button', { name: 'Reports', exact: true }).tap();
        await expect(dialog.getByRole('region', { name: 'Reports' })).toBeVisible();
      }
      await expectFits(page, `${size}: the ${section} page`);
      await expectTargets(dialog, `${size}: the ${section} page`);

      await dialog.getByRole('button', { name: 'Back to administration' }).tap();
      await expect(dialog.getByRole('list', { name: 'Server administration' })).toBeVisible();
      await expect(dialog.getByRole('list', { name: 'Server administration' }).getByRole('button', { name: section, exact: true })).toBeFocused();
    });
  }
}

// expectTargets checks that every button, text field and checkbox label in
// the console is at least 44 px high (the checkbox itself is drawn inside its
// label, which is the target).
async function expectTargets(scope: Locator, view: string): Promise<void> {
  const small = await scope.locator('.admin-console').evaluate((root) => {
    const found: string[] = [];
    for (const el of root.querySelectorAll<HTMLElement>('button, input[type="text"], label')) {
      if (el.closest('[hidden]') !== null) continue;
      const box = el.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) continue;
      if (el instanceof HTMLLabelElement && el.querySelector('input[type="checkbox"], input[type="radio"]') === null) continue;
      if (box.height < 43.5) found.push(`${el.tagName.toLowerCase()} "${el.textContent.trim().slice(0, 40)}" is ${String(Math.round(box.height))} px high`);
    }
    return found;
  });
  expect(small, `${view}: targets under 44 px`).toEqual([]);
}

// Issue #990: everyone is offered Invite someone, so the top bar holds four
// 44 px buttons beside the brand. At every phone width, 320 included, they
// stay on the brand's row and the connection state has the one row under it:
// the bar costs two rows of height, not three, so the conversation keeps its
// room (35-phone-voice-strip measures the log).
for (const [size, options] of phoneSizes) {
  test(`P990 at ${size} the top bar keeps its four buttons beside the brand, in two rows`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await expect(page.getByLabel('To:')).toBeVisible();
    const bar = await page.locator('.topbar').evaluate((el) => {
      const box = (sel: string) => el.querySelector(sel)?.getBoundingClientRect();
      const midline = (sel: string) => {
        const rect = box(sel);
        return rect === undefined ? null : rect.top + rect.height / 2;
      };
      return {
        height: el.getBoundingClientRect().height,
        brandTop: box('.brand')?.top ?? -1,
        actionsTop: box('.topbar-actions')?.top ?? -1,
        statusTop: box('.status')?.top ?? -1,
        connectionMidline: midline('.conn'),
        hostMidline: midline('.status-server'),
        voiceMidline: midline('.status-voice'),
        buttons: el.querySelectorAll('.topbar-actions button').length,
      };
    });
    expect(bar.buttons).toBe(4);
    // The buttons are on the brand's row, not a row of their own, and the
    // state is below both.
    expect(Math.abs(bar.actionsTop - bar.brandTop), 'the buttons are on the brand’s row').toBeLessThan(24);
    expect(bar.statusTop).toBeGreaterThan(bar.actionsTop + 40);
    expect(bar.hostMidline, 'the host shares the connection row').toBe(bar.connectionMidline);
    expect(bar.voiceMidline, 'voice shares the connection row').toBe(bar.connectionMidline);
    expect(bar.height, 'the top bar is two rows high').toBeLessThanOrEqual(72);
  });
}

// Issue #1517: Preview as member on a phone. The banner is a band under the
// top bar on every view, Exit and Refresh are 44 px targets, and nothing
// scrolls sideways.
for (const [size, options] of phoneSizes) {
  test(`P1517 at ${size} the preview band stays under the top bar on every view, its buttons are 44 px, and the page fits`, async ({ meet, secrets, world }) => {
    const tag = `p1517-${size}-${Date.now().toString(36).slice(-5)}`;
    const request: CreatePrincipalRequest = { kind: 'human', name: `${tag}-alice` };
    const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, request)).principal.id;
    const credential: CreateCredentialRequestV1 = { label: tag };
    secrets.push((await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential)).token);
    // alice has a channel, so the preview has a Chat view to show.
    const channel = `${tag}-a`;
    const made = await call(world, world.tokens.operator, 'POST', '/v1/channels', { name: channel, visibility: 'private' });
    expect(made.status, JSON.stringify(made.body)).toBeLessThan(300);
    const added = await call(world, world.tokens.operator, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(id)}`);
    expect(added.status, JSON.stringify(added.body)).toBeLessThan(300);
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    await (await credentialField(page)).fill(world.tokens.operator);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await page.getByRole('button', { name: 'Continue anyway' }).click();
    await expect(statusLine(page)).toContainText('Connected');

    await page.getByRole('button', { name: 'Settings' }).tap();
    const region = page.getByRole('dialog', { name: 'Settings' });
    await region.getByRole('list', { name: 'Server administration' }).getByRole('button', { name: 'Members', exact: true }).tap();
    const row = region.locator('li.community-member').filter({ has: page.locator('.community-name', { hasText: new RegExp(`^${tag}-alice$`) }) });
    await row.getByRole('button', { name: `Actions for ${tag}-alice` }).tap();
    await row.getByRole('menuitem', { name: 'Preview as member' }).tap();
    const band = page.getByRole('region', { name: 'Preview', exact: true });
    await expect(band).toContainText(`Previewing ${tag}-alice, read-only`);

    for (const view of ['Channels', 'Chat', 'Voice'] as const) {
      await showView(page, view);
      await expect(band).toBeVisible();
      const place = await band.evaluate((el) => {
        const bar = document.querySelector('.topbar')?.getBoundingClientRect();
        const box = el.getBoundingClientRect();
        return { below: bar === undefined ? -1 : box.top - bar.bottom, height: box.height };
      });
      expect(place.below, `${size}: the band sits under the top bar on ${view}`).toBeGreaterThanOrEqual(-1);
      expect(place.below, `${size}: the band touches the top bar on ${view}`).toBeLessThan(8);
      for (const name of ['Exit preview', 'Refresh']) {
        const box = await band.getByRole('button', { name }).boundingBox();
        expect(box?.height ?? 0, `${size}: ${name} on ${view}`).toBeGreaterThanOrEqual(43.5);
        expect(box?.width ?? 0, `${size}: ${name} on ${view}`).toBeGreaterThanOrEqual(43.5);
      }
      await expectFits(page, `${size}: the preview, ${view}`);
    }
    await band.getByRole('button', { name: 'Exit preview' }).tap();
    await expect(band).toHaveCount(0);
  });
}
