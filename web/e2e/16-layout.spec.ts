// Issue #536: the lobby's layout at a phone, a tablet and a desktop size, and
// at 200% zoom (a 1440×900 screen zoomed is a 720×450 window). At each, with a
// long channel name, a long person's name, long messages and a larger roster:
// nothing widens the page, the composer and the voice strip are on screen and
// not covered, and the members and settings panels open, fit, take focus and
// give it back on Escape. Media continuity through these panels is in
// 12-screen-share, which has LiveKit.
import type { BrowserContextOptions, Locator, Page, Request as PageRequest, WebSocket, WebSocketRoute } from '@playwright/test';
import { resolve } from 'node:path';
import { build } from 'vite';
import { sourceSixtyNote } from '../src/voice/ShareQualityMenu';
import { hiddenMuteNote } from '../src/voice/phoneHide';
import { keepPageOpenNote } from '../src/calls/BrowserCallControls';
import { createChannelResponseV1, listChannelsResponse, setChannelTopicResponseV1, type PutChannelMemberRequestV1 } from '../src/schema/channel';
import type { MuteScene } from './server-mute-layout';
import type { NativeVoiceHelper } from '../src/platform/desktop/bridge';
import { voiceOccupancyV1, voicePresenceV2, voicePresenceV3, type VoiceOccupancyV1, type VoicePresenceV2, type VoicePresenceV3 } from '../src/schema/voice';
import {
  createCredentialResponseV1, createPrincipalResponse, listDMMessagesResponseV1, loginResponseV1, openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1,
  searchDMMessagesResponseV1, type DMMessageV1, type ListDMMessagesResponseV1, type SearchDMMessagesResponseV1,
} from '../src/schema/generated';
import {
  accountPassword, channelButton, chooseMicrophone, closeAll, credentialField, drawDesktopRail, drawDesktopStrip, expect, expectFits, fakeNativeVoice, mainNav, messages, openChannel, openCommunityMembers, phoneSizes,
  showView, signIn, signInWithPassword, statusLine, test, useDesktopLayout,
} from './fixtures';
import { runV1 } from '../src/schema/run';
import { attach, history, makeChannel, makeMemberLink, memberOf, openSession, post, readState, reply } from './api';
import { busyHistoryBody, busyHistoryCount, enrollPassword, frameDesktopDm, openDesktopSignIn, seedBusyHistory, signInDesktop } from './ui-pass/client';
import { call, loadWorld, ok, principalId, type World } from './world';
import { dockerAvailable, startVoiceWorld, type Member as VoiceMember, type VoiceWorld } from './voice-world';
import { enter, inbound, joinVoice, leaveVoice, type Someone } from './people';

const sizes: readonly (readonly [string, BrowserContextOptions])[] = [
  ...phoneSizes,
  ['768×1024', { viewport: { width: 768, height: 1024 }, hasTouch: true }],
  ['1440×900', { viewport: { width: 1440, height: 900 } }],
  ['1440×900 at 200%', { viewport: { width: 720, height: 450 }, deviceScaleFactor: 2 }],
];

test('P2716 the desktop capture shows the server and password account with desktop copy', async ({ meet, secrets, world }) => {
  const name = `capture-carol-${Date.now().toString(36)}`;
  const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, {
    kind: 'human', name,
  });
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(principal.id)}/credentials`,
    createCredentialResponseV1, { label: 'desktop capture' });
  const initial = { id: principal.id, name, token };
  const addSecret = (secret: string) => { secrets.push(secret); };
  addSecret(token);
  const other = { id: await principalId(world, world.tokens.nick), name: 'nick-test', token: world.tokens.nick };
  await makeChannel(world, name);
  await memberOf(world, name, initial.id, true);
  await memberOf(world, name, other.id, true);

  const options = { viewport: { width: 1215, height: 900 } };
  const { page: signedOut } = await meet(options);
  await openDesktopSignIn(signedOut, world);
  const card = signedOut.getByRole('main');
  await expect(card.getByText(world.origin, { exact: true })).toBeVisible();
  await expect(card.locator('.version')).toBeVisible();
  await drawDesktopStrip(signedOut, { origin: world.origin });
  const outStrip = signedOut.locator('.desktop-bar');
  const host = new URL(world.origin).host;
  await expect(outStrip.locator('.desktop-bar-host')).toHaveText(host);
  await expect(outStrip.locator('.desktop-bar-account')).toHaveText('not signed in yet');
  await expect(card.getByRole('link', { name: 'Get the app' })).toHaveCount(0);
  await expect(card.getByRole('checkbox', { name: 'Keep me signed in on this computer' })).toBeChecked();
  await expect(card.getByRole('status', { name: 'Staying signed in' })).toContainText('system keyring');
  await expect(card.getByRole('link', { name: 'How staying signed in works' })).toBeVisible();

  await signIn(signedOut, world, initial.token, initial.name);
  await openChannel(signedOut, name);
  const refusal = await frameDesktopDm(signedOut, world, initial.token);
  expect(refusal).toContain('HTTP 403. own_sign_in_required');
  // Since #2687 the DM inbox explains why it is unavailable instead of
  // vanishing: a credential without its own sign-in sees the reason.
  await expect(signedOut.getByRole('navigation', { name: 'Direct messages' }).getByRole('status'))
    .toContainText('Direct messages are unavailable here.');
  await signedOut.close();

  const enrolled = await enrollPassword(world, initial, addSecret);
  expect((await call(world, initial.token, 'GET', '/v1/whoami')).status).toBe(401);
  // Carol's browser is still absent. The capture can seed from the rotation.
  await seedBusyHistory(world, name, other, enrolled);
  const seeded = await history(world, other.token, name);
  expect(seeded.map((message) => message.author_id)).toEqual(
    Array.from({ length: busyHistoryCount }, (_, index) => index % 2 === 0 ? enrolled.id : other.id),
  );

  const { page } = await meet(options);
  const logins: string[] = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/v1/login') logins.push(request.method());
  });
  const carol = await signInDesktop(page, world, enrolled, addSecret);
  expect(logins).toEqual(['POST']);
  await openChannel(page, name);
  await drawDesktopStrip(page, { origin: world.origin, account: name });
  const strip = page.locator('.desktop-bar');
  await expect(statusLine(page).locator('.user-server')).toHaveText(world.origin);
  await expect(statusLine(page).locator('.user-who')).toHaveText(name);
  await expect(strip.locator('.desktop-bar-host')).toHaveText(host);
  await expect(strip.locator('.desktop-bar-account')).toHaveText(name);
  await expect(strip).toBeInViewport({ ratio: 1 });
  await expectFits(page, 'desktop capture');

  await expect(page.locator('.desktop-app-banner')).toHaveCount(0);
  const inbox = page.getByRole('navigation', { name: 'Direct messages' });
  // Make the inbox initially clipped by Channels, as it is in a long list.
  await inbox.evaluate((nav) => {
    const panel = nav.closest<HTMLElement>('.channels');
    if (panel === null) throw new Error('No Channels scroller');
    panel.style.maxHeight = `${String(Math.ceil(nav.getBoundingClientRect().height) + 20)}px`;
    nav.style.marginTop = '20rem';
  });
  await expect(inbox).not.toBeInViewport();
  expect(await frameDesktopDm(page, world, carol.token)).toBeUndefined();
  await expect(inbox).toBeInViewport({ ratio: 1 });
  await inbox.getByRole('button', { name: 'DM contact preferences' }).click();
  await expect(inbox.getByRole('combobox', { name: 'Who can message me' })).toHaveValue('everyone');
  await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
  const settings = page.getByRole('dialog', { name: 'Settings' });
  await expect(settings.getByRole('region', { name: 'Sign out' })).toContainText('Sign out ends this sign-in in this app.');
  await expect(settings.getByText(/every tab of this browser/)).toHaveCount(0);
  await expect(settings.getByRole('link', { name: 'Get the desktop app' })).toHaveCount(0);
});

// Issue #1931: a layout probe using the shipped stylesheet, without LiveKit.
// The conversation's intrinsic height exceeds the column: only a compact
// stage may give its track a zero minimum instead of the min-content floor.
// Both compact stage components use this rule. The former nested :has()
// was discarded by Chromium, leaving the conversation at 300 px throughout.
test('P1931 a compact stage lets the conversation use the remaining track', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await page.goto(world.appUrl);
  await page.evaluate(() => {
    const centre = document.createElement('div');
    centre.id = 'compact-stage-probe';
    centre.className = 'centre';
    centre.style.width = '600px';
    centre.style.height = '200px';
    const stage = document.createElement('div');
    stage.className = 'stage';
    const call = document.createElement('div');
    // call-stage uses display: contents; its child supplies the row's height.
    const row = document.createElement('div');
    row.style.height = '44px';
    row.style.flexShrink = '0';
    call.append(row);
    stage.append(call);
    const conversation = document.createElement('div');
    conversation.style.minHeight = '0';
    const content = document.createElement('div');
    content.style.height = '300px';
    conversation.append(content);
    centre.append(stage, conversation);
    document.body.append(centre);
  });
  const centre = page.locator('#compact-stage-probe');
  await expect(centre).toHaveCSS('display', 'grid');
  const conversation = centre.locator(':scope > div').nth(1);
  const height = () => conversation.evaluate((el) => el.getBoundingClientRect().height);
  for (const component of ['call-view', 'call-stage']) {
    const call = centre.locator('.stage > div');
    await call.evaluate((el, name) => { el.setAttribute('class', name); }, component);
    await expect.poll(height, 'an expanded stage keeps the min-content floor').toBeGreaterThanOrEqual(300);
    await call.evaluate((el) => { el.classList.add('compact'); });
    await expect.poll(height, `${component}: a compact stage leaves room for the conversation`).toBeGreaterThan(0);
    await expect.poll(height, `${component}: the conversation fits below the compact row`).toBeLessThan(200);
  }
});

async function buildLayoutFixture(entry: 'watching-layout.tsx' | 'voice-bar-layout.tsx' | 'server-mute-layout.tsx'): Promise<string> {
  const web = resolve(import.meta.dirname, '..');
  const bundle = await build({
    root: web,
    logLevel: 'silent',
    build: { write: false, rolldownOptions: { input: resolve(web, 'e2e', entry) } },
  });
  if (Array.isArray(bundle) || !('output' in bundle)) throw new Error('Expected one layout fixture bundle');
  if (bundle.output.length !== 1) throw new Error('Expected one layout fixture script');
  return bundle.output[0].code;
}

async function useLayoutFont(page: Page, appUrl: string, font: string, extra = ''): Promise<void> {
  // The app's style-src 'self' forbids addStyleTag. A same-origin response
  // override keeps CSP intact and chooses the font before the first render.
  await page.route(new URL('assets/*.css', appUrl).href, async (route) => {
    const response = await route.fetch();
    const css = await response.text();
    await route.fulfill({ response, body: `${css}\n:root { --font: '${font}', sans-serif; }\n${extra}` });
  });
}

// Issue #2608: the real call and player, with fixed incoming stats and track
// state, use the shipped stylesheet without LiveKit or a system PiP window.
// Linux resolves system-ui differently across hosts, so exercise both the
// narrower Noto Sans and the wider DejaVu Sans explicitly.
for (const font of ['Noto Sans', 'DejaVu Sans'] as const) test.describe(`P2608 the watching header (${font})`, () => {
  let playerScript: string;
  const longName = 'AlexandriaMontgomeryWorthingtonInternationalBroadcasts';
  const receivedStats = 'Receiving 3840×2160 · 59 fps · 1.0 Mbps · 1.0% lost';

  test.beforeAll(async () => {
    playerScript = await buildLayoutFixture('watching-layout.tsx');
  });

  const load = async (page: Page, world: World, layout: 'chat' | 'voice' | 'voice-shell' | 'desktop-voice', publisher: string, company = false, people = 0, cameras = false, sound = false, voiceChannel?: string) => {
    await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: playerScript }));
    // The desktop case gives both fonts a narrow stage and caps its height
    // even when the app lets the stage grow to max-content.
    const stage = layout === 'desktop-voice' ? '#root > .desktop-voice-fixture .stage { width: min(100%, 24rem); max-height: 18rem; }' : '';
    await useLayoutFont(page, world.appUrl, font, stage);
    const url = new URL(world.appUrl);
    const params = new URLSearchParams({ layout, publisher, ...(company ? { company: '1' } : {}), ...(people > 0 ? { people: String(people) } : {}), ...(cameras ? { cameras: '1' } : {}), ...(sound ? { sound: '1' } : {}) });
    if (voiceChannel !== undefined) params.set('voiceChannel', voiceChannel);
    url.search = params.toString();
    await page.goto(url.toString());
    expect(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--font').trim())).toBe(`'${font}', sans-serif`);
  };

  const expectWhole = async (part: Locator, what: string) => {
    await expect(part).toBeVisible();
    const width = await part.evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth }));
    expect(width.scroll, `${what}: ${JSON.stringify(width)}`).toBeLessThanOrEqual(width.client);
  };

  const expectPhoneHeader = async (view: Locator, nameFit: 'truncated' | 'whole' | 'either' = 'truncated') => {
    const title = view.locator('.share-title');
    const words = title.locator('.share-words');
    const details = title.locator('.share-details');
    const sound = title.locator('.share-sound');
    const publisher = title.locator('.live-name > :first-child');
    const readout = view.getByRole('status', { name: 'Share quality' });
    await expect(details).toHaveText('with sound');
    await expect(readout).toHaveText(receivedStats);
    // A lone landscape grid tile lays out the detail spans on separate rows.
    if (await details.evaluate((el) => getComputedStyle(el).display !== 'contents')) {
      await expectWhole(details, 'quality and sound');
      await expectInsideTile(details);
    }

    for (const [part, what] of [
      [title, 'title'], [words, 'words'], [sound, 'sound'],
      [title.getByText('LIVE', { exact: true }), 'LIVE'], [title.getByText('Watching', { exact: true }), 'Watching'],
    ] as const) {
      await expectWhole(part, what);
      await expectInsideTile(part);
    }
    await expectWhole(readout, 'received quality');
    await expectStatsPlaced(readout);

    const detailLines = await details.evaluate((el) => {
      const lines = new Map<number, string[]>();
      for (const part of el.querySelectorAll('.share-sound')) {
        if (getComputedStyle(part).display === 'none') continue;
        const last = Array.from(part.getClientRects()).at(-1);
        if (last === undefined) continue;
        const top = Math.round(last.top);
        lines.set(top, [...(lines.get(top) ?? []), part.textContent.trim()]);
      }
      return [...lines.values()].map((parts) => parts.join(' '));
    });
    // Where "with sound" wraps after the separator, neither line starts with one.
    for (const line of detailLines) expect(line, 'a detail line has no leading separator').not.toMatch(/^·/);

    const pills = await title.evaluate((el) => {
      const live = el.querySelector('.live-badge');
      const watching = el.querySelector('.watching-badge');
      if (live === null || watching === null) throw new Error('Missing LIVE or Watching pill');
      const a = live.getBoundingClientRect();
      const b = watching.getBoundingClientRect();
      const sameLine = a.top < b.bottom && a.bottom > b.top;
      return {
        overlap: sameLine && a.left < b.right && a.right > b.left,
        sameLine,
        gap: b.left - a.right,
      };
    });
    expect(pills.overlap, 'LIVE and Watching do not overlap').toBe(false);
    if (pills.sameLine) expect(pills.gap, 'LIVE and Watching stay separated on one line').toBeGreaterThanOrEqual(3);

    const name = await publisher.evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth, overflow: getComputedStyle(el).textOverflow }));
    expect(name.client, 'the publisher retains visible room').toBeGreaterThan(0);
    if (nameFit === 'truncated') expect(name.scroll, 'the long publisher name truncates first').toBeGreaterThan(name.client);
    if (nameFit === 'whole') expect(name.scroll, 'the normal publisher name is not truncated').toBeLessThanOrEqual(name.client);
    expect(name.overflow).toBe('ellipsis');
  };

  const expectInsideTile = async (part: Locator) => {
    const fit = await part.evaluate((el) => {
      const tile = el.closest('.call-share');
      if (tile === null) throw new Error('Missing watched tile');
      const container = getComputedStyle(tile).display === 'contents' ? el.closest('.share-view') : tile;
      if (container === null) throw new Error('Missing watched player');
      const outer = container.getBoundingClientRect();
      const inner = el.getBoundingClientRect();
      const fit = Math.min(inner.left - outer.left, outer.right - inner.right, inner.top - outer.top, outer.bottom - inner.bottom);
      const box = (rect: DOMRect) => ({ left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom, width: rect.width, height: rect.height });
      return { fit, outer: box(outer), inner: box(inner) };
    });
    expect(fit.fit, `the header is inside its tile: ${JSON.stringify(fit)}`).toBeGreaterThanOrEqual(0);
  };

  // The received stats are in the header of a tile, and on the picture of the
  // open call view's lone player (#2695), whose tile may be shorter than its
  // scrolled content: there the whole caption is inside the picture's frame.
  // Waiting for Tap to play sound, the lone player has them in its header.
  // Wherever they are, they clear Pop out, the playback controls, Stop
  // watching and the tap.
  const expectStatsPlaced = async (readout: Locator) => {
    const placed = await readout.evaluate((el) => {
      const caption = el.closest('.share-received');
      const view = el.closest('.share-view');
      if (caption === null || view === null) throw new Error('Missing stats container or player');
      const box = (rect: DOMRect) => ({ left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom });
      const inner = caption.getBoundingClientRect();
      const lone = el.closest('.call-view.call-single-share') !== null;
      const onPicture = lone && getComputedStyle(caption).position === 'absolute';
      const within = onPicture ? view.querySelector('.share-frame') : lone ? view.querySelector('.share-head') : null;
      const outer = within?.getBoundingClientRect();
      const fit = outer === undefined ? null : Math.min(inner.left - outer.left, outer.right - inner.right, inner.top - outer.top, outer.bottom - inner.bottom);
      const overlaps: string[] = [];
      for (const sel of ['.share-pip', '.share-controls', '.share-stop', '.share-tap']) {
        for (const other of view.querySelectorAll(sel)) {
          const r = other.getBoundingClientRect();
          if (r.width === 0 || r.height === 0) continue;
          if (r.left < inner.right && inner.left < r.right && r.top < inner.bottom && inner.top < r.bottom) overlaps.push(`${sel} ${JSON.stringify(box(r))}`);
        }
      }
      return { lone, onPicture, fit, overlaps, caption: box(inner), within: outer === undefined ? null : box(outer) };
    });
    if (!placed.lone) await expectInsideTile(readout);
    else expect(placed.fit ?? -1, `the stats are inside the ${placed.onPicture ? 'picture' : 'header'}: ${JSON.stringify(placed)}`).toBeGreaterThanOrEqual(-0.5);
    expect(placed.overlaps, `the stats clear the player's controls: ${JSON.stringify(placed)}`).toEqual([]);
    return placed.onPicture;
  };

  // In a narrow tile the stats must wrap. The lone player's caption is in a
  // smaller size and may fit one line in a wider font: there it is enough
  // that it is whole and in place.
  const expectWrappedStats = async (readout: Locator, mustWrap = true) => {
    await expect(readout).toHaveText(receivedStats);
    await expect(readout).toBeVisible();
    const geometry = await readout.evaluate((element) => {
      const bounds = element.getBoundingClientRect();
      const range = document.createRange();
      range.selectNodeContents(element.firstElementChild ?? element);
      const text = range.getBoundingClientRect();
      return {
        horizontalOverflow: element.scrollWidth - element.clientWidth,
        textFits: text.left >= bounds.left - 1 && text.right <= bounds.right + 1 && text.bottom <= bounds.bottom + 1,
        lines: new Set(Array.from(range.getClientRects(), (rect) => rect.top)).size,
      };
    });
    expect(geometry.horizontalOverflow, 'the stats have no horizontal overflow').toBeLessThanOrEqual(1);
    expect(geometry.textFits, 'the full measurement fits in the readout').toBe(true);
    if (mustWrap) expect(geometry.lines, 'the measurement wraps in the available width').toBeGreaterThan(1);
    await expectStatsPlaced(readout);
  };

  const expectPictureFillsCall = async (view: Locator) => {
    await expect(view.locator('.share-frame video')).toBeInViewport({ ratio: 1 });
    const geometry = await view.evaluate((el) => {
      const call = el.closest('.call-view');
      const frame = el.querySelector('.share-frame');
      if (call === null || frame === null) throw new Error('Missing open call or share frame');
      const style = getComputedStyle(call);
      const bottom = call.getBoundingClientRect().bottom - parseFloat(style.borderBottomWidth) - parseFloat(style.paddingBottom);
      return { scroll: call.scrollHeight - call.clientHeight, slack: bottom - frame.getBoundingClientRect().bottom };
    });
    expect(geometry.scroll, 'the call view needs no scrolling').toBeLessThanOrEqual(1);
    expect(geometry.slack, 'the picture fills the room under the header').toBeLessThanOrEqual(3);
  };

  const tapPopOut = async (view: Locator) => {
    await view.getByRole('button', { name: 'Pop out' }).tap();
    await view.getByRole('button', { name: 'Return to stage', pressed: true }).tap();
    await expect(view.getByRole('button', { name: 'Pop out', pressed: false })).toBeVisible();
  };

  for (const [width, height] of [[390, 844], [430, 932], [360, 640], [320, 640]] as const) {
    test(`fits and leaves controls tappable at ${String(width)}×${String(height)}`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      await page.addInitScript(() => {
        const pip: { current: HTMLVideoElement | null } = { current: null };
        Object.defineProperty(document, 'pictureInPictureEnabled', { value: true });
        Object.defineProperty(document, 'pictureInPictureElement', { get: () => pip.current });
        Object.defineProperty(document, 'exitPictureInPicture', {
          value() {
            pip.current?.dispatchEvent(new Event('leavepictureinpicture'));
            pip.current = null;
            return Promise.resolve();
          },
        });
        Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', {
          value(this: HTMLVideoElement) {
            pip.current = this;
            this.dispatchEvent(new Event('enterpictureinpicture'));
            return Promise.resolve();
          },
        });
      });
      await load(page, world, 'voice', longName);
      await page.getByRole('region', { name: `${longName}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
      const view = page.getByRole('region', { name: 'Shared screen' });
      await expectPhoneHeader(view);
      await tapPopOut(view);

      const focus = view.getByRole('button', { name: `Focus ${longName}'s screen` });
      await focus.evaluate((el) => {
        el.addEventListener('click', () => { el.setAttribute('data-tapped', 'true'); }, { once: true });
      });
      await focus.tap({ position: { x: 8, y: 8 } });
      await expect(focus).toHaveAttribute('data-tapped', 'true');
      await expectFits(page, `${String(width)}×${String(height)} expanded`);

      await page.getByRole('button', { name: 'Compact', exact: true }).tap();
      await expect(view.locator('.share-title')).toHaveCount(0);
      await expectWhole(view.getByText('LIVE', { exact: true }), 'Compact LIVE');
      await expect(view.locator('.share-frame')).toHaveCSS('width', '96px');
      await tapPopOut(view);
      await expectFits(page, `${String(width)}×${String(height)} Compact`);

      await load(page, world, 'chat', longName);
      await expectPhoneHeader(view);
      await tapPopOut(view);
      await expectFits(page, `${String(width)}×${String(height)} Chat stage`);
    });

    test(`keeps watched headers inside two- and three-column phone grids at ${String(width)}`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      const publisher = width === 360 ? 'Nick Daniel' : 'Christopher Walker';
      await load(page, world, 'voice', publisher, true);
      await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
      const view = page.getByRole('region', { name: 'Shared screen' });
      const clearance = await view.evaluate((el) => {
        const head = el.closest('.call-view')?.querySelector('.call-head');
        if (head === null || head === undefined) throw new Error('Missing sticky call head');
        return el.getBoundingClientRect().top - head.getBoundingClientRect().bottom;
      });
      expect(clearance, 'focus leaves the watched title below the sticky call head').toBeGreaterThanOrEqual(-1);
      await expectPhoneHeader(view, 'either');
      await expect(view.locator('..')).toHaveClass(/main/);
      await expect(page.getByRole('region', { name: "Bea's stream" })).toBeVisible();
      await expectFits(page, `${String(width)} focused with company`);

      await page.getByRole('button', { name: 'Back to grid' }).tap();
      await expectPhoneHeader(view, width === 360 ? 'whole' : 'either');
      await expect(view.locator('..')).not.toHaveClass(/main/);
      await expect(page.locator('.call-grid')).toHaveClass(/cols-2/);
      await expect(page.locator('.call-grid > li')).toHaveCount(3);
      await expectFits(page, `${String(width)} three-tile grid`);

      await load(page, world, 'voice', publisher, true, 4);
      await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
      await page.getByRole('button', { name: 'Back to grid' }).tap();
      await expectPhoneHeader(view, 'either');
      await expect(page.locator('.call-grid')).toHaveClass(/cols-3/);
      await expect(page.locator('.call-grid > li')).toHaveCount(7);
      await expectFits(page, `${String(width)} seven-tile grid`);

      await load(page, world, 'voice', 'alice', true);
      await page.getByRole('region', { name: "alice's stream" }).getByRole('button', { name: 'Watch stream' }).tap();
      await page.getByRole('button', { name: 'Back to grid' }).tap();
      await expectPhoneHeader(view, 'whole');
      await expect(view.locator('..')).not.toHaveClass(/main/);
      await expectFits(page, `${String(width)} normal publisher name in the grid`);

      await load(page, world, 'voice', 'alice');
      await page.getByRole('region', { name: "alice's stream" }).getByRole('button', { name: 'Watch stream' }).tap();
      await expectPhoneHeader(view, 'whole');
      await expect(view.locator('..')).toHaveClass(/main/);
      await expectFits(page, `${String(width)} normal publisher name in the lone player`);
    });
  }

  test('keeps an expanded landscape player to one header row at 667×375', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 667, height: 375 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    await page.addInitScript(() => {
      Object.defineProperty(document, 'pictureInPictureEnabled', { value: true });
      Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { value: () => Promise.resolve() });
    });
    const publisher = 'Nick Daniel';
    await load(page, world, 'voice', publisher);
    await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
    const view = page.getByRole('region', { name: 'Shared screen' });
    await expectPhoneHeader(view, 'whole');
    const titleHeight = await view.locator('.share-title').evaluate((el) => el.getBoundingClientRect().height);
    expect(titleHeight, 'the expanded landscape header stays on one row').toBeLessThanOrEqual(30);
    await expect(view.getByRole('button', { name: 'Pop out' })).toBeVisible();
    await expectFits(page, '667×375 expanded landscape player');
  });

  for (const [width, height, cameras] of [[568, 320, false], [568, 320, true], [640, 360, false], [667, 375, false]] as const) {
    const size = `${String(width)}×${String(height)}${cameras ? ' with camera viewing on' : ''}`;
    test(`P2618 keeps landscape controls in the visible stage with company at ${size}`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      const publisher = 'Nick Daniel';
      const shortest = width === 568;
      await load(page, world, shortest ? 'voice-shell' : 'voice', publisher, true, 0, cameras);
      if (shortest) await showView(page, 'Voice');
      if (!cameras) await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
      const view = page.getByRole('region', { name: 'Shared screen' });
      const stopWatching = view.getByRole('button', { name: 'Stop watching' });
      await expect(view.locator('..')).toHaveClass(/main/);
      await expect(page.locator('.call-grid > li')).toHaveCount(cameras ? 4 : 3);
      await expect(stopWatching).toBeVisible();

      const playback = view.locator('.share-controls');
      const controls = await boxOf(playback, `${size}: share controls`);
      const stage = await boxOf(page.locator('.stage'), `${size}: stage`);
      expect(controls.y, `${size}: controls start below the stage's top edge`).toBeGreaterThanOrEqual(Math.max(stage.y, 0) - 0.5);
      expect(controls.y, `${size}: controls start above the stage's bottom edge`).toBeLessThan(Math.min(stage.y + stage.height, height));

      const watchedTitle = view.locator('.share-title');
      const callHead = page.locator('.call-head');
      const title = await boxOf(watchedTitle, `${size}: watched title`);
      const head = await boxOf(callHead, `${size}: call head`);
      expect(title.y, `${size}: the watched title is below the call head`).toBeGreaterThanOrEqual(head.y + head.height - 1);
      if (cameras) {
        await expect(callHead.locator('.call-controls button')).toHaveCount(5);
        const back = await boxOf(callHead.getByRole('button', { name: 'Back to grid' }), `${size}: Back to grid`);
        const compact = await boxOf(callHead.getByRole('button', { name: 'Compact' }), `${size}: Compact`);
        expect(compact.y, `${size}: the call buttons wrap`).toBeGreaterThanOrEqual(back.y + back.height);
      }
      if (shortest) {
        const stop = await boxOf(stopWatching, `${size}: Stop watching`);
        const topbar = await boxOf(page.locator('.topbar'), `${size}: top bar`);
        const nav = await boxOf(mainNav(page), `${size}: bottom navigation`);
        expect(stop.y, `${size}: Stop watching is below the call head`).toBeGreaterThanOrEqual(head.y + head.height - 1);
        expect(topbar.y, `${size}: the top bar stays on screen`).toBeGreaterThanOrEqual(-0.5);
        expect(stage.y, `${size}: the stage starts below the top bar`).toBeGreaterThanOrEqual(topbar.y + topbar.height - 0.5);
        expect(nav.y + nav.height, `${size}: the sticky navigation stays at the viewport edge`).toBeCloseTo(height, 0);
        expect(stage.y + stage.height, `${size}: the stage ends above the sticky navigation`).toBeLessThanOrEqual(nav.y + 0.5);
        for (const [part, label] of [[watchedTitle, 'title'], [stopWatching, 'Stop watching'], [playback, 'playback controls']] as const) {
          await expect(part, `${size}: the full ${label} stays visible without scrolling the page`).toBeInViewport({ ratio: 0.99 });
        }
      }
      await expectFits(page, `${size} landscape with company`);
    });
  }

  test('keeps the name visible and pills separate in a 360×520 three-column grid', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 360, height: 520 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    await load(page, world, 'voice', longName, true, 4);
    await page.getByRole('region', { name: `${longName}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
    await page.getByRole('button', { name: 'Back to grid' }).tap();
    const view = page.getByRole('region', { name: 'Shared screen' });
    await expectPhoneHeader(view, 'truncated');
    await expect(view.locator('.live-name > :first-child')).toBeVisible();
    await expect(page.locator('.call-grid')).toHaveClass(/cols-3/);
    await expect(page.locator('.call-grid > li')).toHaveCount(7);
    await expectFits(page, '360×520 seven-tile grid');
  });

  test('keeps a lone landscape player to two header rows after Back to grid', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 568, height: 320 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    const publisher = 'Alexandria Montgomery';
    await load(page, world, 'voice', publisher);
    await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
    const view = page.getByRole('region', { name: 'Shared screen' });
    await page.getByRole('button', { name: 'Back to grid' }).tap();
    await expectPhoneHeader(view, 'either');
    await expect(page.locator('.call-grid')).toHaveClass(/cols-1 rows-1/);
    await expect(page.locator('.call-grid > li')).toHaveCount(1);
    const title = await view.locator('.share-title').evaluate((el) => {
      const style = getComputedStyle(el);
      const contentHeight = el.getBoundingClientRect().height - Number.parseFloat(style.paddingTop) - Number.parseFloat(style.paddingBottom);
      return { contentHeight, lineHeight: Number.parseFloat(style.lineHeight) };
    });
    expect(title.contentHeight, `the landscape header uses at most two line boxes: ${JSON.stringify(title)}`).toBeLessThanOrEqual(title.lineHeight * 2 + 0.5);
    // Stop watching (#2694) takes at most one 44 px row under the title in
    // this 228 px tile (the received stats are on the picture, #2695), and
    // the picture keeps the phone stage's 18vh.
    const geometry = await view.evaluate((el) => {
      const box = (sel: string) => {
        const found = el.querySelector(sel);
        if (found === null) throw new Error(`Missing ${sel}`);
        return found.getBoundingClientRect();
      };
      const head = box('.share-head');
      const stop = box('.share-stop');
      return { head: head.height, title: box('.share-title').height, stopInside: stop.left >= head.left - 0.5 && stop.right <= head.right + 0.5 && stop.bottom <= head.bottom + 0.5, video: box('.share-frame video').height };
    });
    expect(geometry.head, `the header is the title and one button row: ${JSON.stringify(geometry)}`).toBeLessThanOrEqual(geometry.title + 44 + 4 + 0.5);
    expect(geometry.stopInside, `Stop watching is inside the header: ${JSON.stringify(geometry)}`).toBe(true);
    expect(geometry.video, `the picture keeps 18vh: ${JSON.stringify(geometry)}`).toBeGreaterThanOrEqual(0.18 * 320 - 1);
    for (const part of ['.share-head', '.share-frame', '.share-controls']) await expectInsideTile(view.locator(part));
    const call = page.getByRole('region', { name: 'Video call' });
    const scroll = await call.evaluate((el) => el.scrollHeight - el.clientHeight);
    expect(scroll, 'the lone tile can scroll inside the call').toBeGreaterThan(0);
    expect(scroll, 'the landscape player does not add the old four-row scroll').toBeLessThanOrEqual(170);
    const pageScroll = await page.evaluate(() => window.scrollY);
    const callScroll = await call.evaluate((el) => {
      el.scrollTop = el.scrollHeight;
      return el.scrollTop;
    });
    expect(callScroll, 'the call view scrolls to reveal playback controls').toBeGreaterThan(0);
    await expect(view.getByRole('button', { name: 'Full screen', exact: true })).toBeInViewport({ ratio: 0.99 });
    expect(await page.evaluate(() => window.scrollY)).toBe(pageScroll);
    await expectFits(page, '568×320 lone landscape grid');
  });

  test('P2695 keeps the picture in the open call at 320×640', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 320, height: 640 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    await load(page, world, 'voice-shell', 'alice');
    await showView(page, 'Voice');
    await page.getByRole('region', { name: "alice's stream" }).getByRole('button', { name: 'Watch stream' }).tap();
    const view = page.getByRole('region', { name: 'Shared screen' });
    await expectPhoneHeader(view, 'whole');
    await expectPictureFillsCall(view);
  });

  // At 200% text Compact was past the edge, Stop watching lay over the name,
  // and the stage left the voice controls 100 px (issue #3651).
  for (const [width, height] of [[360, 640], [320, 568]] as const) test(`P3651 at ${String(width)}×${String(height)} and 200% text a call's buttons and Leave voice are in reach`, async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width, height }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    await load(page, world, 'voice-shell', 'alice');
    await showView(page, 'Voice');
    await setText(page, font, '200%');
    const call = page.getByRole('region', { name: 'Video call' });
    const leave = page.locator('.dock').getByRole('button', { name: 'Leave voice' });
    const watch = call.getByRole('button', { name: 'Watch stream' });
    await expectInReach(page, call.getByRole('button', { name: 'Compact', exact: true }), 'Compact, before watching');
    await expectInReach(page, leave, 'Leave voice, before watching');
    await expectInReach(page, watch, 'Watch stream');
    await watch.tap();

    const view = call.getByRole('region', { name: 'Shared screen' });
    const stop = view.getByRole('button', { name: 'Stop watching' });
    for (const name of ['Back to grid', 'Compact']) await expectInReach(page, call.getByRole('button', { name, exact: true }), name);
    await expectInReach(page, stop, 'Stop watching');
    const heading = await boxOf(call.locator('.call-title'), "the call's heading");
    expect(heading.y + heading.height, 'the heading is above the buttons, not under them').toBeLessThanOrEqual((await boxOf(call.getByRole('button', { name: 'Back to grid' }), 'Back to grid')).y + 0.5);
    await expectInReach(page, leave, 'Leave voice');
    const title = await boxOf(view.locator('.share-title'), 'whose screen it is');
    const stopBox = await boxOf(stop, 'Stop watching');
    expect(title.y + title.height, 'Stop watching is below whose screen it is').toBeLessThanOrEqual(stopBox.y + 0.5);
    expect(stopBox.height, 'Stop watching is on one line').toBeLessThanOrEqual(64);
    expect((await boxOf(view.getByRole('slider'), 'the volume')).width, 'the volume has room to slide').toBeGreaterThanOrEqual(44);
  });

  for (const width of [320, 360]) {
    test(`P2695 keeps the voice channel button and the picture in view at ${String(width)}×640`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height: 640 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      const voiceChannel = 'weekly-screen-sharing-and-design-review-voice-room';
      await load(page, world, 'voice-shell', 'alice', false, 0, false, false, voiceChannel);
      await showView(page, 'Voice');
      await page.getByRole('region', { name: "alice's stream" }).getByRole('button', { name: 'Watch stream' }).tap();
      const call = page.getByRole('region', { name: 'Video call' });
      const channel = call.getByRole('button', { name: `#${voiceChannel}`, exact: true });
      await expectPictureFillsCall(call.getByRole('region', { name: 'Shared screen' }));
      await expect(channel).toBeInViewport({ ratio: 1 });
      await expectWhole(channel, 'the channel label stays inside its button');
      const covered = await channel.evaluate((el) => {
        const box = el.getBoundingClientRect();
        return [box.left + 3, box.left + box.width / 2, box.right - 3].some((x) =>
          !el.contains(document.elementFromPoint(x, box.top + box.height / 2)));
      });
      expect(covered, 'the channel button is unobstructed across its width').toBe(false);

      await call.getByRole('button', { name: 'Back to grid' }).focus();
      await page.keyboard.press('Shift+Tab');
      await expect(channel).toBeFocused();
      const ring = await channel.evaluate((el) => {
        const box = el.getBoundingClientRect();
        const context = el.closest('.call-context')?.getBoundingClientRect();
        if (context === undefined) throw new Error('Missing call context');
        const { outlineWidth, outlineOffset, outlineStyle } = getComputedStyle(el);
        const outset = Math.max(0, parseFloat(outlineWidth) + parseFloat(outlineOffset));
        return {
          visible: outlineStyle !== 'none' && parseFloat(outlineWidth) > 0,
          fits: box.left - outset >= context.left && box.right + outset <= context.right
            && box.top - outset >= context.top && box.bottom + outset <= context.bottom,
        };
      });
      expect(ring, 'the keyboard focus ring fits inside the call context').toEqual({ visible: true, fits: true });
    });
  }

  // A refused autoplay centres Tap to play sound on the picture: the stats
  // leave it for the header until the tap, then return to the picture.
  for (const [width, height, grid] of [[568, 320, true], [667, 375, false], [360, 640, false]] as const) {
    test(`P2695 keeps the received stats clear of Tap to play sound at ${String(width)}×${String(height)}`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      await page.addInitScript(() => {
        // The fixture has no media to play: the first sound is refused, as a
        // browser does without a tap, and every other play succeeds.
        let refused = false;
        Object.defineProperty(HTMLMediaElement.prototype, 'play', {
          value(this: HTMLMediaElement) {
            if (this instanceof HTMLAudioElement && !refused) {
              refused = true;
              return Promise.reject(new DOMException('autoplay refused', 'NotAllowedError'));
            }
            return Promise.resolve();
          },
        });
      });
      const publisher = 'Alexandria Montgomery';
      const portrait = height > width;
      await load(page, world, portrait ? 'voice-shell' : 'voice', publisher, false, 0, false, true);
      if (portrait) await showView(page, 'Voice');
      await page.getByRole('region', { name: `${publisher}'s stream` }).getByRole('button', { name: 'Watch stream' }).tap();
      if (grid) {
        await page.getByRole('button', { name: 'Back to grid' }).tap();
        await expect(page.locator('.call-grid')).toHaveClass(/cols-1 rows-1/);
      }
      const view = page.getByRole('region', { name: 'Shared screen' });
      const readout = view.getByRole('status', { name: 'Share quality' });
      const tap = view.getByRole('button', { name: 'Tap to play sound' });
      await expect(tap).toBeVisible();
      await expect(readout).toHaveText(receivedStats);
      expect(await expectStatsPlaced(readout), 'waiting for the tap, the stats are in the header').toBe(false);
      await expectWhole(readout, 'received quality beside the tap');
      if (portrait) await expectPictureFillsCall(view);
      await tap.tap();
      await expect(tap).toHaveCount(0);
      expect(await expectStatsPlaced(readout), 'after the tap, the stats are on the picture').toBe(true);
      if (portrait) await expectPictureFillsCall(view);
    });
  }

  test('P2695 wraps received stream stats without horizontal overflow in a phone grid', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 320, height: 640 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
    await load(page, world, 'voice', 'alice', true, 4);
    await page.getByRole('region', { name: "alice's stream" }).getByRole('button', { name: 'Watch stream' }).tap();
    await page.getByRole('button', { name: 'Back to grid' }).tap();
    await expect(page.locator('.call-grid')).toHaveClass(/cols-3/);
    const view = page.getByRole('region', { name: 'Shared screen' });
    await expectWrappedStats(view.getByRole('status', { name: 'Share quality' }));
  });

  test('P2695 keeps the picture and controls in view as stats arrive in a constrained open call', async ({ meet, world }) => {
    const { page } = await meet({ viewport: { width: 1215, height: 900 } });
    await load(page, world, 'desktop-voice', longName);
    await drawDesktopStrip(page);
    await page.getByRole('region', { name: `${longName}'s stream` }).getByRole('button', { name: 'Watch stream' }).click();
    const call = page.getByRole('region', { name: 'Video call' });
    await expect(call).toHaveClass(/call-view.*call-single-share/);
    const view = call.getByRole('region', { name: 'Shared screen' });
    const readout = view.getByRole('status', { name: 'Share quality' });
    const picture = view.getByLabel(`${longName}'s screen`, { exact: true });
    const controls = view.locator('.share-controls');
    await expect(view.getByText(/Requested/)).toHaveCount(0);
    await expect(readout).toHaveCount(0);
    const name = await view.locator('.live-name > :first-child').evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth }));
    expect(name.client, 'the long name keeps some room').toBeGreaterThan(0);
    expect(name.scroll, 'the long name gives up room').toBeGreaterThan(name.client);
    await expect(picture).toBeInViewport({ ratio: 1 });
    const before = await boxOf(picture, 'the picture before stats');

    await page.evaluate(() => { window.dispatchEvent(new Event('layout-stats-ready')); });
    await expectWrappedStats(readout, false);
    await expect(picture).toBeInViewport({ ratio: 1 });
    await expect(controls).toBeInViewport({ ratio: 1 });
    await expect(view.getByRole('button', { name: 'Stop watching' })).toBeInViewport({ ratio: 1 });
    const after = await boxOf(picture, 'the picture with stats');
    expect(after.y, 'samples do not move the picture down').toBeCloseTo(before.y);
    expect(after.height, 'samples do not shrink the picture').toBeCloseTo(before.height);
  });

  for (const width of [1215, 1440] as const) {
    test(`keeps all four measured stats in the desktop header at ${String(width)}`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: { width, height: 900 } });
      await load(page, world, 'chat', 'alice');
      const view = page.getByRole('region', { name: 'Shared screen' });
      const readout = view.getByRole('status', { name: 'Share quality' });
      await expect(readout).toBeVisible();
      await expect(readout).toHaveText(receivedStats);
      await expectWhole(readout, 'all four measured stats');
    });
  }
});

test('P2683 under the desktop app’s strip a stream preview leaves Watch and chat fully visible', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 1215, height: 900 } });
  const playerScript = await buildLayoutFixture('watching-layout.tsx');
  await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: playerScript }));
  await page.route(new URL('assets/*.css', world.appUrl).href, async (route) => {
    const response = await route.fetch();
    const css = await response.text();
    // Give the stage and conversation the limited room left by a tall voice dock.
    await route.fulfill({ response, body: `${css}\n.desktop-preview-fixture > .areas { height: 400px; }` });
  });
  const url = new URL(world.appUrl);
  url.searchParams.set('layout', 'desktop-preview');
  await page.goto(url.toString());
  const stage = page.locator('.stage');
  const call = stage.getByRole('region', { name: 'Video call' });
  const watch = call.getByRole('button', { name: 'Watch stream', exact: true });
  await expect(call.getByLabel("Preview of alice's screen")).toBeVisible();
  await drawDesktopStrip(page);

  // Check before clicking, which could scroll a clipped control into view.
  await expect(watch).toBeInViewport({ ratio: 1 });
  const button = await boxOf(watch, 'Watch stream');
  const stageBox = await boxOf(stage, 'the stage');
  expect(button.height).toBeGreaterThanOrEqual(44);
  expect(button.x).toBeGreaterThanOrEqual(stageBox.x);
  expect(button.y).toBeGreaterThanOrEqual(stageBox.y);
  expect(button.x + button.width).toBeLessThanOrEqual(stageBox.x + stageBox.width);
  expect(button.y + button.height).toBeLessThanOrEqual(stageBox.y + stageBox.height);
  for (const [name, area] of [['stage', stage], ['call view', call]] as const) {
    const overflow = await area.evaluate((el) => el.scrollHeight - el.clientHeight);
    expect(overflow, `the ${name} has no vertical overflow`).toBe(0);
  }

  const first = messages(page).getByText('The first channel message.');
  await expect(first).toBeInViewport({ ratio: 1 });
  const firstBox = await boxOf(first, 'the first channel message');
  const header = await boxOf(page.locator('.conv-head'), 'the channel header');
  expect(header.y).toBeGreaterThanOrEqual(stageBox.y + stageBox.height);
  expect(firstBox.y).toBeGreaterThanOrEqual(header.y + header.height);

  await watch.click();
  await expect(stage.getByRole('region', { name: 'Shared screen' })).toBeVisible();
});

// Issue #2864: on a phone, the sharer's own preview is a thumbnail in the
// Voice view's call, with the LIVE badge, beside its controls: at 100% and at
// 200% text it covers neither them nor the dock's Leave voice, and the page
// does not widen. Hidden, the tile keeps its title and controls. 200% text
// uses 390 px here to check the initial tile and dock layout. P2873 checks
// the narrower 320 px case after scrolling the call.
let selfScript: string | undefined;
for (const [size, options] of phoneSizes.filter(([, { viewport }]) => viewport.width === 320 || viewport.width === 390)) {
  for (const text of options.viewport.width === 320 ? ['100%'] as const : ['100%', '200%'] as const) {
    test(`P2864 at ${size}, ${text} text, the sharer's preview leaves its controls and Leave voice uncovered`, async ({ meet, world }) => {
      const { page } = await meet(options);
      selfScript ??= await buildLayoutFixture('watching-layout.tsx');
      const script = selfScript;
      await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
      // Larger text as a browser's setting gives it: the root's font size,
      // which every rem follows. The app's style-src 'self' forbids a style
      // tag, so it is added to the stylesheet's own response.
      if (text === '200%') {
        await page.route(new URL('assets/*.css', world.appUrl).href, async (route) => {
          const response = await route.fetch();
          await route.fulfill({ response, body: `${await response.text()}\nhtml:root { font-size: 32px; }` });
        });
      }
      const url = new URL(world.appUrl);
      url.search = new URLSearchParams({ layout: 'voice-shell', self: '1' }).toString();
      await page.goto(url.toString());
      expect(await page.evaluate(() => getComputedStyle(document.documentElement).fontSize)).toBe(text === '200%' ? '32px' : '16px');
      await showView(page, 'Voice');

      const own = page.getByRole('region', { name: 'Your stream' });
      const preview = own.getByLabel('Preview of your screen', { exact: true });
      const toggle = own.getByRole('button', { name: 'Hide preview of your screen' });
      const stop = own.getByRole('button', { name: 'Stop sharing' });
      const leave = page.getByRole('button', { name: 'Leave voice' });
      await expect(own.getByText('LIVE', { exact: true })).toBeVisible();
      await expect.poll(() => preview.evaluate((video: HTMLVideoElement) => video.videoWidth), { message: 'the preview plays' }).toBeGreaterThan(0);
      const picture = await boxOf(preview, 'the preview');
      const screenSize = page.viewportSize();
      if (screenSize === null) throw new Error('no window size');
      expect(picture.width, `${size}: the preview is drawn`).toBeGreaterThan(0);
      expect(picture.width, `${size}: the preview is a thumbnail, not the stage`).toBeLessThanOrEqual(screenSize.width / 2);
      // LIVE as the call first draws it, before anything is scrolled to.
      const live = own.getByText('LIVE', { exact: true });
      await expect(live, `${size}, ${text}: LIVE is in the window`).toBeInViewport({ ratio: 1 });
      expect(await live.evaluate((el) => {
        const r = el.getBoundingClientRect();
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return at !== null && (at === el || el.contains(at));
      }), `${size}, ${text}: LIVE is not covered`).toBe(true);
      for (const [what, control] of [['Stop sharing', stop], ['Hide preview', toggle], ['Leave voice', leave]] as const) {
        await expectUncovered(page, control, `${size}, ${text}: ${what}`);
        // Both measured where the page is now scrolled to.
        const box = await boxOf(control, what);
        const picture = await boxOf(preview, 'the preview');
        const meets = box.x < picture.x + picture.width && picture.x < box.x + box.width && box.y < picture.y + picture.height && picture.y < box.y + box.height;
        expect(meets, `${size}, ${text}: the preview does not overlap ${what}`).toBe(false);
      }
      await expectFits(page, `${size}, ${text}: sharing with the preview`);

      await toggle.tap();
      await expect(preview).toHaveCount(0);
      await expectUncovered(page, own.getByRole('button', { name: 'Show preview of your screen' }), `${size}, ${text}: Show preview`);
      await expectUncovered(page, stop, `${size}, ${text}: Stop sharing, hidden`);
      await expectFits(page, `${size}, ${text}: sharing with the preview hidden`);
    });
  }
}

// Issue #2873: at 200% text a tall call header must let the tile scroll
// clear of the controls inside the call, without moving the phone navigation.
test('P2873 at 320×640 and 200% text the scrolled tile clears the call controls', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 320, height: 640 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
  selfScript ??= await buildLayoutFixture('watching-layout.tsx');
  const script = selfScript;
  await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
  await page.route(new URL('assets/*.css', world.appUrl).href, async (route) => {
    const response = await route.fetch();
    // Use the stylesheet response so style-src 'self' still applies.
    await route.fulfill({ response, body: `${await response.text()}\nhtml:root { font-size: 32px; }` });
  });
  const url = new URL(world.appUrl);
  url.search = 'layout=voice-shell&self=1';
  await page.goto(url.toString());
  await showView(page, 'Voice');
  const call = page.getByRole('region', { name: 'Video call' });
  const tile = call.getByRole('region', { name: 'Your stream' });
  const nav = mainNav(page);
  await expect(page.locator('html')).toHaveCSS('font-size', '32px');
  await expect(tile).toBeVisible();
  const before = await boxOf(nav, 'the phone navigation before scrolling');

  const scrolled = await call.evaluate((el) => {
    el.scrollTop = el.scrollHeight;
    return el.scrollTop;
  });
  expect(scrolled, 'the call scrolls to reveal the tile').toBeGreaterThan(0);
  const header = await boxOf(call.locator('.call-head'), 'the scrolled call header');
  const player = await boxOf(tile, 'the scrolled tile');
  expect(player.y, 'the tile clears the call header').toBeGreaterThanOrEqual(header.y + header.height - 1);
  await expect(tile).toBeInViewport({ ratio: 0.99 });
  const stop = tile.getByRole('button', { name: 'Stop sharing' });
  expect(await stop.evaluate((el) => {
    const box = el.getBoundingClientRect();
    return el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
  }), 'a tap on Stop sharing reaches the tile').toBe(true);
  expect((await boxOf(nav, 'the phone navigation after scrolling')).y).toBeCloseTo(before.y);
});

// Issue #2864: in the desktop strip the sharer's tile has a width of its own,
// and hidden it is one row, the title beside its one control, no taller than
// with the preview.
test('P2864 the desktop strip\'s own tile is one row when its preview is hidden', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 1215, height: 900 } });
  selfScript ??= await buildLayoutFixture('watching-layout.tsx');
  const script = selfScript;
  await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
  const url = new URL(world.appUrl);
  url.search = new URLSearchParams({ layout: 'desktop-self' }).toString();
  await page.goto(url.toString());
  const own = page.getByRole('region', { name: 'Your stream' });
  await expect(own.getByLabel('Preview of your screen', { exact: true })).toBeVisible();
  await expect(own.getByRole('button', { name: 'Stop sharing' })).toHaveCount(0);
  const shown = await boxOf(own, 'the tile with its preview');
  expect(shown.width, 'the tile has a width of its own').toBeGreaterThan(200);
  await own.getByRole('button', { name: 'Hide preview of your screen' }).click();
  const toggle = own.getByRole('button', { name: 'Show preview of your screen' });
  await expectUncovered(page, toggle, 'Show preview');
  const hidden = await boxOf(own, 'the tile without its preview');
  expect(hidden.height, 'hidden, the tile is no taller than shown').toBeLessThanOrEqual(shown.height + 0.5);
  const title = await boxOf(own.locator('.share-title'), 'the title');
  const button = await boxOf(toggle, 'Show preview');
  expect(button.x, 'the toggle is beside the title').toBeGreaterThanOrEqual(title.x + title.width - 0.5);
  expect(Math.abs(button.y + button.height / 2 - (title.y + title.height / 2)), 'the title and the toggle share a row').toBeLessThanOrEqual(2);
});

async function must(world: World, token: string, method: 'POST' | 'PUT', path: string, body?: unknown): Promise<unknown> {
  const reply = await call(world, token, method, path, body);
  if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)}`);
  return reply.body;
}

interface Member {
  readonly id: number;
  readonly name: string;
  readonly token: string;
}

async function member(world: World, channel: string, name: string, membership?: PutChannelMemberRequestV1): Promise<Member> {
  const op = world.tokens.operator;
  const made = (await must(world, op, 'POST', '/v0/principals', { kind: 'human', name })) as { principal: { id: number } };
  const cred = (await must(world, op, 'POST', `/v1/principals/${String(made.principal.id)}/credentials`, { label: name })) as { token: string };
  await must(world, op, 'PUT', `/v1/channels/${encodeURIComponent(channel)}/members/${String(made.principal.id)}`, membership);
  return { id: made.principal.id, name, token: cred.token };
}

// expectUncovered checks that an element, scrolled into view, lies inside the
// window and is what a tap at its middle would reach: nothing is drawn over it.
async function expectUncovered(page: Page, element: Locator, what: string): Promise<void> {
  await element.scrollIntoViewIfNeeded();
  const box = await element.boundingBox();
  const screen = page.viewportSize();
  if (box === null || screen === null) throw new Error(`${what} has no box on the screen`);
  const where = `${what} is at x ${String(box.x)}, y ${String(box.y)}, ${String(box.width)}×${String(box.height)} on a ${String(screen.width)}×${String(screen.height)} window`;
  expect(box.x, where).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width, where).toBeLessThanOrEqual(screen.width + 0.5);
  expect(box.y + Math.min(box.height, 24), where).toBeLessThanOrEqual(screen.height);
  const reached = await element.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + Math.min(r.height / 2, 12));
    return at !== null && (at === el || el.contains(at));
  });
  expect(reached, `${what} is covered by something else`).toBe(true);
}

test('P536 at every size the lobby fits, its composer and voice strip are uncovered, and its panels take and give back focus', async ({ meet, secrets, world }) => {
  const tag = `p536-${String(Date.now())}`;
  const channel = `${tag}-a-channel-with-a-rather-long-name`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-someone-whose-display-name-is-long`);
  secrets.push(me.token);
  for (let i = 0; i < 12; i++) secrets.push((await member(world, channel, `${tag}-roster-${String(i)}`)).token);
  const longWord = `${tag}-${'w'.repeat(160)}`;
  for (const body of [longWord, `${tag} ${'a line that goes on for a while, '.repeat(12)}and ends`]) {
    await must(world, me.token, 'POST', `/v2/channels/${encodeURIComponent(channel)}/messages`, { body });
  }

  for (const [size, options] of sizes) {
    const { page } = await meet(options);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await expect(messages(page).getByText(longWord)).toBeVisible();
    await expectFits(page, `${size}: the lobby`);
    await expectUncovered(page, page.getByLabel(`Message #${channel}`), `${size}: the composer`);
    if ((options.viewport?.width ?? 1000) < 700) {
      // A phone: the voice section is the Voice view's (not in voice, there
      // is no strip under Chat), and the navigation is on the screen's
      // bottom edge, uncovered, under every view.
      await expectUncovered(page, mainNav(page), `${size}: the navigation`);
      await showView(page, 'Voice');
      await expectUncovered(page, page.getByRole('region', { name: 'Voice', exact: true }), `${size}: the voice section`);
      await expectFits(page, `${size}: the Voice view`);
      await showView(page, 'Channels');
      await expectUncovered(page, channelButton(page, channel), `${size}: the long channel's row`);
      await expectFits(page, `${size}: the Channels view with a long channel name`);
      await showView(page, 'Chat');
    } else {
      await expectUncovered(page, page.getByRole('region', { name: 'Voice', exact: true }), `${size}: the voice strip`);
    }

    // Members: a column on a wide window, a panel over the page otherwise.
    const members = page.getByRole('button', { name: 'Members', exact: true });
    const list = page.getByRole('region', { name: 'Members list' });
    if ((await members.getAttribute('aria-expanded')) === 'true') {
      await expect(list).toContainText(`${tag}-roster-11`);
    } else {
      await members.click();
      await expect(list).toBeFocused();
      await expect(list).toContainText(`${tag}-roster-11`);
      await expectFits(page, `${size}: the members panel`);
      await page.keyboard.press('Escape');
      await expect(list).toBeHidden();
      await expect(members).toBeFocused();
    }

    // Settings: a panel over the page at every size.
    const settings = page.getByRole('button', { name: 'Settings' });
    await settings.click();
    await expect(page.getByRole('heading', { name: 'Settings' })).toBeFocused();
    await expect(page.getByRole('dialog', { name: 'Settings' })).toContainText(me.name);
    await expectFits(page, `${size}: the settings panel`);
    await page.keyboard.press('Escape');
    await expect(page.getByRole('dialog', { name: 'Settings' })).toBeHidden();
    await expect(settings).toBeFocused();
  }
});

// Issue #3368: at desktop widths your own avatar, name, server and Settings are
// a panel at the foot of the channel sidebar, not in the top bar, which keeps
// Notifications, Invite someone and Members. The sidebar scrolls above the
// panel, which stays on screen and uncovered. A phone keeps them in its top bar.
test('P3368 at desktop widths the user panel is at the foot of the sidebar, not the top bar', async ({ meet, secrets, world }) => {
  const tag = `p3368-${String(Date.now())}`;
  const channel = `${tag}-general`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-someone`);
  secrets.push(me.token);
  for (let i = 0; i < 30; i++) await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: `${tag}-filler-${String(i)}` });
  for (const [size, options] of sizes) {
    const width = options.viewport?.width ?? 1000;
    const { page } = await meet(options);
    await signIn(page, world, me.token, me.name);
    const topbar = page.locator('header.topbar');
    const sidebar = page.getByRole('region', { name: 'Channel sidebar' });
    const settings = page.getByRole('button', { name: /^Settings/ });
    if (width < 700) {
      await expect(topbar.getByRole('button', { name: /^Settings/ }), `${size}: a phone keeps Settings in its top bar`).toBeVisible();
      await expect(page.locator('.user-panel')).toHaveCount(0);
      continue;
    }
    const panel = sidebar.locator('.user-panel');
    await expect(panel, `${size}: the user panel is in the sidebar`).toBeVisible();
    await expect(panel).toContainText(me.name);
    await expect(panel).toContainText(new URL(world.origin).host);
    await expect(statusLine(page), `${size}: the connection is read out`).toContainText('Connected');
    await expect(panel.getByRole('button', { name: 'Settings' })).toBeVisible();
    await expect(topbar.getByRole('button', { name: /^Settings/ }), `${size}: Settings is not in the top bar`).toHaveCount(0);
    await expect(topbar.getByRole('status', { name: 'Status' })).toHaveCount(0);
    await expect(topbar.getByRole('button', { name: 'Members', exact: true })).toBeVisible();
    // At the foot of the sidebar, whole, and not scrolled away with the list.
    // Read both boxes together because the voice dock can resize after sign-in.
    const { bottomGap, leftInset, rightInset } = await sidebar.evaluate((el) => {
      const userPanel = el.querySelector('.user-panel');
      if (userPanel === null) throw new Error('No user panel in the sidebar');
      const sb = el.getBoundingClientRect();
      const pb = userPanel.getBoundingClientRect();
      return { bottomGap: Math.abs(pb.bottom - sb.bottom), leftInset: pb.left - sb.left, rightInset: sb.right - pb.right };
    });
    expect(bottomGap, `${size}: the panel sits on the sidebar's bottom edge`).toBeLessThanOrEqual(1);
    expect(leftInset, `${size}: the panel is inside the sidebar`).toBeGreaterThanOrEqual(-1);
    expect(rightInset, `${size}: the panel is inside the sidebar`).toBeGreaterThanOrEqual(-1);
    await expectUncovered(page, settings, `${size}: Settings`);
    const scrollMovement = await sidebar.evaluate((el) => {
      const userPanel = el.querySelector('.user-panel');
      if (userPanel === null) throw new Error('No user panel in the sidebar');
      const before = userPanel.getBoundingClientRect().top;
      el.scrollTop = el.scrollHeight;
      return Math.abs(userPanel.getBoundingClientRect().top - before);
    });
    // To a pixel: how far the sidebar scrolls is rounded to a whole one.
    expect(scrollMovement, `${size}: the panel stays put as the sidebar scrolls`).toBeLessThanOrEqual(1);
    await expectFits(page, `${size}: the lobby with the user panel`);
    await settings.click();
    await expect(page.getByRole('heading', { name: 'Settings' })).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('dialog', { name: 'Settings' })).toBeHidden();
    await expect(settings).toBeFocused();
  }
});

// Issue #3267: in Settings -> Permissions a locked cell's reason (a tooltip
// that opens under its cell) was drawn over the sticky Settings header while
// the drawer scrolled, because the tooltip's z-index outranked the header's.
// Scroll each focused cell until its reason meets the header. The header must
// still be on top.
test('P3267 at 390×844 a locked permission reason never draws over the Settings header', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 390, height: 844 }, hasTouch: true });
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  await page.getByRole('button', { name: /^Settings/ }).click();
  const drawer = page.getByRole('dialog', { name: 'Settings' });
  await drawer.getByRole('button', { name: 'Roles and permissions' }).click();
  const region = drawer.getByRole('region', { name: 'Roles and permissions' });
  await expect(region.getByRole('heading', { name: /^Permissions (in|on) / })).toBeVisible();
  const locked = region.locator('.cell.locked input[type="checkbox"]');
  await expect(locked.first(), 'the page has locked cells').toBeAttached();
  const count = await locked.count();
  let met = 0;
  for (let i = 0; i < count; i++) {
    const found = await locked.nth(i).evaluate((box) => {
      const drawerEl = box.closest('[role="dialog"]');
      const head = drawerEl?.querySelector('.drawer-head');
      const scroller = box.closest('.drawer-body');
      const cell = box.closest('.cell');
      const reason = cell?.querySelector('.reason');
      if (!(scroller instanceof HTMLElement) || !head || !cell || !reason) return 'markup missing';
      box.focus({ preventScroll: true });
      // Put the reason's top edge a little above the header's bottom edge.
      scroller.scrollTop += reason.getBoundingClientRect().top - (head.getBoundingClientRect().bottom - 6);
      const h = head.getBoundingClientRect();
      const r = reason.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) return 'hidden';
      const left = Math.max(h.left, r.left);
      const right = Math.min(h.right, r.right);
      const top = Math.max(h.top, r.top);
      const bottom = Math.min(h.bottom, r.bottom);
      if (right <= left || bottom <= top) return 'clear';
      const on = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
      return on !== null && head.contains(on) ? 'under header' : 'drawn over header';
    });
    expect(found, `locked cell ${String(i)}'s reason`).not.toBe('drawn over header');
    if (found === 'under header') met++;
  }
  expect(met, 'at least one reason reached the header, so the check was exercised').toBeGreaterThan(0);
});

for (const [size, options, desktop] of [
  phoneSizes[2],
  ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }, true],
  ['1440×900', { viewport: { width: 1440, height: 900 } }],
] as const) {
  test(`P2717 settings controls have room at ${size}`, async ({ meet, world }) => {
    const { page } = await meet({ ...options, reducedMotion: 'reduce' });
    const signInBrowser = () => signIn(page, world, world.tokens.browser, 'browser-test');
    if (desktop) {
      await useDesktopLayout(page, world.appUrl, signInBrowser);
      await drawDesktopStrip(page, { origin: world.origin, account: 'browser-test' });
      await expect(page.locator('.desktop-bar')).toBeInViewport({ ratio: 1 });
    } else {
      await signInBrowser();
    }
    await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
    const drawer = page.getByRole('dialog', { name: 'Settings' });
    const header = drawer.locator('.drawer-head');

    // Scroll each set of controls together so the spacing is measured while
    // both sides of the gap are visible, including below the sticky header.
    const center = (target: Locator) => target.evaluate((el) => {
      el.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
    });
    const expectClear = async (target: Locator, name: string) => {
      await expect.soft(target, `${name} is fully in view`).toBeInViewport({ ratio: 1 });
      const box = await boxOf(target, name);
      const head = await boxOf(header, 'Settings header');
      expect.soft(box.y, `${name} clears the sticky Settings header`).toBeGreaterThanOrEqual(head.y + head.height);
      const reached = await target.evaluate((el) => {
        const { left, top, width, height } = el.getBoundingClientRect();
        return el.contains(document.elementFromPoint(left + width / 2, top + height / 2));
      });
      expect.soft(reached, `${name} is uncovered`).toBe(true);
      return box;
    };

    for (const name of ['Message notifications', 'Theme preset', 'Accent color', 'Chat density']) {
      const label = drawer.locator('label').filter({ has: page.getByRole('combobox', { name, exact: true }) });
      const select = label.getByRole('combobox');
      await center(label);
      await expectClear(label, `${name} label`);
      await expectClear(select, `${name} select`);
      const gap = await select.evaluate((control) => {
        const text = control.closest('label')?.firstChild;
        if (!(text instanceof Text)) throw new Error('The select label is missing its text');
        const range = document.createRange();
        range.selectNodeContents(text);
        return control.getBoundingClientRect().top - range.getBoundingClientRect().bottom;
      });
      expect.soft(gap, `${name} has a gap above its select`).toBeGreaterThanOrEqual(6);
    }

    const signOut = drawer.getByRole('region', { name: 'Sign out', exact: true });
    if (desktop) await expect(signOut).toContainText('Sign out ends this sign-in in this app.');
    await center(signOut);
    const here = await expectClear(signOut.getByRole('button', { name: 'Sign out', exact: true }), 'Sign out');
    const everywhere = await expectClear(signOut.getByRole('button', { name: 'Sign out everywhere', exact: true }), 'Sign out everywhere');
    const gap = Math.max(everywhere.x - (here.x + here.width), everywhere.y - (here.y + here.height));
    expect.soft(gap, 'Sign out everywhere has extra separation').toBeGreaterThanOrEqual(12);
    expect(await drawer.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);
    await expectFits(page, `${size}: settings controls`);
  });
}

// ---------------------------------------------------------------- issue #587

// The shared server has no LiveKit, so nobody can be in voice for real. The
// strip is served a presence document instead, on its socket (and on the one
// read it makes after the server closes one): the server's own document for
// the channel, with voice up and the given people in its room. It exists only
// in this test; the product shows only who the server reports. It is v2
// presence, which the page asks for and reads (voice-multi-share.md §7.1).
interface Presence {
  // show sends a new document on every socket the page has open, optionally
  // with a screen publisher whose camera is also on.
  show: (who: readonly number[], sharing?: { id: number; camera?: boolean }) => void;
  // moderate sends the same people as v3 presence, with whom a moderator muted.
  moderate: (who: readonly number[], muted: readonly number[]) => void;
}

// With occupancy, the occupancy feed says the same people, so the channel
// list's rows under the channel list them as well (#3365).
async function servePresence(page: Page, world: World, token: string, channel: string, who: readonly number[], { occupancy = false }: { readonly occupancy?: boolean } = {}): Promise<Presence> {
  const real = await ok(world, token, 'GET', `/v1/channels/${encodeURIComponent(channel)}/voice?schema=conch.voice_presence.v2`, voicePresenceV2);
  const doc = (people: readonly number[], sharing?: { id: number; camera?: boolean }): string => {
    const presence: VoicePresenceV2 = {
      ...real,
      configured: true,
      available: true,
      rooms: [
        {
          participants: people.map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', ...(id === sharing?.id ? { camera: sharing.camera ?? false, sharing: true, share_started_at: '2026-10-18T00:00:00Z' } : {}) })),
        },
      ],
    };
    expect(voicePresenceV2(presence), 'the faked presence document').toEqual([]);
    return JSON.stringify(presence);
  };
  const occupied = (people: readonly number[], sharing?: { id: number }): string => {
    const doc: VoiceOccupancyV1 = {
      schema: 'conch.voice_occupancy.v1',
      configured: true,
      available: true,
      channels: people.length === 0 ? [] : [{ channel_id: real.channel_id, in_voice: people.length, principal_ids: [...people], ...(sharing === undefined ? {} : { sharing_principal_ids: [sharing.id] }) }],
    };
    expect(voiceOccupancyV1(doc), 'the faked occupancy document').toEqual([]);
    return JSON.stringify(doc);
  };
  const moderated = (people: readonly number[], muted: readonly number[]): string => {
    const presence: VoicePresenceV3 = {
      schema: 'conch.voice_presence.v3', channel_id: real.channel_id, configured: true, available: true,
      rooms: [{ participants: people.map((id) => ({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-18T00:00:00Z', ...(muted.includes(id) ? { server_muted: true } : {}) })) }],
    };
    expect(voicePresenceV3(presence), 'the faked v3 presence document').toEqual([]);
    return JSON.stringify(presence);
  };
  let current = doc(who);
  let currentOccupancy = occupied(who);
  const sockets: WebSocketRoute[] = [];
  const occupancySockets: WebSocketRoute[] = [];
  await page.routeWebSocket(/\/v1\/voice\/ws/, (ws) => {
    sockets.push(ws);
    ws.send(current);
  });
  await page.route(/\/v1\/channels\/[^/]+\/voice$/, async (route) => {
    if (route.request().method() !== 'GET') return route.fallback();
    return route.fulfill({ status: 200, contentType: 'application/json', body: current });
  });
  if (occupancy) {
    await page.routeWebSocket(/\/v1\/voice\/occupancy\/ws/, (ws) => {
      // Connected, so that the page's ticket is spent (eight unspent ones a
      // credential is the bound, and this test opens eight pages), and the
      // server's own documents dropped for the faked one.
      ws.connectToServer().onMessage(() => undefined);
      occupancySockets.push(ws);
      ws.send(currentOccupancy);
    });
    await page.route(/\/v1\/voice\/occupancy$/, (route) => route.fulfill({ status: 200, contentType: 'application/json', body: currentOccupancy }));
  }
  return {
    show: (people, sharing) => {
      current = doc(people, sharing);
      currentOccupancy = occupied(people, sharing);
      for (const ws of sockets) ws.send(current);
      for (const ws of occupancySockets) ws.send(currentOccupancy);
    },
    moderate: (people, muted) => {
      current = moderated(people, muted);
      for (const ws of sockets) ws.send(current);
    },
  };
}

type Box = NonNullable<Awaited<ReturnType<Locator['boundingBox']>>>;

async function boxOf(element: Locator, what: string): Promise<Box> {
  const box = await element.boundingBox();
  if (box === null) throw new Error(`${what} has no box on the screen`);
  return box;
}

// The share controls render while the voice session is pending, so the strip's
// layout can be checked without a LiveKit connection (#2604).
for (const [size, options] of [phoneSizes[2], ['1440×900', { viewport: { width: 1440, height: 900 } }]] as const) {
  test(`P2604 Source 60 adds no row or height to the voice strip at ${size}`, async ({ meet, secrets, world }) => {
    const channel = `p2604-${String(Date.now())}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-me`);
    secrets.push(me.token);
    const { page } = await meet(options);
    await servePresence(page, world, me.token, channel, []);
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    try {
      await signIn(page, world, me.token, me.name);
      await openChannel(page, channel);
      await showView(page, 'Voice');
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      const share = voice.getByRole('button', { name: 'Share screen' });
      await expect(share).toBeVisible();
      const strip = voice.locator('.voice-bar');
      // The default is 1080p at 30 fps (#3127), with no caution; Source at
      // 60 fps is a choice.
      await expect(share).toHaveAccessibleDescription('');
      const menu = voice.getByRole('menu', { name: 'Share quality' });
      await voice.getByRole('button', { name: 'Share quality' }).click();
      await menu.getByRole('menuitemradio', { name: /^Source/ }).click();
      await menu.getByRole('menuitemradio', { name: '60 fps' }).click();
      await page.keyboard.press('Escape');
      await expect(menu).toBeHidden();
      await expect(share).toHaveAccessibleDescription(sourceSixtyNote);
      await expect(voice.getByText(sourceSixtyNote, { exact: true }).filter({ visible: true })).toHaveCount(0);
      const before = await boxOf(strip, 'the strip at Source 60');

      await voice.getByRole('button', { name: 'Share quality' }).click();
      await menu.getByRole('menuitemradio', { name: '30 fps' }).click();
      await page.keyboard.press('Escape');
      await expect(menu).toBeHidden();
      await expect(share).toHaveAccessibleDescription('');
      const after = await boxOf(strip, 'the strip at Source 30');
      expect(Math.abs(after.height - before.height)).toBeLessThanOrEqual(0.5);
    } finally {
      release();
    }
  });
}

// Issue #3366 (CMP-2): while not in voice the strip is one row of at most 56 px
// holding the state, Join voice and Watch only. The Watch only explanation is
// that button's description, and the microphone test, its device and its
// privacy note are in Voice options, which opens while not in voice.
for (const [size, options, desktopStrip] of [
  ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
  ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }, true],
] as const) {
  test(`P3366 the not-in-voice strip is one row of at most 56 px at ${size}`, async ({ meet, secrets, world }) => {
    const channel = `p3366-${desktopStrip ? 'desktop' : 'browser'}-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-me`);
    secrets.push(me.token);
    const { page } = await meet(options);
    await servePresence(page, world, me.token, channel, []);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    if (desktopStrip) await drawDesktopStrip(page);
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    const join = voice.getByRole('button', { name: /^Join voice/ });
    const watch = voice.getByRole('button', { name: /^Watch only/ });
    await expect(join).toBeEnabled();
    await expect(voice.locator('.voice-state')).toHaveText('Not in voice');

    const dock = page.locator('.dock');
    const height = (await boxOf(dock, 'the voice dock')).height;
    expect(height, `the idle strip is ${String(Math.round(height))} px tall`).toBeLessThanOrEqual(56);
    // One row: Join voice, Watch only and the state share a line.
    const [stateBox, joinBox, watchBox] = [await boxOf(voice.locator('.voice-state'), 'the state'), await boxOf(join, 'Join voice'), await boxOf(watch, 'Watch only')];
    expect(Math.abs((stateBox.y + stateBox.height / 2) - (joinBox.y + joinBox.height / 2)), 'the state and Join voice are level').toBeLessThanOrEqual(8);
    expect(Math.abs(joinBox.y - watchBox.y), 'Join voice and Watch only are level').toBeLessThanOrEqual(2);
    // The explanation is the button's description, not a line of the strip.
    await expect(watch).toHaveAccessibleDescription('Watch only: hear the room and see shares with your microphone off.');
    await expect(voice.getByText('Private: nothing is sent or recorded', { exact: false })).toHaveCount(0);
    await expect(voice.getByRole('button', { name: 'Test microphone' })).toHaveCount(0);

    // The test is in Voice options, whole and on screen, with its note.
    await voice.getByRole('button', { name: 'Voice options' }).click();
    const test3366 = page.locator('#voice-options');
    await expect(test3366.getByRole('button', { name: 'Test microphone' })).toBeInViewport({ ratio: 1 });
    await expect(test3366.getByRole('combobox', { name: 'Microphone' })).toBeInViewport({ ratio: 1 });
    await expect(test3366.getByText('Private: nothing is sent or recorded, and you are not in voice.')).toBeInViewport({ ratio: 1 });
    expect((await boxOf(dock, 'the voice dock')).height, 'opening Voice options moves nothing under it').toBe(height);
    await test3366.getByRole('button', { name: 'Close' }).click();
    await expect(page.locator('#voice-options')).toBeHidden();
    await expect(page.getByRole('button', { name: 'Test microphone' })).toHaveCount(0);
  });
}

// Issue #3185: the joined voice controls are one compact bar on desktop, with
// Talk key, diagnostics and About talking in Voice options. A phone groups the
// same controls without clipping or reducing their touch targets.
for (const [size, options, desktopStrip] of [
  ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
  ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }, true],
  ['390×844 phone', phoneSizes[2][1], false],
] as const) {
  test(`P3185 the voice bar and its moved options fit at ${size}`, async ({ meet, secrets, world }) => {
    const channel = `p3185-${desktopStrip ? 'desktop' : size.includes('phone') ? 'phone' : 'browser'}-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-me`);
    secrets.push(me.token);
    const { page } = await meet(options);
    await servePresence(page, world, me.token, channel, []);
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    const phone = size.includes('phone');
    try {
      await signIn(page, world, me.token, me.name);
      await openChannel(page, channel);
      if (desktopStrip) await drawDesktopStrip(page);
      if (phone) await showView(page, 'Voice');
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      await voice.getByRole('button', { name: /^Join voice/ }).click();
      await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible();
      await chooseMicrophone(voice, 'push to talk', phone ? 'tap' : 'click');
      await expect(voice.getByRole('button', { name: 'Hold to talk' })).toBeVisible();
      await expect(voice.locator('.voice-phase')).toContainText('·');

      const controls = voice.locator('.voice-controls');
      const geometry = await controls.evaluate((row) => {
        const buttons = Array.from(row.querySelectorAll('button')).filter((button) => button.getClientRects().length > 0);
        const boxes = buttons.map((button) => button.getBoundingClientRect());
        const talk = row.querySelector('.talk')?.getBoundingClientRect();
        const media = row.querySelector('.voice-media-controls')?.getBoundingClientRect();
        const end = row.querySelector('.voice-end-controls')?.getBoundingClientRect();
        return {
          height: row.getBoundingClientRect().height,
          tallest: Math.max(...boxes.map((box) => box.height)),
          tops: [...new Set(boxes.map((box) => Math.round(box.top)))],
          targets: boxes.map((box) => ({ width: box.width, height: box.height })),
          talkWidth: talk?.width ?? 0,
          rowWidth: row.getBoundingClientRect().width,
          mediaBottom: media?.bottom ?? 0,
          endTop: end?.top ?? 0,
        };
      });
      if (phone) {
        expect(geometry.talkWidth, 'Hold to talk is full width').toBeCloseTo(geometry.rowWidth, 0);
        expect(geometry.endTop, 'Voice options and Leave follow the media row').toBeGreaterThanOrEqual(geometry.mediaBottom);
        for (const target of geometry.targets) {
          expect(target.width, 'a phone target is at least 44 px wide').toBeGreaterThanOrEqual(44);
          expect(target.height, 'a phone target is at least 44 px tall').toBeGreaterThanOrEqual(44);
        }
        // Icon names are available to assistive technology without drawing
        // clipped labels beside the glyphs or widening the media row.
        const labels = voice.locator('.voice-icon > .label');
        for (const label of await labels.all()) {
          expect(await label.evaluate((el) => {
            const box = el.getBoundingClientRect();
            return getComputedStyle(el).clipPath === 'inset(50%)' && box.width <= 1 && box.height <= 1;
          })).toBe(true);
        }
        expect(await controls.evaluate((row) => {
          const outer = row.getBoundingClientRect();
          return Array.from(row.querySelectorAll('button')).filter((button) => button.getClientRects().length > 0).flatMap((button) => {
            const box = button.getBoundingClientRect();
            return box.left >= outer.left - 0.5 && box.right <= outer.right + 0.5 ? [] : [{ name: button.getAttribute('aria-label'), left: box.left, right: box.right, outerLeft: outer.left, outerRight: outer.right }];
          });
        }), 'every phone control fits inside the controls row').toEqual([]);
      } else {
        expect(geometry.height, `${size}: the controls are one row tall`).toBeLessThanOrEqual(geometry.tallest + 1);
        expect(geometry.tops, `${size}: every control shares one row`).toHaveLength(1);
      }
      await expect(voice.getByRole('button', { name: 'About talking and sharing' })).toHaveCount(0);
      await expect(voice.locator('.voice-bar').getByRole('button', { name: /^(?:Set talk key|Change talk key|Voice diagnostics|Set a push-to-talk key|Fix push-to-talk key access)$/ })).toHaveCount(0);
      await expect(voice.locator('.voice-notes').getByRole('button', { name: /^(?:Set talk key|Change talk key|Voice diagnostics|Set a push-to-talk key|Fix push-to-talk key access)$/ })).toHaveCount(0);

      if (!phone) {
        const dismiss = voice.getByRole('button', { name: 'Dismiss talk key warning' });
        if (await dismiss.count()) await dismiss.click();
        await voice.locator('.voice-state').focus();
        const names = await controls.getByRole('button').evaluateAll((buttons) => buttons
          .filter((button) => button.getClientRects().length > 0 && !button.matches(':disabled'))
          .map((button) => button.getAttribute('aria-label') ?? button.textContent.trim()));
        for (const name of names) {
          await page.keyboard.press('Tab');
          await expect(voice.getByRole('button', { name, exact: true })).toBeFocused();
        }
        expect(names[0]).toBe('Hold to talk');
        expect(names.at(-2)).toBe('Voice options');
        expect(names.at(-1)).toBe('Leave voice');
      }

      const openMic = voice.getByRole('button', { name: 'Open mic' });
      await openMic.focus();
      await page.keyboard.press('Tab');
      await page.keyboard.press('Shift+Tab');
      await expect(openMic).toBeFocused();
      await expect(openMic.locator('.voice-tooltip')).toHaveText('Open mic');
      await expect(openMic.locator('.voice-tooltip')).toBeVisible();
      expect(await openMic.evaluate((button) => {
        const style = getComputedStyle(button);
        return style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0;
      }), 'the focused icon has a visible ring').toBe(true);

      if (phone) {
        // A tap leaves no tooltip open: hover shows one only where the
        // pointer can hover (review of #3188). A phone browser keeps :hover
        // on what was tapped, which hover() stands in for here.
        await voice.getByRole('button', { name: 'Mute', exact: true }).tap();
        const unmute = voice.getByRole('button', { name: 'Unmute', exact: true });
        await unmute.hover();
        await expect(unmute.locator('.voice-tooltip')).toBeHidden();
        await unmute.tap();
        await expect(voice.getByRole('button', { name: 'Mute', exact: true }).locator('.voice-tooltip')).toBeHidden();
      } else {
        // The rightmost control's tooltip opens inward, inside the window.
        await voice.getByRole('button', { name: 'Voice options' }).focus();
        await page.keyboard.press('Tab');
        const leave = voice.getByRole('button', { name: 'Leave voice' });
        await expect(leave).toBeFocused();
        await expect(leave.locator('.voice-tooltip')).toBeVisible();
        expect(await leave.locator('.voice-tooltip').evaluate((tip) => {
          const box = tip.getBoundingClientRect();
          return box.left >= 0 && box.right <= document.documentElement.clientWidth;
        }), `${size}: the Leave voice tooltip is inside the window`).toBe(true);
      }

      const toggle = voice.getByRole('button', { name: 'Voice options' });
      if (phone) await toggle.tap();
      else await toggle.click();
      const panel = voice.locator('#voice-options');
      await expect(panel.getByRole('region', { name: 'Talk key' })).toBeVisible();
      await expect(panel.getByRole('region', { name: 'About talking' })).toBeVisible();
      await panel.getByRole('button', { name: 'Voice diagnostics' }).click();
      await expect(panel.locator('.voice-diagnostics')).toBeVisible();
      await expect(panel.getByRole('region', { name: 'Call quality' })).toBeVisible();
      await panel.getByRole('button', { name: 'Close', exact: true }).click();
      await expectFits(page, `P3185 ${size}`);
    } finally {
      release();
    }
  });
}

// Review of #3188 (#3192): in a desktop window under 700 px with a mouse, the
// phone-strip layout is drawn but the pointer hovers, so Hold to talk shows its
// tooltip. The strip must not clip it.
test('P3192 at 680×800 with a mouse the Hold to talk tooltip is whole and inside the window', async ({ meet, secrets, world }) => {
  const channel = `p3192-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-me`);
  secrets.push(me.token);
  const { page } = await meet({ viewport: { width: 680, height: 800 } });
  await servePresence(page, world, me.token, channel, []);
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: /^Join voice/ }).click();
    await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible();
    await chooseMicrophone(voice, 'push to talk', 'click');
    const talk = voice.getByRole('button', { name: 'Hold to talk' });
    await expect(talk).toBeVisible();
    // Under Chat the section is the strip, which is where the clip was.
    await showView(page, 'Chat');
    const strip = page.locator('.voice.strip');
    await expect(strip).toBeVisible();
    const stripTalk = strip.getByRole('button', { name: 'Hold to talk' });
    await stripTalk.hover();
    const tip = stripTalk.locator('.voice-tooltip');
    await expect(tip).toBeVisible();
    const result = await tip.evaluate((el) => {
      const box = el.getBoundingClientRect();
      // The tooltip is not clipped by an ancestor: every ancestor that clips
      // contains its box.
      const clipped = [] as string[];
      for (let up = el.parentElement; up !== null; up = up.parentElement) {
        const style = getComputedStyle(up);
        if (style.overflowX === 'visible' && style.overflowY === 'visible') continue;
        const r = up.getBoundingClientRect();
        if (box.left < r.left - 0.5 || box.right > r.right + 0.5 || box.top < r.top - 0.5 || box.bottom > r.bottom + 0.5) {
          clipped.push(up.className || up.tagName);
        }
      }
      return {
        clipped,
        inside: box.left >= 0 && box.right <= document.documentElement.clientWidth && box.top >= 0,
        drawn: box.width > 0 && box.height > 0,
      };
    });
    expect(result.drawn, 'the tooltip has a box').toBe(true);
    expect(result.inside, 'the tooltip is inside the window').toBe(true);
    expect(result.clipped, 'no clipping ancestor cuts the tooltip').toEqual([]);
  } finally {
    release();
  }
});

// Review of #3188: at 360 px the phone Voice view's media row holds Watch
// only's text button "Use microphone" beside Show video. The row wraps: no
// control is clipped or shrunk below a 44 px target, and no text is cut.
test('P3185 at 360×740 the phone media row fits Use microphone and Show video', async ({ meet, secrets, world }) => {
  const channel = `p3185-360-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-me`);
  const other = await member(world, channel, `${channel}-cam`);
  secrets.push(me.token, other.token);
  const { page } = await meet(phoneSizes[1][1]);
  const presence = await servePresence(page, world, me.token, channel, []);
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: /^Watch only/ }).click();
    await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible();
    presence.show([me.id, other.id], { id: other.id, camera: true });
    const media = voice.locator('.voice-media-controls');
    await expect(media.getByRole('button', { name: 'Use microphone', exact: true })).toBeVisible();
    await expect(media.getByRole('button', { name: /^Show video \(\d+\)$/ })).toBeVisible();

    // Measured against the whole controls row and the window, not the media
    // group itself: a group that does not wrap grows past both, and is clipped.
    const misfits = await media.evaluate((row) => {
      const outer = (row.closest('.voice-controls') ?? row).getBoundingClientRect();
      const right = Math.min(outer.right, document.documentElement.clientWidth);
      return Array.from(row.querySelectorAll('button')).filter((button) => button.getClientRects().length > 0).flatMap((button) => {
        const box = button.getBoundingClientRect();
        const name = button.getAttribute('aria-label') ?? button.textContent.trim();
        const problems = [
          box.left < outer.left - 0.5 || box.right > right + 0.5 ? 'outside the controls row' : '',
          box.width < 44 || box.height < 44 ? `a ${String(Math.round(box.width))}×${String(Math.round(box.height))} target` : '',
          // A text button's words are drawn whole. (An icon's hidden tooltip
          // overflows its box by design, so only text buttons are measured.)
          !button.matches('.voice-icon, .share-chooser-button') && button.scrollWidth > button.clientWidth + 1 ? 'its text is cut' : '',
        ].filter((p) => p !== '');
        return problems.length === 0 ? [] : [{ name, problems }];
      });
    });
    expect(misfits, 'every media control fits the 360 px row whole').toEqual([]);
    expect(await media.evaluate((row) => row.getBoundingClientRect().right <= document.documentElement.clientWidth + 0.5), 'the media group stays inside the window').toBe(true);
    await expectFits(page, 'P3185 360×740 watch only');
  } finally {
    release();
  }
});

async function addVoiceOptionsOverflow(options: Locator): Promise<void> {
  // Make overflow deterministic independently of which devices and other
  // participants the client has settings for.
  await options.evaluate((el) => {
    for (let i = 0; i < 48; i++) {
      const line = document.createElement('p');
      line.className = 'hint';
      line.textContent = `Additional option ${String(i + 1)}`;
      el.append(line);
    }
  });
}

for (const [width, desktopStrip] of [[1440, false], [1215, true]] as const) {
  test(`P2693 a tall Voice options popover keeps the top bar and dock clear at ${String(width)}×900`, async ({ meet, secrets, world }) => {
    const channel = `p2693-${String(width)}-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-me`);
    secrets.push(me.token);
    const { page } = await meet({ viewport: { width, height: 900 } });
    await servePresence(page, world, me.token, channel, []);
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    try {
      await signIn(page, world, me.token, me.name);
      await openChannel(page, channel);
      if (desktopStrip) await drawDesktopStrip(page);
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      const toggle = voice.getByRole('button', { name: 'Voice options' });
      await toggle.click();
      const options = voice.locator('.voice-options.popover:not(.sheet)');
      await expect(options).toBeVisible();
      await addVoiceOptionsOverflow(options);

      const topbar = page.locator('.topbar');
      await expect(topbar).toBeInViewport({ ratio: 1 });
      const bar = await boxOf(topbar, 'the top bar');
      const dock = await boxOf(page.locator('.dock'), 'the voice dock');
      const popover = await boxOf(options, 'Voice options');
      expect(popover.y, 'Voice options starts below the top bar').toBeGreaterThanOrEqual(bar.y + bar.height);
      expect(popover.y + popover.height, 'Voice options ends above the dock').toBeLessThan(dock.y);
      await expect(statusLine(page)).toContainText('Connected');
      await expect(options.getByRole('heading', { name: 'Voice options' })).toBeInViewport({ ratio: 1 });
      const close = options.getByRole('button', { name: 'Close', exact: true });
      await expect(close).toBeInViewport({ ratio: 1 });

      const scrollY = await page.evaluate(() => window.scrollY);
      await page.mouse.move(popover.x + popover.width / 2, popover.y + popover.height / 2);
      await page.mouse.wheel(0, 5000);
      await expect.poll(() => options.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
      await expect(options.getByText('Additional option 48', { exact: true })).toBeInViewport({ ratio: 1 });
      expect(await page.evaluate(() => window.scrollY)).toBe(scrollY);
      await close.click();
      await expect(options).toBeHidden();
      await expect(toggle).toBeFocused();
    } finally {
      release();
    }
  });
}

test('P2693 a late update notice repositions Voice options in an overflowing desktop lobby', async ({ meet, secrets, world }) => {
  const channel = `p2693-notice-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-me`);
  secrets.push(me.token);
  const viewport = { width: 1215, height: 320 };
  const { page } = await meet({ viewport });
  await servePresence(page, world, me.token, channel, []);
  let version = 'v-before';
  await page.route('**/healthz', async (route) => {
    await route.fulfill({ json: { status: 'ok', version, db: 'ok', voice: 'not_configured' } });
  });
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: 'Join voice' }).click();
    await voice.getByRole('button', { name: 'Voice options' }).click();
    const options = voice.locator('.voice-options.popover:not(.sheet)');
    await expect(options).toBeVisible();
    await addVoiceOptionsOverflow(options);
    // Clicking the toggle can scroll the document. Return to the top and let
    // that placement settle before the notice moves the lobby.
    await page.evaluate(async () => {
      window.scrollTo(0, 0);
      await new Promise<void>((resolve) => {
        requestAnimationFrame(() => { requestAnimationFrame(() => { resolve(); }); });
      });
    });

    const lobby = page.locator('.lobby');
    const topbar = lobby.locator('.topbar');
    const dock = lobby.locator('.dock');
    const beforeLobby = await boxOf(lobby, 'the overflowing lobby');
    const beforeBar = await boxOf(topbar, 'the top bar before the notice');
    const beforeDock = await boxOf(dock, 'the dock before the notice');
    expect(beforeLobby.height).toBeGreaterThan(viewport.height);
    expect((await boxOf(options, 'Voice options before the notice')).y).toBeGreaterThanOrEqual(beforeBar.y + beforeBar.height);

    version = 'v-after';
    await page.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); });
    await expect(page.locator('.update-notice')).toBeVisible();
    await expect(topbar).toBeInViewport({ ratio: 1 });

    const bar = await boxOf(topbar, 'the top bar after the notice');
    const dockAfter = await boxOf(dock, 'the dock after the notice');
    const popover = await boxOf(options, 'Voice options after the notice');
    expect(bar.y).toBeGreaterThan(beforeBar.y);
    expect(dockAfter.y).toBeGreaterThan(beforeDock.y);
    expect(bar.height).toBeCloseTo(beforeBar.height);
    expect(dockAfter.height).toBeCloseTo(beforeDock.height);
    expect((await boxOf(lobby, 'the lobby after the notice')).height).toBeCloseTo(beforeLobby.height);
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    expect(popover.y, 'Voice options clears the moved top bar').toBeGreaterThanOrEqual(bar.y + bar.height);
    expect(popover.y + popover.height, 'Voice options stays above the moved dock').toBeLessThan(dockAfter.y);
  } finally {
    release();
  }
});

test('P2606 at 390×844 Escape closes Voice options and restores its button', async ({ meet, secrets, world }) => {
  const channel = `p2606-${String(Date.now())}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-me`);
  secrets.push(me.token);
  const { page } = await meet(phoneSizes[2][1]);
  await servePresence(page, world, me.token, channel, []);
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: 'Join voice' }).click();
    const toggle = voice.getByRole('button', { name: 'Voice options' });
    await toggle.click();
    const options = page.getByRole('dialog', { name: 'Voice options' });
    await expect(options).toBeVisible();
    await expect(options.getByRole('button', { name: 'Close' })).toBeFocused();
    const toggleReached = await toggle.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return at !== null && (at === el || el.contains(at));
    });
    expect(toggleReached, 'the sheet covers its toggle; Close and Escape are the ways out').toBe(false);
    await page.keyboard.press('Escape');
    await expect(options).toBeHidden();
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await expect(toggle).toBeFocused();
  } finally {
    release();
  }
});

// Measure the text's own lines: a badge can be centred on a wrapped name.
function publisherNameLayout(name: Locator) {
  return name.evaluate((el) => {
    const text = document.createRange();
    text.selectNodeContents(el);
    const lines = new Set(Array.from(text.getClientRects(), (rect) => rect.top)).size;
    const style = getComputedStyle(el);
    const elided = style.overflowX === 'hidden' && style.textOverflow === 'ellipsis' && el.scrollWidth > el.clientWidth;
    return { lines, elided };
  });
}

// expectInside checks that a chip is drawn whole: inside the strip and inside
// the window.
async function expectInside(page: Page, chip: Locator, strip: Box, what: string): Promise<void> {
  const box = await boxOf(chip, what);
  const screen = page.viewportSize();
  if (screen === null) throw new Error('no window size');
  const where = `${what} is at x ${String(box.x)}, y ${String(box.y)}, ${String(box.width)}×${String(box.height)}`;
  expect(box.x, where).toBeGreaterThanOrEqual(Math.max(strip.x, 0) - 0.5);
  expect(box.y, where).toBeGreaterThanOrEqual(Math.max(strip.y, 0) - 0.5);
  expect(box.x + box.width, where).toBeLessThanOrEqual(Math.min(strip.x + strip.width, screen.width) + 0.5);
  expect(box.y + box.height, where).toBeLessThanOrEqual(Math.min(strip.y + strip.height, screen.height) + 0.5);
}

// The sizes of issue #587's checks, and whether each is a phone.
const rosterSizes: readonly (readonly [string, BrowserContextOptions, boolean])[] = [
  ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
  ['1280×720', { viewport: { width: 1280, height: 720 } }, false],
  ['768×1024', { viewport: { width: 768, height: 1024 }, hasTouch: true }, false],
  ...phoneSizes.map(([size, options]) => [size, options, true] as const),
];

test("P587 the voice roster shows everyone and how many, and the strip's controls stay put as it grows", async ({ meet, secrets, world }) => {
  const tag = `p587-${String(Date.now())}`;
  const channel = `${tag}-voice`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-me`);
  secrets.push(me.token);
  const others: Member[] = [];
  for (let i = 0; i < 7; i++) others.push(await member(world, channel, `${tag}-in-voice-${String(i)}`));
  for (const o of others) secrets.push(o.token);
  const everyone = [me.id, ...others.map((o) => o.id)];
  // The roster is in principal order, and the viewer is named as themselves.
  const names = [me.name, ...others.map((o) => o.name)];

  for (const [size, options, phone] of rosterSizes) {
    const { page } = await meet(options);
    const presence = await servePresence(page, world, me.token, channel, [me.id], { occupancy: true });
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    // On a phone the voice section is the Voice view's.
    if (phone) await showView(page, 'Voice');
    const strip = page.getByRole('region', { name: 'Voice', exact: true });
    // Beside the channel list (700 px and wider) who is in voice is the
    // list's rows under the channel, and the strip has no roster (#3365).
    const stripRoster = strip.getByRole('list', { name: /in voice$/ });
    const roster = phone ? stripRoster : page.getByRole('navigation', { name: 'Channels' }).getByRole('list', { name: `In voice in #${channel}`, exact: true });
    if (phone) {
      await expect(strip.getByRole('heading', { name: '1 in voice' })).toBeVisible();
      await expect(roster).toHaveAccessibleName('1 in voice');
    } else {
      await expect(roster.getByRole('listitem')).toHaveCount(1);
      await expect(stripRoster).toHaveCount(0);
      await expect(strip.getByRole('heading', { name: /in voice$/ })).toHaveCount(0);
    }
    // Not in voice, the controls are Join voice and Watch only, in the row
    // and at its end, where Leave voice is once joined.
    const control = strip.getByRole('button', { name: /^Watch only/ });
    await expect(control).toBeEnabled();
    const alone = await boxOf(control, `${size}: Watch only`);

    presence.show(everyone);
    if (phone) {
      await expect(strip.getByRole('heading', { name: '8 in voice' })).toBeVisible();
      await expect(roster).toHaveAccessibleName('8 in voice');
      for (const name of names) await expect(roster).toContainText(name);
    } else {
      await expect(page.getByRole('navigation', { name: 'Channels' }).getByRole('img', { name: '8 in voice' })).toBeVisible();
      for (const name of names.slice(0, 5)) await expect(roster).toContainText(name);
      await expect(stripRoster).toHaveCount(0);
    }
    // Every chip, those a phone hides too (which are not list items while
    // hidden); in the channel list five rows and "+3 more".
    const chips = roster.locator('li');
    await expect(chips).toHaveCount(phone ? 8 : 6);

    if (phone) {
      // The Voice view shows everyone, by name (issue #929): the compact
      // strip's three chips and "+5 more" are for the strip under Chat and
      // Channels, once joined.
      await expect(strip.getByRole('button', { name: /more$/ })).toBeHidden();
      for (let i = 0; i < 8; i++) {
        await expect(chips.nth(i)).toBeVisible();
        await expect(chips.nth(i).locator('.who')).toBeVisible();
      }
    } else {
      await expect(strip.getByRole('button', { name: /more$/ })).toBeHidden();
      // With everyone in voice, the controls are where they were with one.
      const crowd = await boxOf(control, `${size}: Watch only`);
      expect(Math.abs(crowd.x - alone.x), `${size}: Watch only moved sideways`).toBeLessThanOrEqual(1);
      expect(Math.abs(crowd.y - alone.y), `${size}: Watch only moved up or down`).toBeLessThanOrEqual(1);
    }

    // On a phone the dock is capped at part of the screen and scrolls within
    // itself, so each chip is scrolled to before it is measured. A row of the
    // channel list stays inside the channel sidebar.
    const holder = phone ? strip : page.getByRole('region', { name: 'Channel sidebar' });
    for (let i = 0; i < (phone ? 8 : 6); i++) {
      const chip = chips.nth(i);
      await expect(chip).toBeVisible();
      await chip.scrollIntoViewIfNeeded();
      await expectInside(page, chip, await boxOf(holder, `${size}: who is in voice`), `${size}: ${names[i] ?? ''}'s ${phone ? 'chip' : 'row'}`);
    }

    // With the roster growth measured, start a share beyond the compact
    // roster's first three chips. The phone Voice view shows that publisher
    // with the LIVE pill (#2555); the channel list lists them first, with it.
    const publisher = others[3];
    if (publisher === undefined) throw new Error('missing publisher');
    presence.show(everyone, { id: publisher.id });
    if (!phone) {
      const row = roster.getByRole('button', { name: `${publisher.name}, sharing their screen` });
      const badge = row.getByText('LIVE', { exact: true });
      await expectUncovered(page, badge, `${size}: the LIVE pill`);
      await expect(roster.getByRole('listitem').first()).toContainText(publisher.name);
      await expectInside(page, badge, await boxOf(row, `${size}: the publisher row`), `${size}: the LIVE pill in its row`);
    } else {
      const live = roster.getByRole('listitem', { name: `${publisher.name}, sharing their screen` });
      const badge = live.getByText('LIVE', { exact: true });
      await expectUncovered(page, badge, `${size}: the LIVE pill`);
      const pill = await boxOf(badge, `${size}: the LIVE pill`);
      const publisherName = live.locator('.who');
      const name = await boxOf(publisherName, `${size}: the publisher name`);
      const chip = await boxOf(live, `${size}: the publisher chip`);
      const nameLayout = await publisherNameLayout(publisherName);
      expect(nameLayout.lines, `${size}: the publisher name stays on one line`).toBe(1);
      if (options.viewport?.width === 320 || options.viewport?.width === 360) {
        expect(nameLayout.elided, `${size}: the long publisher name is elided`).toBe(true);
      }
      expect(pill.x, `${size}: the pill follows the name`).toBeGreaterThanOrEqual(name.x + name.width);
      expect(pill.x + pill.width, `${size}: the pill fits inside the chip`).toBeLessThanOrEqual(chip.x + chip.width);
      expect(Math.abs(pill.y + pill.height / 2 - name.y - name.height / 2), `${size}: the pill is on the name's line`).toBeLessThanOrEqual(1);
    }
    await expectFits(page, `${size}: the lobby with eight in voice`);
    if (phone) await showView(page, 'Chat');
    await expectUncovered(page, page.getByLabel(`Message #${channel}`), `${size}: the composer`);
  }
});

// A long publisher name and LIVE stay together in a moderator's roster, with
// the camera under them (#2555), and neither adds a row (#2832). Remove from
// voice is in the person's menu.
for (const [size, options] of phoneSizes.filter(([, { viewport }]) => viewport.width === 320 || viewport.width === 360)) {
  test(`P2555 at ${size} the moderator can see the publisher name beside LIVE`, async ({ meet, secrets, world }) => {
    const tag = `p2555-${String(Date.now())}`;
    const channel = `${tag}-voice`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const moderator = await member(world, channel, `${tag}-moderator`, { manages: true, can_decide: false });
    const first = await member(world, channel, `${tag}-first`);
    const second = await member(world, channel, `${tag}-second`);
    const publisher = await member(world, channel, `A publisher with a long display name ${tag}`);
    secrets.push(moderator.token, first.token, second.token, publisher.token);
    // Four participants exercise the capped roster that the Voice view expands.
    const everyone = [moderator.id, first.id, second.id, publisher.id];
    const { page } = await meet(options);
    const presence = await servePresence(page, world, moderator.token, channel, everyone);
    await signIn(page, world, moderator.token, moderator.name);
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    const roster = voice.getByRole('list', { name: '4 in voice' });
    const before = await boxOf(roster, `${size}: the roster`);
    presence.show(everyone, { id: publisher.id, camera: true });

    const live = roster.getByRole('listitem', { name: `${publisher.name}, sharing their screen` });
    await live.scrollIntoViewIfNeeded();
    const camera = live.locator('.tag').filter({ hasText: 'camera' });
    await expect(camera).toBeVisible();
    expect(Math.abs((await boxOf(roster, `${size}: the roster`)).height - before.height), `${size}: LIVE and the camera add no row`).toBeLessThanOrEqual(0.5);

    const publisherName = live.locator('.who');
    const name = await boxOf(publisherName, `${size}: the publisher name`);
    expect(name.width, `${size}: the publisher name has visible width`).toBeGreaterThan(0);
    const layout = await publisherNameLayout(publisherName);
    expect(layout.lines, `${size}: the publisher name stays on one line`).toBe(1);
    expect(layout.elided, `${size}: the long publisher name is elided`).toBe(true);

    const badge = live.getByText('LIVE', { exact: true });
    const pill = await boxOf(badge, `${size}: the LIVE pill`);
    expect(Math.abs(pill.y + pill.height / 2 - name.y - name.height / 2), `${size}: LIVE is on the name's line`).toBeLessThanOrEqual(1);
    const nameRowBottom = Math.max(name.y + name.height, pill.y + pill.height);
    const tagBox = await boxOf(camera, `${size}: the camera tag`);
    expect(tagBox.y, `${size}: the camera tag is below the name and LIVE`).toBeGreaterThanOrEqual(nameRowBottom);
    await expectUncovered(page, badge, `${size}: the LIVE pill`);
    // Not in voice, there is no volume to set: the menu is the removal alone.
    await badge.tap();
    const menu = voice.getByRole('group', { name: `${publisher.name} in voice`, exact: true });
    await expect(menu.getByRole('button', { name: `Remove ${publisher.name} from voice`, exact: true })).toBeVisible();
    await expect(menu.getByRole('slider')).toHaveCount(0);
    await expectFits(page, `${size}: the publisher's menu`);
  });
}


// Issue #2512: the phone Voice view's chips are half a row. At 320 px the
// most crowded remote chip, a long name sharing with its camera on, keeps
// the name at least a few characters wide with its ellipsis, LIVE whole and
// the camera as a whole icon, all inside the chip, and the roster no taller.
// A quiet remote name is centred on its avatar as the viewer's own is.
// At 200% text two chips with LIVE cannot share a row of 320 px, so the
// roster has one column there (#2846), for a member and for a manager.
for (const { title, large, manages } of [
  { title: 'P2512 at 320×640 a sharer with the camera on fits half a row and the names are level', large: false, manages: false },
  { title: 'P2846 at 320×640 and 200% text a sharer with the camera on shows LIVE whole and moves nothing', large: true, manages: false },
  { title: 'P2846 at 320×640 and 200% text a channel manager sees a sharer’s LIVE whole and nothing moves', large: true, manages: true },
] as const) test(title, async ({ meet, secrets, world }) => {
  const tag = `p2512-${String(Date.now())}`;
  const channel = `${tag}-voice`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-me`, { manages, can_decide: false });
  // Short, and its own in each of these tests: three digits of the clock alone repeat.
  const quiet = await member(world, channel, `Jo${large ? (manages ? '3' : '2') : '1'}${tag.slice(-3)}`);
  const publisher = await member(world, channel, `A publisher with a long display name ${tag}`);
  const fourth = await member(world, channel, `${tag}-fourth`);
  secrets.push(me.token, quiet.token, publisher.token, fourth.token);
  const everyone = [me.id, quiet.id, publisher.id, fourth.id];
  const [, options] = phoneSizes[0];
  const { page } = await meet(options);
  const presence = await servePresence(page, world, me.token, channel, everyone);
  await signIn(page, world, me.token, me.name);
  await openChannel(page, channel);
  await showView(page, 'Voice');
  if (large) await page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
  const roster = page.getByRole('region', { name: 'Voice', exact: true }).getByRole('list', { name: '4 in voice' });
  const chipOf = (who: Member) => roster.getByRole('listitem').filter({ has: page.locator('.who').and(page.getByText(who.name, { exact: true })) });
  await expect(chipOf(publisher)).toBeVisible();

  // The names are level: the quiet remote one is where the viewer's is. In
  // one column, each is as far down its own chip.
  // The viewer is listed in voice elsewhere, so their own name has a suffix.
  const centre = async (chip: Locator) => {
    const box = await boxOf(chip.locator('.who'), 'a name');
    return box.y + box.height / 2 - (large ? (await boxOf(chip, 'a chip')).y : 0);
  };
  expect(Math.abs((await centre(chipOf(quiet))) - (await centre(roster.locator('li.me')))), 'a quiet name is level with the viewer’s').toBeLessThanOrEqual(1);
  const before = await boxOf(roster, 'the roster');
  // Every chip and the control under them, against where they were in the
  // Voice section: the checks below scroll the page and, at 200% text, the
  // roster itself (issue #3651).
  const places = async () => {
    const section = await boxOf(page.getByRole('region', { name: 'Voice', exact: true }), 'the Voice section');
    const boxes = [await boxOf(page.getByRole('button', { name: /^Join voice/ }), 'Join voice')];
    const scrolled = await roster.evaluate((el) => el.scrollTop);
    for (const li of await roster.getByRole('listitem').all()) {
      const box = await boxOf(li, 'a chip');
      boxes.push({ ...box, y: box.y + scrolled });
    }
    return boxes.map((box) => ({ ...box, x: box.x - section.x, y: box.y - section.y }));
  };
  const quietPlaces = await places();
  const expectInPlace = async (when: string) => {
    const now = await places();
    expect(now.length, when).toBe(quietPlaces.length);
    for (const [i, box] of now.entries()) {
      for (const edge of ['x', 'y', 'width', 'height'] as const) {
        expect(Math.abs(box[edge] - (quietPlaces[i]?.[edge] ?? Number.NaN)), `${when}: ${i === 0 ? 'Join voice' : `chip ${String(i)}`} ${edge}`).toBeLessThanOrEqual(0.5);
      }
    }
  };

  presence.show(everyone, { id: publisher.id, camera: true });
  const chip = roster.getByRole('listitem', { name: `${publisher.name}, sharing their screen` });
  const live = chip.getByText('LIVE', { exact: true });
  const camera = chip.locator('.tag-camera');
  await expect(live).toBeVisible();
  await expect(camera).toBeVisible();
  await expect(camera).toContainText('camera');
  const after = await boxOf(roster, 'the roster');
  expect(Math.abs(after.height - before.height), 'LIVE and the camera add no row').toBeLessThanOrEqual(0.5);
  await expectInPlace('LIVE came');

  const outer = await boxOf(chip, 'the sharer’s chip');
  expect(await chip.evaluate((li) => li.scrollWidth <= li.clientWidth && li.scrollHeight <= li.clientHeight), 'nothing overflows the chip').toBe(true);
  const name = chip.locator('.who');
  const nameBox = await boxOf(name, 'the sharer’s name');
  const layout = await publisherNameLayout(name);
  expect(layout.elided, 'the long name ends in an ellipsis').toBe(true);
  const threeLetters = await name.evaluate((el) => { const probe = document.createElement('span'); probe.textContent = 'Aaa'; el.append(probe); const w = probe.getBoundingClientRect().width; probe.remove(); return w; });
  expect(nameBox.width, 'the name keeps room for a few letters').toBeGreaterThanOrEqual(threeLetters - 1);
  const icon = await boxOf(camera.locator('.icon'), 'the camera icon');
  expect(icon.width, 'the camera icon is drawn whole').toBeGreaterThanOrEqual(9);
  const parts = [['the name', nameBox], ['LIVE', await boxOf(live, 'LIVE')], ['the camera', await boxOf(camera, 'the camera')]] as const;
  for (const [what, box] of parts) {
    expect(box.x, `${what} starts inside the chip`).toBeGreaterThanOrEqual(outer.x - 0.5);
    expect(box.x + box.width, `${what} ends inside the chip`).toBeLessThanOrEqual(outer.x + outer.width + 0.5);
    expect(box.y, `${what} is inside the chip`).toBeGreaterThanOrEqual(outer.y - 0.5);
    expect(box.y + box.height, `${what} is inside the chip`).toBeLessThanOrEqual(outer.y + outer.height + 0.5);
  }
  for (let i = 0; i < parts.length; i++) {
    for (let j = i + 1; j < parts.length; j++) {
      const [a, p] = parts[i] ?? [];
      const [b, q] = parts[j] ?? [];
      if (p === undefined || q === undefined) continue;
      const meet = p.x < q.x + q.width - 0.5 && q.x < p.x + p.width - 0.5 && p.y < q.y + q.height - 0.5 && q.y < p.y + p.height - 0.5;
      expect(meet, `${a ?? ''} and ${b ?? ''} do not overlap`).toBe(false);
    }
  }
  await expectUncovered(page, live, 'LIVE');
  expect(await live.evaluate((el) => el.scrollWidth <= el.clientWidth), 'the pill holds its whole word').toBe(true);
  await expectFits(page, 'a crowded chip at 320 px');

  presence.show(everyone);
  await expect(live).toHaveCount(0);
  await expectInPlace('LIVE went');
});

// The desktop app's own voice panel in a window as narrow as a phone (#2846):
// from the first frame in voice, through the connection and the first presence
// that lists the viewer, no control moves. Alone, the roster itself appears
// then; as the fifth person, a third row of chips.
for (const [size, options, others] of [
  [...phoneSizes[0], 0], [...phoneSizes[1], 0], [...phoneSizes[2], 0], [...phoneSizes[1], 4],
] as const) {
  test(`P2846 at ${size} joining ${others === 0 ? 'alone' : `${String(others)} people`} in the desktop app moves no voice control`, async ({ meet, secrets, world }) => {
    const tag = `p2846-${String(Date.now())}`;
    const channel = `${tag}-voice`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${tag}-me`);
    secrets.push(me.token);
    const there: number[] = [];
    for (let i = 0; i < others; i++) {
      const other = await member(world, channel, `${tag}-other-${String(i)}`);
      secrets.push(other.token);
      there.push(other.id);
    }
    const { page } = await meet({ viewport: options.viewport });
    const presence = await servePresence(page, world, me.token, channel, there);
    const helper = await fakeNativeVoice(page);
    await useDesktopLayout(page, world.appUrl, () => signIn(page, world, me.token, me.name));
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    const leave = voice.getByRole('button', { name: 'Leave voice', exact: true });
    await voice.getByRole('button', { name: /^Join voice/ }).click();
    await expect(leave).toBeVisible();
    // What is unseen is also unsaid: nobody is listed before presence says so.
    await expect(voice.getByRole('list')).toHaveCount(others === 0 ? 0 : 1);
    await expect(voice.getByRole('listitem')).toHaveCount(others);

    const place = async (name: string): Promise<Box> => boxOf(voice.getByRole('button', { name, exact: true }), name);
    const same = (now: Box, before: Box, what: string) => {
      for (const edge of ['x', 'y', 'width', 'height'] as const) expect(Math.abs(now[edge] - before[edge]), `${what} ${edge}`).toBeLessThanOrEqual(0.5);
    };
    const joined = { options: await place('Voice options'), leave: await place('Leave voice') };
    const connected: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
    await helper.show({ status: 'running', generation: 1, channel, retryable: false, helper: connected });
    await expect(voice.getByRole('button', { name: 'Mute', exact: true })).toBeVisible();
    same(await place('Voice options'), joined.options, 'connected: Voice options');
    same(await place('Leave voice'), joined.leave, 'connected: Leave voice');

    const controls = ['Mute', 'Deafen', 'Voice options', 'Leave voice'] as const;
    const before = new Map<string, Box>();
    for (const name of controls) before.set(name, await place(name));
    presence.show([me.id, ...there]);
    const list = voice.getByRole('list', { name: `${String(others + 1)} in voice` });
    await expect(list.getByRole('listitem')).toHaveCount(others + 1);
    for (const name of controls) {
      const was = before.get(name);
      if (was === undefined) throw new Error(`no box for ${name}`);
      same(await place(name), was, `listed: ${name}`);
    }
    // The room is the browser's list, and offers nothing new.
    await expect(voice.getByText('Tap a person for options')).toHaveCount(0);
    await expectFits(page, `the desktop app's voice at ${size}`);
  });
}

// The state line names the channel, and "Connected" is a wider word than "In
// voice", so at some name lengths only the first of them fitted on one line
// and the controls went down a line on connecting (#2846). Which lengths
// depends on the font, so this tries them all, up to a name that fits in none.
for (const [size, options] of phoneSizes.slice(0, 3)) {
  test(`P2846 at ${size} connecting in the desktop app moves no voice control, however long the channel's name`, async ({ meet, world }) => {
    const { page } = await meet({ viewport: options.viewport });
    const helper = await fakeNativeVoice(page);
    await useDesktopLayout(page, world.appUrl, () => signIn(page, world, world.tokens.nick, 'nick'));
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    const leave = voice.getByRole('button', { name: 'Leave voice', exact: true });
    const state = voice.locator('.voice-phase');
    const connected: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
    const moved: string[] = [];
    for (let length = 1; length <= 48; length++) {
      const channel = 'a'.repeat(length);
      await helper.show({ status: 'starting', generation: 1, channel, retryable: false });
      await expect(state).toHaveText(`In voice · #${channel}`);
      const before = await boxOf(leave, 'Leave voice while joining');
      await helper.show({ status: 'running', generation: 1, channel, retryable: false, helper: connected });
      await expect(state).toHaveText(`Connected · #${channel}`);
      const after = await boxOf(leave, 'Leave voice when connected');
      for (const edge of ['x', 'y', 'width', 'height'] as const) {
        const by = after[edge] - before[edge];
        if (Math.abs(by) > 0.5) moved.push(`${String(length)} letters: ${edge} by ${String(by)} px`);
      }
    }
    expect(moved, 'the name lengths at which connecting moves Leave voice').toEqual([]);
    // The name is the way back to its channel: shortened, never gone.
    const back = voice.getByRole('button', { name: `#${'a'.repeat(48)}`, exact: true });
    expect((await boxOf(back, 'the way back')).width, 'the shortened name is still there to read and press').toBeGreaterThan(100);
    await expectUncovered(page, back, 'the way back to the channel');
    await expectFits(page, `a long channel name in the desktop app at ${size}`);
  });
}

// No line above the controls moves them, whatever it says (#2846): from the
// first frame in voice, through the connection, a lost connection and the
// person's own mute, deafen and talking, each status is measured against the
// first. Both fonts, since a line that wraps in one fits in the other.
const layoutFonts = ['Noto Sans', 'DejaVu Sans'] as const;
const smallPhones = [
  ['360×640', { viewport: { width: 360, height: 640 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }],
  ['320×568', { viewport: { width: 320, height: 568 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }],
] as const satisfies readonly (readonly [string, BrowserContextOptions])[];

for (const [size, options] of phoneSizes.slice(0, 3)) {
  test(`P2846 at ${size} no status in the desktop app moves a voice control`, async ({ meet, world }) => {
    const { page } = await meet({ viewport: options.viewport });
    const helper = await fakeNativeVoice(page);
    await useDesktopLayout(page, world.appUrl, () => signIn(page, world, world.tokens.nick, 'nick'));
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    const leave = voice.getByRole('button', { name: 'Leave voice', exact: true });
    const channel = 'voice-room';
    const ready: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
    const statuses: readonly (readonly [string, Partial<NativeVoiceHelper>])[] = [
      ['connecting', { phase: 'connecting' }],
      ['mic on · hold your talk key to talk', {}],
      ['TALKING', { transmitting: true }],
      ['muted', { muted: true }],
      ['deafened', { deafened: true }],
      ['no microphone', { capture: 'unavailable' }],
      ['listen only', { blocked: ['no_publish_grant'] }],
      ['talk key held too long: release and press again', { blocked: ['max_transmit'] }],
      ['the talk key device sent unreadable data', { ptt: 'lost', pttProblem: 'partial_record' }],
      ['reconnecting (the connection was lost) in 12 s…', { phase: 'reconnecting', reason: 'connection_lost', retryInMs: 12_000 }],
      ['reconnecting (the voice helper did not start in time) in 12 s…', { phase: 'reconnecting', reason: 'start_timeout', retryInMs: 12_000 }],
    ];
    const moved: string[] = [];
    for (const font of layoutFonts) {
      await page.evaluate((f) => { document.documentElement.style.setProperty('--font', `'${f}', sans-serif`); }, font);
      await helper.show({ status: 'starting', generation: 1, channel, retryable: false });
      await expect(voice.locator('.voice-sub')).toHaveText(`joining #${channel}…`);
      const first = await boxOf(leave, 'Leave voice while joining');
      for (const [words, over] of statuses) {
        await helper.show({ status: 'running', generation: 1, channel, retryable: false, helper: { ...ready, ...over } });
        await expect(voice.locator('.voice-sub')).toHaveText(words === 'connecting' ? `joining #${channel}…` : words);
        const now = await boxOf(leave, words);
        for (const edge of ['x', 'y', 'width', 'height'] as const) {
          if (Math.abs(now[edge] - first[edge]) > 0.5) moved.push(`${font}, ${words}: ${edge} by ${String(now[edge] - first[edge])} px`);
        }
      }
    }
    expect(moved, 'the statuses that move Leave voice').toEqual([]);
  });
}

// The same in the browser's panel, drawn by the voice-bar fixture in place of
// LiveKit: the channel's name at every length, for a channel on screen and for
// another one, and every status between the join and the settled call.
test.describe('P2846 the browser voice bar', () => {
  let script: string;
  test.beforeAll(async () => { script = await buildLayoutFixture('voice-bar-layout.tsx'); });

  for (const font of layoutFonts) for (const [size, options] of phoneSizes.slice(0, 3)) {
    test(`P2846 at ${size} no state or status moves a voice control (${font})`, async ({ meet, world }) => {
      const { page } = await meet({ viewport: options.viewport });
      await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
      await useLayoutFont(page, world.appUrl, font);
      await page.goto(world.appUrl);
      await showView(page, 'Voice');
      const { moved, seen } = await page.evaluate(async () => {
        const show = window.showVoice;
        if (show === undefined) throw new Error('no voice bar fixture');
        const section = () => document.querySelector('section[aria-label="Voice"]');
        // Where the controls start, and each of them. A state that brings or
        // takes a button (Show video, Use microphone) is only held to the first.
        const read = () => {
          const row = section()?.querySelector('.voice-controls');
          const start = row?.getBoundingClientRect();
          if (row === null || row === undefined || start === undefined || start.width === 0) throw new Error('the controls are not drawn');
          const buttons = Array.from(row.querySelectorAll('button'), (button) => {
            const r = button.getBoundingClientRect();
            return [r.left, r.top, r.width, r.height];
          });
          return { start: [start.left, start.top, start.width], buttons };
        };
        const moved: string[] = [];
        const seen = new Set<string>();
        type State = Parameters<typeof show>[0];
        const compare = async (what: string, viewed: string, states: readonly State[]) => {
          let first: ReturnType<typeof read> | undefined;
          for (const state of states) {
            show({ mode: 'ptt', channel: 'general', ...state }, viewed);
            // React counts updates in one task without an end as a loop.
            await new Promise((done) => { setTimeout(done, 0); });
            const words = section()?.querySelector('.voice-state')?.textContent ?? '';
            seen.add(words);
            const now = read();
            first ??= now;
            const was = first;
            const differ = (a: readonly number[], b: readonly number[]) => a.some((v, i) => Math.abs(v - (b[i] ?? 0)) > 0.5);
            if (differ(now.start, was.start)) moved.push(`${what}, "${words}": the controls from ${was.start.join(', ')} to ${now.start.join(', ')}`);
            else if (now.buttons.length === was.buttons.length && now.buttons.some((box, i) => differ(box, was.buttons[i] ?? []))) moved.push(`${what}, "${words}": a control among the others`);
          }
        };
        const phases = [{ phase: 'connecting' }, { phase: 'connected' }, { phase: 'reconnecting' }] as const;
        for (let length = 1; length <= 48; length++) {
          const channel = 'a'.repeat(length);
          for (const viewed of [channel, 'general']) await compare(`a name of ${String(length)}`, viewed, phases.map((phase) => ({ ...phase, channel })));
        }
        const quiet = { phase: 'connected' } as const;
        await compare('push to talk', 'general', [
          ...phases, { ...quiet, talking: true }, { ...quiet, talking: true, transmitting: true }, { ...quiet, muted: true }, { ...quiet, deafened: true },
          { ...quiet, cameraTrack: 'captured' }, { ...quiet, cameraTrack: 'published' }, { ...quiet, cameraTrack: 'published', muted: true },
        ]);
        // The grant may turn out to be listen only.
        await compare('listen only', 'general', [phases[0], ...phases.map((phase) => ({ ...phase, listenOnly: true }))]);
        const watching = phases.map((phase) => ({ ...phase, watchOnly: true }));
        await compare('watch only', 'general', [...watching, ...watching.map((state) => ({ ...state, listenOnly: true }))]);
        // Beside one's own voice elsewhere, which may turn out to be gone.
        await compare('watch only beside another voice', 'general', [
          ...watching.map((state) => ({ ...state, viewer: true, listenOnly: state.phase !== 'connecting' })), ...watching,
        ]);
        return { moved, seen: [...seen] };
      });
      // The words that wrap were really drawn, or this proves nothing of them.
      for (const words of ['Listen only. Watching beside your voice on another device.', 'Deafened (you hear no one, and you are muted).', 'Reconnecting · #general', 'Sending video']) {
        expect(seen.some((said) => said.includes(words)), words).toBe(true);
      }
      expect(moved, 'the states that move a control').toEqual([]);
      await expectFits(page, `the voice bar at ${size}`);
    });
  }

  for (const [size, options] of smallPhones) for (const font of layoutFonts) {
    test(`P3655 at ${size} the viewer's talking label fits its chip (${font})`, async ({ meet, world }) => {
      const { page } = await meet(options);
      await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
      await page.goto(world.appUrl);
      await showView(page, 'Voice');
      const chip = page.locator('.voice-roster li.me');
      await expect(chip).toHaveAttribute('data-principal', /\d+/);
      const viewer = Number(await chip.getAttribute('data-principal'));
      await page.evaluate((id) => {
        if (window.showVoice === undefined) throw new Error('no voice bar fixture');
        window.showVoice({ phase: 'connected', channel: 'general', mode: 'open', transmitting: true, speaking: new Set([id]) }, 'general');
      }, viewer);
      const label = chip.locator('.flag');
      await expect(label).toHaveText('you · talking');
      for (const scale of ['130%', '150%', '200%'] as const) {
        await setText(page, font, scale);
        await expectWords(page, label, `you · talking at ${size}, ${font}, ${scale}`, chip);
      }
    });
  }
});

// Mute for everyone (#3609): the mark, the line the muted person reads and the
// word on a chip come and go, and nothing else moves by them: no control, no
// person's chip, tile or row, and no line of another. Every state is measured
// against the same call with nobody muted, one after another.
//
// moved lists what is elsewhere than it was. The elements are matched by their
// place in the page's order, so one that appears or goes is reported too; the
// marks themselves are not among them.
const callParts = [
  'section[aria-label="Voice"]', '.voice-bar', '.voice-controls', '.voice-controls button', '.voice-state', '.voice-roster li', '.voice-roster .face', '.voice-phase-line',
  '.voice-open', '.voice-open-line', '.talk', '.call-tile', '.call-tile .call-name', '.stage', '.conversation', '.composer', '.channels li', '.channels button', '.members li', '.member-actions',
] as const;
type Places = Record<string, readonly (readonly number[])[]>;
const placesOf = (page: Page): Promise<Places> => page.evaluate((parts) => Object.fromEntries(parts.map((part) => [
  part,
  Array.from(document.querySelectorAll(part)).map((el) => { const r = el.getBoundingClientRect(); return [r.left, r.top, r.width, r.height]; }).filter(([, , w]) => w !== 0),
])), callParts);
function moved(what: string, before: Places, now: Places): readonly string[] {
  return callParts.flatMap((part) => {
    const was = before[part] ?? [];
    const is = now[part] ?? [];
    if (was.length !== is.length) return [`${what}: ${String(was.length)} of ${part} became ${String(is.length)}`];
    return is.flatMap((box, i) => box.some((v, edge) => Math.abs(v - (was[i]?.[edge] ?? 0)) > 0.5) ? [`${what}: ${part} ${String(i)} from ${(was[i] ?? []).join(', ')} to ${box.join(', ')}`] : []);
  });
}
const moderatedLine = "Muted by a moderator. Others can't hear you.";
const muteSizes = [
  ['1280×800', { viewport: { width: 1280, height: 800 } }],
  ["the desktop app's narrow 420×800", { viewport: { width: 420, height: 800 } }],
  phoneSizes[2], phoneSizes[0],
] as const;
test.describe('P3609 a mute for everyone', () => {
  let script: string;
  test.beforeAll(async () => { script = await buildLayoutFixture('server-mute-layout.tsx'); });

  for (const font of layoutFonts) for (const [size, options] of muteSizes) {
    test(`P3609 in the browser at ${size} a mark or its end moves nothing (${font})`, async ({ meet, world }) => {
      const { page } = await meet(options);
      await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
      await useLayoutFont(page, world.appUrl, font);
      await page.goto(world.appUrl);
      const show = async (scene: MuteScene) => {
        await page.evaluate(async (s) => {
          window.showMutes?.(s);
          await new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); });
        }, scene);
      };
      const wrong: string[] = [];
      const [alice, bo, long, robot] = [7, 8, 9, 10] as const;
      const taken = { listenOnly: true } as const;
      const phone = options.viewport.width < 700;
      for (const view of phone ? ['Voice', 'Channels', 'Chat'] as const : ['Chat'] as const) {
        if (phone) await showView(page, view);
        await show({});
        const quiet = await placesOf(page);
        expect(quiet[phone && view !== 'Voice' ? (view === 'Chat' ? '.voice-open' : '.channels li') : '.voice-controls button']?.length, `${view}: the parts are drawn`).toBeGreaterThan(0);
        // The call before, and after a moderator's mute or its end.
        const own = { muted: [bo, long] } as const;
        const talking: MuteScene = { state: { talking: true, transmitting: true }, sending: [alice, bo] };
        const scenes: readonly (readonly [string, MuteScene, MuteScene])[] = [
          ['Bo muted', {}, { moderated: [bo] }],
          ['the long name muted', {}, { moderated: [long] }],
          ['everybody else muted, two of them muted already', own, { ...own, moderated: [bo, long, robot] }],
          ['Alice and Bo muted as they talk', talking, { state: taken, moderated: [alice, bo] }],
          ['Alice muted, before presence says so', {}, { state: taken }],
          ['Alice muted', {}, { state: taken, moderated: [alice] }],
          ['Alice muted, and by herself before', { state: { muted: true }, muted: [alice] }, { state: { ...taken, muted: true }, moderated: [alice], muted: [alice] }],
          ['the mute lifted', { state: taken, moderated: [alice, bo, long, robot] }, {}],
        ];
        for (const [what, before, after] of scenes) {
          await show(before);
          const was = await placesOf(page);
          await show(after);
          wrong.push(...moved(`${view}, ${what}`, was, await placesOf(page)));
          const line = page.locator('.voice-tx:visible');
          if (after.moderated?.includes(alice) === true && view !== 'Channels' && await line.count() > 0) {
            await expect(line).toHaveText(moderatedLine);
            const fit = await line.evaluate((el) => ({ wide: el.scrollWidth - el.clientWidth, high: el.scrollHeight - el.clientHeight }));
            expect(Math.max(fit.wide, fit.high), `${view}, ${what}: the line is whole`).toBeLessThanOrEqual(0);
          }
        }
        await show({ state: taken, moderated: [alice, bo, long, robot] });
        if (phone && view !== 'Voice') {
          // The strip has no room for the line: it is over it for a moment,
          // whole and in the window, and takes no press from what is under it.
          const over = page.locator('.strip-said');
          await expect(over).toHaveText(moderatedLine);
          const box = await boxOf(over, 'the line over the strip');
          const strip = await boxOf(page.getByRole('region', { name: 'Voice', exact: true }), 'the strip');
          expect(box.x).toBeGreaterThanOrEqual(0);
          expect(box.x + box.width).toBeLessThanOrEqual(options.viewport.width);
          expect(box.y + box.height, 'the line covers no control of the strip').toBeLessThanOrEqual(strip.y + 0.5);
          expect(await over.evaluate((el) => {
            const at = el.getBoundingClientRect();
            el.style.pointerEvents = 'auto';
            const seen = document.elementFromPoint(at.left + at.width / 2, at.top + at.height / 2);
            el.style.pointerEvents = '';
            return el.contains(seen);
          }), 'the line is drawn over the page').toBe(true);
        }
        await expectFits(page, `${view} with everybody muted at ${size}`);
      }
      expect(wrong, 'what moved').toEqual([]);
    });
  }

  // The desktop app's own panel, from the helper's word and presence, with the
  // channel list and the member list beside it. The viewer manages the channel.
  for (const [size, options] of [...muteSizes, ["the desktop app's least 360×480", { viewport: { width: 360, height: 480 } }] as const]) {
    test(`P3609 in the desktop app at ${size} a mark or its end moves nothing, and the three lists agree`, async ({ meet, secrets, world }) => {
      const tag = `p3609-${String(Date.now())}`;
      await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: tag });
      const me = await member(world, tag, `${tag}-me`, { can_decide: false, manages: true });
      const other = await member(world, tag, `${tag}-with-a-name-that-is-rather-long`);
      secrets.push(me.token, other.token);
      const { page } = await meet({ viewport: options.viewport });
      const presence = await servePresence(page, world, me.token, tag, [me.id, other.id], { occupancy: true });
      let reads = 0;
      let muted: readonly number[] = [];
      await page.route(/\/v1\/channels\/[^/]+\/voice\/mutes(\?|$)/, (route) => {
        reads += 1;
        return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ mutes: muted.map((id) => ({ principal_id: id, name: 'somebody', muted_by: me.id, created_at: '2026-10-18T00:00:00Z' })) }) });
      });
      const helper = await fakeNativeVoice(page);
      await useDesktopLayout(page, world.appUrl, () => signIn(page, world, me.token, me.name));
      await openChannel(page, tag);
      const said = async (over: Partial<NativeVoiceHelper>) => {
        const ready: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
        await helper.show({ status: 'running', generation: 1, channel: tag, retryable: false, helper: { ...ready, ...over } });
      };
      const phone = options.viewport.width < 700;
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      const all = [me.id, other.id];
      const wrong: string[] = [];
      for (const font of layoutFonts) {
        await page.evaluate((f) => { document.documentElement.style.setProperty('--font', `'${f}', sans-serif`); }, font);
        for (const view of phone ? ['Voice', 'Channels', 'Chat'] as const : ['Chat'] as const) {
          await showView(page, view);
          const marks = page.locator('.server-muted:visible');
          const settle = async (count: 'none' | 'some') => {
            if (count === 'none') await expect(marks).toHaveCount(0);
            else if (!phone || view !== 'Chat') await expect(marks.first()).toBeVisible();
            await page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); }));
          };
          await said({});
          muted = [];
          presence.moderate(all, []);
          await settle('none');
          const quiet = await placesOf(page);
          expect(quiet[view === 'Channels' ? '.channels li' : view === 'Voice' || !phone ? '.voice-controls button' : '.conversation']?.length, `${view}: the parts are drawn`).toBeGreaterThan(0);
          muted = [other.id];
          presence.moderate(all, muted);
          await settle('some');
          wrong.push(...moved(`${font}, ${view}, the other muted`, quiet, await placesOf(page)));
          await said({ transmitting: true });
          muted = all;
          presence.moderate(all, muted);
          await said({ blocked: ['no_publish_grant'] });
          await settle('some');
          const line = voice.locator('.voice-sub:visible');
          if (await line.count() > 0) await expect(line).toHaveText(moderatedLine);
          await expect(voice.getByText('TALKING').filter({ visible: true })).toHaveCount(0);
          wrong.push(...moved(`${font}, ${view}, both muted`, quiet, await placesOf(page)));
          await expectFits(page, `the desktop app's ${view} with everybody muted at ${size}`);
          if (!phone) {
            // The call's list and the members', which the list of the muted fills.
            await expect(page.locator('.channels .server-muted')).toHaveCount(2);
            await expect(page.locator('.member-details .server-muted')).toHaveCount(2);
          }
          muted = [];
          presence.moderate(all, muted);
          await said({});
          await settle('none');
          if (await line.count() > 0) await expect(line).toHaveText('You can talk again.');
          wrong.push(...moved(`${font}, ${view}, lifted`, quiet, await placesOf(page)));
        }
      }
      expect(wrong, 'what moved').toEqual([]);
      // Read as the channel and its member list opened, and not again since.
      expect(reads).toBeLessThanOrEqual(3);
    });
  }
});

// The app's smallest window, 360 by 480 (#2846): the page scrolls there, and at
// the end of its scroll the controls had too little room above or below them
// for Voice options, so it opened as a squeezed modal over the page with the
// controls out of use. Opening it makes room above them instead.
test('P2846 at 360×480 Voice options in the desktop app leaves the voice controls in reach from the end of the page', async ({ meet, secrets, world }) => {
  const tag = `p2846-${String(Date.now())}`;
  const channel = `${tag}-voice`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-me`);
  secrets.push(me.token);
  const { page } = await meet({ viewport: { width: 360, height: 480 } });
  await servePresence(page, world, me.token, channel, [me.id]);
  const helper = await fakeNativeVoice(page);
  await useDesktopLayout(page, world.appUrl, () => signIn(page, world, me.token, me.name));
  await openChannel(page, channel);
  await showView(page, 'Voice');
  const voice = page.getByRole('region', { name: 'Voice', exact: true });
  await voice.getByRole('button', { name: /^Join voice/ }).click();
  // Muted by the screen lock: its note under the controls makes the page longer.
  const connected: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: true, deafened: false, blocked: [], ptt: 'ready' };
  await helper.show({ status: 'running', generation: 1, channel, retryable: false, helper: connected, mutedByLock: true });
  await expect(voice.getByRole('listitem')).toHaveCount(1);
  const controls = voice.locator('.voice-controls');
  const toggle = controls.getByRole('button', { name: 'Voice options', exact: true });
  await expect(toggle).toBeVisible();
  await expect(voice.getByRole('combobox', { name: 'Resolution', exact: true })).toBeVisible();
  await page.evaluate(() => { window.scrollTo(0, document.documentElement.scrollHeight); });
  await toggle.click();

  const panel = page.locator('#voice-options');
  await expect(panel).toBeVisible();
  await expect(panel).not.toHaveAttribute('role', 'dialog');
  await expect(panel).toBeInViewport({ ratio: 1 });
  const [box, row, nav] = [await boxOf(panel, 'Voice options'), await boxOf(controls, 'the controls'), await boxOf(mainNav(page), 'the navigation')];
  expect(box.y + box.height, 'the panel ends above the controls').toBeLessThanOrEqual(row.y);
  expect(row.y + row.height, 'the controls are above the navigation').toBeLessThanOrEqual(nav.y + 0.5);
  expect(box.height, 'the panel has more than 40% of the window').toBeGreaterThan(192);
  for (const name of ['Unmute', 'Deafen', 'Voice options', 'Leave voice']) {
    await expectUncovered(page, controls.getByRole('button', { name, exact: true }), name);
  }
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
  await expect(toggle).toBeFocused();
});

// The app's share quality choices in a window as narrow as a phone (#3614):
// the long Resolution option took the whole line, and its label ran down the
// side one letter to a line. Each label is on one line beside its select, or
// above it with large text, and the select stays inside the panel.
for (const [size, options] of phoneSizes.slice(0, 3)) {
  test(`P3614 at ${size} the desktop app's share quality labels are on one line and the selects fit, at 100% and 200% text`, async ({ meet, secrets, world }) => {
    const tag = `p3614-${String(Date.now())}`;
    const channel = `${tag}-voice`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${tag}-me`);
    secrets.push(me.token);
    const { page } = await meet({ viewport: options.viewport });
    await servePresence(page, world, me.token, channel, [me.id]);
    const helper = await fakeNativeVoice(page);
    await useDesktopLayout(page, world.appUrl, () => signIn(page, world, me.token, me.name));
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: /^Join voice/ }).click();
    const connected: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
    await helper.show({ status: 'running', generation: 1, channel, retryable: false, helper: connected });
    const resolution = voice.getByRole('combobox', { name: 'Resolution', exact: true });
    await expect(resolution).toHaveValue('source');
    // Closed, the select may shorten the choice; the open list has it whole.
    await expect(resolution.locator('option:checked')).toHaveText(/^Source \(up to 4K\) · about \d+ Mbps up \(estimate\)$/);

    for (const text of ['100%', '200%'] as const) {
      await page.evaluate((t) => { document.documentElement.style.fontSize = t; }, text);
      for (const name of ['Resolution', 'Frame rate'] as const) {
        const where = `${name} at ${size} and ${text} text`;
        const select = voice.getByRole('combobox', { name, exact: true });
        const label = voice.locator('.share-quality > .label', { hasText: name });
        await select.scrollIntoViewIfNeeded();
        expect((await publisherNameLayout(label)).lines, `${where}: the label is on one line`).toBe(1);
        const panel = await boxOf(voice, 'the voice panel');
        const box = await boxOf(select, where);
        const words = await boxOf(label, `${where}: the label`);
        expect(box.x, `${where}: starts inside the panel`).toBeGreaterThanOrEqual(panel.x - 0.5);
        expect(box.x + box.width, `${where}: ends inside the panel`).toBeLessThanOrEqual(panel.x + panel.width + 0.5);
        expect(box.width, `${where}: has room for its choice`).toBeGreaterThanOrEqual(80);
        const beside = words.x + words.width <= box.x + 0.5;
        const above = words.y + words.height <= box.y + 0.5;
        expect(beside || above, `${where}: the label is beside or above the select`).toBe(true);
        if (text === '100%') expect(beside, `${where}: beside it, where there is room`).toBe(true);
      }
      await expectFits(page, `the share quality at ${size} and ${text} text`);
    }
  });
}

// Serve the channel list an occupancy document, as for presence in #587, so
// we can check its layout from outside the call without LiveKit.
async function showChannelListShare(page: Page, world: World, channel: string, viewer: Member, other: Member, publisher: Member): Promise<Locator> {
  const people = [other.id, publisher.id].sort((a, b) => a - b);
  const channelId = (await ok(world, viewer.token, 'GET', '/v1/channels', listChannelsResponse)).channels.find((c) => c.name === channel)?.id;
  if (channelId === undefined) throw new Error(`${channel} is not among the viewer's channels`);
  const occupancy: VoiceOccupancyV1 = {
    schema: 'conch.voice_occupancy.v1',
    configured: true,
    available: true,
    channels: [{ channel_id: channelId, in_voice: people.length, principal_ids: people, sharing_principal_ids: [publisher.id] }],
  };
  expect(voiceOccupancyV1(occupancy), 'the faked occupancy document').toEqual([]);
  const body = JSON.stringify(occupancy);
  await page.routeWebSocket(/\/v1\/voice\/occupancy\/ws/, (ws) => {
    ws.send(body);
  });
  await page.route(/\/v1\/voice\/occupancy$/, (route) => route.fulfill({ status: 200, contentType: 'application/json', body }));
  await signIn(page, world, viewer.token, viewer.name);
  await showView(page, 'Channels');
  return page.getByRole('navigation', { name: 'Channels' }).getByRole('list', { name: `In voice in #${channel}` });
}

const channelListSizes = [phoneSizes[0], phoneSizes[2], ['1440×900', { viewport: { width: 1440, height: 900 } }]] as const;

// The channel list's LIVE pill (#2555, part 2): someone with a long name
// shares a screen in a channel's voice, and the person looking at the list is
// not in the call. The pill sits after the name on the name's line, inside the
// row and the list; the name elides before the pill is pushed out; nothing
// widens the page.
for (const [size, options] of channelListSizes) {
  test(`P2555 at ${size} the channel list shows LIVE beside a long sharer's name`, async ({ meet, secrets, world }) => {
    const tag = `p2555b-${String(Date.now())}`;
    const channel = `${tag}-voice`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const viewer = await member(world, channel, `${tag}-viewer`);
    const other = await member(world, channel, `${tag}-other`);
    const publisher = await member(world, channel, `A publisher with a really very long display name ${tag}`);
    secrets.push(viewer.token, other.token, publisher.token);
    const { page } = await meet(options);
    const list = await showChannelListShare(page, world, channel, viewer, other, publisher);
    const row = list.getByRole('button', { name: `${publisher.name}, sharing their screen` });
    await expect(row).toBeVisible();
    const badge = row.getByText('LIVE', { exact: true });
    await expectUncovered(page, badge, `${size}: the LIVE pill`);
    const pill = await boxOf(badge, `${size}: the LIVE pill`);
    const nameText = row.locator('.live-name > :first-child');
    const name = await boxOf(nameText, `${size}: the sharer's name`);
    const button = await boxOf(row, `${size}: the sharer's row`);
    const listBox = await boxOf(list, `${size}: the in-voice list`);

    expect(name.width, `${size}: the name has visible width`).toBeGreaterThan(0);
    const layout = await publisherNameLayout(nameText);
    expect(layout.lines, `${size}: the name stays on one line`).toBe(1);
    expect(layout.elided, `${size}: the long name elides rather than pushing LIVE out`).toBe(true);
    expect(pill.x, `${size}: LIVE follows the name`).toBeGreaterThanOrEqual(name.x + name.width - 0.5);
    expect(Math.abs(pill.y + pill.height / 2 - name.y - name.height / 2), `${size}: LIVE is on the name's line`).toBeLessThanOrEqual(1);
    expect(pill.x + pill.width, `${size}: LIVE is inside the row`).toBeLessThanOrEqual(button.x + button.width + 0.5);
    expect(button.x + button.width, `${size}: the row is inside the list`).toBeLessThanOrEqual(listBox.x + listBox.width + 0.5);
    const overflow = await row.evaluate((el) => el.scrollWidth - el.clientWidth);
    expect(overflow, `${size}: the row's content does not overflow it`).toBeLessThanOrEqual(0);
    // The sharer is listed first, and theirs is the only pill.
    await expect(list.getByRole('button').first()).toHaveAccessibleName(`${publisher.name}, sharing their screen`);
    await expect(list.locator('.live-badge')).toHaveCount(1);
    await expectFits(page, `${size}: the channel list with a sharer`);
  });
}

// A short sharer's name leaves room for centring to show up (#2587). Compare
// the text edges, since both buttons already fill the width of the list.
for (const [size, options] of channelListSizes) {
  test(`P2587 at ${size} voice names line up under their channel`, async ({ meet, secrets, world }) => {
    const tag = Date.now().toString(36);
    const channel = `p2587-${tag}-voice`;
    await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: channel, visibility: 'private' });
    const viewer = await member(world, channel, `${channel}-viewer`);
    const other = await member(world, channel, `Robin ${tag}`);
    const publisher = await member(world, channel, `Lee ${tag}`);
    secrets.push(viewer.token, other.token, publisher.token);
    const { page } = await meet(options);
    const list = await showChannelListShare(page, world, channel, viewer, other, publisher);

    const first = list.getByRole('button').first();
    await expect(first).toHaveAccessibleName(`${publisher.name}, sharing their screen`);
    const channelName = await boxOf(channelButton(page, channel).locator('.channel-name'), `${size}: the channel name`);
    const name = await boxOf(first.locator('.live-name > :first-child'), `${size}: the sharer's name`);
    expect(Math.abs(name.x - channelName.x - 12), `${size}: the first name is indented by about 12 px`).toBeLessThanOrEqual(3);

    // The name's text, after the avatar (#3365).
    const otherLeft = await list.getByRole('button', { name: other.name, exact: true }).locator('.voice-person-name').evaluate((el) => {
      const text = document.createRange();
      text.selectNodeContents(el);
      return text.getBoundingClientRect().left;
    });
    expect(Math.abs(otherLeft - name.x), `${size}: both names start at the same edge`).toBeLessThanOrEqual(1);
  });
}


// ---------------------------------------------------------------- issue #929

// The phone layout, at the four phone sizes: Chat, Channels and Voice, one at a
// time, under a bottom navigation. Nothing here has LiveKit, so nobody can join:
// the strip is served a presence document (as for #587) and the test asserts
// that no view, channel or panel asked for a voice session. A call carried
// through the views is in 12-screen-share and 10-voice, which have LiveKit.
for (const [size, options] of phoneSizes) {
  test(`P929 at ${size} the views fit, keep drafts and the log's place, join nothing, and survive a rotation`, async ({ meet, secrets, world }) => {
    const tag = `p929-${size.slice(0, 3)}-${String(Date.now())}`;
    const first = `${tag}-a-channel-with-a-rather-long-name`;
    const second = `${tag}-second`;
    const op = world.tokens.operator;
    await must(world, op, 'POST', '/v0/channels', { name: first });
    await must(world, op, 'POST', '/v0/channels', { name: second });
    const me = await member(world, first, `${tag}-someone-whose-display-name-is-long`);
    secrets.push(me.token);
    await must(world, op, 'PUT', `/v1/channels/${encodeURIComponent(second)}/members/${String(me.id)}`);
    const others: Member[] = [];
    for (let i = 0; i < 7; i++) others.push(await member(world, first, `${tag}-in-voice-${String(i)}`));
    for (const o of others) secrets.push(o.token);
    for (let i = 0; i < 40; i++) {
      await must(world, me.token, 'POST', `/v2/channels/${encodeURIComponent(first)}/messages`, { body: `${tag} line ${String(i + 1)} ${'and on it goes '.repeat(i % 5)}` });
    }

    const { page } = await meet(options);
    let sessions = 0;
    page.on('request', (r) => {
      if (r.method() === 'POST' && r.url().endsWith('/voice/session')) sessions++;
    });
    await servePresence(page, world, me.token, first, [me.id, ...others.map((o) => o.id)]);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, first);
    const nav = mainNav(page);
    const log = messages(page);
    const composer = page.getByLabel(`Message #${first}`);

    // Three labelled buttons, finger-sized, the current one marked.
    await expect(nav.getByRole('button')).toHaveText(['Chat', 'Channels', 'Voice']);
    for (const name of ['Chat', 'Channels', 'Voice']) {
      const box = await boxOf(nav.getByRole('button', { name, exact: true }), `${size}: ${name}`);
      expect(box.width, `${size}: ${name} is ${String(box.width)}×${String(box.height)}`).toBeGreaterThanOrEqual(44);
      expect(box.height, `${size}: ${name} is ${String(box.width)}×${String(box.height)}`).toBeGreaterThanOrEqual(44);
    }
    await expectUncovered(page, nav, `${size}: the navigation`);

    // A draft, and the log scrolled up from its end.
    await composer.fill(`${tag} half a thought`);
    await log.evaluate((el) => {
      el.scrollTop = el.scrollHeight - el.clientHeight - 300;
    });
    const placed = await log.evaluate((el) => el.scrollTop);
    expect(placed, `${size}: the log is scrolled up from its end`).toBeGreaterThan(0);

    for (const view of ['Channels', 'Voice', 'Chat'] as const) {
      await showView(page, view);
      await expectFits(page, `${size}: the ${view} view`);
      if (view === 'Voice') {
        const strip = page.getByRole('region', { name: 'Voice', exact: true });
        await expect(strip.getByRole('heading', { name: '8 in voice' })).toBeVisible();
        await expect(composer, `${size}: the composer is not drawn in the Voice view`).toBeHidden();
        await expectUncovered(page, strip.getByRole('button', { name: /^Watch only/ }), `${size}: Watch only`);
        await expectUncovered(page, nav.getByRole('button', { name: 'Chat', exact: true }), `${size}: the way back to Chat`);
      }
    }
    await expect(composer).toHaveValue(`${tag} half a thought`);
    expect(Math.abs((await log.evaluate((el) => el.scrollTop)) - placed), `${size}: the log kept its place through Channels and Voice`).toBeLessThanOrEqual(2);

    // Scrolled up by only a little (40 px, more than the 24 px that still
    // counts as the end): not snapped back to the newest message either, by
    // the log being resized behind the Voice view and back.
    await log.evaluate((el) => {
      el.scrollTop = el.scrollHeight - el.clientHeight - 40;
    });
    const near = await log.evaluate((el) => el.scrollTop);
    for (const view of ['Voice', 'Channels', 'Chat'] as const) await showView(page, view);
    await expect(composer).toHaveValue(`${tag} half a thought`);
    expect(Math.abs((await log.evaluate((el) => el.scrollTop)) - near), `${size}: the log kept a place 40 px from its end`).toBeLessThanOrEqual(2);

    // Another channel, chosen in Channels: Chat is back, with the other
    // channel's own (empty) box; this one's draft is there on return.
    await showView(page, 'Channels');
    await expect(channelButton(page, first)).toHaveAttribute('aria-current', 'true');
    await channelButton(page, second).click();
    await expect(mainNav(page).getByRole('button', { name: 'Chat', exact: true })).toHaveAttribute('aria-current', 'page');
    await expect(page.getByRole('heading', { name: second })).toBeFocused();
    await expect(page.getByLabel(`Message #${second}`)).toHaveValue('');
    await page.getByLabel(`Message #${second}`).fill(`${tag} for the second`);
    await openChannel(page, first);
    await expect(composer).toHaveValue(`${tag} half a thought`);

    // Settings from the Voice view, and back: the view and the focus.
    await showView(page, 'Voice');
    const settings = page.getByRole('button', { name: 'Settings' });
    await settings.click();
    await expect(page.getByRole('dialog', { name: 'Settings' })).toBeVisible();
    await expectFits(page, `${size}: Settings over the Voice view`);
    await page.keyboard.press('Escape');
    await expect(settings).toBeFocused();
    await expect(nav.getByRole('button', { name: 'Voice', exact: true })).toHaveAttribute('aria-current', 'page');
    await showView(page, 'Chat');

    // The on-screen keyboard shortens the window. This is a resize, which is
    // not a keyboard: it checks the layout gives the composer and the
    // navigation the room that is left, not what a real keyboard does.
    const full = options.viewport;
    await composer.focus();
    await page.setViewportSize({ width: full.width, height: Math.round(full.height * 0.55) });
    await expectUncovered(page, composer, `${size}: the composer with a short window`);
    await expectUncovered(page, page.getByRole('button', { name: 'Send' }), `${size}: Send with a short window`);
    await expectFits(page, `${size}: a short window`);
    await page.setViewportSize(full);
    await expect(composer).toHaveValue(`${tag} half a thought`);

    // Turned on its side the window is wider than a phone: the tablet layout,
    // with no navigation; turned back, the phone layout and the same page.
    await page.setViewportSize({ width: full.height, height: full.width });
    // (Landscape is 700 px or wider for all but the 320 px phone, whose 640 px
    // is still a phone's width.)
    if (full.height >= 700) await expect(nav).toHaveCount(0);
    else await expect(nav).toBeVisible();
    await expectFits(page, `${size}: on its side`);
    await expectUncovered(page, composer, `${size}: the composer on its side`);
    await page.setViewportSize(full);
    await expect(nav).toBeVisible();
    await expect(composer).toHaveValue(`${tag} half a thought`);
    await expectFits(page, `${size}: turned back`);

    expect(sessions, `${size}: nothing asked for a voice session`).toBe(0);
  });
}

// ---------------------------------------------------------------- issue #1813

// In a short desktop window the page scrolls as a document (issue #536). It
// used to leave an empty band under the composer: the members list made the
// middle row taller than the conversation. Now the conversation sets the row,
// so at every height, with or without voice on the server, with a notice bar
// above the page and under the desktop app's strip (issue #1980), the composer
// sits on the voice dock, and with the page
// scrolled to its end the composer is whole. Over 560 px the page fills the
// window unless the dock leaves the conversation too little, when it scrolls the
// same way (issue #1815), so 561, 600 and 640 are here too. Joined and watching
// a share, which hold the dock up, are in 12-screen-share, which has LiveKit,
// under the desktop app's strip as well.
//
// Each state has one page per pixel ratio, resized through the heights: every
// page is one more live session on the one credential, which may hold 16
// (MaxLiveSessionsPerCredential), and the test's pages all live until it ends.
// Past the budget the page still draws, but its members panel says "Could not
// start a session", which is not the page these cases mean to measure.
const shortWindows: readonly (readonly [string, { readonly width: number; readonly height: number }, number])[] = [
  ...[400, 470, 560, 561, 600, 640].map((height) => [`1215×${String(height)}`, { width: 1215, height }, 1] as const),
  ['720×450 at 200%', { width: 720, height: 450 }, 2],
];

// With voice set up on the server the dock is taller: the strip's roster, its
// buttons and its status (about 130 px against 58 px without). In the desktop
// app the client is under the app's strip, which takes its own height from the
// page (issue #1980).
const dockStates = ['no voice', 'voice set up, nobody joined', 'a notice bar above the page', "voice set up, under the desktop app's strip"] as const;

test('P1813 in a short window the composer stays on the voice dock, whole, as the person scrolls', async ({ meet, secrets, world }) => {
  const tag = `p1813-${String(Date.now())}`;
  const channel = `${tag}-c`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-me`);
  secrets.push(me.token);
  const others: Member[] = [];
  // A members list longer than any of these windows.
  for (let i = 0; i < 30; i++) others.push(await member(world, channel, `${tag}-roster-${String(i)}`));
  for (const o of others) secrets.push(o.token);
  for (let i = 0; i < 60; i++) {
    await must(world, me.token, 'POST', `/v2/channels/${encodeURIComponent(channel)}/messages`, { body: `${tag} message ${String(i)} ${'words '.repeat(i % 7 === 0 ? 40 : 3)}` });
  }

  for (const state of dockStates) {
    // The state's page at each pixel ratio, opened at the first window of it.
    const pages = new Map<number, Page>();
    for (const [size, viewport, deviceScaleFactor] of shortWindows) {
      let page = pages.get(deviceScaleFactor);
      if (page === undefined) {
        ({ page } = await meet({ viewport, deviceScaleFactor }));
        pages.set(deviceScaleFactor, page);
        if (state === 'voice set up, nobody joined' || state === "voice set up, under the desktop app's strip") await servePresence(page, world, me.token, channel, others.slice(0, 2).map((o) => o.id));
        await signIn(page, world, me.token, me.name);
        await openChannel(page, channel);
        await expect(messages(page).getByText(`${tag} message 59`)).toBeVisible();
        if (state === "voice set up, under the desktop app's strip") await drawDesktopStrip(page);
        if (state === 'a notice bar above the page') {
          // What the update notice does (UpdateNotice.tsx): a bar above the
          // page, its height in --notice-h on the root.
          await page.evaluate(() => {
            const bar = document.createElement('div');
            bar.textContent = 'A new version is ready';
            bar.style.height = '44px';
            document.body.prepend(bar);
            document.documentElement.style.setProperty('--notice-h', '44px');
          });
        }
      } else {
        await page.setViewportSize(viewport);
        await page.evaluate(() => {
          window.scrollTo(0, 0);
        });
      }
      // What is measured is the signed-in lobby with its members list, not a
      // page that ran out of sessions.
      await expect(statusLine(page)).toContainText('Connected');
      await expect(page.getByText('Could not start a session'), `${size}, ${state}: the members panel started a session`).toHaveCount(0);
      const composer = page.locator('.composer');
      const dock = page.locator('.dock');
      const screen = page.viewportSize();
      if (screen === null) throw new Error('no window size');

      // The composer's bottom edge is on the dock's top edge; and, with the
      // page scrolled to its end, the composer and the dock are whole inside
      // the window.
      const settled = async (step: string): Promise<void> => {
        const where = `${size}, ${state}, ${step}`;
        await expect(async () => {
          const c = await boxOf(composer, `${where}: the composer`);
          const d = await boxOf(dock, `${where}: the dock`);
          expect(Math.abs(c.y + c.height - d.y), `${where}: the composer is ${String(d.y - c.y - c.height)} px above the dock`).toBeLessThanOrEqual(1);
        }).toPass({ timeout: 2000 });
        await page.evaluate(() => {
          window.scrollTo(0, document.documentElement.scrollHeight);
        });
        const c = await boxOf(composer, `${where}: the composer at the end of the page`);
        const d = await boxOf(dock, `${where}: the dock at the end of the page`);
        expect(c.y, `${where}: the composer's top at the end of the page`).toBeGreaterThanOrEqual(-0.5);
        expect(c.y + c.height, `${where}: the composer's bottom at the end of the page`).toBeLessThanOrEqual(d.y + 1);
        expect(d.y + d.height, `${where}: the dock's bottom at the end of the page`).toBeLessThanOrEqual(screen.height + 0.5);
        await page.evaluate(() => {
          window.scrollTo(0, 0);
        });
      };
      const wheel = async (x: number, y: number, dy: number, step: string): Promise<void> => {
        await page.mouse.move(x, y);
        await page.mouse.wheel(0, dy);
        await settled(step);
      };

      await settled('at the start');
      const box = await boxOf(messages(page), `${size}: the log`);
      const mid = { x: box.x + box.width / 2, y: Math.min(box.y + box.height / 2, screen.height - 10) };
      await wheel(mid.x, mid.y, -3000, 'wheel up past the top of the messages');
      await wheel(mid.x, mid.y, 6000, 'wheel down to the end');
      await wheel(mid.x, mid.y, 3000, 'wheel past the end of the messages');
      await wheel(20, screen.height - 20, 2000, 'wheel in the bottom corner');
      await wheel(screen.width - 20, screen.height / 2, 2000, 'wheel over the members column');
      await page.keyboard.press('End');
      await settled('the End key');
    }
  }
});

// ---------------------------------------------------------------- issue #1815

// Over 560 px the page grows past the window only for what a tall dock
// squeezes: the composer and the stage's 300 px (issue #1815). Anything else
// tall in the centre column keeps scrolling inside itself, as in the
// full-height layout. Run detail with a long task and a many-line outcome, at
// 1440×900 and in a window just over 560 px: the page does not scroll, the
// dock is whole in the window, and the run detail ends on the dock and
// scrolls inside itself to its last line.
test('P1815 a long Run detail scrolls inside its column, and the dock stays in the window', async ({ meet, world }) => {
  const tag = `p1815-${String(Date.now())}`;
  const session = await openSession(world, world.tokens.worker, `${tag}-client`);
  // The longest task the schema allows (one line), and an outcome of many lines.
  const task = `${tag} ${'a long task for the layout '.repeat(18)}`.slice(0, 512);
  const outcome = Array.from({ length: 120 }, (_, i) => String(i)).join('\n').slice(0, 512);
  const started = await ok(world, world.tokens.worker, 'POST', `/v1/sessions/${String(session.id)}/runs`, runV1, { channel: 'general', task });
  await must(world, world.tokens.worker, 'POST', `/v1/runs/${String(started.id)}/state`, { state: 'running', outcome });
  try {
    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await openChannel(page, 'general');
    const panel = page.getByRole('region', { name: 'Members list' });
    await panel.getByRole('button', { name: 'Show sessions for worker-test' }).click();
    await panel.getByRole('button', { name: new RegExp(`^Run #${String(started.id)} · `) }).click();
    const detail = page.getByRole('article', { name: 'Run detail' });
    await expect(detail.getByRole('heading', { name: `Run #${String(started.id)}` })).toBeVisible();
    const outcomeText = detail.locator('dd.ag-prose');
    await expect(outcomeText).toBeVisible();
    const dock = page.locator('.dock');

    for (const viewport of [{ width: 1440, height: 900 }, { width: 1215, height: 600 }]) {
      await page.setViewportSize(viewport);
      const where = `${String(viewport.width)}×${String(viewport.height)}, a long Run detail`;
      await expect(async () => {
        const scroll = await page.evaluate(() => ({ page: document.documentElement.scrollHeight, window: window.innerHeight }));
        expect(scroll.page, `${where}: the page is ${String(scroll.page)} px tall in a ${String(scroll.window)} px window`).toBeLessThanOrEqual(scroll.window + 1);
        const d = await boxOf(dock, `${where}: the dock`);
        expect(d.y, `${where}: the dock's top`).toBeGreaterThanOrEqual(0);
        expect(d.y + d.height, `${where}: the dock's bottom`).toBeLessThanOrEqual(viewport.height + 0.5);
        const r = await boxOf(detail, `${where}: the run detail`);
        expect(r.y + r.height, `${where}: the run detail's bottom`).toBeLessThanOrEqual(d.y + 1);
      }).toPass({ timeout: 5000 });
      // It scrolls inside itself, to its last line, above the dock.
      const inside = await detail.evaluate((el) => {
        el.scrollTop = el.scrollHeight;
        return { scrolled: el.scrollTop, overflow: el.scrollHeight - el.clientHeight };
      });
      expect(inside.overflow, `${where}: the run detail is taller than its box`).toBeGreaterThan(0);
      expect(inside.scrolled, `${where}: the run detail scrolls`).toBeGreaterThan(0);
      const last = await boxOf(outcomeText, `${where}: the outcome`);
      const d = await boxOf(dock, `${where}: the dock`);
      expect(last.y + last.height, `${where}: the outcome's end, scrolled to`).toBeLessThanOrEqual(d.y + 1);
    }
  } finally {
    await call(world, world.tokens.worker, 'DELETE', `/v1/sessions/${String(session.id)}`);
  }
});

// ---------------------------------------------------------------- issue #1980

// A maximized window on a Windows laptop's screen: the taskbar (48 px) and the
// window's title bar (32 px) come off the screen's height. Not in voice and
// not watching, with voice set up on the server, a members list and a log
// longer than the window: the page does not scroll and the voice dock is whole
// in the window. In the desktop app the client sits under the app's strip
// (ProfileBar's header.desktop-bar), in #root beside the lobby: the lobby
// takes what the strip leaves of the window. It used to be a whole window
// tall under the strip, so the dock was the strip's height under the window's
// edge and the page scrolled; the browser cases passed throughout.
const windowsScreens = [
  [1280, 800],
  [1366, 768],
  [1280, 720],
] as const;
const windowsChrome = 48 + 32;
const clientPlaces = ['in a browser', "under the desktop app's strip"] as const;

test('P1980 on a Windows laptop screen, not in voice, the dock is in the window and the page does not scroll', async ({ meet, secrets, world }) => {
  const tag = `p1980-${String(Date.now())}`;
  const channel = `${tag}-c`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${tag}-me`);
  secrets.push(me.token);
  const others: Member[] = [];
  for (let i = 0; i < 30; i++) others.push(await member(world, channel, `${tag}-roster-${String(i)}`));
  for (const o of others) secrets.push(o.token);
  for (let i = 0; i < 40; i++) {
    await must(world, me.token, 'POST', `/v2/channels/${encodeURIComponent(channel)}/messages`, { body: `${tag} message ${String(i)} ${'words '.repeat(i % 7 === 0 ? 40 : 3)}` });
  }

  // One page per place, resized through the screens (one live session each on
  // the credential; see P1813).
  for (const place of clientPlaces) {
    const { page } = await meet({ viewport: { width: windowsScreens[0][0], height: windowsScreens[0][1] - windowsChrome } });
    await servePresence(page, world, me.token, channel, []);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await expect(messages(page).getByText(`${tag} message 39`)).toBeVisible();
    const dock = page.locator('.dock');
    await expect(dock.getByRole('button', { name: 'Join voice' })).toBeVisible();
    if (place === "under the desktop app's strip") await drawDesktopStrip(page);
    for (const [width, height] of windowsScreens) {
      const viewport = { width, height: height - windowsChrome };
      await page.setViewportSize(viewport);
      const where = `a maximized window (${String(viewport.width)}×${String(viewport.height)}) on a ${String(width)}×${String(height)} screen, ${place}`;
      await expect(statusLine(page)).toContainText('Connected');
      await expect(page.getByText('Could not start a session'), `${where}: the members panel started a session`).toHaveCount(0);
      // Nothing overflows here, so the page does not scroll and the lobby
      // fills the window: the dock is on the window's bottom edge, not
      // floating above a blank band.
      await expect(async () => {
        const scroll = await page.evaluate(() => ({ page: document.documentElement.scrollHeight, window: window.innerHeight }));
        expect(scroll.page, `${where}: the page is ${String(scroll.page)} px tall in a ${String(scroll.window)} px window`).toBeLessThanOrEqual(scroll.window + 1);
        const d = await boxOf(dock, `${where}: the dock`);
        expect(d.y, `${where}: the dock's top`).toBeGreaterThanOrEqual(0);
        expect(Math.abs(d.y + d.height - viewport.height), `${where}: the dock's bottom is at ${String(d.y + d.height)}, the window's at ${String(viewport.height)}`).toBeLessThanOrEqual(1);
      }).toPass({ timeout: 5000 });
      // The composer still sits on the dock.
      const c = await boxOf(page.locator('.composer'), `${where}: the composer`);
      const d = await boxOf(dock, `${where}: the dock`);
      expect(Math.abs(c.y + c.height - d.y), `${where}: the composer is ${String(d.y - c.y - c.height)} px above the dock`).toBeLessThanOrEqual(1);
    }
  }
});

// The desktop app draws its strip over the sign-in card too, while it checks a
// kept credential ("Checking your sign-in…") and over the form after. The
// strip's layout is the lobby's alone (issue #1980): the card keeps the width
// it has in a browser, so it does not start narrow, fitted to its one line,
// and jump wider when the form replaces it. The check is held until the card
// has been measured, then answered as an expired credential, which brings the
// form back in the same page under the same strip.
test('P1980 under the desktop app\'s strip the "Checking your sign-in" card is as wide as the form', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 1280, height: 720 } });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  let answer: () => void = () => undefined;
  const answered = new Promise<void>((resolve) => {
    answer = resolve;
  });
  await page.route(/\/v1\/whoami$/, async (route) => {
    await answered;
    await route.fulfill({ status: 401, contentType: 'application/json', body: '{"error":"unauthorized"}' });
  });
  await page.reload();
  const card = page.locator('#root > main.signin');
  await expect(card.getByRole('status')).toHaveText('Checking your sign-in…');
  await drawDesktopStrip(page);
  const checking = await boxOf(card, 'the "Checking your sign-in" card');
  answer();
  await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
  await expect(page.locator('#root > .desktop-bar'), 'the strip is still drawn over the form').toHaveCount(1);
  const form = await boxOf(card, 'the sign-in form');
  expect(Math.abs(checking.width - form.width), `the checking card is ${String(checking.width)} px wide, the form ${String(form.width)} px`).toBeLessThanOrEqual(1);
});

// The password refusal belongs with the form, with room between it and the
// invite-only line, at all three sizes from the sign-in UI audit (#2714).
for (const [size, options] of [
  ['1440×900 browser', { viewport: { width: 1440, height: 900 } }],
  phoneSizes[2],
  ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }],
] as const) {
  test(`P2714 a password refusal is spaced from the invite-only line at ${size}`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    const inviteOnly = page.getByText('You need an invite link or an account to join.');
    await expect(inviteOnly).toBeVisible();
    if (size === '1215×900 desktop layout') await drawDesktopStrip(page);
    const signInForm = page.getByRole('region', { name: 'Sign in' });
    const nameLabel = signInForm.getByText('Name', { exact: true });
    const operator = page.getByText('Operator or script?');
    const operatorOffset = async () => (await boxOf(operator, 'the operator disclosure')).y - (await boxOf(inviteOnly, 'the invite-only line')).y;
    const initialOperatorOffset = await operatorOffset();

    await signInWithPassword(page, `nobody-p2714-${String(options.viewport.width)}`, 'not the password of anyone at all');
    const error = signInForm.getByRole('alert');
    await expect(error).toHaveText('The name or password is not right.');

    const invitation = await boxOf(inviteOnly, 'the invite-only line');
    const refusal = await boxOf(error, 'the password refusal');
    const name = await boxOf(nameLabel, 'the name label');
    expect(refusal.y - (invitation.y + invitation.height), 'gap above the password refusal').toBeGreaterThanOrEqual(8);
    expect(name.y - (refusal.y + refusal.height), 'gap below the password refusal').toBeGreaterThanOrEqual(8);
    expect(Math.abs(await operatorOffset() - initialOperatorOffset), 'disclosure movement after the refusal').toBeLessThanOrEqual(1);

    await operator.click();
    await expect(error).toHaveCount(0);
    expect(Math.abs(await operatorOffset() - initialOperatorOffset), 'disclosure movement after opening it').toBeLessThanOrEqual(1);
  });
}

// A tall solid PNG, drawn in the page: an image attachment as the image-heavy
// chats of issue #2133 have them.
async function tallImage(page: Page): Promise<Uint8Array<ArrayBuffer>> {
  const image = await page.evaluate(async () => {
    const canvas = document.createElement('canvas');
    canvas.width = 320;
    canvas.height = 560;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('no canvas for the fixture image');
    context.fillStyle = '#168953';
    context.fillRect(0, 0, canvas.width, canvas.height);
    const png = await new Promise<Blob | null>((resolve) => {
      canvas.toBlob(resolve, 'image/png');
    });
    if (png === null) throw new Error('no fixture image');
    return Array.from(new Uint8Array(await png.arrayBuffer()));
  });
  return new Uint8Array(image);
}

// Issue #2725: the desktop app's server rail sits at the window's left edge,
// beside everything else: the strip, the lobby and its voice dock lay out in
// what it leaves, collapsed or with names shown, and nothing covers anything.
// The composer's controls (Attach, the text, formatting, Add emoji, Send) are
// each fully in the box and the window at 1215×900 and 1024×768.
test('P2725 at the desktop-app size the server rail sits beside the client, clear of the strip and the voice dock', async ({ meet, secrets, world }) => {
  const tag = `p2725-${String(Date.now())}`;
  const channel = `${tag}-c`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const addSecret = (secret: string) => { secrets.push(secret); };
  const created = await member(world, channel, `${tag}-me`);
  addSecret(created.token);
  // A password account, as the app's (and the capture's) sign-in is.
  const enrolled = await enrollPassword(world, created, addSecret);
  const { page } = await meet({ viewport: { width: 1215, height: 900 } });
  await servePresence(page, world, enrolled.token, channel, []);
  // The lobby may open another channel at sign-in. Watch the selected
  // channel's message sockets so even a drop that recovers is visible.
  const channelSockets: WebSocket[] = [];
  page.on('websocket', (socket) => {
    const url = new URL(socket.url());
    if (url.pathname === '/v2/ws' && url.searchParams.get('channel') === channel) channelSockets.push(socket);
  });
  const me = await signInDesktop(page, world, enrolled, addSecret);
  await openChannel(page, channel);
  // Wait for the real channel socket so the layout is checked with a usable
  // composer. A capture document that blocks loopback sockets fails here.
  const field = page.getByLabel(`Message #${channel}`);
  await expect(field, 'the desktop layout connects to the channel').toBeEnabled();
  const dock = page.locator('.dock');
  const join = dock.getByRole('button', { name: 'Join voice' });
  await expect(join).toBeVisible();
  await drawDesktopStrip(page, { origin: world.origin, account: me.name });
  const host = new URL(world.origin).host;
  await drawDesktopRail(page, [
    { label: host, account: me.name, active: true, signIn: 'kept' },
    { label: 'home.example.org', account: null, active: false, signIn: 'signed-out' },
  ]);
  const rail = page.getByRole('navigation', { name: 'Servers' });
  const active = rail.getByRole('button', { name: `${host} — ${me.name}` });
  await expect(active).toHaveAttribute('aria-current', 'page');
  await expect(rail.getByRole('button', { name: 'home.example.org — not signed in' })).toBeVisible();

  // The composer's own controls: each fully in view, inside the box and
  // uncovered, with room left for the text (the rail must not squeeze it).
  const box = page.locator('.composer-box');
  const controls = [
    ['Attach', box.getByRole('button', { name: 'Attach', exact: true })],
    ['the message field', field],
    ['Add emoji', box.getByRole('button', { name: 'Add emoji' })],
    ['Send', box.getByRole('button', { name: 'Send', exact: true })],
  ] as const;
  const formatting = [box.getByRole('button', { name: 'Formatting', exact: true }), box.getByRole('toolbar', { name: 'Formatting' })] as const;

  // Each preference at each size. Below 1200px the rail keeps the choice but
  // is drawn collapsed, with no toggle (ServerRail's roomyWidth), so the
  // client keeps the width its own layout fits: the 1024×768 cases follow a
  // 1215×900 one that set the preference.
  const cases = [
    [1215, 900, 'collapsed'],
    [1215, 900, 'expanded'],
    [1024, 768, 'expanded'],
    [1215, 900, 'collapsed'],
    [1024, 768, 'collapsed'],
  ] as const;
  for (const [width, height, state] of cases) {
    await page.setViewportSize({ width, height });
    const roomy = width >= 1200;
    // The rail updates on a media query change. Wait for that render before
    // reading the class, which otherwise can still reflect the narrow window.
    await expect(rail.locator('.desktop-rail-toggle'), `the toggle at ${String(width)}px`).toHaveCount(roomy ? 1 : 0);
    if (roomy) {
      const expanded = await rail.evaluate((el) => el.classList.contains('expanded'));
      if (expanded !== (state === 'expanded')) await rail.getByRole('button', { name: state === 'expanded' ? 'Show server names' : 'Hide server names' }).click();
    }
    await expect(rail).toHaveClass(state === 'expanded' && roomy ? /\bexpanded\b/ : /^desktop-rail$/);
    const where = `the rail with the ${state} preference at ${String(width)}×${String(height)}`;
    await expect(async () => {
      const r = await boxOf(rail, `${where}: the rail`);
      expect(r.x, `${where}: the rail's left edge`).toBe(0);
      expect(r.height, `${where}: the rail is the window's height`).toBeGreaterThanOrEqual(height - 1);
      for (const [name, element] of [['the strip', page.locator('#root > .desktop-bar')], ['the lobby', page.locator('#root > .lobby')], ['the voice dock', dock], ['the composer', page.locator('.composer')]] as const) {
        const b = await boxOf(element, `${where}: ${name}`);
        expect(b.x, `${where}: ${name} starts at ${String(b.x)}, the rail ends at ${String(r.x + r.width)}`).toBeGreaterThanOrEqual(r.x + r.width - 0.5);
        expect(b.x + b.width, `${where}: ${name} ends inside the window`).toBeLessThanOrEqual(width + 0.5);
      }
      // The dock is still on the window's bottom edge.
      const d = await boxOf(dock, `${where}: the dock`);
      expect(Math.abs(d.y + d.height - height), `${where}: the dock's bottom is at ${String(d.y + d.height)}`).toBeLessThanOrEqual(1);
    }).toPass({ timeout: 5000 });
    await expectFits(page, where);
    await expectUncovered(page, join, `${where}: Join voice`);
    await expectUncovered(page, page.getByRole('region', { name: 'Voice', exact: true }), `${where}: the voice strip`);
    await expectUncovered(page, active, `${where}: the active entry`);
    await expectUncovered(page, rail.getByRole('button', { name: 'Manage servers' }), `${where}: Manage servers`);

    // Exactly one way to the formatting controls is on screen: the toolbar
    // beside the text, or its toggle.
    const shownFormatting = [];
    for (const f of formatting) if (await f.isVisible()) shownFormatting.push(f);
    expect(shownFormatting, `${where}: the formatting toolbar or its toggle is shown`).toHaveLength(1);
    const b = await boxOf(box, `${where}: the composer box`);
    for (const [name, control] of [...controls, ['the formatting controls', shownFormatting[0] ?? formatting[0]]] as const) {
      await expect(control, `${where}: ${name} is fully in view`).toBeInViewport({ ratio: 1 });
      const c = await boxOf(control, `${where}: ${name}`);
      expect(c.x, `${where}: ${name} starts inside the composer box`).toBeGreaterThanOrEqual(b.x - 0.5);
      expect(c.x + c.width, `${where}: ${name} ends at ${String(c.x + c.width)}, the box at ${String(b.x + b.width)}`).toBeLessThanOrEqual(b.x + b.width + 0.5);
      await expectUncovered(page, control, `${where}: ${name}`);
    }
    const fieldBox = await boxOf(field, `${where}: the message field`);
    expect(fieldBox.width, `${where}: the message field is ${String(fieldBox.width)} px wide`).toBeGreaterThanOrEqual(120);
  }

  // Collapsed, a hovered entry shows its account beside it (UX-01).
  await rail.getByRole('button', { name: 'home.example.org — not signed in' }).hover();
  const card = rail.locator('.desktop-rail-card');
  await expect(card).toContainText('not signed in');
  const c = await boxOf(card, 'the card');
  const r = await boxOf(rail, 'the rail');
  expect(c.x, 'the card is beside the rail').toBeGreaterThanOrEqual(r.x + r.width);
  await expect(card).toBeInViewport({ ratio: 1 });
  await expect(statusLine(page).locator('.user-conn'), 'the desktop layout finishes connected').toHaveText('Connected');
  await expect(field, 'the composer is still usable').toBeEnabled();
  expect(channelSockets.length, 'the selected channel opened a message socket').toBeGreaterThan(0);
  expect(channelSockets.some((socket) => socket.isClosed()), 'the selected channel kept its message socket open').toBe(false);
});

// The composer is one slim bar at every width (issue #3364, UI review CMP-4):
// [attach] [To: chip] [text] [Aa] [emoji] [send] in one row, with the
// formatting toolbar behind Aa instead of a second row, at the wide size and
// on a phone.
test('P3364 the composer is one slim bar, with formatting behind Aa and the To chip inside it', async ({ meet, secrets, world }) => {
  const channel = `bar-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-member`);
  secrets.push(me.token);
  for (const [width, options] of [[1440, { viewport: { width: 1440, height: 900 } }], [390, phoneSizes[2][1]]] as const) {
  const { page } = await meet(options);
  await servePresence(page, world, me.token, channel, []);
  await signIn(page, world, me.token, me.name);
  await openChannel(page, channel);

  const composer = page.locator('.composer');
  const box = page.locator('.composer-box');
  const field = page.getByLabel(`Message #${channel}`);
  await expect(field).toBeEnabled();
  const toggle = box.getByRole('button', { name: 'Formatting', exact: true });
  const toolbar = box.getByRole('toolbar', { name: 'Formatting' });
  const chip = box.locator('.audience-chip');
  const send = box.getByRole('button', { name: 'Send', exact: true });

  {
    const where = `${String(width)} px wide`;
    // The bar is one row: at most 64 px with an empty draft.
    await expect(async () => {
      const c = await boxOf(composer, `${where}: the composer`);
      expect(c.height, `${where}: the composer is ${String(c.height)} px tall`).toBeLessThanOrEqual(64);
    }).toPass({ timeout: 5000 });
    // No toolbar at rest; Aa opens it above the bar, and Esc closes it and
    // gives the focus back to the text.
    await expect(toolbar, `${where}: the toolbar is closed until Aa`).toBeHidden();
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await toggle.click();
    await expect(toolbar, `${where}: Aa opens the toolbar`).toBeVisible();
    const t = await boxOf(toolbar, `${where}: the toolbar`);
    const b = await boxOf(box, `${where}: the bar`);
    expect(t.y + t.height, `${where}: the toolbar opens above the bar`).toBeLessThanOrEqual(b.y + 0.5);
    await toolbar.getByRole('button', { name: 'Bold' }).focus();
    await page.keyboard.press('Escape');
    await expect(toolbar).toBeHidden();
    await expect(field, `${where}: Esc gives the focus back to the text`).toBeFocused();
    await toggle.click();
    await expect(toolbar).toBeVisible();
    await toggle.click();
    await expect(toolbar, `${where}: a second click closes it`).toBeHidden();
    // The To: chip and Send are in the text's row, inside the bar.
    const f = await boxOf(field, `${where}: the text`);
    for (const [name, control] of [['the To: chip', chip], ['Send', send]] as const) {
      const c = await boxOf(control, `${where}: ${name}`);
      expect(Math.abs((c.y + c.height / 2) - (f.y + f.height / 2)), `${where}: ${name} is in the text's row`).toBeLessThanOrEqual(8);
      expect(c.x, `${where}: ${name} starts inside the bar`).toBeGreaterThanOrEqual(b.x - 0.5);
      expect(c.x + c.width, `${where}: ${name} ends inside the bar`).toBeLessThanOrEqual(b.x + b.width + 0.5);
      await expectUncovered(page, control, `${where}: ${name}`);
    }
    await expect(chip.getByRole('combobox', { name: 'To:' })).toBeVisible();
    expect(f.width, `${where}: the text is ${String(f.width)} px wide`).toBeGreaterThanOrEqual(width < 700 ? 60 : 200);
    await expectFits(page, where);
    if (width < 700) {
      for (const [name, control] of [['Attach', box.getByRole('button', { name: 'Attach', exact: true })], ['Aa', toggle], ['Add emoji', box.getByRole('button', { name: 'Add emoji' })], ['Send', send]] as const) {
        const c = await boxOf(control, `${where}: ${name}`);
        expect(c.width, `${where}: ${name} is ${String(c.width)} px wide`).toBeGreaterThanOrEqual(44 - 0.5);
        expect(c.height, `${where}: ${name} is ${String(c.height)} px tall`).toBeGreaterThanOrEqual(44 - 0.5);
      }
    }
  }
  }
});

test('P2133 scrolling an image-heavy desktop chat keeps the composer in place', async ({ meet, secrets, world }) => {
  const channel = `composer-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-member`);
  secrets.push(me.token);
  const { page } = await meet({ viewport: { width: 1215, height: 900 } });
  const bytes = await tallImage(page);
  for (let i = 0; i < 6; i++) {
    await attach(world, me.token, channel, `Attachment ${String(i)}`, [{ filename: `sample-${String(i)}.png`, mediaType: 'image/png', bytes }]);
  }
  await servePresence(page, world, me.token, channel, []);
  await signIn(page, world, me.token, me.name);
  await openChannel(page, channel);
  await drawDesktopStrip(page);

  const log = messages(page);
  const composer = page.locator('.composer');
  const dock = page.locator('.dock');
  await expect(log.getByRole('button', { name: 'Enlarge sample-5.png' })).toBeVisible();

  // 440: with the slim composer (#3364) and the one-row not-in-voice strip (#3366) the page stops shrinking at 473 px.
  for (const height of [900, 440]) {
    await page.setViewportSize({ width: 1215, height });
    await log.evaluate((element) => {
      window.scrollTo(0, 0);
      element.scrollTop = element.scrollHeight;
    });
    // Jump to latest takes a row under the log while it shows (issue #2684):
    // measure the end once it has gone.
    await expect(page.getByRole('button', { name: /^Jump to latest/ })).toBeHidden();
    await log.evaluate((element) => { element.scrollTop = element.scrollHeight; });
    const maximum = await log.evaluate((element) => element.scrollHeight - element.clientHeight);
    expect(maximum).toBeGreaterThan(0);
    if (height === 440) {
      expect(await page.evaluate(() => document.documentElement.scrollHeight)).toBeGreaterThan(height);
    }
    const before = await boxOf(composer, 'the composer before scrolling');
    const transcript = await boxOf(log, 'the transcript');
    await page.mouse.move(transcript.x + 40, transcript.y + 30);
    await page.mouse.wheel(0, -200);
    await expect.poll(() => log.evaluate((element) => element.scrollTop)).toBeLessThan(maximum - 20);
    await page.mouse.wheel(0, 2000);
    await expect.poll(() => log.evaluate((element) => element.scrollTop)).toBeGreaterThanOrEqual(maximum - 1);

    // Scroll past the end, allowing Chromium to apply a chained scroll if
    // there is one. The short window has extra document space to scroll into.
    await page.mouse.wheel(0, 2000);
    await page.evaluate(() => new Promise<void>((resolve) => {
      requestAnimationFrame(() => {
        requestAnimationFrame(() => { resolve(); });
      });
    }));
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    const after = await boxOf(composer, 'the composer after scrolling');
    expect(after.y).toBeCloseTo(before.y, 0);
    expect(after.y + after.height).toBeCloseTo((await boxOf(dock, 'the voice dock')).y, 0);

    if (height === 440) {
      const header = await boxOf(page.locator('.topbar'), 'the top bar');
      await page.mouse.move(header.x + 20, header.y + header.height / 2);
      await page.mouse.wheel(0, 2000);
      await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
      await expect(page.getByRole('textbox', { name: `Message #${channel}` })).toBeInViewport();
    }
  }
});

for (const [size, options] of [
  ['1440×900 browser', { viewport: { width: 1440, height: 900 } }],
  ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }],
  phoneSizes[2],
] as const) {
  test(`P2684 Jump to latest fits without covering either composer at ${size}`, async ({ meet, secrets, world }) => {
    const channel = `p2684-${String(options.viewport.width)}-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const reader = await member(world, channel, `${channel}-reader`);
    const author = await member(world, channel, `${channel}-author`);
    secrets.push(reader.token, author.token);
    const body = (i: number) => `Checklist update ${String(i)}\nThe browser, desktop and phone views are ready for another review.`;
    for (let i = 1; i <= 30; i++) await post(world, author.token, channel, body(i));

    const { page } = await meet(options);
    await signIn(page, world, reader.token, reader.name);
    await openChannel(page, channel);
    if (options.viewport.width === 1215) await drawDesktopStrip(page);

    const log = messages(page);
    const newest = log.getByRole('listitem').filter({ hasText: 'Checklist update 30' });
    const jump = page.getByRole('button', { name: /^Jump to latest \([1-9]\d* newer messages?\)$/ });
    await expect(newest).toBeInViewport();
    await expect(jump).toBeHidden();
    const composer = page.locator('.composer');
    const before = await boxOf(composer, 'the composer before scrolling');
    const scrollBack = () => log.evaluate((element) => {
      element.scrollTop = (element.scrollHeight - element.clientHeight) / 2;
    });
    await scrollBack();
    await expect(newest).not.toBeInViewport();
    await expect(jump).toBeInViewport({ ratio: 1 });

    const button = await boxOf(jump, 'Jump to latest');
    const feed = await boxOf(page.locator('.log-wrap'), 'the feed');
    const after = await boxOf(composer, 'the composer while scrolled back');
    expect(button.x).toBeGreaterThanOrEqual(feed.x);
    expect(button.x + button.width).toBeLessThanOrEqual(feed.x + feed.width);
    expect(button.y).toBeGreaterThanOrEqual(feed.y);
    expect(button.y + button.height).toBeLessThanOrEqual(feed.y + feed.height);
    expect(button.y + button.height).toBeLessThanOrEqual(after.y);
    expect(after.y).toBeCloseTo(before.y, 0);

    await jump.click();
    await expect(newest).toBeInViewport();
    await expect(jump).toBeHidden();
    await scrollBack();
    await expect(jump).toBeVisible();
    await log.evaluate((element) => { element.scrollTop = element.scrollHeight; });
    await expect(jump).toBeHidden();

    const root = log.getByRole('listitem').filter({ hasText: 'Checklist update 15' });
    await root.getByRole('button', { name: /^More actions for / }).click();
    await root.getByRole('menuitem', { name: 'Reply', exact: true }).click();
    if (options.viewport.width < 700) {
      // A phone opens the thread as its own view over the feed (issue #2685):
      // the feed's cue goes with the feed, and the reply box is the view's.
      const view = page.getByRole('region', { name: /^Thread around / });
      await expect(view.getByText('Loading thread…')).toBeHidden();
      await expect(log).toBeHidden();
      await expect(jump).toBeHidden();
      const reply = view.getByRole('textbox', { name: /^Reply to / });
      await reply.fill('A reply in the thread view');
      await view.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await expect(reply).toBeInViewport({ ratio: 1 });
      await expect(view.getByRole('button', { name: 'Send reply' })).toBeInViewport({ ratio: 1 });
      return;
    }
    const thread = log.getByRole('region', { name: /^Thread around / });
    await expect(thread.getByText('Loading thread…')).toBeHidden();
    const replyBox = thread.getByRole('textbox', { name: /^Reply to / });
    const sendReply = thread.getByRole('button', { name: 'Send reply' });
    await replyBox.fill('An inline reply');
    await expect(sendReply).toBeEnabled();
    await expect(jump).toBeInViewport({ ratio: 1 });
    // Put the reply form at the bottom of the log after the cue takes its space.
    await sendReply.evaluate((button) => {
      const viewport = button.closest('.log');
      const form = button.closest('.reply-box');
      if (viewport === null || form === null) throw new Error('Missing reply form or message viewport');
      viewport.scrollTop += form.getBoundingClientRect().bottom - viewport.getBoundingClientRect().bottom + 4;
    });
    await expect(newest).not.toBeInViewport();
    const threadCue = await boxOf(jump, 'Jump to latest with an open thread');
    for (const control of [replyBox, sendReply]) {
      await expect(control).toBeInViewport({ ratio: 1 });
      const rect = await boxOf(control, 'the inline reply control');
      expect(rect.y + rect.height).toBeLessThanOrEqual(threadCue.y);
      await control.click({ trial: true });
    }
  });
}

async function openFeedWithHistory(
  page: Page, world: World, secrets: string[], channel: string,
) {
  await makeChannel(world, channel);
  const reader = await member(world, channel, `${channel}-reader`);
  const author = await member(world, channel, `${channel}-author`);
  secrets.push(reader.token, author.token);
  for (let i = 1; i <= 40; i++) {
    await post(world, author.token, channel, `History note ${String(i)}\nSecond line\nThird line`);
  }
  await signIn(page, world, reader.token, reader.name);
  await openChannel(page, channel);
  const log = messages(page);
  await expect(log.getByText(/History note 40/)).toBeInViewport();
  await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
  return { log, reader, author };
}

function endGap(log: Locator) {
  return log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
}

const longTopic = 'Bring your questions, plans and progress to the weekly check-in. Share what changed, ask for help and leave a note for anyone who could not make it. Keep decisions and next steps here so everyone can find them before our next meeting. See you around!';

const topicSize = (topic: Locator) => topic.evaluate((el) => ({
  height: el.clientHeight, full: el.scrollHeight, line: parseFloat(getComputedStyle(el).lineHeight),
}));

for (const [width, height] of [[320, 568], [360, 640], [390, 844]] as const) {
  test(`P3906 a long topic leaves room for chat at ${String(width)}×${String(height)}`, { tag: width === 320 ? '@cross' : [] }, async ({ meet, secrets, world }) => {
    const name = `weekly-check-in-${String(width)}`;
    const { channel } = await ok(world, world.tokens.operator, 'POST', '/v1/channels', createChannelResponseV1, { name, visibility: 'private' });
    const reader = await member(world, name, `reader-${String(width)}`);
    secrets.push(reader.token);
    const setTopic = (topic: string) => ok(world, world.tokens.operator, 'PUT', `/v1/channels/${String(channel.id)}/topic`, setChannelTopicResponseV1, { topic });
    for (let i = 1; i <= 30; i++) await post(world, reader.token, name, `Check-in note ${String(i)}\nProgress and next steps`);

    const { page } = await meet({ viewport: { width, height }, hasTouch: true });
    await signIn(page, world, reader.token, reader.name);
    await openChannel(page, name);
    const header = page.locator('.conversation-body > .conv-head');
    const heading = header.getByRole('heading', { name, exact: true });
    const topic = header.locator('.channel-topic');
    const search = header.getByRole('button', { name: 'Search', exact: true });
    const show = header.getByRole('button', { name: 'Show topic' });
    const hide = header.getByRole('button', { name: 'Hide topic' });
    const composer = page.getByRole('form', { name: 'Message composer' });
    const tabs = mainNav(page);
    const log = messages(page);
    const newest = log.getByText(/Check-in note 30/);
    const atEnd = async (state: string) => {
      await expect.poll(() => endGap(log), { message: state }).toBeLessThanOrEqual(1);
      await expect(newest).toBeInViewport();
    };
    const nameSize = () => heading.evaluate((el) => {
      const { width, height } = el.getBoundingClientRect();
      return { width, height, lines: Math.round(height / parseFloat(getComputedStyle(el).lineHeight)) };
    });
    await expect(heading).toBeVisible();
    await expect(topic).toHaveCount(0);
    const nameWithoutTopic = await nameSize();
    if (width === 390) expect(nameWithoutTopic.lines).toBe(1);

    await setTopic('Weekly plans');
    await expect(topic).toHaveText('Weekly plans');
    await expect(show).toHaveCount(0);
    expect(await nameSize(), 'name with a short topic').toEqual(nameWithoutTopic);
    const topicWidth = (await boxOf(topic, 'the short topic')).width;
    await atEnd('the short topic');
    const searchHeight = (await boxOf(search, 'Search with a short topic')).height;
    const composerTop = (await boxOf(composer, 'the composer')).y;
    const tabsTop = (await boxOf(tabs, 'the view tabs')).y;

    const clear = async (state: string) => {
      await expectComposerClear(composer, header, tabs, state);
      await expect(composer).toBeInViewport({ ratio: 1 });
      await expect(tabs).toBeInViewport({ ratio: 1 });
      expect((await boxOf(composer, 'the composer')).y).toBeCloseTo(composerTop, 0);
      expect((await boxOf(tabs, 'the view tabs')).y).toBeCloseTo(tabsTop, 0);
      expect((await boxOf(search, 'Search')).height).toBe(searchHeight);
      await expectFits(page, state);
    };
    const oneAccessibleTopic = async (text: string) => {
      expect((await header.ariaSnapshot()).split(text)).toHaveLength(2);
    };
    const clearToggle = async (toggle: Locator) => {
      const box = await boxOf(toggle, 'the topic chevron');
      expect(box.width).toBeGreaterThanOrEqual(44);
      expect(box.height).toBeGreaterThanOrEqual(44);
      const firstRow = await log.evaluate((el) => {
        const view = el.getBoundingClientRect();
        const row = Array.from(el.querySelectorAll('li[data-message-id]'), (item) => item.getBoundingClientRect())
          .find((item) => item.bottom > view.top && item.top < view.bottom);
        if (row === undefined) throw new Error('No visible message');
        const y = Math.max(row.top, view.top);
        return { x: row.x, y, width: row.width, height: Math.min(row.bottom, view.bottom) - y };
      });
      for (const [label, other] of [
        ['the name', await boxOf(heading, 'the name')],
        ['Search', await boxOf(search, 'Search')],
        ['the first visible message', firstRow],
      ] as const) {
        const width = Math.min(box.x + box.width, other.x + other.width) - Math.max(box.x, other.x);
        const height = Math.min(box.y + box.height, other.y + other.height) - Math.max(box.y, other.y);
        expect(Math.min(width, height), `overlap with ${label}`).toBeLessThanOrEqual(0.5);
      }
      return box;
    };

    for (const [kind, text] of [['words', longTopic], ['one word', 'W'.repeat(250)]] as const) {
      expect(text).toHaveLength(250);
      await setTopic(text);
      await expect(topic).toHaveText(text);
      const closed = await topicSize(topic);
      expect(closed.height, 'two lines of topic').toBeLessThanOrEqual(Math.ceil(2 * closed.line));
      expect(closed.full).toBeGreaterThan(closed.height);
      await expect(show).toHaveAttribute('aria-expanded', 'false');
      expect((await boxOf(show, 'Show topic')).height).toBeGreaterThanOrEqual(44);
      expect(await nameSize(), 'name with a long closed topic').toEqual(nameWithoutTopic);
      const topicBox = await boxOf(topic, 'the long topic');
      expect(topicBox.width).toBe(topicWidth);
      const headerBox = await boxOf(header, 'the chat header');
      const headerPadding = await header.evaluate((el) => {
        const style = getComputedStyle(el);
        return parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) +
          parseFloat(style.borderTopWidth) + parseFloat(style.borderBottomWidth);
      });
      expect(headerBox.height).toBeLessThanOrEqual(nameWithoutTopic.height + topicBox.height + headerPadding + 0.5);
      await oneAccessibleTopic(text);
      await clear(`${kind}, closed`);
      await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await atEnd(`${kind}, at the end before toggling`);
      await clearToggle(show);

      await show.press('Space');
      await expect(hide).toBeFocused();
      await expect(hide).toHaveAttribute('aria-expanded', 'true');
      await oneAccessibleTopic(text);
      const open = await topicSize(topic);
      expect(open.height).toBeGreaterThan(closed.height);
      expect(open.height).toBeLessThanOrEqual(Math.ceil(height / 3));
      expect(await nameSize(), 'name with a long open topic').toEqual(nameWithoutTopic);
      const openToggle = await clearToggle(hide);
      if (open.full > open.height) {
        await expect(topic).toHaveCSS('overflow-y', 'auto');
        expect(await topic.evaluate((el) => { el.scrollTop = el.scrollHeight; return el.scrollTop; })).toBeGreaterThan(0);
        expect(await boxOf(hide, 'Hide topic after scrolling')).toEqual(openToggle);
        await topic.evaluate((el) => { el.scrollTop = 0; });
      }
      await clear(`${kind}, open`);
      await atEnd(`${kind}, still at the end after expanding`);
      await hide.press('Enter');
      await expect(show).toBeFocused();
      await atEnd(`${kind}, still at the end after collapsing`);

      const earlier = log.locator('li[data-message-id]').filter({ hasText: 'Check-in note 15' });
      await earlier.evaluate((row) => {
        const view = row.closest('.log');
        if (view === null) throw new Error('Missing log');
        view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 8;
      });
      const jump = page.getByRole('button', { name: /^Jump to latest/ });
      await expect(jump).toBeVisible();
      const offset = async () => (await boxOf(earlier, 'the message being read')).y - (await boxOf(log, 'the log')).y;
      const before = await offset();
      await show.click();
      await expect(earlier).toBeInViewport();
      await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThanOrEqual(1);
      await hide.click();
      await expect(earlier).toBeInViewport();
      await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThanOrEqual(1);
      await jump.click();
      await atEnd(`${kind}, after jumping to latest`);
    }

    if (width === 390) {
      const rtlTopic = 'الخطط والأسئلة للاجتماع الأسبوعي. '.repeat(6).trim();
      await setTopic(rtlTopic);
      await expect(topic).toHaveText(rtlTopic);
      await expect(topic).toHaveCSS('direction', 'rtl');
      const chevron = await clearToggle(show);
      const paragraph = await boxOf(topic, 'the right-to-left topic');
      expect(chevron.x).toBeGreaterThanOrEqual(paragraph.x + paragraph.width - 0.5);
      await show.click();
      await oneAccessibleTopic(rtlTopic);
      await clearToggle(hide);

      await setTopic('W'.repeat(250));
      await expect(topic).toHaveText('W'.repeat(250));
      await setText(page, 'DejaVu Sans', '200%');
      await expect(show).toBeVisible();
      const large = await topicSize(topic);
      expect(large.height).toBeLessThanOrEqual(Math.ceil(large.line));
      await show.click();
      await expect(hide).toBeVisible();
      expect((await topicSize(topic)).height).toBeGreaterThan(large.height);
      await page.setViewportSize({ width: 320, height: 568 });
      await expect.poll(async () => (await topicSize(topic)).height).toBe(1);
      await expect(hide).toBeHidden();
      await oneAccessibleTopic('W'.repeat(250));

      await setText(page, 'DejaVu Sans', '100%');
      await page.setViewportSize({ width: 1000, height: 800 });
      await expect(hide).toBeHidden();
      const wide = await topicSize(topic);
      expect(wide.full).toBe(wide.height);
      await oneAccessibleTopic('W'.repeat(250));
    }
  });
}

for (const [size, viewport] of [
  ['desktop', { width: 1440, height: 900 }],
  ['phone', { width: 390, height: 844 }],
] as const) {
  test(`P3516 sending from earlier in the feed follows the sent message on ${size}`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const channel = `p3516-send-${Date.now().toString(36)}`;
    const { page } = await meet({ viewport, hasTouch: size === 'phone' });
    const { log } = await openFeedWithHistory(page, world, secrets, channel);

    await log.evaluate((el) => { el.scrollTop = el.scrollHeight - el.clientHeight - 1400; });
    const jump = page.getByRole('button', { name: /^Jump to latest/ });
    await expect(jump).toBeVisible();
    const composer = page.getByRole('textbox', { name: `Message #${channel}` });
    const body = 'Sent from earlier in the feed';
    await composer.fill(body);
    if (size === 'phone') await page.getByRole('button', { name: 'Send', exact: true }).click();
    else await composer.press('Enter');

    const sent = log.locator(':scope > .messages > li[data-message-id]').filter({ hasText: body });
    await expect(sent).toBeAttached();
    await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
    await expect(sent).toBeInViewport();
    await expect(jump).toBeHidden();
  });
}

test('P3516 a taller window keeps the newest message in view and reads the next arrival', { tag: '@cross' }, async ({ meet, secrets, world }) => {
  const channel = `p3516-size-${Date.now().toString(36)}`;
  const { page } = await meet({ viewport: { width: 1280, height: 720 } });
  const { log, reader, author } = await openFeedWithHistory(page, world, secrets, channel);
  const banner = page.getByRole('region', { name: 'Get the desktop app' });
  await expect(banner).toBeHidden();

  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(banner).toBeVisible();
  await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
  const jump = page.getByRole('button', { name: /^Jump to latest/ });
  await expect(jump).toBeHidden();

  const arrival = await post(world, author.token, channel, 'A live message after resizing');
  await expect(log.getByText(arrival.body, { exact: true })).toBeInViewport();
  await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
  await expect(jump).toBeHidden();
  await expect.poll(async () => {
    const state = (await readState(world, reader.token)).find((mark) => mark.channel_id === arrival.channel_id);
    return state === undefined ? undefined : [state.last_read_id, state.unread];
  }).toEqual([arrival.id, 0]);
});

// The cue takes its own space below the log. A press in the feed keeps it
// while the log reaches the bottom under the press, so the pressed control
// does not move and the click lands (#2743's 28-replies failure).
test('P2684 a press in the feed keeps Jump to latest until it ends, and the click lands', async ({ meet, secrets, world }) => {
  const channel = `p2684-press-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const reader = await member(world, channel, `${channel}-reader`);
  const author = await member(world, channel, `${channel}-author`);
  secrets.push(reader.token, author.token);
  for (let i = 1; i <= 20; i++) await post(world, author.token, channel, `Earlier note ${String(i)}`);
  const root = await post(world, author.token, channel, 'Thread for the press');
  await reply(world, author.token, channel, root.id, 'A reply in it');
  const tall = await post(world, author.token, channel, Array.from({ length: 14 }, (_, i) => `Last note line ${String(i + 1)}`).join('\n'));

  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await signIn(page, world, reader.token, reader.name);
  await openChannel(page, channel);
  const log = messages(page);
  const jump = page.getByRole('button', { name: /^Jump to latest \(1 newer message\)$/ });
  const last = log.locator(`:scope > .messages > [data-message-id="${String(tall.id)}"]`);
  const moreLast = last.getByRole('button', { name: /^More actions for / });
  await expect(last).toBeInViewport();
  await expect.poll(() => log.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(28);
  // The newest message starts in view and ends just past the bottom.
  // Bottom is within 24 px of the end (nearBottom): 28 px out shows the cue,
  // and 5 px of scrolling, less than half the More button, takes it away.
  // The cue's own space shortens the log, so place again once it shows.
  const frames = () => page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); }));
  const nearEnd = async () => {
    const place = () => log.evaluate((el) => { el.scrollTop = el.scrollHeight - el.clientHeight - 28; });
    await place();
    await expect(jump).toBeVisible();
    await place();
    await frames();
  };
  const toEnd = async () => {
    await log.evaluate((el) => { el.scrollTop = el.scrollHeight - el.clientHeight - 23; });
    await frames();
  };
  await nearEnd();
  await expect(jump).toBeVisible();

  // A real press on More, held while the log reaches the bottom. The mouse
  // goes straight there: hovering the row would scroll it into view.
  const before = await boxOf(moreLast, 'More before the press');
  await page.mouse.move(before.x + before.width / 2, before.y + before.height / 2);
  await expect(jump).toBeVisible();
  await page.mouse.down();
  await toEnd();
  await expect(jump, 'the cue stays while the press is down').toBeVisible();
  const held = await boxOf(moreLast, 'More during the press');
  expect(Math.abs(held.y - before.y), 'More stays under the press').toBeLessThan(before.height / 2);
  await page.mouse.up();
  await expect(last.getByRole('menuitem', { name: 'Reply', exact: true }), 'the click opened the menu').toBeVisible();
  await expect(jump, 'the cue goes once the press is over').toBeHidden();
  await page.keyboard.press('Escape');

  // The press is the pointer that started it, and leaving the page ends it.
  const press = (type: string, pointerId: number, at: 'more' | 'window' | 'reply') => page.evaluate(({ type, pointerId, at, id, root }) => {
    const target = at === 'window' ? document.body
      : at === 'more' ? document.querySelector(`.log > .messages > [data-message-id="${String(id)}"] .more-actions`)
        : document.querySelector(`.log > .messages > [data-message-id="${String(root)}"] .thread-view textarea`);
    if (target === null) throw new Error(`no ${at} to press`);
    target.dispatchEvent(new PointerEvent(type, { pointerId, bubbles: true, composed: true }));
  }, { type, pointerId, at, id: tall.id, root: root.id });
  for (const [label, end] of [
    ['window blur', async () => { await page.evaluate(() => { window.dispatchEvent(new Event('blur')); }); }],
    ['the same pointer up', () => press('pointerup', 7, 'window')],
  ] as const) {
    await nearEnd();
    await expect(jump).toBeVisible();
    await press('pointerdown', 7, 'more');
    await press('pointerdown', 8, 'window');
    await press('pointerup', 8, 'window');
    await toEnd();
    await expect(jump, `another pointer's release keeps the cue (${label})`).toBeVisible();
    await end();
    await expect(jump, `${label} ends the press`).toBeHidden();
  }

  // Two presses in the feed: the cue stays until the last is released.
  await nearEnd();
  await expect(jump).toBeVisible();
  await press('pointerdown', 10, 'more');
  await press('pointerdown', 11, 'more');
  await toEnd();
  await press('pointerup', 10, 'window');
  await frames();
  await expect(jump, 'one of two presses released keeps the cue').toBeVisible();
  await press('pointerup', 11, 'window');
  await expect(jump, 'releasing the last press lets the cue go').toBeHidden();

  // A press on an inline thread's controls counts as a press in the feed.
  const rootRow = log.locator(`:scope > .messages > [data-message-id="${String(root.id)}"]`);
  await rootRow.getByRole('button', { name: '1 reply', exact: true }).click();
  await expect(log.getByRole('region', { name: /^Thread around / }).getByText('A reply in it')).toBeVisible();
  await nearEnd();
  await expect(jump).toBeVisible();
  await press('pointerdown', 9, 'reply');
  await toEnd();
  await expect(jump, 'a press in the inline thread keeps the cue').toBeVisible();
  await press('pointerup', 9, 'window');
  await expect(jump).toBeHidden();
});

// The unread notice floats over the top of the log; on a small phone the log
// is short enough for it to reach the cue below. The cue waits until the
// notice is dismissed, so both take a tap.
test('P2684 Jump to latest and the unread notice share a short feed on a small phone', async ({ meet, secrets, world }) => {
  const channel = `p2684-notice-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const reader = await member(world, channel, `${channel}-reader`);
  const author = await member(world, channel, `${channel}-author`);
  secrets.push(reader.token, author.token);
  // More than one page unread, so the first unread is not held.
  for (let i = 1; i <= 130; i++) await post(world, author.token, channel, `Notice check ${String(i)}`);

  const { page } = await meet(phoneSizes[0][1]);
  // Older pages fail, so Jump to first unread ends in the notice.
  await page.route(/\/channels\/[^/]+\/messages\?.*before=/, (route) => route.abort());
  await signIn(page, world, reader.token, reader.name);
  await openChannel(page, channel);
  await page.getByRole('button', { name: 'Jump to first unread' }).click();
  const notice = page.locator('.unread-problem');
  await expect(notice).toBeVisible();

  // Watching a share on this phone leaves the log about 140 px (see
  // 35-phone-voice-strip.spec.ts); give the feed that height here, through
  // the CSSOM (the page's style-src allows it), without a LiveKit share.
  const log = messages(page);
  await log.evaluate((element) => {
    const wrap = element.closest<HTMLElement>('.log-wrap');
    if (wrap === null) throw new Error('no log wrapper');
    wrap.style.flex = 'none';
    wrap.style.height = '200px';
  });
  await expect.poll(() => log.evaluate((element) => element.clientHeight)).toBeLessThanOrEqual(200);
  const jump = page.getByRole('button', { name: /^Jump to latest/ });
  await log.evaluate((element) => {
    element.scrollTop = (element.scrollHeight - element.clientHeight) / 2;
  });
  await expect.poll(() => log.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight)).toBeGreaterThan(100);
  // While the notice is up the cue is not drawn, so the two never meet.
  await expect(notice).toBeVisible();
  await expect(jump).toBeHidden();
  const onTop = async (control: Locator, selector: string) => {
    const rect = await boxOf(control, selector);
    return page.evaluate(({ x, y, at }) => document.elementFromPoint(x, y)?.closest(at) !== null,
      { x: rect.x + rect.width / 2, y: rect.y + rect.height / 2, at: selector });
  };
  const dismiss = page.getByRole('button', { name: 'Dismiss unread notice' });
  expect(await onTop(dismiss, '.unread-problem button'), 'Dismiss unread notice is covered').toBe(true);
  await dismiss.click();
  await expect(notice).toBeHidden();
  // Dismissed, the cue comes back for the newer messages below.
  await expect(jump).toBeInViewport({ ratio: 1 });
  await expect(jump).toHaveText(/^Jump to latest \([1-9]\d* newer messages?\)$/);
  expect(await onTop(jump, '.jump'), 'Jump to latest is covered').toBe(true);
  await jump.click();
  await expect(jump).toBeHidden();
  await expect(log.getByRole('listitem').filter({ hasText: 'Notice check 130' })).toBeInViewport();
});

// Issue #2133 at a normal desktop size. A row without menu actions is not
// positioned: a send still pending (as one is while its images upload), or a
// message its author removed (a tombstone has no menu, and stays). Its
// visually hidden text took .log-wrap as its containing block and sat at its
// unscrolled place, outside the transcript's clip: .centre grew thousands of
// pixels of empty overflow, a second scrollbar, and a wheel over the composer
// slid it away from the dock. .log is now that containing block.
for (const trigger of ['a pending send', 'a removed message'] as const) {
  test(`P2133 ${trigger} in an image-heavy chat adds no scroll to the conversation column`, async ({ meet, secrets, world }) => {
    const channel = `unpositioned-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-member`);
    const other = await member(world, channel, `${channel}-other`);
    secrets.push(me.token, other.token);
    const { page } = await meet({ viewport: { width: 1215, height: 900 } });
    const bytes = await tallImage(page);
    for (let i = 0; i < 6; i++) {
      await attach(world, other.token, channel, `Attachment ${String(i)}`, [{ filename: `sample-${String(i)}.png`, mediaType: 'image/png', bytes }]);
    }
    if (trigger === 'a removed message') {
      // The newest row: a message its author removed.
      const posted = await post(world, me.token, channel, 'soon removed');
      expect((await call(world, me.token, 'DELETE', `/v2/channels/${channel}/messages/${String(posted.id)}/own`)).status).toBe(204);
    }
    await servePresence(page, world, me.token, channel, []);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await drawDesktopStrip(page);
    const log = messages(page);
    await expect(log.getByRole('button', { name: 'Enlarge sample-5.png' })).toBeVisible();

    if (trigger === 'a pending send') {
      // Hold the send, so its row stays pending.
      await page.route('**/v2/channels/*/messages*', (route) => (route.request().method() === 'POST' ? new Promise<void>(() => undefined) : route.fallback()));
      await page.getByRole('textbox', { name: `Message #${channel}` }).fill('still sending');
      await page.keyboard.press('Enter');
      await expect(log.locator('.message.pending')).toHaveCount(1);
    } else {
      await expect(log.locator('.message:not(.has-actions)')).toHaveCount(1);
    }
    await log.evaluate((element) => { element.scrollTop = element.scrollHeight; });
    // The transcript itself overflows, so the check below is not vacuous.
    expect(await log.evaluate((element) => element.scrollHeight - element.clientHeight)).toBeGreaterThan(0);

    const centre = page.locator('.centre');
    const overflow = () => centre.evaluate((element) => element.scrollHeight - element.clientHeight);
    expect(await overflow(), 'the conversation column has no scroll of its own').toBeLessThanOrEqual(1);

    const composer = page.locator('.composer');
    const before = await boxOf(composer, 'the composer before the wheel');
    await page.mouse.move(before.x + before.width / 2, before.y + 8);
    await page.mouse.wheel(0, 3000);
    await page.evaluate(() => new Promise<void>((resolve) => {
      requestAnimationFrame(() => {
        requestAnimationFrame(() => { resolve(); });
      });
    }));
    expect(await centre.evaluate((element) => element.scrollTop)).toBe(0);
    const after = await boxOf(composer, 'the composer after the wheel');
    expect(after.y).toBeCloseTo(before.y, 0);
    expect(after.y + after.height).toBeCloseTo((await boxOf(page.locator('.dock'), 'the voice dock')).y, 0);
  });
}

// Issue #2168: the directory is inside the Channels scroller. A private
// channel's visually hidden label used to escape its clip at the row's
// unscrolled position and lengthen the document.
test('P2168 a private channel at the end of a long list adds no stray scroll', async ({ meet, secrets, world }) => {
  const tag = `p2168-${Date.now().toString(36)}`;
  const channel = `zz-${tag}-private`;
  const operator = world.tokens.operator;
  for (let i = 0; i < 32; i++) {
    await must(world, operator, 'POST', '/v1/channels', { name: `${tag}-${String(i)}`, visibility: 'public' });
  }
  await must(world, operator, 'POST', '/v1/channels', { name: channel, visibility: 'private' });
  const me = await member(world, channel, `${tag}-member`);
  secrets.push(me.token);

  const viewports = [
    ['1215×900', { viewport: { width: 1215, height: 900 } }],
    phoneSizes[2],
  ] as const;
  for (const [size, options] of viewports) {
    const { page } = await meet(options);
    await signIn(page, world, me.token, me.name);
    await showView(page, 'Channels');
    await page.getByRole('button', { name: 'Browse channels' }).click();

    const column = page.locator('.channels');
    const directory = page.getByRole('region', { name: 'Channel directory' });
    const last = directory.locator('.directory-row').last();
    await expect(last.getByRole('button', { name: channel, exact: true })).toBeVisible();
    await expect(last.locator('.private-mark .vh')).toHaveText('Private');
    const { scrolled, trailingSpace } = await column.evaluate((element) => {
      element.scrollTop = element.scrollHeight;
      const end = element.lastElementChild;
      if (end === null) throw new Error('the channel column is empty');
      const padding = Number.parseFloat(getComputedStyle(element).paddingBottom);
      return {
        scrolled: element.scrollTop,
        trailingSpace: element.getBoundingClientRect().bottom - end.getBoundingClientRect().bottom - padding,
      };
    });
    expect(scrolled, `${size}: the channel column scrolls`).toBeGreaterThan(0);
    expect.soft(trailingSpace, `${size}: the column ends at its content`).toBeLessThanOrEqual(1);
    const overflow = await page.evaluate(() => document.documentElement.scrollHeight - window.innerHeight);
    expect.soft(overflow, `${size}: the document has no scroll of its own`).toBeLessThanOrEqual(1);
    await expect.soft(last, `${size}: the private row is still in view at the end of the column`).toBeInViewport({ ratio: 1 });
  }
});

// Issue #3363 (UI review CMP-1): the chrome controls rest as text with no
// border, show a fill on hover and a 2px ring on keyboard focus; the form
// buttons keep their border.
test('P3363 header, channel-list and member-row buttons are quiet at rest', async ({ meet, secrets, world }) => {
  const tag = `p3363-${Date.now().toString(36)}`;
  const channel = `${tag}-room`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: channel, visibility: 'private' });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 4, landing_channels: [channel] });
  secrets.push(code);
  const meName = `${tag}-me`;
  const otherName = `${tag}-other`;
  const me = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: meName, password: accountPassword });
  const other = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: otherName, password: accountPassword });
  secrets.push(me.token, other.token);

  for (const [size, options] of [['1440×900', { viewport: { width: 1440, height: 900 } }], ['1215×900', { viewport: { width: 1215, height: 900 } }]] as const) {
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    await signInWithPassword(page, meName);
    await expect(statusLine(page)).toContainText('Connected');
    await openChannel(page, channel);
    const borderOf = (locator: Locator) => locator.evaluate((element) => Number.parseFloat(getComputedStyle(element).borderTopWidth) * (getComputedStyle(element).borderTopStyle === 'none' ? 0 : 1));
    const topbar = page.locator('.topbar-actions');
    const quiet = [
      topbar.getByRole('button', { name: 'Notifications' }),
      topbar.getByRole('button', { name: 'Members' }),
      // Settings moved from the header to the user panel (#3368); it stays quiet there.
      page.locator('.user-panel').getByRole('button', { name: 'Settings' }),
      page.getByRole('button', { name: 'Browse channels' }),
      page.getByRole('button', { name: 'New channel' }),
      page.locator('.ag-person').filter({ hasText: otherName }).getByRole('button', { name: /^Message/ }),
    ];
    for (const button of quiet) {
      await expect(button, `${size}: the button is shown`).toBeVisible();
      expect.soft(await borderOf(button), `${size}: ${await button.innerText()} has no border at rest`).toBe(0);
    }
    const first = quiet[0];
    if (first === undefined) throw new Error('no quiet buttons');
    await first.hover();
    expect.soft(await first.evaluate((element) => getComputedStyle(element).backgroundColor), `${size}: a hovered button is filled`).not.toBe('rgba(0, 0, 0, 0)');
    await page.mouse.move(0, 0);
    await first.focus();
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Tab');
    await expect(first).toBeFocused();
    expect.soft(await first.evaluate((element) => Number.parseFloat(getComputedStyle(element).outlineWidth)), `${size}: keyboard focus shows a 2px ring`).toBeGreaterThanOrEqual(2);
    // A form's button keeps its border.
    await page.getByRole('button', { name: 'New channel' }).click();
    const form = page.getByRole('form', { name: 'New channel' });
    expect.soft(await borderOf(form.locator('button[type="submit"]')), `${size}: a form's button keeps its border`).toBeGreaterThan(0);
  }
});

test('P2703 Members opens at the top with the viewer’s Approver badge in view', async ({ meet, secrets, world }) => {
  const tag = `p2703-${Date.now().toString(36)}`;
  const first = `${tag}-first`;
  const second = `${tag}-second`;
  await makeChannel(world, first);
  await makeChannel(world, second);
  const earlier = await member(world, first, `${tag}-earlier`);
  const me = await member(world, first, `${tag}-approver`, { can_decide: true });
  secrets.push(earlier.token, me.token);
  await memberOf(world, second, earlier.id, true);
  await must(world, world.tokens.operator, 'PUT', `/v1/channels/${second}/members/${String(me.id)}`, { can_decide: true });
  // The community directory keeps the scroller tall while the channel roster
  // is loading, so shrinking content cannot clear the old scroll position.
  for (let i = 0; i < 36; i++) {
    const { principal } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, {
      kind: 'human', name: `${tag}-person-${String(i)}`,
    });
    await memberOf(world, first, principal.id, true);
    await memberOf(world, second, principal.id, true);
  }
  await post(world, me.token, second, 'The release notes are ready.');
  const { page: earlierPage } = await meet();
  await signIn(earlierPage, world, earlier.token, earlier.name);
  await openChannel(earlierPage, first);

  for (const [size, options, desktopStrip] of [
    ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
    ['1215×900', { viewport: { width: 1215, height: 900 } }, true],
    ['768×1024', { viewport: { width: 768, height: 1024 }, hasTouch: true }, false],
    [...phoneSizes[2], false],
  ] as const) {
    const { page } = await meet(options);
    await signIn(page, world, me.token, me.name);
    if (desktopStrip) await drawDesktopStrip(page, { origin: world.origin, account: me.name });
    const toggle = page.getByRole('button', { name: 'Members', exact: true });
    const scroller = page.getByRole('complementary', { name: 'Members panel' });
    const list = scroller.getByRole('region', { name: 'Members list' });
    const firstRow = list.locator('.ag-person').first();
    const openMembers = async () => {
      if (await toggle.getAttribute('aria-expanded') === 'false') await toggle.click();
      await expect(list.locator('.ag-person.state-online').getByRole('button', { name: earlier.name, exact: true })).toBeVisible();
    };
    const expectAtTop = async () => {
      await expect(firstRow.getByRole('button', { name: me.name, exact: true })).toBeVisible();
      await expect.poll(() => scroller.evaluate((element) => element.scrollTop), `${size}: Members scrollTop`).toBe(0);
      await expect(firstRow, `${size}: the first person is in view`).toBeInViewport({ ratio: 1 });
      await expect(firstRow.getByText('Approver', { exact: true }), `${size}: the viewer’s badge is in view`).toBeInViewport({ ratio: 1 });
    };
    const scrollDown = async () => {
      const community = await openCommunityMembers(list);
      await expect(community.getByRole('listitem').last()).toBeVisible();
      expect(await scroller.evaluate((element) => {
        element.scrollTop = 200;
        return element.scrollTop;
      }), `${size}: Members can scroll`).toBeGreaterThan(0);
    };
    const closeMembers = async () => {
      if (options.viewport.width < 1100) await page.keyboard.press('Escape');
      else await toggle.click();
      await expect(list).toBeHidden();
    };

    await openChannel(page, first);
    await openMembers();
    await scrollDown();
    // The wide column stays open during the switch. A drawer is dismissed
    // before the channel list can be used and reopened after the switch.
    if (options.viewport.width < 1100) await closeMembers();
    await openChannel(page, second);
    await expect(messages(page).getByText('The release notes are ready.')).toBeVisible();
    await openMembers();
    await expectAtTop();

    await scrollDown();
    await closeMembers();
    await openMembers();
    await expectAtTop();
    await page.close();
  }
  await earlierPage.close();
});

test('P2715 People rows fit a long name, presence and badges on two lines', async ({ meet, secrets, world }) => {
  const tag = `p2715-${Date.now().toString(36)}`;
  await makeChannel(world, tag);
  const viewer = await member(world, tag, `${tag}-viewer`, { manages: true, can_decide: true });
  const peer = await member(world, tag, `${tag}-${'wide-name-'.repeat(7)}peer`, { manages: true, can_decide: true });
  secrets.push(viewer.token, peer.token);
  // A manager can see the peer's Approver badge. Promote the viewer as well
  // so their own row exercises all four badges. Blocking leaves only the menu.
  await must(world, world.tokens.operator, 'PUT', `/v1/principals/${String(viewer.id)}/role`, { role: 'operator' });
  await must(world, viewer.token, 'PUT', `/v1/blocks/${String(peer.id)}`);

  const measureRow = (row: Locator) => row.evaluate((element) => {
    const name = element.querySelector<HTMLElement>('.ag-name > button');
    const details = [...element.querySelectorAll<HTMLElement>('.member-details > *')];
    const presence = element.querySelector<HTMLElement>('.member-details > .ag-status');
    const menu = element.querySelector('.message-menu > .more-actions');
    if (name === null || presence === null) throw new Error('The person needs a name and presence.');
    const rowBox = element.getBoundingClientRect();
    const nameBox = name.getBoundingClientRect();
    const presenceBox = presence.getBoundingClientRect();
    const menuBox = menu?.getBoundingClientRect();
    const text = document.createRange();
    text.selectNodeContents(name);
    return {
      nameLine: text.getBoundingClientRect().height <= Number.parseFloat(getComputedStyle(name).lineHeight) + 1,
      truncated: name.scrollWidth > name.clientWidth && getComputedStyle(name).textOverflow === 'ellipsis',
      belowName: presenceBox.top >= nameBox.bottom - 1,
      sameLine: details.every((item) => {
        const box = item.getBoundingClientRect();
        return box.top < presenceBox.bottom && box.bottom > presenceBox.top;
      }),
      fitsRow: [name, ...details].every((item) => {
        const box = item.getBoundingClientRect();
        return box.left >= rowBox.left - 1 && box.right <= rowBox.right + 1 && box.bottom <= rowBox.bottom + 1;
      }) && details.every((item) => item.scrollWidth <= item.clientWidth + 1),
      hasDot: getComputedStyle(presence, '::before').content === '""',
      clearsMenu: menuBox === undefined || nameBox.right <= menuBox.left + 1,
      menuWidth: menuBox?.width ?? 0,
      rowHeight: rowBox.height,
    };
  });
  const twoLines = { nameLine: true, belowName: true, sameLine: true, fitsRow: true, hasDot: true, clearsMenu: true };

  for (const [size, options, desktop] of [
    ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
    ['1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }, true],
    [...phoneSizes[2], false],
    [...phoneSizes[0], false],
  ] as const) {
    const { page } = await meet(options);
    await useLayoutFont(page, world.appUrl, 'DejaVu Sans');
    await page.goto(world.appUrl);
    await (await credentialField(page)).fill(viewer.token);
    await page.getByRole('button', { name: 'Use credential' }).click();
    await page.getByRole('button', { name: 'Continue anyway' }).click();
    await expect(statusLine(page)).toContainText('Connected');
    if (desktop) await drawDesktopStrip(page, { origin: world.origin, account: viewer.name });
    await openChannel(page, tag);
    const members = page.getByRole('button', { name: 'Members', exact: true });
    if (await members.getAttribute('aria-expanded') === 'false') await members.click();
    const panel = page.getByRole('region', { name: 'Members list' });
    const profileButton = { name: peer.name, exact: true };
    const people = panel.locator('li.ag-person');
    const row = people.filter({ has: page.getByRole('button', profileButton) });
    await expect(row.locator('.ag-status')).toHaveText('offline');
    await expect(row.locator('.member-details .identity-label')).toHaveText(['Manager', 'Approver']);
    await expect(row.getByRole('button', { name: `Actions for ${peer.name}`, exact: true })).toBeVisible();
    await expect(row.getByRole('button', { name: `Message ${peer.name}`, exact: true })).toHaveCount(0);
    const peerGeometry = await measureRow(row);
    expect(peerGeometry.truncated, `${size}: the long name ends in an ellipsis`).toBe(true);
    expect.soft(peerGeometry, `${size}: the blocked peer's two lines fit beside its menu`).toMatchObject(twoLines);
    if ('isMobile' in options) expect.soft(peerGeometry.menuWidth, `${size}: the menu has a full touch target`).toBeGreaterThanOrEqual(44);
    await expect(row.getByTitle(peer.name, { exact: true })).toBeVisible();

    const ownRow = people.filter({ has: page.getByRole('button', { name: viewer.name, exact: true }) });
    await expect(ownRow.locator('.ag-status')).toHaveText('online');
    await expect(ownRow.locator('.member-details .identity-label')).toHaveText(['You', 'Operator', 'Manager', 'Approver']);
    await expect(ownRow.locator('.member-sessions')).toHaveCount(0);
    const ownGeometry = await measureRow(ownRow);
    expect.soft(ownGeometry, `${size}: all four badges and presence fit on one details line`).toMatchObject(twoLines);
    if ('isMobile' in options) expect.soft(ownGeometry.rowHeight, `${size}: four badges fit within the phone row budget`).toBeLessThan(64);

    const panelOverflow = await page.getByRole('complementary', { name: 'Members panel' })
      .evaluate((element) => element.scrollWidth - element.clientWidth);
    expect(panelOverflow, `${size}: the Members panel has no horizontal overflow`).toBeLessThanOrEqual(1);
    await expectFits(page, `${size}: People panel`);

    const directory = panel.getByRole('region', { name: 'Community members', exact: true });
    const toggle = directory.getByRole('button', { name: 'Community members', exact: true });
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await expect(directory.getByRole('list', { name: 'People', exact: true })).toBeHidden();
    await expect(panel.getByRole('button', profileButton)).toHaveCount(1);
    await toggle.press('Enter');
    await expect(directory.getByRole('button', profileButton)).toBeVisible();
    await page.close();
  }
});

// Issue #2685: a long thread opens at its header, where the root and first
// reply can be read. Focusing the composer at the end would hide them.
// In the page's own font and in DejaVu Sans, which CI has and which sets
// wider than a developer's Noto Sans (the merge-queue failures of #2743).
for (const font of [undefined, 'DejaVu Sans'] as const) test(`P2685 a thread opens at its start and keeps Close in reach on a phone${font === undefined ? '' : ` in ${font}`}`, async ({ meet, secrets, world }) => {
  const tag = `p2685-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const me = await member(world, tag, `${tag}-reader`);
  secrets.push(me.token);

  const longBody = Array.from({ length: 48 }, (_, i) => `Line ${String(i + 1)} of the transcript`).join('\n');
  await post(world, me.token, tag, longBody);
  const root = await post(world, me.token, tag, 'The release notes are ready for review.');
  const first = await reply(world, me.token, tag, root.id, 'I checked the screenshots.');
  await reply(world, me.token, tag, root.id, `Desktop notes\n${longBody}`);
  await reply(world, me.token, tag, root.id, `Phone notes\n${longBody}`);

  for (const [size, options, layout] of [
    ['1440×900', { viewport: { width: 1440, height: 900 } }, 'browser'],
    ['1215×900', { viewport: { width: 1215, height: 900 } }, 'desktop strip'],
    [...phoneSizes[2], 'phone'],
  ] as const) {
    const { page } = await meet(options);
    if (font !== undefined) {
      // Through a constructed stylesheet, which style-src 'self' allows.
      await page.addInitScript((f) => {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(`html:root { --font: '${f}', sans-serif; }`);
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      }, font);
    }
    await signIn(page, world, me.token, me.name);
    if (layout === 'desktop strip') await drawDesktopStrip(page);
    await openChannel(page, tag);
    const log = page.locator('.log');
    const opener = log.locator(`:scope > .messages > [data-message-id="${String(root.id)}"]`).getByRole('button', { name: '3 replies' });
    await opener.scrollIntoViewIfNeeded();
    const feedTop = await log.evaluate((el) => el.scrollTop);
    expect(feedTop, `${size}: the feed is scrolled before opening`).toBeGreaterThan(0);
    await opener.click();

    const thread = page.getByRole('region', { name: /^Thread around / });
    const heading = thread.getByRole('heading', { name: 'Thread', exact: true });
    const close = thread.getByRole('button', { name: 'Close thread' });
    const clip = await boxOf(layout === 'phone' ? thread : log, `${size}: the scrolling view`);
    for (const [label, item] of [
      ['Thread title', heading],
      ['Close thread', close],
      ['root message', thread.getByText(root.body, { exact: true })],
      ['first reply', thread.getByText(first.body, { exact: true })],
    ] as const) {
      await expect(item, `${size}: ${label}`).toBeInViewport({ ratio: 1 });
      await expectInside(page, item, clip, `${size}: ${label}`);
    }
    await expect(heading).toBeFocused();

    if (layout === 'phone') {
      await expect(log).toBeHidden();
      const chat = await boxOf(page.locator('.conversation-body'), 'the phone Chat pane');
      expect(clip).toEqual(chat);
      const headingAtOpen = await boxOf(heading, 'the phone thread title on open');
      const scrolled = await thread.evaluate((el) => {
        el.scrollTop = el.scrollHeight;
        return el.scrollTop;
      });
      expect(scrolled, 'the phone thread scrolls inside Chat').toBeGreaterThan(100);
      await expectInside(page, close, clip, 'Close thread after scrolling');
      expect((await boxOf(heading, 'the phone thread title after scrolling')).y).toBeCloseTo(headingAtOpen.y, 0);
      await close.tap();
      await expect.poll(() => log.evaluate((el) => el.scrollTop)).toBe(feedTop);
      await expect(opener).toBeFocused();
      await opener.tap();
      await expect(heading).toBeFocused();

      // Crossing the breakpoint keeps the reply the reader was at first in
      // whichever view scrolls the thread. Where in it depends on how the
      // reply re-wraps at the new width, except for a reply that starts at
      // the top: that one stays at the top, below the phone view's header.
      const readingAt = (scroller: Locator) => scroller.evaluate((el) => {
        const head = el.matches('.thread-page .thread-view') ? el.querySelector(':scope > .thread-head') : null;
        const top = head === null ? el.getBoundingClientRect().top + el.clientTop : head.getBoundingClientRect().bottom;
        for (const row of Array.from(el.querySelectorAll<HTMLElement>('.thread-view > .messages > li'))) {
          const box = row.getBoundingClientRect();
          if (box.bottom - top >= 1) return { id: row.dataset.messageId ?? '?', offset: box.top - top };
        }
        return null;
      });
      const sameReading = async (scroller: Locator, want: { readonly id: string; readonly offset: number }, exact = false) => {
        const got = await readingAt(scroller);
        return got !== null && got.id === want.id && (!exact || Math.abs(got.offset - want.offset) <= 1);
      };
      // A page hears of a scroll in the next frame; no reader scrolls and
      // turns the phone within one.
      const frames = () => page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); }));
      await thread.evaluate((el) => { el.scrollTop = 140; });
      await frames();
      const reading = await readingAt(thread);
      if (reading === null) throw new Error('no reply in the phone thread view');
      await page.setViewportSize({ width: 900, height: 844 });
      const inline = log.getByRole('region', { name: /^Thread around / });
      await expect(inline).toBeVisible();
      await expect.poll(() => sameReading(log, reading), 'the same reply in the same place inline').toBe(true);
      await page.setViewportSize(options.viewport);
      await expect(log).toBeHidden();
      await expect.poll(() => sameReading(thread, reading), 'the same reply in the same place on the phone').toBe(true);
      // A reader deep in a long reply stays at the same line of it both ways,
      // and is not sent back to the reply's start.
      const lineAt = (scroller: Locator) => scroller.evaluate((el) => {
        const head = el.matches('.thread-page .thread-view') ? el.querySelector(':scope > .thread-head') : null;
        const top = head === null ? el.getBoundingClientRect().top + el.clientTop : head.getBoundingClientRect().bottom;
        const body = Array.from(el.querySelectorAll<HTMLElement>('.thread-view > .messages > li .body')).find((b) => b.textContent.startsWith('Desktop notes'));
        if (body === undefined) return null;
        const box = body.getBoundingClientRect();
        const at = document.caretPositionFromPoint(box.left + 4, top + 4);
        if (at === null || !body.contains(at.offsetNode)) return null;
        const before = document.createRange();
        before.setStart(body, 0);
        before.setEnd(at.offsetNode, at.offset);
        return { line: before.toString().split('\n').length - 1, rowTop: (body.closest('li')?.getBoundingClientRect().top ?? 0) - top };
      });
      await thread.evaluate((el) => {
        const head = el.querySelector(':scope > .thread-head');
        const body = Array.from(el.querySelectorAll<HTMLElement>('.thread-view > .messages > li .body')).find((b) => b.textContent.startsWith('Desktop notes'));
        const row = body?.closest('li');
        if (head === null || row === null || row === undefined) throw new Error('no long reply in the phone thread view');
        el.scrollTop += row.getBoundingClientRect().top - head.getBoundingClientRect().bottom + 300;
      });
      await frames();
      const deep = await lineAt(thread);
      if (deep === null) throw new Error('no line of the long reply at the top of the phone view');
      expect(deep.rowTop, 'the reader is deep in the reply').toBeLessThan(-250);
      const sameLine = async (scroller: Locator) => {
        const got = await lineAt(scroller);
        return got !== null && Math.abs(got.line - deep.line) <= 1 && got.rowTop < -200;
      };
      await page.setViewportSize({ width: 900, height: 844 });
      await expect(inline).toBeVisible();
      await expect.poll(() => sameLine(log), 'the same line of the long reply inline').toBe(true);
      await page.setViewportSize(options.viewport);
      await expect(log).toBeHidden();
      await expect.poll(() => sameLine(thread), 'the same line of the long reply on the phone').toBe(true);
      // A reply at the top of the wide log is not left under the phone
      // view's header when the window narrows.
      await page.setViewportSize({ width: 900, height: 844 });
      await expect(inline).toBeVisible();
      // The wide log may still be settling from the resize (issue #2685's
      // merge-queue failure): place the reply, and narrow only once it has
      // stayed there for two frames.
      let top = { id: '', offset: 0 };
      await expect(async () => {
        const placed = await log.evaluate((el) => {
          const row = el.querySelector<HTMLElement>('.thread-view > .messages > li:nth-child(3)');
          if (row === null) return null;
          // Eight pixels into its name line: nothing of the reply above is in
          // view, and the name line is cut, as a reader at the reply's start
          // may leave it.
          el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop + 8;
          return { id: row.dataset.messageId ?? '?', offset: row.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop };
        });
        if (placed === null) throw new Error('no third row in the inline thread');
        top = placed;
        await frames();
        expect(await sameReading(log, top, true), 'the reply stays at the top of the wide log').toBe(true);
      }).toPass();
      await page.setViewportSize(options.viewport);
      await expect(log).toBeHidden();
      // The reply is shown from its start, at the header's edge itself.
      await expect.poll(() => sameReading(thread, { id: top.id, offset: 0 }, true), 'the reply starts at the header').toBe(true);
      await expect(heading).toBeFocused();
    }

    await page.keyboard.press('Escape');
    await expect(thread).toHaveCount(0);
    await expect(opener).toBeFocused();
    if (layout === 'phone') await expect.poll(() => log.evaluate((el) => el.scrollTop)).toBe(feedTop);
  }
});

// Issue #3134: at any place in a thread, switching between the phone view and
// the inline one keeps the same reply and line at the top, and going back ends
// within a line of the start. The places are the exact edges of replies, a
// pixel either side, a cut and a just hidden name line, and lines deep in
// replies that wrap differently at the two widths.
for (const font of [undefined, 'DejaVu Sans'] as const) test(`P2685 a layout switch keeps the reader's line in a thread${font === undefined ? '' : ` in ${font}`}`, { tag: '@cross' }, async ({ meet, secrets, world, browserName }) => {
  test.skip(browserName === 'webkit', 'tried on Chromium and Firefox only: WebKit does not start on the machine this was written on');
  const tag = `p2685-line-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const me = await member(world, tag, `${tag}-reader`);
  secrets.push(me.token);
  const lines = Array.from({ length: 48 }, (_, i) => `Line ${String(i + 1)} of the transcript`).join('\n');
  const paragraph = Array.from({ length: 60 }, (_, i) => `Sentence ${String(i + 1)} wraps with the window.`).join(' ');
  const root = await post(world, me.token, tag, 'The release notes are ready for review.');
  const replies: number[] = [];
  for (const body of ['I checked the screenshots.', paragraph, lines, 'A short one.', paragraph, 'Another short one.', lines]) {
    replies.push((await reply(world, me.token, tag, root.id, body)).id);
  }

  const phone = { width: 390, height: 844 };
  const wide = { width: 900, height: 844 };
  const { page } = await meet({ viewport: phone });
  if (font !== undefined) await useLayoutFont(page, world.appUrl, font);
  await signIn(page, world, me.token, me.name);
  await openChannel(page, tag);
  const log = page.locator('.log');
  await log.locator(`:scope > .messages > [data-message-id="${String(root.id)}"]`).getByRole('button', { name: `${String(replies.length)} replies` }).click();
  const thread = page.getByRole('region', { name: /^Thread around / });
  await expect(thread.locator(`[data-message-id="${String(replies.at(-1))}"]`)).toBeAttached();
  await expect(log).toBeHidden();
  const frames = () => page.evaluate(() => new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); }));

  // The reply at the top of the view, and how far below it a character of
  // that reply is: the one named, or else the first of its top line. A last
  // few pixels of a reply hold none of its text and do not count as reading it.
  type Reading = { readonly id: string; readonly char: number; readonly at: number; readonly line: number };
  const readingAt = (scroller: Locator, want: Reading | null = null) => scroller.evaluate((el, held): Reading => {
    const head = el.matches('.thread-page .thread-view') ? el.querySelector(':scope > .thread-head') : null;
    const top = head === null ? el.getBoundingClientRect().top + el.clientTop : head.getBoundingClientRect().bottom;
    const row = Array.from(el.querySelectorAll<HTMLElement>('.thread-view > .messages > li[data-message-id]')).find((r) => r.getBoundingClientRect().bottom - top > 4);
    const from = held === null ? row : el.querySelector<HTMLElement>(`.thread-view > .messages > li[data-message-id="${held.id}"]`);
    const body = from?.querySelector('.body');
    if (row === undefined || body === null || body === undefined) throw new Error('no reply at the top of the thread');
    const texts: Text[] = [];
    const walk = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
    while (walk.nextNode() !== null) texts.push(walk.currentNode as Text);
    const range = document.createRange();
    let before = 0;
    for (const text of texts) {
      for (let i = 0; i < text.length; i++) {
        range.setStart(text, i);
        range.setEnd(text, i + 1);
        const box = range.getBoundingClientRect();
        if (held === null ? box.width > 0 && box.bottom - top >= 1 : before + i === held.char) {
          return { id: row.dataset.messageId ?? '?', char: before + i, at: Math.round((box.top - top) * 10) / 10, line: Number.parseFloat(getComputedStyle(body).lineHeight) };
        }
      }
      before += text.length;
    }
    throw new Error('no line at the top of the thread');
  }, want);

  // Each place is a distance below the start of a reply; the name line's
  // height stands for the first line after it.
  const places: { readonly reply: number; readonly by: number | 'name' }[] = [];
  for (const id of replies.slice(1)) for (const by of [-1, 0, 1, 8, 'name'] as const) places.push({ reply: id, by });
  for (const id of [replies[1], replies[2], replies[4]]) for (const by of [140, 300, 555]) places.push({ reply: id ?? 0, by });
  const moved: string[] = [];
  for (const place of places) {
    const label = `reply ${String(replies.indexOf(place.reply) + 1)} ${place.by === 'name' ? 'after its name' : `at ${String(place.by)} px`}`;
    await thread.evaluate((el, { reply: id, by }) => {
      const row = el.querySelector<HTMLElement>(`:scope > .messages > li[data-message-id="${String(id)}"]`);
      const name = row?.querySelector('.msg-head');
      const head = el.querySelector(':scope > .thread-head');
      if (row === null || head === null || name === null || name === undefined) throw new Error('no such reply');
      const start = by === 'name' ? name.getBoundingClientRect().bottom : row.getBoundingClientRect().top + by;
      el.scrollTop += start - head.getBoundingClientRect().bottom;
    }, place);
    await frames();
    const before = await readingAt(thread);
    const check = async (where: string, scroller: Locator) => {
      await frames();
      const now = await readingAt(scroller, before);
      if (now.id !== before.id || Math.abs(now.at - before.at) > before.line) {
        moved.push(`${label}, ${where}: reply ${String(replies.indexOf(Number(before.id)) + 1)} to ${String(replies.indexOf(Number(now.id)) + 1)}, line from ${String(before.at)} to ${String(now.at)} px`);
      }
    };
    await page.setViewportSize(wide);
    await expect(log).toBeVisible();
    await check('inline', log);
    // Deep in a reply, drag the window narrower instead: each step wraps the
    // lines above anew. A reply arriving meanwhile moves nothing either.
    if (typeof place.by === 'number' && place.by > 100) {
      for (const width of [820, 760, 705]) {
        await page.setViewportSize({ ...wide, width });
        await frames();
      }
      const late = await reply(world, me.token, tag, root.id, 'One more.');
      await expect(thread.locator(`[data-message-id="${String(late.id)}"]`)).toBeAttached();
      await frames();
    }
    await page.setViewportSize(phone);
    await expect(log).toBeHidden();
    await check('back on the phone', thread);
  }
  // The line is also kept once a picture has loaded late above it: the last
  // place left the reader in reply 5, and reply 1 grows.
  await thread.evaluate((el, id) => {
    const body = el.querySelector<HTMLElement>(`:scope > .messages > li[data-message-id="${String(id)}"] .body`);
    if (body !== null) body.style.paddingBottom = '300px';
  }, replies[0]);
  await frames();
  const reading = await readingAt(thread);
  await page.setViewportSize(wide);
  await expect(log).toBeVisible();
  await frames();
  const under = await readingAt(log, reading);
  if (under.id !== reading.id || Math.abs(under.at - reading.at) > reading.line) moved.push(`under a late picture: line from ${String(reading.at)} to ${String(under.at)} px`);
  await page.setViewportSize(phone);
  await expect(log).toBeHidden();
  await frames();
  // A phone's address bar goes as the reader scrolls: the view grows in the
  // same frame, and the scroll still counts.
  await thread.evaluate((el) => {
    el.style.bottom = '40px';
    el.scrollTop -= 1500;
  });
  await frames();
  const scrolledTo = await readingAt(thread);
  await page.setViewportSize(wide);
  await expect(log).toBeVisible();
  await frames();
  const after = await readingAt(log, scrolledTo);
  if (after.id !== scrolledTo.id || Math.abs(after.at - scrolledTo.at) > scrolledTo.line) moved.push(`scrolled as the view changed height: line from ${String(scrolledTo.at)} to ${String(after.at)} px`);
  await page.setViewportSize(phone);
  await expect(log).toBeHidden();
  await thread.evaluate((el) => { el.style.bottom = ''; });
  await frames();
  expect(moved, 'places where the reader was moved by more than a line').toEqual([]);

  // At the newest reply, with the reply box in view, it stays there.
  await thread.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await frames();
  const { end, line } = await thread.evaluate((el) => ({ end: el.scrollTop, line: Number.parseFloat(getComputedStyle(el).lineHeight) }));
  const box = thread.getByRole('textbox');
  await expect(box).toBeInViewport({ ratio: 1 });
  await page.setViewportSize(wide);
  await expect(log).toBeVisible();
  await expect(box, 'the reply box inline').toBeInViewport({ ratio: 1 });
  await page.setViewportSize(phone);
  await expect(log).toBeHidden();
  await frames();
  await expect(box, 'the reply box back on the phone').toBeInViewport({ ratio: 1 });
  expect(Math.abs(await thread.evaluate((el) => el.scrollTop) - end), 'within a line of the end').toBeLessThanOrEqual(line);
});

test('P2685 a hidden channel thread leaves the DM column scrollable on a short phone', async ({ meet, secrets, world }) => {
  const tag = `p2685-dm-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [tag] });
  secrets.push(code);
  const readerName = `${tag}-reader`;
  const peerName = `${tag}-peer`;
  const reader = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: readerName, password: accountPassword });
  const peer = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: peerName, password: accountPassword });
  secrets.push(reader.token, peer.token);
  const root = await post(world, peer.token, tag, 'Thread behind the DM');
  await reply(world, peer.token, tag, root.id, 'A reply in the channel');
  await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });

  const { page } = await meet({ ...phoneSizes[2][1], viewport: { width: 667, height: 375 } });
  await page.goto(world.appUrl);
  await signInWithPassword(page, readerName);
  await expect(statusLine(page)).toContainText('Connected');
  await openChannel(page, tag);
  await page.locator('.log').getByRole('button', { name: '1 reply', exact: true }).tap();
  const thread = page.getByRole('region', { name: /^Thread around / });
  await expect(thread).toBeVisible();
  const centre = page.getByRole('main');
  await expect(centre).toHaveCSS('overflow-y', 'clip');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: peerName, exact: true }).tap();
  await expect(page.getByRole('region', { name: `Conversation with ${peerName}` })).toBeVisible();
  await expect(centre).toHaveCSS('overflow-y', 'auto');
  await page.getByRole('button', { name: 'Back', exact: true }).tap();
  await showView(page, 'Chat');
  await expect(thread).toBeVisible();
});

// A watched share puts a stage above Chat; the thread's own scroller must
// still end inside the window, with its reply box reachable.
test('P2685 with a share watched, a thread on a short phone scrolls to its reply box', async ({ meet, secrets, world }) => {
  const tag = `p2685-stage-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const me = await member(world, tag, `${tag}-reader`);
  secrets.push(me.token);
  const longBody = Array.from({ length: 24 }, (_, i) => `Line ${String(i + 1)} of the notes`).join('\n');
  await post(world, me.token, tag, longBody);
  const root = await post(world, me.token, tag, 'Thread under a watched share');
  await post(world, me.token, tag, longBody);
  for (const n of [1, 2, 3]) await reply(world, me.token, tag, root.id, `Reply ${String(n)}\n${longBody}`);

  const { page } = await meet({ ...phoneSizes[2][1], viewport: { width: 667, height: 375 } });
  await signIn(page, world, me.token, me.name);
  await openChannel(page, tag);
  // Stands in for the watched share the stage holds (a portal target).
  await page.locator('.stage').evaluate((el) => {
    const share = document.createElement('div');
    share.style.height = '160px';
    el.append(share);
  });
  const log = page.locator('.log');
  const opener = log.getByRole('button', { name: '3 replies', exact: true });
  // Clear of the Jump to latest cue at the log's foot, so the tap needs no scroll.
  await opener.evaluate((el) => { el.scrollIntoView({ block: 'center', behavior: 'instant' }); });
  const feedTop = await log.evaluate((el) => el.scrollTop);
  expect(feedTop, 'the feed is scrolled before opening').toBeGreaterThan(0);
  await opener.tap();
  const thread = page.getByRole('region', { name: /^Thread around / });
  await expect(thread).toBeVisible();
  await expect(thread.getByRole('button', { name: 'Close thread' })).toBeInViewport({ ratio: 1 });
  await thread.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await expect(thread.getByRole('textbox', { name: /^Reply to / })).toBeInViewport({ ratio: 1 });
  await expect(thread.getByRole('button', { name: 'Close thread' })).toBeInViewport({ ratio: 1 });
  // The feed gave up its height, not its place.
  await thread.getByRole('button', { name: 'Close thread' }).tap();
  await expect.poll(() => log.evaluate((el) => el.scrollTop)).toBe(feedTop);
  await expect(opener).toBeFocused();
});

test('P2721 keyboard help restores focus and F6 cycles through visible regions', async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, 'general');

  const draft = page.getByLabel('Message #general');
  await draft.focus();
  await page.keyboard.press('Control+/');
  const sheet = page.getByRole('dialog', { name: 'Keyboard shortcuts' });
  await expect(sheet.getByRole('button', { name: 'Close' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(sheet).toBeHidden();
  await expect(draft).toBeFocused();

  const sidebar = page.getByRole('region', { name: 'Channel sidebar' });
  const conversation = page.getByRole('region', { name: 'Conversation', exact: true });
  // F6 lands in the composer's text field, inside its form landmark.
  const composer = draft;
  await expect(page.getByRole('form', { name: 'Message composer' }).getByLabel('Message #general')).toHaveCount(1);
  const members = page.getByRole('region', { name: 'Members list' });
  const voice = page.getByRole('region', { name: 'Voice', exact: true });
  const membersButton = page.getByRole('button', { name: 'Members', exact: true });
  await membersButton.focus();
  for (const region of [sidebar, conversation, composer, members, voice, sidebar]) {
    await page.keyboard.press('F6');
    await expect(region).toBeFocused();
  }
  for (const region of [voice, members, composer, conversation, sidebar]) {
    await page.keyboard.press('Shift+F6');
    await expect(region).toBeFocused();
  }

  await membersButton.click();
  await expect(members).toBeHidden();
  await draft.focus();
  await page.keyboard.press('F6');
  await expect(voice).toBeFocused();
  await page.keyboard.press('Shift+F6');
  await expect(composer).toBeFocused();

  // Opened from a region, the sheet keeps Tab inside it and gives focus back
  // to that region; the key that opened it closes it too.
  await page.keyboard.press('Control+/');
  const close = sheet.getByRole('button', { name: 'Close' });
  const list = sheet.getByRole('region', { name: 'Shortcut list' });
  await expect(close).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(list).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(close).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(list).toBeFocused();
  await page.keyboard.press('Control+/');
  await expect(sheet).toBeHidden();
  await expect(composer).toBeFocused();
});

test('P2721 the shortcut sheet fits at 390 px with 44 px rows', async ({ meet, world }) => {
  const [size, options] = phoneSizes[2];
  const { page } = await meet(options);
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, 'general');

  const settingsButton = page.getByRole('button', { name: /^Settings/ });
  await settingsButton.focus();
  // Chat is the only visible view. F6 skips the Channels, Members and Voice areas.
  for (const region of [
    page.getByRole('region', { name: 'Conversation', exact: true }),
    page.getByLabel('Message #general'),
    page.getByRole('region', { name: 'Conversation', exact: true }),
  ]) {
    await page.keyboard.press('F6');
    await expect(region).toBeFocused();
  }

  await settingsButton.click();
  const settings = page.getByRole('dialog', { name: 'Settings' });
  const entry = settings.getByRole('button', { name: 'Keyboard shortcuts' });
  await entry.click();
  const sheet = page.getByRole('dialog', { name: 'Keyboard shortcuts' });
  await expect(sheet).toBeVisible();
  await expectFits(page, `${size}: keyboard shortcuts`);
  const layout = await sheet.evaluate((el) => {
    const { left, right, top, bottom } = el.getBoundingClientRect();
    const list = el.querySelector('.shortcuts-list');
    return {
      left, right, top, bottom,
      overflow: Math.max(el.scrollWidth - el.clientWidth, list === null ? 0 : list.scrollWidth - list.clientWidth),
      rowHeights: [...el.querySelectorAll('dl > div')].map((row) => row.getBoundingClientRect().height),
    };
  });
  expect(layout.left, `${size}: the sheet starts on screen`).toBeGreaterThanOrEqual(0);
  expect(layout.right, `${size}: the sheet ends on screen`).toBeLessThanOrEqual(options.viewport.width);
  expect(layout.top, `${size}: the sheet's top is on screen`).toBeGreaterThanOrEqual(0);
  expect(layout.bottom, `${size}: the sheet's bottom is on screen`).toBeLessThanOrEqual(options.viewport.height);
  expect(layout.overflow, `${size}: nothing in the sheet scrolls sideways`).toBeLessThanOrEqual(1);
  expect(layout.rowHeights.length).toBeGreaterThan(0);
  expect(Math.min(...layout.rowHeights), `${size}: every row is a 44 px target`).toBeGreaterThanOrEqual(44);
  // The list scrolls under the head: its last row can be brought into view.
  const lastRow = sheet.getByRole('region', { name: 'Formatting' }).getByText('Inline code');
  await lastRow.scrollIntoViewIfNeeded();
  await expect(lastRow, `${size}: the last row scrolls into view`).toBeInViewport({ ratio: 1 });

  await sheet.getByRole('button', { name: 'Close' }).click();
  await expect(entry).toBeFocused();
});

// Issue #2869: in a phone browser a private call says the microphone mutes if
// the page is left, and once it was left, that it was muted. At 390×844 and
// 320×640 either line fits the window, covers none of the call's buttons, and
// the page does not scroll. Geometry, not pixels. The call is real (LiveKit in
// Docker), since the controls show only once its audio is joined; the hide is
// the page's visibilityState overridden and the event dispatched, as
// 46-camera-phone does.
test.describe('P2869 a private call on a phone', () => {
  let vw: VoiceWorld;
  let local: World;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the phone call layout needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the phone call layout needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    local = { ...loadWorld(), origin: vw.origin, appUrl: vw.appUrl };
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  const callControls = (page: Page) => page.locator('section[aria-label="Private call"], section[aria-label="Private call controls"]');
  const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });

  // Each person has an account of their own (the act-as rule refuses an
  // operator-issued credential on DM and call routes).
  async function people(tag: string): Promise<[string, string]> {
    const { code } = await makeMemberLink(local, vw.operator, { kind: 'member', max_uses: 2, landing_channels: [vw.channel] });
    const names: string[] = [];
    for (const who of ['caller', 'phone']) {
      const name = `${tag}-${who}-${Math.floor(Math.random() * 0xffff).toString(16)}`;
      const made = await ok(local, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
      vw.addLiveKitToken(made.token);
      names.push(name);
    }
    return [names[0] ?? '', names[1] ?? ''];
  }

  async function signedIn(page: Page, name: string): Promise<void> {
    await page.goto(vw.appUrl);
    await signInWithPassword(page, name);
    await expect(statusLine(page)).toContainText('Connected');
  }

  // expectCallFits checks the line in the call: inside the window, over none of
  // the call's buttons and under none, which are each what a tap reaches, and
  // the page scrolls neither way.
  async function expectCallFits(page: Page, line: Locator, what: string): Promise<void> {
    await expect(line).toBeVisible();
    const screen = page.viewportSize();
    if (screen === null) throw new Error('no window');
    const note = await boxOf(line, what);
    const where = `${what} is at x ${String(note.x)}, y ${String(note.y)}, ${String(note.width)}×${String(note.height)} on a ${String(screen.width)}×${String(screen.height)} window`;
    expect(note.x, where).toBeGreaterThanOrEqual(0);
    expect(note.y, where).toBeGreaterThanOrEqual(0);
    expect(note.x + note.width, where).toBeLessThanOrEqual(screen.width + 0.5);
    expect(note.y + note.height, where).toBeLessThanOrEqual(screen.height + 0.5);
    const buttons = callControls(page).getByRole('button');
    const count = await buttons.count();
    expect(count, 'the call has buttons').toBeGreaterThan(0);
    for (let i = 0; i < count; i++) {
      const b = buttons.nth(i);
      if (!(await b.isVisible())) continue;
      const label = `the call's ${(await b.textContent()) ?? 'button'} button`;
      const box = await boxOf(b, label);
      const apart = box.x + box.width <= note.x + 0.5 || note.x + note.width <= box.x + 0.5 || box.y + box.height <= note.y + 0.5 || note.y + note.height <= box.y + 0.5;
      expect(apart, `${what} overlaps ${label}`).toBe(true);
      await expectUncovered(page, b, label);
    }
    const page_ = await page.evaluate(() => ({
      scrollWidth: document.documentElement.scrollWidth, scrollHeight: document.documentElement.scrollHeight,
      innerWidth: window.innerWidth, innerHeight: window.innerHeight,
    }));
    expect(page_.scrollWidth, `${what}: the page is ${String(page_.scrollWidth)} px wide`).toBeLessThanOrEqual(page_.innerWidth);
    expect(page_.scrollHeight, `${what}: the page is ${String(page_.scrollHeight)} px tall`).toBeLessThanOrEqual(page_.innerHeight);
  }

  for (const [size, options] of [phoneSizes[2], phoneSizes[0]] as const) {
    test(`at ${size} the keep-open line and the mute note fit and cover no call button`, async ({ browser }) => {
      test.setTimeout(120_000);
      const [callerName, phoneName] = await people(`p2869-${size.replace('×', 'x')}`);
      const callerContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' });
      const phoneContext = await browser.newContext({ ...options, serviceWorkers: 'block' });
      try {
        const caller = await callerContext.newPage();
        const phone = await phoneContext.newPage();
        await signedIn(caller, callerName);
        await signedIn(phone, phoneName);

        // The caller (a desktop) rings the phone from their conversation.
        const members = button(caller, 'Members');
        if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
        const directory = await openCommunityMembers(caller);
        await directory.getByRole('button', { name: `Message ${phoneName}`, exact: true }).click();
        await button(caller, `Call ${phoneName}`).click();
        await button(phone, 'Answer').click();
        await button(caller, 'Join call').click();
        await button(phone, 'Join call').click();
        await expect(callControls(phone).getByRole('button', { name: 'Mute', exact: true })).toBeVisible({ timeout: 30_000 });

        await expectCallFits(phone, callControls(phone).getByText(keepPageOpenNote, { exact: true }), 'the keep-open line');

        // The page is left and comes back: muted, and it says why.
        await phone.evaluate(() => {
          let state: DocumentVisibilityState = 'hidden';
          Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
          document.dispatchEvent(new Event('visibilitychange'));
          state = 'visible';
          document.dispatchEvent(new Event('visibilitychange'));
        });
        await expect(callControls(phone).getByRole('button', { name: 'Unmute', exact: true })).toBeVisible();
        await expect(callControls(phone).getByText(keepPageOpenNote, { exact: true })).toHaveCount(0);
        await expectCallFits(phone, callControls(phone).getByText(hiddenMuteNote, { exact: true }), 'the mute note');
      } finally {
        await closeAll(phoneContext);
        await closeAll(callerContext);
      }
    });
  }
});

// Issue #3126: on a phone a normal, an edited and a removed message are one
// compact row. The name button's 44 px target had made a normal row's header
// a blank line tall, so its body sat lower and further in than a removed
// row's. Geometry only: every row's body starts at the same left edge, close
// under its header, and no row's header is taller than a text line and a half.
test('P3126 phone message rows of every kind align and keep the body under the header', async ({ meet, secrets, world }) => {
  const tag = Date.now().toString(36);
  const channel = `p3126-rows-${tag}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const reader = await member(world, channel, `r${tag}`);
  const plain = await member(world, channel, `p${tag}`);
  const edited = await member(world, channel, `e${tag}`);
  const removed = await member(world, channel, `x${tag}`);
  secrets.push(reader.token, plain.token, edited.token, removed.token);
  await post(world, plain.token, channel, 'A plain message.');
  const toEdit = await post(world, edited.token, channel, 'Before the edit.');
  expect((await call(world, edited.token, 'PUT', `/v2/channels/${channel}/messages/${String(toEdit.id)}/body`, { body: 'After the edit.' })).status).toBe(200);
  const toRemove = await post(world, removed.token, channel, 'Soon removed.');
  expect((await call(world, removed.token, 'DELETE', `/v2/channels/${channel}/messages/${String(toRemove.id)}/own`)).status).toBe(204);

  const { page } = await meet({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });
  await signIn(page, world, reader.token, reader.name);
  await openChannel(page, channel);
  const rows = messages(page).locator('li.message');
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(2).locator('.body')).toContainText('removed by its author');
  const measured = await rows.evaluateAll((items) => items.map((item) => {
    const head = item.querySelector('.msg-head');
    const body = item.querySelector('.body');
    if (head === null || body === null) throw new Error('a message row has no header or body');
    const h = head.getBoundingClientRect();
    const b = body.getBoundingClientRect();
    return { headHeight: h.height, headLeft: h.left, bodyLeft: b.left, gap: b.top - h.bottom, line: Number.parseFloat(getComputedStyle(head).lineHeight) };
  }));
  for (const [index, row] of measured.entries()) {
    expect(row.headHeight, `row ${String(index)}: the header is a text line, not a 44 px target`).toBeLessThanOrEqual(row.line * 1.5);
    expect(row.gap, `row ${String(index)}: no blank line between header and body`).toBeLessThanOrEqual(4);
    expect(Math.abs(row.bodyLeft - row.headLeft), `row ${String(index)}: the body is under the name`).toBeLessThanOrEqual(1);
    expect(Math.abs(row.bodyLeft - (measured[0]?.bodyLeft ?? 0)), `row ${String(index)}: bodies share a left edge`).toBeLessThanOrEqual(1);
    expect(Math.abs(row.headHeight - (measured[2]?.headHeight ?? 0)), `row ${String(index)}: header height matches a removed row's`).toBeLessThanOrEqual(2);
  }
});

// Issue #3122: while a share is offered or watched, the stage gives way before
// the voice strip. At 1215×900 under the desktop app's strip, and at 1440×900,
// the page does not scroll and every strip control, Leave voice included, is
// whole in the window. On a 390×844 phone with a share offered, the Voice
// view's Voice options and Leave voice are clear of the bottom navigation as
// the view first draws, both when a share is offered and while watching
// (#3136). The player keeps its floor (#2187). The Chat view keeps the
// channel's title row under the player, with no banner between the player
// and the log. Measure geometry before scrolling. The share is real (LiveKit
// in Docker), as in the capture that found it. Carol and Bob set their
// passwords by link, so the account notice appears in their conversations.
test.describe('P3122 a share on the stage leaves the voice strip in the window', () => {
  let vw: VoiceWorld;
  let local: World;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the share layout needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the share layout needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    const world = loadWorld();
    local = { ...world, origin: vw.origin, appUrl: vw.appUrl, tokens: { ...world.tokens, operator: vw.operator } };
    await seedBusyHistory(local, vw.channel, vw.alice, vw.carol);
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
  const leaveButton = (page: Page) => voice(page).getByRole('button', { name: 'Leave voice', exact: true });

  // expectStripInWindow: the page does not scroll either way, and every
  // visible control of the strip, Leave voice among them, is whole in the
  // window and is what a click at its middle reaches (nothing covers it and
  // the dock does not clip it). Measured as the page is, nothing scrolled.
  async function expectStripInWindow(page: Page, what: string): Promise<void> {
    await expect.soft(leaveButton(page), `${what}: Leave voice is whole in the window`).toBeInViewport({ ratio: 1 });
    const controls = await voice(page).locator('.voice-controls').evaluate((strip) => {
      const out: { name: string; whole: boolean; reached: boolean }[] = [];
      for (const button of strip.querySelectorAll('button')) {
        const r = button.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        out.push({
          name: button.getAttribute('aria-label') ?? button.textContent,
          whole: r.left >= 0 && r.top >= 0 && r.right <= window.innerWidth && r.bottom <= window.innerHeight,
          reached: at !== null && (at === button || button.contains(at)),
        });
      }
      return out;
    });
    expect(controls.length, `${what}: the strip has controls`).toBeGreaterThan(0);
    expect.soft(controls.filter(({ whole }) => !whole).map(({ name }) => name), `${what}: strip controls not whole in the window`).toEqual([]);
    expect.soft(controls.filter(({ reached }) => !reached).map(({ name }) => name), `${what}: strip controls covered or clipped`).toEqual([]);
    const scroll = await page.evaluate(() => ({
      width: document.documentElement.scrollWidth - window.innerWidth,
      height: document.documentElement.scrollHeight - window.innerHeight,
      top: document.scrollingElement?.scrollTop ?? 0,
    }));
    expect.soft(scroll, `${what}: the page does not scroll`).toEqual({ width: 0, height: 0, top: 0 });
  }

  test('at 1215×900 under the desktop strip, at 1440×900 and on a phone', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Someone[] = [];
    // A password set by a link someone else made, then a sign-in of the
    // member's own with it, which is when the account notice shows.
    const withNotice = async (member: VoiceMember): Promise<VoiceMember> => {
      await enrollPassword(local, member, vw.addSecret);
      const login = await ok(local, '', 'POST', '/v1/login', loginResponseV1, { name: member.name, password: accountPassword });
      if (login.next !== 'signed_in') throw new Error(`${member.name} did not get a member sign-in`);
      vw.addSecret(login.token);
      return { ...member, token: login.token };
    };
    try {
      const alice = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
      people.push(alice);
      const carol = await enter(browser, vw, await withNotice(vw.carol), { context: { viewport: { width: 1215, height: 900 } } });
      people.push(carol);
      const bob = await enter(browser, vw, await withNotice(vw.bob), { context: phoneSizes[2][1] });
      people.push(bob);
      await drawDesktopStrip(carol.page, { origin: vw.origin, account: carol.member.name });
      for (const p of people) await joinVoice(p, 'Join voice');
      for (const p of [carol, bob]) await expect(p.page.locator('.conversation > .account-notice')).toHaveCount(1);

      await voice(alice.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(alice.page).getByText(/You are sharing your screen/)).toBeVisible({ timeout: 30_000 });

      const offered = (page: Page) => page.locator('.call-share').filter({ hasText: `${alice.member.name} · LIVE` }).getByRole('button', { name: 'Watch stream' });
      await expect(offered(carol.page)).toBeVisible({ timeout: 30_000 });
      await expect(offered(bob.page)).toBeVisible({ timeout: 30_000 });

      // Desktop: under the desktop app's strip, then a 1440×900 browser.
      const desktop = async (state: string) => {
        await expectStripInWindow(carol.page, `1215×900 under the desktop strip, ${state}`);
        await carol.page.locator('#root > .desktop-bar').evaluate((bar) => { bar.remove(); });
        await carol.page.setViewportSize({ width: 1440, height: 900 });
        await expectStripInWindow(carol.page, `1440×900, ${state}`);
        await carol.page.setViewportSize({ width: 1215, height: 900 });
        await drawDesktopStrip(carol.page, { origin: vw.origin, account: carol.member.name });
      };
      await desktop('a share offered');

      // Phone Voice view: Voice options and Leave voice end above the
      // navigation, whole in the window and uncovered, as the view draws.
      const nav = mainNav(bob.page);
      const phoneVoice = async (state: string, size = '390×844') => {
        const lobby = bob.page.locator('.lobby.phone.view-voice');
        expect.soft(await lobby.evaluate((el) => el.scrollTop), `${size} ${state}: the Voice view starts at the top`).toBe(0);
        for (const [name, control] of [['Voice options', voice(bob.page).getByRole('button', { name: 'Voice options' })], ['Leave voice', leaveButton(bob.page)]] as const) {
          const what = `${size} Voice view, ${state}: ${name}`;
          expect.soft(await control.evaluate((el) => {
            const r = el.getBoundingClientRect();
            const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
            return at !== null && (at === el || el.contains(at));
          }), `${what} is not covered`).toBe(true);
          const box = await boxOf(control, what);
          const bar = await boxOf(nav, 'the phone navigation');
          expect.soft(box.y + box.height, `${what} ends above the navigation`).toBeLessThanOrEqual(bar.y + 0.5);
          expect.soft(box.width, `${what} touch target width`).toBeGreaterThanOrEqual(44);
          expect.soft(box.height, `${what} touch target height`).toBeGreaterThanOrEqual(44);
          await expect.soft(control, `${what} is whole in the window`).toBeInViewport({ ratio: 1 });
        }
      };
      await phoneVoice('a share offered');

      for (const p of [carol, bob]) {
        await offered(p.page).click();
        await expect(p.page.getByRole('region', { name: 'Shared screen' })).toBeVisible({ timeout: 30_000 });
        await expect.poll(async () => (await inbound(p.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
      }
      await desktop('watching');
      await phoneVoice('watching');

      // A busy roster adds rows in Voice unless it stays on one scrollable row.
      const listeners = await vw.members(6);
      for (const member of listeners) {
        const person = await enter(browser, vw, member);
        people.push(person);
        await joinVoice(person, 'Watch only');
      }
      const roster = voice(bob.page).getByRole('list', { name: '9 in voice' });
      await expect(roster.getByRole('listitem')).toHaveCount(9);
      for (const [, { viewport }] of [phoneSizes[2], phoneSizes[1]]) {
        await bob.page.setViewportSize(viewport);
        const size = `${String(viewport.width)}×${String(viewport.height)}`;
        await phoneVoice('watching with nine in voice', size);
      }

      const chips = await roster.getByRole('listitem').evaluateAll((items) => items.map((item) => {
        const { top, height } = item.getBoundingClientRect();
        return { top, height };
      }));
      expect.soft(new Set(chips.map(({ top }) => top)).size, 'the roster is one row').toBe(1);
      expect.soft(Math.min(...chips.map(({ height }) => height)), 'each roster chip is at least 44 px tall').toBeGreaterThanOrEqual(44);
      await roster.press('ArrowRight');
      await expect.poll(() => roster.evaluate((el) => el.scrollLeft), { message: 'the focused roster scrolls with the keyboard' }).toBeGreaterThan(0);
      const lastName = roster.getByRole('listitem').last().locator('.who');
      await lastName.scrollIntoViewIfNeeded();
      await expect(lastName).toBeInViewport({ ratio: 1 });
      await bob.page.setViewportSize(phoneSizes[2][1].viewport);

      // Phone Chat while watching: the title row is under the player, and no
      // banner sits between the player and the log.
      await showView(bob.page, 'Chat');
      const player = bob.page.getByRole('region', { name: 'Shared screen' });
      const title = bob.page.locator('.conversation .conv-head');
      const log = messages(bob.page);
      await expect(title).toContainText(vw.channel);
      await expect.soft(title, 'the title row is whole in the window').toBeInViewport({ ratio: 1 });
      const playerBox = await boxOf(player, 'the player');
      const titleBox = await boxOf(title, 'the title row');
      const logBox = await boxOf(log, 'the log');
      expect.soft(titleBox.y, 'the title row is under the player').toBeGreaterThanOrEqual(playerBox.y + playerBox.height - 0.5);
      expect.soft(logBox.y, 'the log is under the title row').toBeGreaterThanOrEqual(titleBox.y + titleBox.height - 0.5);
      for (const banner of await bob.page.locator('.conversation > .banner').all()) {
        if (!(await banner.isVisible())) continue;
        const box = await boxOf(banner, 'a banner');
        const between = box.y + box.height > playerBox.y + playerBox.height + 0.5 && box.y < logBox.y - 0.5;
        expect.soft(between, 'no banner sits between the player and the log').toBe(false);
      }
    } finally {
      for (const p of people) await p.close().catch(() => undefined);
    }
  });

  test('P3906 the topic and unread cue fit in voice and under a watched stream', async ({ browser }) => {
    const channels = await ok(local, vw.operator, 'GET', '/v1/channels', listChannelsResponse);
    const channel = channels.channels.find((entry) => entry.name === vw.channel);
    if (channel === undefined) throw new Error('Missing voice room');
    const member = await vw.addMember('topic-reader');
    const [first] = await history(local, member.token, vw.channel);
    if (first === undefined) throw new Error('Missing chat history');
    await must(local, member.token, 'PUT', `/v1/channels/${vw.channel}/read-state`, { last_read_id: first.id });

    const people: Someone[] = [];
    let release = () => {};
    const held = new Promise<void>((resolve) => { release = resolve; });
    try {
      const alice = await enter(browser, vw, vw.alice);
      people.push(alice);
      const reader = await enter(browser, vw, member, {
        context: { viewport: { width: 320, height: 568 }, hasTouch: true },
        before: async (page) => {
          await page.route('**/v1/read-state', async (route) => { await held; await route.continue(); });
        },
      });
      people.push(reader);
      const { page } = reader;
      await expect(messages(page).getByText(busyHistoryBody(busyHistoryCount), { exact: true })).toBeInViewport();
      release();
      const cue = page.getByRole('button', { name: 'Jump to first unread' });
      await expect(cue).toBeVisible();
      await showView(page, 'Voice');
      const join = voice(page).getByRole('button', { name: 'Join voice' });
      const joinHeight = (await boxOf(join, 'Join voice with no topic')).height;
      await showView(page, 'Chat');
      await ok(local, vw.operator, 'PUT', `/v1/channels/${String(channel.id)}/topic`, setChannelTopicResponseV1, { topic: longTopic });
      await expect(page.locator('.conv-head .channel-topic')).toHaveText(longTopic);
      await showView(page, 'Voice');
      expect((await boxOf(join, 'Join voice with a long topic')).height).toBe(joinHeight);
      await joinVoice(reader, 'Watch only');
      await showView(page, 'Chat');
      const header = page.locator('.conversation-body > .conv-head');
      const show = header.getByRole('button', { name: 'Show topic' });
      const hide = header.getByRole('button', { name: 'Hide topic' });
      const dock = page.locator('.dock');
      const composer = page.getByRole('form', { name: 'Message composer' });
      const stage = page.getByRole('region', { name: 'Shared screen' });
      const check = async (state: string) => {
        await expectComposerClear(composer, header, dock, state);
        await expect(dock.getByRole('button', { name: 'Leave voice' })).toBeInViewport({ ratio: 1 });
        await expect(mainNav(page)).toBeInViewport({ ratio: 1 });
        await expect(cue).toBeInViewport({ ratio: 1 });
        const box = await boxOf(cue, 'Jump to first unread');
        expect(box.y + box.height).toBeLessThanOrEqual((await boxOf(composer, 'the composer')).y + 0.5);
        await cue.click({ trial: true });
      };
      await check('in voice, closed');
      await show.click();
      await check('in voice, open');
      await hide.click();

      await page.setViewportSize({ width: 390, height: 844 });
      await joinVoice(alice, 'Join voice');
      await voice(alice.page).getByRole('button', { name: 'Share screen' }).click();
      await expect(voice(alice.page).getByText(/You are sharing your screen/)).toBeVisible({ timeout: 30_000 });
      await showView(page, 'Voice');
      await page.getByRole('button', { name: 'Watch stream', exact: true }).click();
      await expect.poll(async () => (await inbound(page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
      await showView(page, 'Chat');
      for (const state of ['closed', 'open'] as const) {
        if (state === 'open') await show.click();
        await check(`watching, ${state}`);
        const player = await boxOf(stage, 'the watched stream');
        expect(player.y + player.height).toBeLessThanOrEqual((await boxOf(header, 'the chat header')).y + 0.5);
      }

      await page.setViewportSize({ width: 360, height: 640 });
      await expect(hide).toBeHidden();
      expect((await header.ariaSnapshot()).split(longTopic)).toHaveLength(2);
    } finally {
      release();
      for (const person of people) await person.close();
    }
  });
});

// Issue #3127: the "Get the desktop app" banner is there whether or not the
// person is in voice, so joining and leaving move nothing. On main it left on
// joining and came back on leaving, and the page jumped by its height.
test.describe('P3127 the desktop app banner and joining voice', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the banner layout needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the banner layout needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  test('the page below the banner does not move when voice is joined or left', async ({ browser }) => {
    test.setTimeout(120_000);
    const a = await enter(browser, vw, vw.alice, { context: { viewport: { width: 1440, height: 900 } } });
    try {
      const banner = a.page.getByRole('region', { name: 'Get the desktop app' });
      await expect(banner).toBeVisible();
      // What the banner's height moved: the banner itself and the page's
      // columns under the top bar. (The stage's own padding opening above the
      // conversation in voice is a separate matter, not this one's.)
      const tops = async () => ({
        banner: (await boxOf(banner, 'the banner')).y,
        columns: (await boxOf(a.page.locator('.areas'), 'the columns')).y,
      });
      const before = await tops();
      await joinVoice(a, 'Join voice');
      await expect(banner).toBeVisible();
      expect(await tops(), 'the banner and columns after joining').toEqual(before);
      await leaveVoice(a);
      await expect(banner).toBeVisible();
      expect(await tops(), 'the banner and columns after leaving').toEqual(before);
      // The conversation's Search stays reachable through both (27-search).
      await expect(a.page.getByRole('button', { name: 'Search', exact: true })).toBeVisible();
    } finally {
      await a.close();
    }
  });
});

test.describe('P3506 chat layout through voice and channel access changes', () => {
  let vw: VoiceWorld;
  let local: World;
  let stopWorld: (() => void) | undefined;
  const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the voice and alert layout tests need Docker for LiveKit');
      info.skip(true, 'Docker is not available; the voice and alert layout tests need LiveKit');
      return;
    }
    const world = loadWorld();
    vw = await startVoiceWorld(world);
    stopWorld = vw.stop;
    local = { ...world, origin: vw.origin, appUrl: vw.appUrl, tokens: { ...world.tokens, operator: vw.operator } };
    await seedBusyHistory(local, vw.channel, vw.alice);
  });

  test.afterAll(() => { stopWorld?.(); });

  for (const [width, height] of [[1440, 900], [1280, 720]] as const) {
    test(`at ${String(width)}×${String(height)} joining and leaving voice keeps the chat and reading position steady`, async ({ browser }) => {
      const member = await vw.addMember(`reader-${String(width)}`);
      const reader = await enter(browser, vw, member, { context: { viewport: { width, height } } });
      try {
        const { page } = reader;
        const log = messages(page);
        const newest = log.getByText(busyHistoryBody(busyHistoryCount), { exact: true });
        await expect(newest).toBeInViewport();
        await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
        const tops = async () => ({
          header: (await boxOf(page.locator('.conv-head'), 'the chat header')).y,
          log: (await boxOf(log, 'the log')).y,
        });
        const before = await tops();
        const centre = await boxOf(page.locator('.centre'), 'the chat column');
        expect(Math.abs(before.header - centre.y), 'no gap above chat while out of voice').toBeLessThanOrEqual(1);
        const expectStill = async (when: string) => {
          const now = await tops();
          for (const part of ['header', 'log'] as const) {
            expect.soft(Math.abs(now[part] - before[part]), `${part} ${when}`).toBeLessThanOrEqual(1);
          }
        };

        const logHeight = await log.evaluate((el) => el.clientHeight);
        await joinVoice(reader, 'Join voice');
        await expectStill('in voice');
        expect(await log.evaluate((el) => el.clientHeight), 'the dock changes the available log height').not.toBe(logHeight);
        await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
        await expect(newest).toBeInViewport();
        await leaveVoice(reader);
        await expectStill('after leaving');
        await expect.poll(() => endGap(log)).toBeLessThanOrEqual(1);
        await expect(newest).toBeInViewport();

        await log.evaluate((el) => { el.scrollTop = Math.floor((el.scrollHeight - el.clientHeight) / 2); });
        await expect(page.getByRole('button', { name: /^Jump to latest/ })).toBeVisible();
        const scrollTop = () => log.evaluate((el) => el.scrollTop);
        const earlier = await scrollTop();
        expect(earlier).toBeGreaterThan(1);
        await joinVoice(reader, 'Join voice');
        await expectStill('in voice while reading earlier messages');
        expect(Math.abs(await scrollTop() - earlier)).toBeLessThanOrEqual(1);
        await leaveVoice(reader);
        await expectStill('after leaving while reading earlier messages');
        expect(Math.abs(await scrollTop() - earlier)).toBeLessThanOrEqual(1);
      } finally {
        await reader.close();
      }
    });
  }

  for (const watching of [false, true]) {
    test(`the phone shows the lost-access alert above the composer ${watching ? 'while watching a share' : 'without a share'}`, async ({ browser }) => {
      const suffix = watching ? 'share' : 'chat';
      const longChannel = `z-confidentialplanningdocumentsandquarterlyreviewnotes-${suffix}`;
      const shortChannel = `z-notes-${suffix}`;
      for (const channel of [longChannel, shortChannel]) await makeChannel(local, channel);
      const sharer = watching ? await enter(browser, vw, vw.alice) : null;
      try {
        if (sharer !== null) {
          await joinVoice(sharer, 'Join voice');
          await voice(sharer.page).getByRole('button', { name: 'Share screen', exact: true }).click();
          await expect(voice(sharer.page).getByText(/You are sharing your screen/)).toBeVisible({ timeout: 30_000 });
        }
        for (const [[size, context], textSize] of [[phoneSizes[2], '100%'], [phoneSizes[1], '100%'], [phoneSizes[0], '100%'], [phoneSizes[2], '200%']] as const) {
          const channel = textSize === '200%' ? shortChannel : longChannel;
          const member = await vw.addMember(`phone-${suffix}-${String(context.viewport.width)}-${textSize === '200%' ? 'large' : 'normal'}`);
          await memberOf(local, channel, member.id, true);
          const reader = await enter(browser, vw, member, { context });
          try {
            const { page } = reader;
            if (watching) {
              await joinVoice(reader, 'Watch only');
              await page.getByRole('button', { name: 'Watch stream', exact: true }).click();
              await expect.poll(async () => (await inbound(page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
            }
            // Keep watching voice-room while losing access to a different chat.
            await openChannel(page, channel);
            if (textSize === '200%') {
              await page.evaluate(() => {
                document.documentElement.style.fontSize = '200%';
                document.body.style.fontSize = '30px';
              });
              await expect(page.locator('html')).toHaveCSS('font-size', '32px');
            }
            await memberOf(local, channel, member.id, false);
            const alert = page.getByRole('alert').filter({ hasText: `You no longer have access to #${channel}` });
            await expect(alert).toBeVisible();
            await expect(page.locator('.composer textarea')).toHaveAttribute('placeholder', `Message #${vw.channel}`);
            await expect(page.getByRole('region', { name: 'Shared screen' })).toHaveCount(watching ? 1 : 0);

            const where = `${size}, ${textSize} text`;
            const alertBox = await boxOf(alert, 'the lost-access alert');
            const composer = await boxOf(page.locator('.composer'), 'the composer');
            expect.soft(alertBox.y + alertBox.height, `${where}: the alert ends above the composer`).toBeLessThanOrEqual(composer.y + 1);
            await expect.soft(alert, `${where}: the entire alert fits in the window`).toBeInViewport({ ratio: 1 });
            const text = await alert.evaluate((el) => {
              const rect = el.getBoundingClientRect();
              const range = document.createRange();
              range.selectNodeContents(el);
              const lines = [...range.getClientRects()];
              return {
                rows: new Set(lines.map((line) => line.top)).size,
                fits: lines.every((line) => line.left >= rect.left && line.right <= rect.right),
                reached: lines.every((line) => el.contains(document.elementFromPoint((line.left + line.right) / 2, (line.top + line.bottom) / 2))),
                scroll: [window.scrollY, el.closest('.centre')?.scrollTop],
              };
            });
            expect.soft(text.rows, `${where}: the alert text wraps`).toBeGreaterThan(1);
            expect.soft(text.fits, `${where}: the text stays inside the alert`).toBe(true);
            expect.soft(text.reached, `${where}: the text is uncovered`).toBe(true);
            expect.soft(text.scroll, `${where}: no scrolling to see the alert`).toEqual([0, 0]);
          } finally {
            await reader.close();
          }
        }
      } finally {
        await sharer?.close();
      }
    });
  }
});

// Issue #2861: at 200% text on a small phone the composer ran under the view
// tabs, whatever was open in it, and its text box had no width left. The log
// gives way now, and the composer stays between the channel's header and the
// tabs, scrolling inside itself when it must. In both layout fonts, since a
// line that wraps in one fits in the other. At 100% the composer is the one
// row it was, with 3.25rem kept for the log (6rem before issue #3646).
// Playwright takes a file's bytes as a Node Buffer, which web/ has no types for.
const nodeBuffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;
const smallNote = { name: 'a-long-file-name-for-a-note-on-a-phone.txt', mimeType: 'text/plain', buffer: nodeBuffer.from('x') };

// setText sets the page's font, and its text size as a share of 16 px.
// Through a constructed stylesheet, which style-src 'self' allows.
async function setText(page: Page, font: string, size: '100%' | '130%' | '150%' | '200%'): Promise<void> {
  const css = `html:root { --font: '${font}', sans-serif; font-size: ${size}; }`;
  const apply = (text: string) => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync(text);
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  };
  await page.addInitScript(apply, css);
  await page.evaluate(apply, css);
}

// expectComposerClear checks that the composer lies between the header above
// it and what is below it, that a tap at its centre reaches it, that its text
// box has room for words, and that its column has nothing to scroll.
async function expectComposerClear(composer: Locator, header: Locator, below: Locator, where: string): Promise<void> {
  await expect(async () => {
    const box = await boxOf(composer, `${where}: the composer`);
    const top = await boxOf(header, `${where}: the header`);
    const bottom = await boxOf(below, `${where}: what is below the composer`);
    expect(box.y, `${where}: the composer starts below the header`).toBeGreaterThanOrEqual(top.y + top.height - 0.5);
    expect(box.y + box.height, `${where}: the composer ends above what is below it`).toBeLessThanOrEqual(bottom.y + 0.5);
    const seen = await composer.evaluate((form) => {
      const reaches = (el: Element) => {
        const r = el.getBoundingClientRect();
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return at !== null && el.contains(at);
      };
      const text = form.querySelector('textarea');
      const send = form.querySelector('button[type="submit"]');
      const column = form.closest('.centre');
      if (text === null || send === null || column === null) throw new Error('no text box, Send or column');
      return { composer: reaches(form), text: reaches(text), send: reaches(send), textWidth: text.clientWidth, hidden: column.scrollHeight - column.clientHeight };
    });
    expect(seen, `${where}: a tap reaches the composer, its text box and Send`).toMatchObject({ composer: true, text: true, send: true });
    // It was 0 px wide at 200% before the fix.
    expect(seen.textWidth, `${where}: the text box has room for words`).toBeGreaterThan(32);
    expect(seen.hidden, `${where}: nothing in the column is below the tabs`).toBeLessThanOrEqual(1);
  }).toPass({ timeout: 10_000 });
}

for (const [size, options] of smallPhones) for (const font of layoutFonts) {
  test(`P2861 at ${size} the composer stays above the view tabs at 100% and 200% text (${font})`, async ({ meet, secrets, world }) => {
    test.setTimeout(150_000);
    const tag = `p2861-a-channel-with-a-long-name-${Date.now().toString(36)}`;
    const made = (await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' })) as { channel: { id: number } };
    const me = await member(world, tag, `${tag}-and-a-person-with-a-longer-one`);
    secrets.push(me.token);
    for (let i = 0; i < 8; i++) await post(world, me.token, tag, `Message ${String(i)}, long enough to wrap over two or more lines on a phone.`);
    const root = await post(world, me.token, tag, 'The root of a thread');
    await reply(world, me.token, tag, root.id, 'A reply in it');
    const { page } = await meet(options);
    await signIn(page, world, me.token, me.name);
    await openChannel(page, tag);
    const composer = page.getByRole('form', { name: 'Message composer' });
    const header = page.locator('.conversation-body > .conv-head');
    const tabs = mainNav(page);
    const log = page.getByRole('log', { name: 'Messages' });
    const text = composer.getByRole('textbox', { name: `Message #${tag}` });
    const files = composer.getByRole('list', { name: 'Files to send' });

    for (const textSize of ['100%', '200%'] as const) {
      const at = (state: string) => `${size}, ${font}, ${textSize}, ${state}`;
      await setText(page, font, textSize);
      await expect(page.locator('html')).toHaveCSS('font-size', textSize === '200%' ? '32px' : '16px');
      // A topic as well, at 200% only: the P3646 rows have one at 100%.
      if (textSize === '200%') {
        const topic = 'A topic with enough words in it to wrap on a small phone';
        await must(world, world.tokens.operator, 'PUT', `/v1/channels/${String(made.channel.id)}/topic`, { topic });
        await expect(header.getByText(topic, { exact: true })).toBeVisible();
      }
      await expectComposerClear(composer, header, tabs, at('empty'));
      const row = composer.locator('.composer-box');
      await expect(row, at('the composer is one row at 100% only')).toHaveCSS('flex-wrap', textSize === '200%' ? 'wrap' : 'nowrap');
      if (textSize === '100%') await expect(page.locator('.conversation-feed > .log-wrap'), at('the log keeps its least height')).toHaveCSS('min-height', '52px');

      // A message's menu: the sheet ends above the composer.
      const more = log.getByRole('button', { name: /^More actions for / }).last();
      await more.focus();
      await page.keyboard.press('Enter');
      const menu = page.getByRole('menu', { name: /^More actions for / });
      await expect(menu).toBeVisible();
      await expectComposerClear(composer, header, tabs, at('a menu open'));
      const sheet = await boxOf(menu, 'the menu');
      expect(sheet.y + sheet.height, at('the menu ends above the composer')).toBeLessThanOrEqual((await boxOf(composer, 'the composer')).y + 0.5);
      await page.keyboard.press('Escape');
      await expect(menu).toHaveCount(0);

      await text.fill(Array.from({ length: 12 }, (_, i) => `line ${String(i)}`).join('\n'));
      await expectComposerClear(composer, header, tabs, at('a long draft'));
      await text.fill('');

      await composer.getByLabel('Choose files').setInputFiles(smallNote);
      const remove = files.getByRole('button', { name: /^Remove/ });
      await expect(remove).toBeVisible();
      await expectComposerClear(composer, header, tabs, at('an attachment'));
      await expectUncovered(page, remove, at('Remove, in the attachment'));
      await remove.click();
      await expect(files).toHaveCount(0);

      // Up in an empty composer edits the last message, in its row.
      await text.press('ArrowUp');
      const editor = log.getByRole('textbox', { name: /^Edit/ });
      await expect(editor).toBeFocused();
      await expectComposerClear(composer, header, tabs, at('an edit open'));
      await page.keyboard.press('Escape');
      await expect(editor).toHaveCount(0);

      // A reader who has scrolled back, so the Jump to latest cue shows, picks
      // people to whisper to and types line after line: each takes some of the
      // log's last pixels. A log with no height at all counted no newer
      // messages, and the cue came and went until React stopped the page.
      // At 200% only: the P3646 rows do this at 100%.
      if (textSize === '200%') {
        await log.evaluate((el) => { el.scrollTop = 0; });
        await expect(page.getByRole('button', { name: /^Jump to latest/ })).toHaveCount(1);
        const audience = composer.getByRole('combobox', { name: 'To:' });
        await audience.selectOption({ label: 'Whisper to…' });
        const people = composer.getByRole('group', { name: 'Whisper to' });
        await expect(people).toBeVisible();
        const whisper = composer.locator('textarea');
        for (let lines = 1; lines <= 6; lines++) {
          await whisper.fill(Array.from({ length: lines }, (_, i) => `line ${String(i)}`).join('\n'));
          await expectComposerClear(composer, header, tabs, at(`whispering ${String(lines)} lines over a log read back`));
        }
        await whisper.fill('');
        await audience.selectOption({ label: `#${tag}` });
        await expect(people).toHaveCount(0);
        await composer.getByRole('button', { name: 'Add emoji' }).click();
        const picker = page.getByRole('searchbox', { name: 'Search emoji' });
        await expect(picker).toBeVisible();
        await expectComposerClear(composer, header, tabs, at('the emoji picker open'));
        await picker.press('Escape');
        await expect(picker).toHaveCount(0);
      }

      // A reply is written in the thread, which covers Chat on a phone.
      const opener = log.getByRole('button', { name: '1 reply', exact: true });
      await opener.focus();
      await page.keyboard.press('Enter');
      const thread = page.getByRole('region', { name: /^Thread around / });
      await expect(thread).toBeVisible();
      const pane = await boxOf(thread, 'the thread');
      expect(pane.y + pane.height, at('the thread ends above the tabs')).toBeLessThanOrEqual((await boxOf(tabs, 'the tabs')).y + 0.5);
      const answer = thread.getByRole('textbox', { name: /^Reply to / });
      await answer.fill('A reply');
      await expectUncovered(page, answer, at('the reply box'));
      await expectUncovered(page, thread.getByRole('button', { name: 'Send reply' }), at('Send reply'));
      await answer.fill('');
      await thread.getByRole('button', { name: 'Close thread' }).click();
      await expect(thread).toHaveCount(0);
      await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
      await expectFits(page, at('at the end'));
    }
  });
}

for (const [size, options] of smallPhones) test(`P2861 at ${size} and 200% text a direct message's composer stays above the view tabs`, async ({ meet, secrets, world }) => {
  const tag = `p2861-dm-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [tag] });
  secrets.push(code);
  const readerName = `${tag}-reader`;
  const peerName = `${tag}-a-peer-with-a-long-name`;
  const reader = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: readerName, password: accountPassword });
  const peer = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: peerName, password: accountPassword });
  secrets.push(reader.token, peer.token);
  await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  const { page } = await meet(options);
  await page.goto(world.appUrl);
  await signInWithPassword(page, readerName);
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: peerName, exact: true }).tap();
  const composer = page.locator('form.dm-composer');
  await composer.locator('input[type="file"]').setInputFiles(smallNote);
  await expect(composer.getByRole('button', { name: /^Remove/ })).toBeVisible();
  for (const font of layoutFonts) {
    await setText(page, font, '200%');
    await expect(page.locator('html')).toHaveCSS('font-size', '32px');
    await expectComposerClear(composer, page.locator('.dm-header'), mainNav(page), `${size}, ${font}, a direct message with a file`);
    await expectUncovered(page, composer.getByRole('button', { name: /^Remove/ }), `${size}, ${font}, Remove`);
  }
});

// In voice at this size the strip takes three rows and leaves little: the log
// gives way below the 3.25rem it keeps at 100%, so the composer is in view.
test('P2861 at 390×844 and 200% text the composer stays above the voice strip', async ({ meet, secrets, world }) => {
  const channel = `p2861-voice-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
  const me = await member(world, channel, `${channel}-me`);
  secrets.push(me.token);
  await post(world, me.token, channel, 'A message to read in voice');
  const { page } = await meet(phoneSizes[2][1]);
  await servePresence(page, world, me.token, channel, []);
  // The session stays pending, so the strip shows without LiveKit (#2604).
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: 'Join voice' }).click();
    await showView(page, 'Chat');
    await expect(voice.getByRole('button', { name: 'Leave voice' })).toBeVisible();
    for (const font of layoutFonts) {
      await setText(page, font, '200%');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');
      await expectComposerClear(page.getByRole('form', { name: 'Message composer' }), page.locator('.conversation-body > .conv-head'), page.locator('.dock'), `390×844, ${font}, in voice`);
    }
  } finally {
    release();
  }
});

// At the ordinary text size a composer with files, the emoji picker, the
// whisper list or suggestions was taller than what the log's 6rem left, and
// ran under the view tabs, out of voice and in it (issue #3646). Now the log
// gives way down to a line, the list above the box scrolls, and the box stays
// in reach. The channel has a topic that wraps.
const grownFiles = Array.from({ length: 10 }, (_, i) => ({ ...smallNote, name: `a-long-file-name-for-note-${String(i)}.txt` }));
const draftOf = (lines: number) => Array.from({ length: lines }, (_, i) => `line ${String(i)}`).join('\n');

for (const [size, options] of [...smallPhones, phoneSizes[2]] as const) for (const font of layoutFonts) {
  test(`P3646 at ${size} a composer that has grown stays above what is below it (${font})`, async ({ meet, secrets, world }) => {
    test.setTimeout(120_000);
    const tag = `p3646-a-long-name-${Date.now().toString(36)}`;
    const made = (await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' })) as { channel: { id: number } };
    const topic = 'A topic with enough words in it to wrap on a small phone, and on a larger one';
    await must(world, world.tokens.operator, 'PUT', `/v1/channels/${String(made.channel.id)}/topic`, { topic });
    const me = await member(world, tag, `${tag}-me`);
    secrets.push(me.token);
    for (const n of [1, 2, 3, 4, 5]) secrets.push((await member(world, tag, `${tag}-person-with-a-long-name-${String(n)}`)).token);
    for (let i = 0; i < 12; i++) await post(world, me.token, tag, `Message ${String(i)}, long enough to wrap over two or more lines on a phone.`);
    const root = await post(world, me.token, tag, 'The root of a thread');
    await reply(world, me.token, tag, root.id, 'A reply in it');
    const { page } = await meet(options);
    await servePresence(page, world, me.token, tag, []);
    // The session stays pending, so the strip shows without LiveKit (#2604).
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    try {
      await signIn(page, world, me.token, me.name);
      await setText(page, font, '100%');
      await openChannel(page, tag);
      const composer = page.getByRole('form', { name: 'Message composer' });
      const header = page.locator('.conversation-body > .conv-head');
      await expect(header.getByText(topic, { exact: true })).toBeVisible();
      const log = page.getByRole('log', { name: 'Messages' });
      const text = composer.locator('textarea');
      const audience = composer.getByRole('combobox', { name: 'To:' });
      const files = composer.getByRole('list', { name: 'Files to send' });
      const jump = page.getByRole('button', { name: /^Jump to latest/ });

      for (const place of ['out of voice', 'in voice'] as const) {
        const at = (state: string) => `${size}, ${font}, ${place}, ${state}`;
        if (place === 'in voice') {
          await showView(page, 'Voice');
          await page.getByRole('region', { name: 'Voice', exact: true }).getByRole('button', { name: 'Join voice' }).click();
          await showView(page, 'Chat');
          await expect(page.locator('.dock').getByRole('button', { name: 'Leave voice' })).toBeVisible();
        }
        const below = place === 'in voice' ? page.locator('.dock') : mainNav(page);
        const clear = async (state: string) => {
          await expectComposerClear(composer, header, below, at(state));
          // A line of a message and the log's padding.
          expect((await boxOf(log, 'the log')).height, at(`${state}: the log keeps a height`)).toBeGreaterThanOrEqual(43.5);
        };

        // Read back, so the Jump to latest cue wants a part of the log too.
        await log.evaluate((el) => { el.scrollTop = 0; });
        await expect(jump).toHaveCount(1);
        await composer.getByLabel('Choose files').setInputFiles(grownFiles);
        const remove = files.getByRole('button', { name: /^Remove/ });
        await expect(remove).toHaveCount(grownFiles.length);
        await clear('ten files');
        await text.fill(draftOf(14));
        await clear('ten files and a long draft');
        await text.fill('');
        await remove.last().scrollIntoViewIfNeeded();
        await expectUncovered(page, remove.last(), at('Remove, of the tenth file'));
        while (await remove.count() > 1) await remove.first().click();
        await clear('a file under a topic that wraps');

        // Up in an empty composer edits the last message, in its row.
        await log.evaluate((el) => { el.scrollTop = el.scrollHeight; });
        await text.press('ArrowUp');
        const editor = log.getByRole('textbox', { name: /^Edit/ });
        await expect(editor).toBeFocused();
        await clear('an edit open and a file');
        await page.keyboard.press('Escape');
        await expect(editor).toHaveCount(0);
        await remove.click();
        await expect(files).toHaveCount(0);

        await log.evaluate((el) => { el.scrollTop = 0; });
        await expect(jump).toHaveCount(1);
        await composer.getByRole('button', { name: 'Add emoji' }).click();
        const picker = page.getByRole('searchbox', { name: 'Search emoji' });
        await expect(picker).toBeVisible();
        await expect(composer.locator('.emoji-cell').first()).toBeVisible();
        await clear('the emoji picker open');
        const cell = composer.locator('.emoji-cell').last();
        await cell.scrollIntoViewIfNeeded();
        await expectUncovered(page, cell, at('the last emoji'));
        await picker.press('Escape');
        await expect(picker).toHaveCount(0);

        // Each line takes some of the log's last pixels: the cue must not come
        // and go with them (see the P2861 rows).
        await audience.selectOption({ label: 'Whisper to…' });
        await expect(composer.getByRole('group', { name: 'Whisper to' })).toBeVisible();
        for (const lines of [1, 2, 3, 4, 6, 14]) {
          await text.fill(draftOf(lines));
          await clear(`whispering ${String(lines)} lines over a log read back`);
          const gone = await page.evaluate(async () => {
            let missed = 0;
            for (let i = 0; i < 20; i++) {
              await new Promise((resolve) => { requestAnimationFrame(resolve); });
              if (document.querySelector('.log-wrap > .jump') === null) missed++;
            }
            return missed;
          });
          expect(gone, at(`the Jump to latest cue stays, ${String(lines)} lines`)).toBe(0);
        }
        await text.fill('');
        await audience.selectOption({ label: `#${tag}` });

        // The option the arrow keys are on is in view, in a list that scrolls.
        await text.pressSequentially(':smi');
        const options = composer.locator('.emoji-suggestions li');
        await expect(options.first()).toBeVisible();
        await clear('emoji suggestions');
        const count = await options.count();
        for (let i = 1; i <= count; i++) {
          // Not expectUncovered, which scrolls to what it checks.
          const inView = await composer.locator('.emoji-suggestions li[aria-selected="true"]').evaluate((el) => {
            const r = el.getBoundingClientRect();
            return [r.top + 1, r.bottom - 1].every((y) => el.contains(document.elementFromPoint(r.left + r.width / 2, y)));
          });
          expect(inView, at(`suggestion ${String(i)} of ${String(count)} is in view`)).toBe(true);
          await text.press('ArrowDown');
        }
        await text.fill('');

        // In voice a long draft under a tall header can take more than there
        // is. The column scrolls then, and both stay in reach.
        await text.fill(draftOf(14));
        if (place === 'out of voice') await expectComposerClear(composer, header, below, at('a long draft'));
        await expectUncovered(page, text, at('the text box, a long draft'));
        await expectUncovered(page, composer.getByRole('button', { name: 'Send', exact: true }), at('Send, a long draft'));
        await text.fill('');

        // A reply is written in the thread, which covers Chat on a phone. What
        // the composer holds is there again after it.
        await composer.getByLabel('Choose files').setInputFiles(grownFiles.slice(0, 3));
        await expect(remove).toHaveCount(3);
        const opener = log.getByRole('button', { name: '1 reply', exact: true });
        await opener.focus();
        await page.keyboard.press('Enter');
        const thread = page.getByRole('region', { name: /^Thread around / });
        const answer = thread.getByRole('textbox', { name: /^Reply to / });
        await answer.fill('A reply');
        await expectUncovered(page, answer, at('the reply box'));
        await expectUncovered(page, thread.getByRole('button', { name: 'Send reply' }), at('Send reply'));
        await answer.fill('');
        await thread.getByRole('button', { name: 'Close thread' }).click();
        await expect(thread).toHaveCount(0);
        await clear('three files, after a reply');
        while (await remove.count() > 0) await remove.first().click();
        await expect(files).toHaveCount(0);
      }
    } finally {
      release();
    }
  });
}

for (const [size, options] of smallPhones) test(`P3646 at ${size} a direct message's composer with files stays above the view tabs`, async ({ meet, secrets, world }) => {
  const tag = `p3646-dm-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [tag] });
  secrets.push(code);
  const readerName = `${tag}-reader`;
  const peerName = `${tag}-a-peer-with-a-long-name`;
  const reader = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: readerName, password: accountPassword });
  const peer = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: peerName, password: accountPassword });
  secrets.push(reader.token, peer.token);
  await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  const { page } = await meet(options);
  await page.goto(world.appUrl);
  await signInWithPassword(page, readerName);
  await expect(statusLine(page)).toContainText('Connected');
  await showView(page, 'Channels');
  await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: peerName, exact: true }).tap();
  const composer = page.locator('form.dm-composer');
  const remove = composer.getByRole('button', { name: /^Remove/ });
  for (const [i, file] of grownFiles.slice(0, 6).entries()) {
    await composer.locator('input[type="file"]').setInputFiles(file);
    await expect(remove).toHaveCount(i + 1);
  }
  for (const font of layoutFonts) {
    await setText(page, font, '100%');
    await expectComposerClear(composer, page.locator('.dm-header'), mainNav(page), `${size}, ${font}, a direct message with six files`);
    expect((await boxOf(page.locator('.dm-log'), 'the messages')).height, `${size}, ${font}: the messages keep a height`).toBeGreaterThanOrEqual(43.5);
    await remove.last().scrollIntoViewIfNeeded();
    await expectUncovered(page, remove.last(), `${size}, ${font}, Remove, of the sixth file`);
  }
});

// ---------------------------------------------------------------- issue #3781

// In a wide window a direct message conversation was as tall as its messages,
// and so was the page: the box to write in was under the window, and the
// conversation opened at its oldest message.
//
// longDm opens a conversation of 100 messages. The server takes 20 sends at
// once from one person, so the history is answered here, a page at a time as
// the server pages it; the conversation, its members and what the test sends
// are real.
async function longDm(page: Page, world: World, secrets: string[], tag: string) {
  await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [tag] });
  secrets.push(code);
  const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
  const me = await redeem(`${tag}-me`);
  const peer = await redeem(`${tag}-peer`);
  secrets.push(me.token, peer.token);
  const { conversation } = await ok(world, me.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
  const all: DMMessageV1[] = Array.from({ length: 100 }, (_, i) => ({
    schema: 'conch.dm_message.v1', id: i + 1, conversation_id: conversation.id, revision: i + 1,
    author_id: (i % 3 === 0 ? me : peer).principal.id, created_at: new Date(Date.UTC(2026, 9, 1, 0, i)).toISOString(),
    body: `Message ${String(i + 1)} ${'words '.repeat(i % 7 === 0 ? 40 : 3)}`,
  }));
  await page.route(/\/v1\/dms\/\d+\/messages\?/, async (route) => {
    if (route.request().method() !== 'GET') return route.fallback();
    const query = new URL(route.request().url()).searchParams;
    const before = Number(query.get('before') ?? all.length + 1);
    const messages = all.filter((m) => m.id < before).slice(-Number(query.get('limit'))).reverse();
    const oldest = messages.at(-1)?.id ?? 1;
    const answer: ListDMMessagesResponseV1 = { order: 'desc', messages, ...(oldest > 1 ? { next_before: oldest } : {}) };
    expect(listDMMessagesResponseV1(answer), 'the faked history').toEqual([]);
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(answer) });
  });
  await page.goto(world.appUrl);
  await signInWithPassword(page, me.principal.name);
  await expect(statusLine(page)).toContainText('Connected');
  const open = async () => {
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.principal.name}\\b`) }).click();
    await expect(page.locator('.dm-log li[data-message]')).toHaveCount(50);
  };
  return { me, peer, open, log: page.locator('.dm-log') };
}

// expectDmHolds checks that the messages scroll and the page does not, that
// the box to write in is in the window, and that the log is at its newest
// message. Only where tight says so, at 200% text with the voice panel open,
// may the page be taller than the window, and only once the header, the box
// and the panel have left the log no more than its least height: by what they
// need, never by the messages.
async function expectDmHolds(page: Page, where: string, tight = false): Promise<void> {
  await expect(async () => {
    const at = await page.evaluate(() => {
      const log = document.querySelector<HTMLElement>('.dm-log');
      const composer = document.querySelector('.dm-composer');
      const dock = document.querySelector('.dock');
      if (log === null || composer === null || dock === null) throw new Error('no conversation');
      const box = composer.getBoundingClientRect();
      return {
        page: document.documentElement.scrollHeight, window: window.innerHeight,
        least: log.offsetHeight <= Math.ceil(parseFloat(getComputedStyle(log).minHeight)),
        scrolls: log.scrollHeight - log.clientHeight, toEnd: log.scrollHeight - log.clientHeight - log.scrollTop,
        top: box.top, bottom: box.bottom, dock: dock.getBoundingClientRect().top,
      };
    });
    if (!(tight && at.least)) expect(at.page, `${where}: the page is ${String(at.page)} px tall in a ${String(at.window)} px window`).toBeLessThanOrEqual(at.window + 1);
    expect(at.scrolls, `${where}: the messages scroll`).toBeGreaterThan(500);
    expect(at.toEnd, `${where}: px below the newest messages in view`).toBeLessThanOrEqual(1);
    expect(at.top, `${where}: the box to write in starts in the window`).toBeGreaterThanOrEqual(0);
    expect(at.bottom, `${where}: the box to write in ends in the window`).toBeLessThanOrEqual(at.window + 0.5);
    expect(at.bottom, `${where}: the box to write in ends above the voice panel`).toBeLessThanOrEqual(at.dock + 1);
  }).toPass({ timeout: 5000 });
}

const dmWindows = [[1440, 900], [1024, 700], [800, 600]] as const;

test('P3781 a long direct message scrolls in the page, with the box to write in in the window', async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  const tag = `p3781-${Date.now().toString(36)}`;
  const { me, open } = await longDm(page, world, secrets, tag);
  const eachSize = async (place: string, tight = false) => {
    for (const [width, height] of dmWindows) {
      await page.setViewportSize({ width, height });
      await expectDmHolds(page, `${String(width)}×${String(height)}, ${place}`, tight);
    }
  };
  await open();
  await eachSize('in a browser');
  for (const font of layoutFonts) {
    await setText(page, font, '200%');
    await eachSize(`200% text, ${font}`);
  }
  await setText(page, layoutFonts[0], '100%');
  await drawDesktopStrip(page);
  await eachSize("under the desktop app's strip");

  // The session stays pending, so the panel is open without LiveKit (#2604).
  await servePresence(page, world, me.token, tag, []);
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await page.reload();
    await expect(statusLine(page)).toContainText('Connected');
    await openChannel(page, tag);
    await page.getByRole('button', { name: 'Join voice' }).first().click();
    await expect(page.getByRole('button', { name: 'Leave voice' })).toBeVisible();
    await open();
    await eachSize('in voice');
    for (const font of layoutFonts) {
      await setText(page, font, '200%');
      await eachSize(`in voice, ${font}, 200% text`, true);
    }
  } finally {
    release();
  }
});

// The way back to the newest message takes its room from the messages, as in a
// channel: never from the box to write in, and it doesn't come and go.
for (const [size, options] of [...smallPhones, phoneSizes[2], ['1280×800', { viewport: { width: 1280, height: 800 } }]] as const) {
  test(`P3878 at ${size} the cue for newer direct messages fits beside the box to write in`, async ({ meet, secrets, world }) => {
    test.setTimeout(90_000);
    const { page } = await meet(options);
    const { open, log } = await longDm(page, world, secrets, `p3878-a-long-name-${Date.now().toString(36)}`);
    const phone = size !== '1280×800';
    if (phone) await showView(page, 'Channels');
    await open();
    const cue = page.getByRole('button', { name: /^Jump to latest/ });
    const composer = page.locator('.dm-composer');
    const files = composer.getByRole('button', { name: /^Remove/ });
    for (const font of layoutFonts) for (const text of ['100%', '200%'] as const) {
      await setText(page, font, text);
      await log.evaluate((el) => { el.scrollTop = el.scrollHeight / 2; });
      const fits = async (what: string) => {
        const where = `${size}, ${font}, ${text}, ${what}`;
        await expect(cue, where).toBeVisible();
        await expectUncovered(page, cue, `${where}: the cue`);
        if (phone) await expectComposerClear(composer, page.locator('.dm-header'), mainNav(page), where);
        else await expectUncovered(page, composer.getByRole('textbox'), `${where}: the text box`);
        const [list, button, box] = [await boxOf(log, 'the messages'), await boxOf(cue, 'the cue'), await boxOf(composer, 'the composer')];
        expect(list.height, `${where}: the messages keep a height`).toBeGreaterThan(20);
        expect(button.y, `${where}: the cue is under the messages`).toBeGreaterThanOrEqual(list.y + list.height - 0.5);
        expect(button.y + button.height, `${where}: the cue is over the composer`).toBeLessThanOrEqual(box.y + 0.5);
        const changes = await cue.evaluate(async (el) => {
          let seen = 0;
          const watch = new MutationObserver((records) => { seen += records.length; });
          watch.observe(el.parentElement ?? el, { childList: true });
          for (let n = 0; n < 20; n++) await new Promise((done) => { requestAnimationFrame(done); });
          watch.disconnect();
          return seen;
        });
        expect(changes, `${where}: the cue comes and goes`).toBe(0);
      };
      await fits('nothing written');
      await composer.getByRole('textbox').fill(draftOf(8));
      await composer.locator('input[type="file"]').setInputFiles(grownFiles[0] ?? []);
      await expect(files).toHaveCount(1);
      await fits('a long draft and a file');
      await files.click();
      await composer.getByRole('textbox').fill('');
    }
  });
}

// The strip, the account notice and the header can take the whole column of the
// smallest phone. A log without a height showed nothing, and what came in
// counted as read all the same.
test('P3878 at 320×568, in voice and 200% text, a direct message keeps a part of its log, and is read once it is seen', async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const tag = `p3878-voice-${Date.now().toString(36)}`;
  await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: tag });
  const made = await member(world, tag, `${tag}-me`);
  const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 1, landing_channels: [tag] });
  secrets.push(made.token, code);
  // A password set by a link of someone else: the notice says so.
  await enrollPassword(world, made, (secret) => { secrets.push(secret); });
  const me = await ok(world, '', 'POST', '/v1/login', loginResponseV1, { name: made.name, password: accountPassword });
  if (me.next !== 'signed_in') throw new Error('no sign-in of their own');
  const { principal: peer, token: peerToken } = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: `${tag}-peer`, password: accountPassword });
  secrets.push(me.token, peerToken);
  const { conversation } = await ok(world, me.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.id });
  const messages = `/v1/dms/${String(conversation.id)}/messages`;
  for (let n = 1; n <= 12; n++) await ok(world, me.token, 'POST', messages, postDMMessageResponseV1, { body: `Message ${String(n)}, long enough to wrap on a phone`, client_nonce: `${tag}-${String(n)}` });
  const { page } = await meet(smallPhones[1][1]);
  await servePresence(page, world, me.token, tag, []);
  // The session stays pending, so the strip shows without LiveKit (#2604).
  let release = () => {};
  const grant = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/voice/session', async (route) => {
    await grant;
    await route.abort().catch(() => undefined);
  });
  try {
    await page.goto(world.appUrl);
    await signInWithPassword(page, made.name);
    await expect(statusLine(page)).toContainText('Connected');
    await openChannel(page, tag);
    await showView(page, 'Voice');
    await page.getByRole('region', { name: 'Voice', exact: true }).getByRole('button', { name: 'Join voice' }).click();
    await showView(page, 'Channels');
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: new RegExp(`^${peer.name}\\b`) }).click();
    const log = page.locator('.dm-log');
    await expect(log.locator('li[data-message]')).toHaveCount(12);
    await expect(page.locator('.account-notice').filter({ visible: true })).toHaveCount(1);
    for (const font of layoutFonts) {
      await setText(page, font, '200%');
      const where = `320×568, 200% text, ${font}, in voice`;
      await expect.poll(async () => (await boxOf(log, 'the messages')).height, { message: `${where}: the messages keep a height` }).toBeGreaterThanOrEqual(23.5);
      await log.evaluate((el) => { el.scrollTop = 0; });
      const marks: string[] = [];
      const count = (request: PageRequest) => { if (request.url().endsWith('/read-state')) marks.push(request.url()); };
      page.on('request', count);
      await ok(world, peerToken, 'POST', messages, postDMMessageResponseV1, { body: `Received in ${font}`, client_nonce: crypto.randomUUID() });
      const cue = page.getByRole('button', { name: /^Jump to latest/ });
      await expect(cue, where).toBeAttached();
      await expect(log.getByText(`Received in ${font}`)).toBeAttached();
      expect(marks, `${where}: read before it is seen`).toEqual([]);
      await expectUncovered(page, cue, `${where}: the cue`);
      await cue.click();
      await expect.poll(() => marks.length, { message: `${where}: read once it is seen` }).toBe(1);
      await expectUncovered(page, page.locator('.dm-composer').getByRole('textbox'), `${where}: the text box`);
      page.off('request', count);
    }
  } finally {
    release();
  }
});

test('P3781 what takes room in a direct message takes it from the messages, and older ones keep the place', async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const { page } = await meet({ viewport: { width: 1024, height: 700 } });
  const { me, peer, open, log } = await longDm(page, world, secrets, `p3781-room-${Date.now().toString(36)}`);
  await open();
  await expectDmHolds(page, 'opened');
  const composer = page.locator('.dm-composer');
  const text = composer.getByRole('textbox');

  // A longer draft and files.
  const files = composer.getByRole('button', { name: /^Remove/ });
  await text.fill(draftOf(8));
  for (const [i, file] of grownFiles.slice(0, 3).entries()) {
    await composer.locator('input[type="file"]').setInputFiles(file);
    await expect(files).toHaveCount(i + 1);
  }
  await expectDmHolds(page, 'a draft with three files');
  while (await files.count() > 0) await files.first().click();

  // A send that failed is a row of the list.
  await page.route(/\/v1\/dms\/\d+\/messages$/, (route) => route.abort());
  await text.fill('This one fails');
  await text.press('Enter');
  await expect(log.getByRole('button', { name: 'Discard' })).toBeVisible();
  await expectDmHolds(page, 'a failed send');
  await log.getByRole('button', { name: 'Discard' }).click();

  // Message 100 is the reader's own: its editor is in the list.
  const newest = log.locator('li[data-message]').last();
  await newest.hover();
  await newest.getByRole('button', { name: /^More actions/ }).click();
  await page.getByRole('menuitem', { name: 'Edit' }).click();
  await expect(newest.getByLabel('Edit message')).toBeFocused();
  await expectDmHolds(page, 'a message being edited');
  await newest.getByRole('button', { name: 'Cancel' }).click();

  // Older messages: the one at the top of the view stays where it was.
  const first = log.locator('li[data-message$=":51"]');
  await expect(newest.getByLabel('Edit message')).toHaveCount(0);
  await log.hover();
  await expect(async () => {
    await page.mouse.wheel(0, -10_000);
    expect(await log.evaluate((el) => el.scrollTop)).toBe(0);
  }).toPass({ timeout: 5000 });
  const before = await boxOf(first, 'message 51');
  await log.getByRole('button', { name: 'Load earlier messages' }).click();
  await expect(log.locator('li[data-message]')).toHaveCount(100);
  await expect.poll(async () => Math.abs((await boxOf(first, 'message 51')).y - before.y), { message: 'message 51 moved, in px' }).toBeLessThanOrEqual(1);
  // And in a window of another height it still does.
  await page.setViewportSize({ width: 1024, height: 600 });
  await expect.poll(async () => Math.abs((await boxOf(first, 'message 51')).y - before.y), { message: 'message 51 moved, in px' }).toBeLessThanOrEqual(1);
  await page.setViewportSize({ width: 1024, height: 700 });

  // The notice of a block stands over the list.
  await expect(async () => {
    await page.mouse.wheel(0, 20_000);
    expect(await log.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(1);
  }).toPass({ timeout: 5000 });
  await must(world, me.token, 'PUT', `/v1/blocks/${String(peer.principal.id)}`);
  const notice = page.locator('.dm-transcript > .banner');
  await expect(notice).toBeVisible();
  await expect(async () => {
    const at = await boxOf(notice, 'the notice');
    const list = await boxOf(log, 'the messages');
    expect(at.y + at.height, 'the notice is over the messages').toBeLessThanOrEqual(list.y + 0.5);
    const end = await log.evaluate((el) => ({ below: el.scrollHeight - el.clientHeight - el.scrollTop, page: document.documentElement.scrollHeight - window.innerHeight }));
    expect(end.page, 'the page with a notice, px over the window').toBeLessThanOrEqual(1);
    expect(end.below, 'px below the newest messages in view').toBeLessThanOrEqual(1);
  }).toPass({ timeout: 10_000 });
});

// The search inside a direct message put its results over the messages at
// their full height: six made the page taller than a 700 px window (issue
// #3788). In a wide window the results scroll now, as the messages do.
test('P3788 many results of a search in a direct message scroll in the page, and the keyboard reaches them all', async ({ meet, secrets, world }) => {
  test.setTimeout(90_000);
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  const { peer, open, log } = await longDm(page, world, secrets, `p3788-${Date.now().toString(36)}`);
  // The words searched for say how many matches there are.
  await page.route(/\/v1\/dms\/\d+\/search\?/, async (route) => {
    const url = new URL(route.request().url());
    const words = url.searchParams.get('q') ?? '';
    if (words === 'fails') return route.fulfill({ status: 500, contentType: 'application/json', body: '{}' });
    const newest = Number(url.searchParams.get('before') ?? Number(words) + 1) - 1;
    const messages: DMMessageV1[] = Array.from({ length: Math.min(newest, 50) }, (_, i) => ({
      schema: 'conch.dm_message.v1', id: newest - i, conversation_id: Number(url.pathname.split('/')[3]), revision: 1,
      author_id: peer.principal.id, created_at: new Date(Date.UTC(2026, 9, 1, 0, newest - i)).toISOString(),
      body: `Match ${String(newest - i)} ${'words '.repeat(i % 7 === 3 ? 40 : 3)}`,
    }));
    const answer: SearchDMMessagesResponseV1 = { messages, ...(newest > 50 ? { next_before: newest - 49 } : {}) };
    expect(searchDMMessagesResponseV1(answer), 'the faked results').toEqual([]);
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(answer) });
  });
  await open();
  await page.locator('.dm-search-button').click();
  const search = page.getByRole('region', { name: 'Search this conversation' });
  const results = search.getByRole('list', { name: 'Search results' });
  const rows = results.getByRole('listitem');
  const find = async (words: string) => {
    await search.getByRole('searchbox').fill(words);
    await search.getByRole('button', { name: 'Search', exact: true }).click();
  };
  const hidden = (list: Locator) => list.evaluate((el) => el.scrollHeight - el.clientHeight);

  for (const place of clientPlaces) {
    if (place === "under the desktop app's strip") await drawDesktopStrip(page);
    for (const [width, height] of dmWindows) {
      await page.setViewportSize({ width, height });
      const where = `${String(width)}×${String(height)}, ${place}`;
      for (const count of [100, 6]) {
        await find(String(count));
        await expect(rows).toHaveCount(Math.min(count, 50));
        await expectDmHolds(page, `${where}, ${String(count)} matches`);
        await expectUncovered(page, search.getByRole('button', { name: 'Close search' }), `${where}: Close search`);
        await expectUncovered(page, rows.first(), `${where}: the newest match`);
        if (count === 100) {
          expect(await hidden(results), `${where}: the results scroll`).toBeGreaterThan(500);
          await expectUncovered(page, search.getByRole('button', { name: 'More results' }), `${where}: More results`);
        }
      }
      // What was right before stays: one match is whole, and the messages have
      // the room it does not need. So have they beside no match and an error.
      await find('1');
      await expect(rows).toHaveCount(1);
      await expectDmHolds(page, `${where}, one match`);
      expect(await hidden(results), `${where}: one match is whole`).toBeLessThanOrEqual(1);
      for (const [words, line] of [['0', 'Nothing found for “0”.'], ['fails', 'Search failed. Try again.']] as const) {
        await find(words);
        await expect(search.getByText(line)).toBeVisible();
        await expectDmHolds(page, `${where}, ${line}`);
      }
      const gap = (await boxOf(log, 'the messages')).y - await search.evaluate((el) => el.getBoundingClientRect().bottom);
      expect(Math.abs(gap), `${where}: px between the search and the messages`).toBeLessThanOrEqual(1);
    }
  }

  // By keyboard alone, from the box: the list is a stop after Close search and
  // scrolls to its last row, and More results is the next stop.
  const inList = (row: Locator) => row.evaluate((el) => {
    const list = el.parentElement?.getBoundingClientRect();
    const box = el.getBoundingClientRect();
    return list !== undefined && box.top >= list.top - 1 && box.bottom <= list.bottom + 1;
  });
  await find('100');
  await expect(rows).toHaveCount(50);
  await search.getByRole('searchbox').press('Enter');
  await search.getByRole('button', { name: 'Close search' }).focus();
  await page.keyboard.press('Tab');
  await expect(results).toBeFocused();
  await page.keyboard.press('End');
  await expect.poll(() => inList(rows.last()), { message: 'the last match of the first page is in view' }).toBe(true);
  await page.keyboard.press('Tab');
  await expect(search.getByRole('button', { name: 'More results' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(rows).toHaveCount(100);
  await results.focus();
  await page.keyboard.press('End');
  await expect(rows.last()).toContainText('Match 1 ');
  await expect.poll(() => inList(rows.last()), { message: 'the last match is in view' }).toBe(true);
  // Another search starts at its newest match.
  await find('80');
  await expect(rows.first()).toContainText('Match 80 ');
  expect(await results.evaluate((el) => el.scrollTop), 'the new results start at the top').toBe(0);
  await results.focus();
  await page.keyboard.press('Escape');
  await expect(search).toHaveCount(0);
});

// At 200% text the top bar was wider than these phones: Settings and the voice
// state were past the edge, where nothing scrolls, and so was Call in a direct
// message. In voice the strip took so many rows that Leave voice ended under
// the view tabs (issue #3647).
//
// expectWhole checks that a control is wholly on the screen as it is, with
// nothing scrolled to it, takes a 44 px touch, and is what a tap reaches.
async function expectWhole(page: Page, control: Locator, what: string): Promise<void> {
  await expect(async () => {
    const box = await boxOf(control, what);
    const screen = page.viewportSize();
    if (screen === null) throw new Error('the page has no window');
    expect(box.x, `${what} starts on the screen`).toBeGreaterThanOrEqual(-0.5);
    expect(box.x + box.width, `${what} ends on the screen`).toBeLessThanOrEqual(screen.width + 0.5);
    expect(box.y, `${what} starts on the screen`).toBeGreaterThanOrEqual(-0.5);
    expect(box.y + box.height, `${what} ends on the screen`).toBeLessThanOrEqual(screen.height + 0.5);
    expect(Math.min(box.width, box.height), `${what} takes a 44 px touch`).toBeGreaterThanOrEqual(43.5);
    const reached = await control.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return at !== null && el.contains(at);
    });
    expect(reached, `a tap reaches ${what}`).toBe(true);
  }).toPass({ timeout: 10_000 });
}

// expectWords checks that text is on screen and fits inside its box.
async function expectWords(page: Page, part: Locator, what: string, inside?: Locator, inset = 0): Promise<void> {
  await expect(async () => {
    const box = await boxOf(part, what);
    expect(box.x, `${what} starts on the screen`).toBeGreaterThanOrEqual(-0.5);
    expect(box.x + box.width, `${what} ends on the screen`).toBeLessThanOrEqual((page.viewportSize()?.width ?? 0) + 0.5);
    expect(await part.evaluate((el) => el.scrollWidth - el.clientWidth), `${what} is not cut short`).toBeLessThanOrEqual(1);
    if (inside !== undefined) {
      const boundary = await boxOf(inside, `the box around ${what}`);
      const text = await part.evaluate((el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        const { left, right, top, bottom } = range.getBoundingClientRect();
        return { left, right, top, bottom };
      });
      expect(text.left - boundary.x, `${what} fits at the left`).toBeGreaterThanOrEqual(inset - 0.5);
      expect(boundary.x + boundary.width - text.right, `${what} fits at the right`).toBeGreaterThanOrEqual(inset - 0.5);
      expect(text.top, `${what} fits at the top`).toBeGreaterThanOrEqual(boundary.y - 0.5);
      expect(text.bottom, `${what} fits at the bottom`).toBeLessThanOrEqual(boundary.y + boundary.height + 0.5);
    }
  }).toPass({ timeout: 10_000 });
}

for (const [size, options] of smallPhones) for (const font of layoutFonts) {
  test(`P3647 at ${size} and 200% text the top bar, a direct message's header and the voice strip are wholly on the screen (${font})`, async ({ meet, secrets, world }) => {
    const tag = `p3647-a-long-name-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v1/channels', { name: tag, visibility: 'private' });
    const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: [tag] });
    secrets.push(code);
    const readerName = `${tag}-reader`;
    const peerName = `${tag}-a-peer`;
    const reader = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: readerName, password: accountPassword });
    const peer = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: peerName, password: accountPassword });
    secrets.push(reader.token, peer.token);
    await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
    await post(world, reader.token, tag, 'A message to read in voice');
    const { page } = await meet(options);
    await servePresence(page, world, reader.token, tag, []);
    // The connection to conchd, which the test cuts at the end.
    const sockets: (() => Promise<void>)[] = [];
    let cut = false;
    await page.routeWebSocket((url) => url.pathname === '/v2/ws', (socket) => {
      if (cut) {
        void socket.close();
        return;
      }
      socket.connectToServer();
      sockets.push(() => socket.close());
    });
    // The session stays pending, so the strip shows without LiveKit (#2604).
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    try {
      await page.goto(world.appUrl);
      await signInWithPassword(page, readerName);
      await expect(statusLine(page)).toContainText('Connected');
      await setText(page, font, '200%');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');
      const at = (what: string) => `${size}, ${font}, ${what}`;
      const bar = page.locator('.topbar');
      const voiceState = bar.locator('.status-voice');
      const expectBar = async (state: string) => {
        for (const name of ['Notifications', 'Invite someone', 'Members', /^Settings/]) {
          await expectWhole(page, bar.getByRole('button', { name }), at(`${String(name)}, ${state}`));
        }
        await expectWords(page, voiceState, at(`the voice state, ${state}`));
        // It was 179 px before.
        expect((await boxOf(bar, 'the top bar')).height, at(`the top bar is no taller than it was, ${state}`)).toBeLessThanOrEqual(130);
      };

      await openChannel(page, tag);
      await expect(voiceState).toHaveText('Not in voice');
      await expectBar('out of voice');
      // Shrunk to a dot, and off the screen, but read out.
      await expect(statusLine(page)).toContainText(new URL(world.origin).host);
      await expect(statusLine(page)).toContainText('Connected');
      await expect(bar.getByRole('heading', { name: 'Conch' })).toHaveCount(1);
      expect((await boxOf(bar.locator('.conn'), 'the connection')).width, at('Connected is its dot')).toBeGreaterThan(8);

      await showView(page, 'Channels');
      await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: peerName, exact: true }).tap();
      const header = page.locator('.dm-header');
      for (const name of ['Back', 'Search', `Call ${peerName}`]) await expectWhole(page, header.getByRole('button', { name, exact: true }), at(`${name}, in a direct message`));
      expect((await boxOf(header.locator('h2'), 'the name')).width, at('the name keeps some letters')).toBeGreaterThan(64);

      await openChannel(page, tag);
      await showView(page, 'Voice');
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      await voice.getByRole('button', { name: 'Join voice' }).click();
      await showView(page, 'Chat');
      await expect(voiceState).toHaveText('Voice connecting');
      await expectBar('in voice');
      const strip = page.locator('.dock');
      const composer = page.getByRole('form', { name: 'Message composer' });
      const log = page.getByRole('log', { name: 'Messages' });
      const expectStrip = async (mode: string, names: readonly (string | RegExp)[]) => {
        const tabs = await boxOf(mainNav(page), 'the tabs');
        for (const name of names) {
          const control = strip.getByRole('button', { name, exact: true });
          await expectWhole(page, control, at(`${String(name)}, ${mode}`));
          const box = await boxOf(control, String(name));
          expect(box.y + box.height, at(`${String(name)} ends above the tabs, ${mode}`)).toBeLessThanOrEqual(tabs.y + 0.5);
        }
        await expectComposerClear(composer, page.locator('.conversation-body > .conv-head'), strip, at(`the composer, ${mode}`));
        expect((await boxOf(log, 'the log')).height, at(`a line of the messages, ${mode}`)).toBeGreaterThanOrEqual(24);
      };
      const place = /^Connecting to #/;
      await expect(strip.locator('.open-mic')).toBeVisible();
      await expectStrip('open microphone', [place, 'Open mic', 'Mute', 'Leave voice']);
      await strip.getByRole('button', { name: 'Open mic', exact: true }).tap();
      await expectStrip('push to talk', [place, 'Hold to talk', 'Open mic', 'Mute', 'Leave voice']);
      await strip.getByRole('button', { name: 'Mute', exact: true }).tap();
      const unmute = strip.getByRole('button', { name: 'Unmute', exact: true });
      await expectWhole(page, unmute, at('Unmute'));
      await expectWords(page, unmute, at('Unmute'));

      // Not connected, it says so in words, beside the longest voice state.
      cut = true;
      for (const close of sockets) await close();
      const lost = bar.locator('.conn:not(.conn-connected)');
      await expect(lost).toHaveText(/connecting$/i);
      await expectWords(page, lost, at('the connection, when it is lost'));
      expect((await boxOf(lost, 'the connection')).width, at('the lost connection is in words')).toBeGreaterThan(100);
      await expectBar('not connected');
    } finally {
      release();
    }
  });
}

// Mute for everyone (issue #3609) in the phone's layout of large text (#2861,
// #3646, #3647): the strip's state button is a row there, so a word in it that
// is wider or narrower than the one it replaces moves the channel's name, and
// with the camera on "Muted" ran past the edge.
//
// expectMark checks that a mark, scrolled to, is on the screen with all of its
// shield, and that nothing is drawn over it. In the channel list it lets a
// press through to the row, so it takes one only while it is asked.
async function expectMark(page: Page, mark: Locator, what: string): Promise<void> {
  await mark.evaluate((el: HTMLElement) => { el.style.pointerEvents = 'auto'; });
  await expectUncovered(page, mark, what);
  await mark.evaluate((el: HTMLElement) => { el.style.pointerEvents = ''; });
  await expectWords(page, mark, what);
  const icon = await boxOf(mark.locator('svg'), `${what}, its shield`);
  const box = await boxOf(mark, what);
  expect(Math.min(icon.width, icon.height), `${what}: the shield can be seen`).toBeGreaterThanOrEqual(12);
  expect(icon.x, `${what}: the shield is in its mark`).toBeGreaterThanOrEqual(box.x - 0.5);
  expect(icon.x + icon.width, `${what}: the shield is in its mark`).toBeLessThanOrEqual(box.x + box.width + 0.5);
}

test.describe('P3609 a mute for everyone at large text', () => {
  let script: string;
  test.beforeAll(async () => { script = await buildLayoutFixture('server-mute-layout.tsx'); });

  for (const [size, options] of smallPhones) for (const font of layoutFonts) {
    test(`P3609 at ${size} and 200% text the strip, the marks and a person's menu are whole, and nothing moves (${font})`, async ({ meet, world }) => {
      const { page } = await meet(options);
      const [alice, bo, long, robot] = [7, 8, 9, 10] as const;
      await page.route(new URL('assets/*.js', world.appUrl).href, (route) => route.fulfill({ contentType: 'text/javascript', body: script }));
      // The list of the muted, which the person's menu reads: as presence says.
      let muted: readonly number[] = [];
      await page.route('**/v1/whoami', (route) => route.fulfill({ contentType: 'application/json', body: JSON.stringify({ id: alice, kind: 'human', name: 'Alice', role: 'member' }) }));
      await page.route('**/voice/mutes*', (route) => route.fulfill({ contentType: 'application/json', body: JSON.stringify({ mutes: muted.map((id) => ({ principal_id: id, name: 'somebody', muted_by: alice, created_at: '2026-10-18T00:00:00Z' })) }) }));
      await page.goto(world.appUrl);
      await setText(page, font, '200%');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');
      const at = (what: string) => `${size}, ${font}, ${what}`;
      const show = async (scene: MuteScene) => {
        muted = scene.moderated ?? [];
        await page.evaluate(async (s) => {
          window.showMutes?.(s);
          await new Promise((done) => { requestAnimationFrame(() => { requestAnimationFrame(done); }); });
        }, scene);
      };
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      const strip = page.locator('.dock');
      const over = page.locator('.strip-said');
      const composer = page.getByRole('form', { name: 'Message composer' });
      const taken = { listenOnly: true } as const;
      const everybody = [alice, bo, long, robot];
      const wrong: string[] = [];

      await showView(page, 'Chat');
      const cameras = [['', {}], [', with the camera on', { cameraTrack: 'published', camera: { kind: 'sending' } }]] as const;
      for (const [camera, on] of cameras) {
        await show({ state: on });
        await expect(over).toHaveCount(0);
        const state = page.locator('.voice-open');
        const quiet = await placesOf(page);
        const places: readonly (readonly [string, MuteScene])[] = [
          ['Sending', { state: { ...on, talking: true, transmitting: true }, sending: [alice] }],
          ['Muted', { state: { ...on, ...taken }, moderated: everybody }],
        ];
        for (const [word, scene] of places) {
          await show(scene);
          const what = at(`"${word}"${camera}`);
          wrong.push(...moved(what, quiet, await placesOf(page)));
          await expectWhole(page, state, `${what}, its button`);
          const says = state.locator('.voice-open-sending').filter({ visible: true });
          await expect(says).toHaveText(word);
          await expectWords(page, says, what);
          // Its words, and the name beside them, in the button and apart.
          const button = await boxOf(state, 'the button');
          const drawn = await boxOf(says, word);
          const name = await boxOf(state.locator('.voice-open-line'), "the channel's name");
          expect(drawn.x, `${what} is in its button`).toBeGreaterThanOrEqual(button.x);
          expect(drawn.x + drawn.width, `${what} ends before the channel's name`).toBeLessThanOrEqual(name.x + 0.5);
          expect(name.x + name.width, `${what}: the channel's name is in the button`).toBeLessThanOrEqual(button.x + button.width);
          // Some letters of the name are left beside either word.
          expect(name.width, `${what} leaves the channel's name room`).toBeGreaterThanOrEqual(32);
          if (camera !== '') {
            const glyph = await boxOf(state.locator('.voice-open-phase svg'), 'the camera');
            expect(glyph.x + glyph.width, `${what} is beside the camera`).toBeLessThanOrEqual(drawn.x + 0.5);
          }
        }

        // The whole line, over the strip and not on it, in the window; a press
        // still reaches what is under it, and it goes by itself.
        await expect(over).toHaveText(moderatedLine);
        const line = await boxOf(over, 'the line over the strip');
        const dock = await boxOf(strip, 'the strip');
        const bar = await boxOf(page.locator('.topbar'), 'the top bar');
        expect(line.x, at('the line starts in the window')).toBeGreaterThanOrEqual(0);
        expect(line.x + line.width, at('the line ends in the window')).toBeLessThanOrEqual(options.viewport.width);
        expect(line.y, at('the line is below the top bar')).toBeGreaterThanOrEqual(bar.y + bar.height);
        expect(line.y + line.height, at('the line covers no control of the strip')).toBeLessThanOrEqual(dock.y + 0.5);
        const cut = await over.evaluate((el) => Math.max(el.scrollWidth - el.clientWidth, el.scrollHeight - el.clientHeight));
        expect(cut, at('the line is whole')).toBeLessThanOrEqual(0);
        await expectComposerClear(composer, page.locator('.conv-head'), strip, at('the composer, under the line'));
        for (const name of ['Open mic', 'Mute', 'Leave voice']) await expectWhole(page, strip.getByRole('button', { name, exact: true }), at(`${name}, under the line`));
        await expect(over).toHaveCount(0, { timeout: 6_000 });
        await expectComposerClear(composer, page.locator('.conv-head'), strip, at('the composer, after the line'));
      }

      await show({ state: taken, moderated: everybody, muted: [bo] });
      await showView(page, 'Channels');
      await expect(over).toHaveCount(0, { timeout: 6_000 });
      const rows = page.locator('.channels .server-muted');
      await expect(rows).toHaveCount(everybody.length);
      for (const [i, mark] of (await rows.all()).entries()) await expectMark(page, mark, at(`mark ${String(i)} in the channel list`));

      await showView(page, 'Voice');
      const chips = page.locator('.voice-roster .face > .server-muted');
      await expect(chips).toHaveCount(everybody.length);
      for (const [i, mark] of (await chips.all()).entries()) await expectMark(page, mark, at(`mark ${String(i)} on a chip`));
      const tiles = page.locator('.call-server-muted');
      expect(await tiles.count(), at('the tiles are drawn')).toBeGreaterThan(1);
      for (const [i, mark] of (await tiles.all()).entries()) await expectMark(page, mark, at(`mark ${String(i)} on a tile`));
      const words = voice.locator('.voice-tx');
      await expect(words).toHaveText(moderatedLine);
      await expectWords(page, words, at('the state line'));

      // The menu of the longest name, before the mute and with it.
      for (const [name, moderated] of [['Mute for everyone', []], ['Unmute for everyone', [long]]] as const) {
        await show({ moderated });
        await voice.locator(`.voice-roster li[data-principal="${String(long)}"] .who`).click();
        const menu = page.locator('.voice-person-sheet');
        const box = await boxOf(menu, "the person's menu");
        expect(box.y, at('the menu starts in the window')).toBeGreaterThanOrEqual(0);
        expect(box.y + box.height, at('the menu ends above the tabs')).toBeLessThanOrEqual((await boxOf(mainNav(page), 'the tabs')).y + 1);
        expect(await menu.evaluate((el) => el.scrollWidth - el.clientWidth), at('the menu has nothing past its side')).toBeLessThanOrEqual(1);
        for (const button of ['Mute for me', name, 'Remove from voice', 'Close']) {
          const control = menu.locator('button', { hasText: button });
          await expect(control).toHaveCount(1);
          await control.scrollIntoViewIfNeeded();
          await expectWhole(page, control, at(`${button} in the menu`));
          await expectWords(page, control, at(`${button} in the menu`));
        }
        await menu.getByRole('button', { name: 'Close' }).click();
        await expect(menu).toHaveCount(0);
      }
      await expectFits(page, at('the Voice view'));
      expect(wrong, 'what moved').toEqual([]);
    });

    test(`P3609 at ${size} and 200% text the marks in the channel's and the members' lists are whole (${font})`, async ({ meet, secrets, world }) => {
      const tag = `p3609-${Date.now().toString(36)}`;
      await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: tag });
      const me = await member(world, tag, `${tag}-me`, { can_decide: false, manages: true });
      const other = await member(world, tag, `${tag}-with-a-name-that-is-rather-long`);
      secrets.push(me.token, other.token);
      const all = [me.id, other.id];
      const { page } = await meet(options);
      await page.route(/\/v1\/channels\/[^/]+\/voice\/mutes(\?|$)/, (route) => route.fulfill({
        contentType: 'application/json', body: JSON.stringify({ mutes: all.map((id) => ({ principal_id: id, name: 'somebody', muted_by: me.id, created_at: '2026-10-18T00:00:00Z' })) }),
      }));
      const presence = await servePresence(page, world, me.token, tag, all, { occupancy: true });
      await signIn(page, world, me.token, me.name);
      await setText(page, font, '200%');
      await openChannel(page, tag);
      presence.moderate(all, all);
      const lists = [
        ['the channel list', '.channels .server-muted', () => showView(page, 'Channels')],
        ['the member list', '.member-details .server-muted', () => page.getByRole('button', { name: 'Members', exact: true }).click()],
      ] as const;
      for (const [list, marks, open] of lists) {
        await open();
        await expect(page.locator(marks)).toHaveCount(all.length);
        for (const [i, mark] of (await page.locator(marks).all()).entries()) {
          await expectMark(page, mark, `${size}, ${font}, mark ${String(i)} in ${list}`);
          // Past the panel's edge it is found only by scrolling sideways.
          expect(await mark.evaluate((el) => {
            let aside = 0;
            for (let at = el.parentElement; at !== null; at = at.parentElement) aside += at.scrollLeft;
            return aside;
          }), `${size}, ${font}, mark ${String(i)} in ${list} is in view without scrolling sideways`).toBe(0);
        }
        await expectFits(page, `${size}, ${font}, ${list}`);
      }
    });
  }
});

// expectInReach checks that a control can be scrolled to, and is then wholly
// on the screen above the view tabs.
async function expectInReach(page: Page, control: Locator, what: string): Promise<void> {
  await expect(async () => {
    await control.evaluate((el) => { el.scrollIntoView({ block: 'center', behavior: 'instant' }); });
    const box = await boxOf(control, what);
    const tabs = await boxOf(mainNav(page), 'the tabs');
    expect(box.y + box.height, `${what} ends above the tabs`).toBeLessThanOrEqual(tabs.y + 0.5);
    expect(tabs.y + tabs.height, `the tabs stay on the screen with ${what}`).toBeLessThanOrEqual((page.viewportSize()?.height ?? 0) + 0.5);
  }).toPass({ timeout: 10_000 });
  await expectWhole(page, control, what);
}

// Issue #3651: at 200% text Join voice was a word or two to a line beside
// Watch only, and ended under the view tabs. In voice, the send phrase and the
// microphone's level ran past the edge.
for (const [size, options] of smallPhones) for (const font of layoutFonts) {
  test(`P3651 and P3655 at ${size} the Voice controls are in reach and the tabs and views fit (${font})`, async ({ meet, secrets, world }) => {
    const channel = `p3651-a-long-name-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `${channel}-reader`);
    secrets.push(me.token);
    const others: number[] = [];
    for (let i = 0; i < 4; i++) {
      const other = await member(world, channel, `${channel}-other-${String(i)}`);
      secrets.push(other.token);
      others.push(other.id);
    }
    const { page } = await meet(options);
    const presence = await servePresence(page, world, me.token, channel, []);
    // The session stays pending, so the controls show without LiveKit (#2604).
    let release = () => {};
    const grant = new Promise<void>((resolve) => { release = resolve; });
    await page.route('**/voice/session', async (route) => {
      await grant;
      await route.abort().catch(() => undefined);
    });
    try {
      await signIn(page, world, me.token, me.name);
      await openChannel(page, channel);
      await showView(page, 'Voice');
      const at = (what: string) => `${size}, ${font}, ${what}`;
      const voice = page.getByRole('region', { name: 'Voice', exact: true });
      const button = (name: string | RegExp) => voice.getByRole('button', { name, exact: true });
      const join = button(/^Join voice/);
      const watchOnly = button(/^Watch only/);
      const dock = page.locator('.dock');
      // The dock can scroll separately while the document still fits (#3655).
      const expectViewsFit = async (state: string) => {
        for (const scale of ['100%', '130%', '150%', '200%'] as const) {
          await setText(page, font, scale);
          for (const view of ['Chat', 'Channels', 'Voice'] as const) {
            await showView(page, view);
            const where = at(`${view}, ${scale}, ${state}`);
            await expectFits(page, where);
            for (const [name, part] of [['lobby', page.locator('.lobby')], ['dock', dock]] as const) {
              const [scroll, client] = await part.evaluate((el) => [el.scrollWidth, el.clientWidth] as const);
              expect(scroll, `${where}: the ${name} fits its ${String(client)} px width`).toBeLessThanOrEqual(client);
            }
            if (scale === '200%') {
              const tab = mainNav(page).getByRole('button', { name: view, exact: true });
              await expectWords(page, tab.locator('.nav-label'), where, tab, 4);
            }
          }
        }
      };

      await setText(page, font, '100%');
      expect((await boxOf(join, 'Join voice')).y, at('at 100% Join voice and Watch only share a row')).toBeCloseTo((await boxOf(watchOnly, 'Watch only')).y, 0);

      await expectViewsFit('out of voice');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');

      // expectSides checks that nothing drawn in the view is past its sides.
      const expectSides = async (state: string) => {
        const past = await dock.evaluate((el) => Array.from(el.querySelectorAll('*')).filter((part) => {
          const box = part.getBoundingClientRect();
          const style = getComputedStyle(part);
          if (box.width <= 1 || box.height <= 1 || style.visibility === 'hidden' || style.clipPath !== 'none' || part.closest('.vh') !== null) return false;
          return box.left < -0.5 || box.right > window.innerWidth + 0.5;
        }).map((part) => `${part.tagName} ${part.getAttribute('class') ?? ''} ${part.textContent.slice(0, 40)}`));
        expect(past, at(`nothing is past the sides, ${state}`)).toEqual([]);
      };
      // expectJoin checks Join voice where the view opens, before any scroll.
      const expectJoin = async (state: string) => {
        await dock.evaluate((el) => { el.scrollTop = 0; });
        await expectWhole(page, join, at(`Join voice, ${state}`));
        const box = await boxOf(join, 'Join voice');
        expect(box.y + box.height, at(`Join voice ends above the tabs, ${state}`)).toBeLessThanOrEqual((await boxOf(mainNav(page), 'the tabs')).y + 0.5);
        // Two lines: the words, and the channel's name.
        expect(box.height, at(`Join voice is not a word to a line, ${state}`)).toBeLessThanOrEqual(100);
        const words = await join.locator('.btn-text').evaluate((el) => el.scrollWidth - el.clientWidth);
        expect(words, at(`the words Join voice are not cut short, ${state}`)).toBeLessThanOrEqual(1);
        await expectSides(state);
      };

      await expectJoin('nobody in voice');
      await expectInReach(page, watchOnly, at('Watch only'));
      await expectUncovered(page, page.locator('#voice-watch-hint'), at('what Watch only does'));
      const voiceOptions = button('Voice options');
      await expectInReach(page, voiceOptions, at('Voice options'));
      await voiceOptions.tap();
      const sheet = page.locator('#voice-options');
      await expectInReach(page, sheet.getByRole('combobox', { name: 'Microphone' }), at('the microphone choice'));
      await sheet.getByRole('button', { name: 'Close', exact: true }).tap();

      presence.show(others);
      const roster = voice.getByRole('listitem');
      await expect(roster).toHaveCount(others.length);
      await expectJoin('four in voice');
      await expectInReach(page, roster.last(), at('the last person in voice'));

      await join.tap();
      const leave = button('Leave voice');
      await expect(leave).toBeVisible();
      await expect(voice.locator('.open-mic')).toBeVisible();
      await expectSides('open microphone');
      for (const name of ['Open mic', 'Mute', 'Deafen', 'Voice options', 'Leave voice']) await expectInReach(page, button(name), at(`${name}, open microphone`));
      await button('Open mic').tap();
      const talk = button(/Hold to talk/);
      await expect(talk).toBeVisible();
      await expectSides('push to talk');
      await expectInReach(page, talk, at('Hold to talk'));
      await expectWords(page, talk, at('Hold to talk'));
      // Big enough for a finger, and not so big that Leave voice is far below.
      expect((await boxOf(talk, 'Hold to talk')).height, at('Hold to talk is not two buttons tall')).toBeLessThanOrEqual(100);
      const row = await Promise.all(['Open mic', 'Mute', 'Deafen'].map(async (name) => (await boxOf(button(name), name)).y));
      expect(Math.max(...row) - Math.min(...row), at('the icon buttons share a row')).toBeLessThanOrEqual(1);
      expect((await boxOf(button('Mute'), 'Mute')).height, at('Mute is one button tall')).toBeLessThanOrEqual(64);
      for (const name of ['Open mic', 'Mute', 'Deafen', 'Voice options', 'Leave voice']) await expectInReach(page, button(name), at(`${name}, push to talk`));
      await expectViewsFit('in voice');
    } finally {
      release();
    }
  });
}

// Issue #3258: the console's Temporary voice rooms page on a phone and in the
// drawer, at 100% and 200% text: nothing scrolls sideways, a long lobby name
// wraps, and every control can be reached, the question before turning the
// feature off among them. The server cannot make rooms yet, so the page is
// told that it can, with three open; the settings are never saved here.
for (const [size, options, phone] of [
  [phoneSizes[0][0], phoneSizes[0][1], true],
  [phoneSizes[2][0], phoneSizes[2][1], true],
  ['1440×900', { viewport: { width: 1440, height: 900 } }, false],
] as const) for (const text of ['100%', '200%'] as const) {
  test(`P3258 at ${size} and ${text} text the Temporary voice rooms settings fit and are in reach`, async ({ meet, world }) => {
    const lobby = `p3258-a-lobby-with-a-long-name-${Date.now().toString(36)}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: lobby });
    const id = (await ok(world, world.tokens.operator, 'GET', '/v1/channels', listChannelsResponse)).channels.find((c) => c.name === lobby)?.id;
    if (id === undefined) throw new Error(`${lobby} is not listed`);
    await must(world, world.tokens.operator, 'PUT', `/v1/channels/${String(id)}/settings`, { visibility: 'public', temporary_room_lobby: true });
    try {
      const { page } = await meet(options);
      await page.route('**/v1/temporary-rooms/settings', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ enabled: true, grace_seconds: 60, available: true, rooms_open: 3 }) }));
      await page.goto(world.appUrl);
      await (await credentialField(page)).fill(world.tokens.operator);
      await page.getByRole('button', { name: 'Use credential' }).click();
      await page.getByRole('button', { name: 'Continue anyway' }).click();
      await expect(statusLine(page)).toContainText('Connected');
      await page.getByRole('button', { name: 'Settings' }).click();
      await setText(page, layoutFonts[0], text);
      // The body's own text is sized in px, which a larger root leaves alone:
      // it is doubled too, so that every word here is twice as large.
      if (text === '200%') {
        await page.evaluate(() => {
          const sheet = new CSSStyleSheet();
          sheet.replaceSync('html:root body { font-size: 30px; }');
          document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
        });
      }
      if (phone) await page.getByRole('button', { name: 'Temporary voice rooms', exact: true }).tap();
      const rooms = page.getByRole('region', { name: 'Temporary voice rooms', exact: true });
      const at = (what: string) => `${what} at ${size} and ${text} text`;
      await rooms.getByRole('checkbox', { name: 'Temporary voice rooms are on in this community' }).uncheck();
      await rooms.getByRole('button', { name: 'Save settings' }).click();
      await expect(rooms.getByRole('group', { name: 'Confirm turning temporary voice rooms off' })).toBeFocused();
      const words = [rooms.getByText('3 temporary rooms are open.', { exact: true }), rooms.getByText(lobby, { exact: true })];
      const controls = [
        rooms.getByLabel('Seconds an empty room stays open'),
        rooms.getByRole('button', { name: 'Save settings' }),
        rooms.getByRole('button', { name: 'Turn off and close every room' }),
        rooms.getByRole('button', { name: 'Cancel' }),
        rooms.getByRole('button', { name: 'Change who can start rooms' }),
        rooms.getByRole('button', { name: `Channel settings for ${lobby}` }),
        rooms.getByRole('button', { name: 'Set Largest capacity of a temporary room' }),
        rooms.getByRole('button', { name: 'Save limits' }),
      ];
      for (const control of phone ? words : [...words, ...controls]) {
        // To the middle, and again if the limits arrive under it meanwhile.
        await expect(async () => {
          await control.evaluate((el) => { el.scrollIntoView({ block: 'center', behavior: 'instant' }); });
          await expectUncovered(page, control, at(String(control)));
        }).toPass({ timeout: 10_000 });
      }
      if (phone) for (const control of controls) await expectInReach(page, control, at(String(control)));
      if (phone) {
        for (const button of await rooms.getByRole('button').all()) expect((await boxOf(button, 'a button')).height, at(`${await button.innerText()} is tall enough to tap`)).toBeGreaterThanOrEqual(43.5);
      }
      const past = await rooms.evaluate((el) => Array.from(el.querySelectorAll('*')).filter((part) => {
        const box = part.getBoundingClientRect();
        const own = el.getBoundingClientRect();
        return box.width > 1 && (box.left < own.left - 0.5 || box.right > own.right + 0.5);
      }).map((part) => `${part.tagName} ${part.textContent.slice(0, 40)}`));
      expect(past, at('nothing is past the sides of the section')).toEqual([]);
      await expectFits(page, at('the Temporary voice rooms settings'));
    } finally {
      await must(world, world.tokens.operator, 'PUT', `/v1/channels/${String(id)}/settings`, { temporary_room_lobby: false, visibility: 'private' });
    }
  });
}

// Issue #3698: the phone drawers fit at large text, including the download
// link in Settings and a long name with several badges in Members.
test.describe('P3698 phone panels at 200% text', () => {
  // The agent a test made has no manifest. Left in the community, it gives every
  // later page of an operator a 404 in the console, which other files refuse.
  let made: number | null = null;
  test.afterEach(async ({ world }) => {
    const id = made;
    made = null;
    if (id !== null) await must(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/disable`);
  });

  async function expectNoSidewaysScroll(panel: Locator): Promise<void> {
    const widths = await panel.evaluate((el) => ({ client: el.clientWidth, scroll: el.scrollWidth }));
    expect(widths.scroll, 'the panel contents fit its width').toBe(widths.client);
  }

  async function expectControlsInReach(page: Page, panel: Locator): Promise<void> {
    const controls = panel.locator('button, a[href], input:not([type="file"]), select, textarea, summary, .avatar-picker-label')
      .filter({ visible: true });
    for (const control of await controls.all()) {
      const label = await control.evaluate((el) => el.getAttribute('aria-label') ?? (el.textContent.trim() || el.localName));
      await control.evaluate((el) => { el.scrollIntoView({ block: 'center', inline: 'nearest' }); });
      await expect(control, label).toBeInViewport({ ratio: 1 });
      await expectUncovered(page, control, label);
    }
  }

  for (const [size, options] of smallPhones) for (const font of layoutFonts) {
    test(`Settings fits at ${size} (${font})`, async ({ meet, secrets, world }) => {
      const tag = `p3698-${Date.now().toString(36)}`;
      await makeChannel(world, tag);
      const viewer = await member(world, tag, `${tag}-${'LongName'.repeat(7)}`);
      secrets.push(viewer.token);
      const { page } = await meet(options);
      await page.route('**/healthz', async (route) => {
        const response = await route.fetch();
        const body = (await response.json()) as Record<string, unknown>;
        await route.fulfill({ response, json: { ...body, download_page: true } });
      });
      await signIn(page, world, viewer.token, viewer.name);
      await setText(page, font, '200%');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');
      await page.getByRole('button', { name: /^Settings/ }).click();
      const drawer = page.getByRole('dialog', { name: 'Settings' });
      const download = drawer.getByRole('link', { name: 'Get the apps' });
      await expect(download).toBeVisible();
      await expectNoSidewaysScroll(drawer);

      const close = drawer.getByRole('button', { name: 'Close' });
      await expectWords(page, close.locator('.label'), 'Close label', close);
      await expectWords(page, download, 'download link');
      await expect(drawer.getByRole('region', { name: 'Account', exact: true })).toContainText(viewer.name);
      for (const name of ['Change your name', 'Password', 'Copy or paste a list']) {
        await drawer.getByRole('button', { name, exact: true }).click();
      }
      await expectNoSidewaysScroll(drawer);
      await expectControlsInReach(page, drawer);
      await close.click();
      await expect(drawer).toBeHidden();
    });

    test(`Members fits at ${size} (${font})`, async ({ meet, secrets, world }) => {
      const tag = `p3698-${Date.now().toString(36)}`;
      await makeChannel(world, tag);
      const viewer = await member(world, tag, `${tag}-${'LongName'.repeat(7)}`, { manages: true, can_decide: true });
      secrets.push(viewer.token);
      await must(world, world.tokens.operator, 'PUT', `/v1/principals/${String(viewer.id)}/role`, { role: 'operator' });
      const { principal: agent } = await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, {
        kind: 'agent', name: `${tag}-agent`,
      });
      made = agent.id;
      await memberOf(world, tag, agent.id, true);

      const { page } = await meet(options);
      await page.goto(world.appUrl);
      await (await credentialField(page)).fill(viewer.token);
      await page.getByRole('button', { name: 'Use credential' }).click();
      await page.getByRole('button', { name: 'Continue anyway' }).click();
      await expect(statusLine(page)).toContainText('Connected');
      await openChannel(page, tag);
      await setText(page, font, '200%');
      await expect(page.locator('html')).toHaveCSS('font-size', '32px');
      await page.getByRole('button', { name: 'Members', exact: true }).click();
      const panel = page.getByRole('complementary', { name: 'Members panel' });
      const name = panel.getByRole('button', { name: viewer.name, exact: true });
      const row = panel.locator('.ag-person').filter({ has: page.getByRole('button', { name: viewer.name, exact: true }) });
      const details = row.locator('.member-details');
      const badges = details.locator('.identity-label');
      await expect(badges).toHaveText(['You', 'Operator', 'Manager', 'Approver']);
      await expectNoSidewaysScroll(panel);

      await expect(name).toHaveCSS('text-overflow', 'ellipsis');
      expect(await name.evaluate((el) => el.scrollWidth > el.clientWidth), 'the long name is shortened').toBe(true);
      await row.scrollIntoViewIfNeeded();
      for (const badge of await badges.all()) {
        await expectWords(page, badge, await badge.innerText(), details);
      }
      const agentRow = panel.locator('.ag-agent').filter({ has: page.getByRole('button', { name: agent.name, exact: true }) });
      const agentBadge = agentRow.getByText('Agent', { exact: true });
      await agentBadge.scrollIntoViewIfNeeded();
      await expectWords(page, agentBadge, 'Agent badge', agentRow);
      await expectControlsInReach(page, panel);
      await panel.getByRole('button', { name: 'Close', exact: true }).click();
      await expect(panel).toBeHidden();
    });
  }
});

// Issue #3852: a long name without spaces took the channel's header so many
// lines that the newest message and the composer were behind the view tabs. In
// Firefox it did so at 200% text, where none of the large text rules applied;
// at 100% it left a 320×568 phone two messages in any browser.
for (const [width, height] of [[390, 844], [320, 568]] as const) for (const font of layoutFonts) {
  test(`P3852 at ${String(width)}×${String(height)} the longest channel name leaves the newest message and the composer in view (${font})`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const stamp = `${Date.now().toString(36)}${font === 'Noto Sans' ? 'n' : 'd'}`;
    const channel = `${'W'.repeat(100 - stamp.length)}${stamp}`;
    await must(world, world.tokens.operator, 'POST', '/v0/channels', { name: channel });
    const me = await member(world, channel, `p3852-${stamp}`);
    secrets.push(me.token);
    for (let i = 1; i <= 30; i++) await post(world, me.token, channel, `Line ${String(i)}`);
    const { page } = await meet({ viewport: { width, height }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    const header = page.locator('.conversation-body > .conv-head');
    const heading = header.getByRole('heading', { name: channel, exact: true });
    const composer = page.getByRole('form', { name: 'Message composer' });
    const newest = messages(page).getByText('Line 30', { exact: true });
    for (const size of ['100%', '200%'] as const) {
      await setText(page, font, size);
      const at = (what: string) => `${String(width)}×${String(height)}, ${font}, ${size}, ${what}`;
      await expect(heading).toHaveText(channel);
      await expect.poll(async () => (await boxOf(header, 'the header')).height / height, at('the share of the screen the header takes')).toBeLessThanOrEqual(0.16);
      await expectComposerClear(composer, header, mainNav(page), at('the composer'));
      await expect(async () => {
        const line = await boxOf(newest, 'the newest message');
        expect(line.y, at('the newest message is below the header')).toBeGreaterThanOrEqual((await boxOf(header, 'the header')).y + (await boxOf(header, 'the header')).height - 0.5);
        expect(line.y + line.height, at('the newest message is above the composer')).toBeLessThanOrEqual((await boxOf(composer, 'the composer')).y + 0.5);
      }).toPass({ timeout: 10_000 });

      // The whole name can be read in Search, one tap from the header.
      await header.getByRole('button', { name: 'Search', exact: true }).tap();
      const panel = page.getByRole('region', { name: `Search #${channel}` });
      const whole = panel.getByText(`Messages in #${channel}`, { exact: true });
      await expect(whole).toBeInViewport({ ratio: 1 });
      await expectWords(page, whole, at('the whole name in Search'), panel);
      await panel.getByRole('button', { name: 'Close search' }).tap();
      await expect(header).toBeVisible();
    }
  });
}

test.describe('P3862 long names in phone messages', () => {
  const viewports = [smallPhones[1][1].viewport, phoneSizes[2][1].viewport] as const;
  const firstLetter = { chromium: 'W', firefox: 'M', webkit: 'N' };

  async function expectNameLineFits(page: Page, line: Locator, text: string): Promise<void> {
    await expect(line).toBeVisible();
    // The DM prompt inherits the body's 15px font. Scale that text as well as rem sizes.
    await page.evaluate(() => {
      const sheet = new CSSStyleSheet();
      sheet.replaceSync('body { font-size: 0.9375rem; }');
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
    });
    for (const viewport of viewports) {
      await page.setViewportSize(viewport);
      for (const size of ['100%', '200%'] as const) {
        await setText(page, 'DejaVu Sans', size);
        await expect(page.locator('html')).toHaveCSS('font-size', size === '200%' ? '32px' : '16px');
        await line.scrollIntoViewIfNeeded();
        const at = `${String(viewport.width)}×${String(viewport.height)} at ${size} text`;
        const { x, width } = await boxOf(line, at);
        const fit = await line.evaluate((el) => ({ client: el.clientWidth, scroll: el.scrollWidth }));
        expect.soft(x, at).toBeGreaterThanOrEqual(-0.5);
        expect.soft(x + width, at).toBeLessThanOrEqual(viewport.width + 0.5);
        expect.soft(fit.scroll, `${at}, the text fits the line`).toBeLessThanOrEqual(fit.client + 1);
        expect(await line.ariaSnapshot(), at).toContain(text);
      }
    }
  }

  test('the thread reply hint fits with a long channel name', { tag: '@cross' }, async ({ browserName, meet, secrets, world }) => {
    const channel = firstLetter[browserName] + 'W'.repeat(99);
    await makeChannel(world, channel);
    const me = await member(world, channel, `p3862-thread-${browserName}`);
    secrets.push(me.token);
    const root = await post(world, me.token, channel, 'The root of a thread');
    await reply(world, me.token, channel, root.id, 'A reply in it');

    const { page } = await meet({ viewport: viewports[0], hasTouch: true });
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await messages(page).getByRole('button', { name: '1 reply', exact: true }).click();
    const thread = page.getByRole('region', { name: /^Thread around / });
    const text = `Replying to #${channel}; the audience cannot be changed.`;
    await expectNameLineFits(page, thread.getByText(text, { exact: true }), text);
  });

  test('the empty direct message fits with a long peer name', { tag: '@cross' }, async ({ browserName, meet, secrets, world }) => {
    const peerName = firstLetter[browserName] + 'W'.repeat(99);
    const readerName = `p3862-dm-${browserName}`;
    const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2 });
    secrets.push(code);
    const reader = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: readerName, password: accountPassword });
    const peer = await ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name: peerName, password: accountPassword });
    secrets.push(reader.token, peer.token);
    await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });

    const { page } = await meet({ viewport: viewports[0], hasTouch: true });
    await page.goto(world.appUrl);
    await signInWithPassword(page, readerName);
    await showView(page, 'Channels');
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: peerName, exact: true }).click();
    const text = `No messages yet. Say hello to ${peerName}.`;
    await expectNameLineFits(page, messages(page).getByText(text, { exact: true }), text);
  });
});

// The compose bar should leave room for words as the side columns and controls grow.
for (const size of ['150%', '200%'] as const) {
  test(`P3935 the desktop composer has room for words at ${size} text`, { tag: '@cross' }, async ({ meet, secrets, world }) => {
    const channel = `p3935-${Date.now().toString(36)}`;
    await makeChannel(world, channel);
    const me = await member(world, channel, `${channel}-member`);
    secrets.push(me.token);
    const { page } = await meet({ viewport: { width: 1280, height: 900 } });
    await signIn(page, world, me.token, me.name);
    await openChannel(page, channel);
    await setText(page, 'DejaVu Sans', size);

    const composer = page.getByRole('form', { name: 'Message composer' });
    const field = composer.getByRole('textbox');
    const controls = [
      composer.getByRole('button', { name: 'Attach', exact: true }),
      composer.getByRole('combobox', { name: 'To:' }),
      field,
      composer.getByRole('button', { name: 'Formatting', exact: true }),
      composer.getByRole('button', { name: 'Add emoji' }),
      composer.getByRole('button', { name: 'Send', exact: true }),
    ] as const;
    const expectRoom = async (where: string) => {
      const room = await field.evaluate((el) => {
        const font = getComputedStyle(el);
        const context = document.createElement('canvas').getContext('2d');
        if (context === null) throw new Error('Cannot measure letters');
        context.font = `${font.fontSize} ${font.fontFamily}`;
        const letter = context.measureText('abcdefghijklmnopqrstuvwxyz').width / 26;
        return (el.clientWidth - parseFloat(font.paddingLeft) - parseFloat(font.paddingRight)) / letter;
      });
      expect(room, `${where}: space for average letters`).toBeGreaterThanOrEqual(12);
    };

    for (const width of [1280, 1440, 1024]) {
      await page.setViewportSize({ width, height: 900 });
      const where = `${String(width)} px at ${size}`;
      expect(await page.locator('.channels').evaluate((el) => el.scrollWidth - el.clientWidth), `${where}: the channel column fits`).toBeLessThanOrEqual(1);
      if (width > 1099) await expect(page.getByRole('complementary', { name: 'Members panel' })).toBeVisible();
      await expectRoom(where);
      await field.fill('Hello, are you coming tonight?');
      await expectRoom(`${where}, with a draft`);
      for (const control of controls) await expectUncovered(page, control, where);
      const boxes = await Promise.all(controls.map((control) => boxOf(control, where)));
      for (const [i, first] of boxes.entries()) {
        for (const next of boxes.slice(i + 1)) {
          // A later Tab stop is farther right on this row, or on a lower row.
          const below = next.y >= first.y + first.height - 0.5;
          const beside = next.x >= first.x + first.width - 0.5 && next.y + next.height > first.y;
          expect(below || beside, `${where}: controls fit in screen order`).toBe(true);
        }
      }
      await controls[0].focus();
      for (const control of controls.slice(1)) {
        await page.keyboard.press('Tab');
        await expect(control).toBeFocused();
      }
      await field.clear();
    }
  });
}

test('P3935 the 360 px phone composer keeps every control on one row and 60 px for text', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet({ viewport: { width: 360, height: 640 }, hasTouch: true });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await openChannel(page, 'general');
  await setText(page, 'DejaVu Sans', '100%');
  const bar = page.locator('.composer:not(.dm-composer) .composer-box');
  const field = await boxOf(bar.getByRole('textbox'), 'the phone text box');
  expect(field.width).toBeGreaterThanOrEqual(60);

  const center = field.y + field.height / 2;
  const buttons = bar.getByRole('button');
  await expect(buttons).toHaveCount(4);
  for (const control of [...await buttons.all(), bar.getByRole('combobox', { name: 'To:' })]) {
    const box = await boxOf(control, 'a control in the phone bar');
    expect(box.y).toBeLessThan(center);
    expect(box.y + box.height).toBeGreaterThan(center);
    expect(box.height).toBeGreaterThanOrEqual(44);
    expect(box.width).toBeGreaterThanOrEqual(44);
    await expectUncovered(page, control, 'a control in the phone bar');
  }
});

for (const [width, height] of [[390, 844], [360, 640]] as const) {
  test(`P3935 the app banner fits ${String(width)}×${String(height)} at 200% text`, { tag: '@cross' }, async ({ meet, world }) => {
    const { page } = await meet({
      viewport: { width, height },
      hasTouch: true,
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/149.0.0.0 Safari/537.36',
    });
    // Firefox's touch emulation leaves this at zero. Exercise the same
    // download choice a touch device in desktop-site mode gets.
    await page.addInitScript(() => { Object.defineProperty(navigator, 'maxTouchPoints', { value: 1 }); });
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await setText(page, 'DejaVu Sans', '200%');

    const name = 'Get Conch for Android or desktop';
    const banner = page.getByRole('region', { name });
    const line = banner.getByText(name);
    const dismiss = banner.getByRole('button', { name: 'Dismiss app banner' });
    await expect(banner).toBeVisible();
    expect((await boxOf(banner, 'the app banner')).height).toBeLessThanOrEqual(height / 3);
    const wholeWords = await line.evaluate((el) => {
      const text = el.firstChild;
      if (text === null) return false;
      const range = document.createRange();
      return [...(text.textContent ?? '').matchAll(/\S+/g)].every((word) => {
        range.setStart(text, word.index);
        range.setEnd(text, word.index + word[0].length);
        return range.getClientRects().length === 1;
      });
    });
    expect(wholeWords, 'words stay whole when the banner wraps').toBe(true);
    await expect(dismiss).toBeInViewport({ ratio: 1 });
    await dismiss.click();
    await expect(banner).toHaveCount(0);
    await expectUncovered(page, page.getByRole('form', { name: 'Message composer' }).getByRole('textbox'), 'writing after dismissing the banner');
  });
}
