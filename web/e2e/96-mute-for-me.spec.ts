// Mute for me, remembered on the account (issue #3575): alice, bob and carol in
// one voice room against the voice world's pinned LiveKit, alice and carol each
// sending a tone of their own the whole time. Bob mutes alice.
//
// What it asserts: on bob's page the element playing the track that carries
// alice's tone is muted and at volume 0, while carol's plays; on carol's page
// alice still plays. That holds from the first moment her track plays: after a
// reload, in a second browser bob signs in to, and when alice leaves and comes
// back. Unmute brings her back at the volume she had before the mute. And that
// the words are the same in the row's menu, on the tile and in Voice options,
// and fit a phone, at twice the text size too.
//
// And that two pages of bob's that mute different people at the same moment
// lose neither mute (issue #3581).
//
// The three made their own sign-ins (a member link), as people do: the voice
// world's own members hold credentials the operator made, whose settings
// conchd does not keep (own_sign_in_required). One test is of that.
//
// A tone is read from the received track, and what is played from the element
// that plays that track, since a volume acts after the network: the two are
// matched by the track. Without Docker it fails when CI is set and is skipped
// otherwise, as in 10-voice.
import type { Browser, Locator, Page } from '@playwright/test';
import { redeemInviteResponseV1, voicePreferencesV1, type VoiceVolumeV1 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, expect, expectFits, inVoiceList, occupantRow, openChannel, phones, showView, test } from './fixtures';
import { enter, expectClean, joinVoice, leave, leaveVoice, type EnterOptions, type Someone } from './people';
import { recordHeard, syntheticMicrophone, toneLevels } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';
import { loadWorld, ok, type World } from './world';

const tones = { alice: 450, carol: 950 } as const;
// Above any idle track and under a tone, which reads about -18 dB (see
// 65-who-hears-whom).
const heardDb = -40;

const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

function popOutColours(button: Locator) {
  return button.locator('svg path').first().evaluate((icon) => {
    const square = icon.closest('button');
    if (square === null) throw new Error('Pop out has no button');
    return { icon: getComputedStyle(icon).stroke, square: getComputedStyle(square).backgroundColor };
  });
}

// recordPlaying keeps, for every audio element that starts to play, whether it
// was silent at that moment.
const recordPlaying = () => {
  const w = window as unknown as { __played: { track: string; silent: boolean }[] };
  w.__played = [];
  document.addEventListener(
    'playing',
    (e) => {
      const el = e.target;
      if (!(el instanceof HTMLAudioElement) || !(el.srcObject instanceof MediaStream)) return;
      w.__played.push({ track: el.srcObject.getAudioTracks()[0]?.id ?? '', silent: el.muted && el.volume === 0 });
    },
    true,
  );
};

// plays is how the page plays the one person whose tone it is, and whether they
// were silent at every moment their track began to play; null until their tone
// is received and played.
async function plays(page: Page, tone: number): Promise<{ muted: boolean; volume: number; silentFromTheStart: boolean } | null> {
  const carrying = (await toneLevels(page, [tone], 300)).filter((t) => t.live && (t.db[0] ?? -120) > heardDb).map((t) => t.streamId);
  if (carrying.length !== 1) return null;
  return page.evaluate((stream) => {
    const w = window as unknown as { __heardStreams: Record<string, string>; __played: { track: string; silent: boolean }[] };
    for (const el of document.querySelectorAll('audio')) {
      const track = el.srcObject instanceof MediaStream ? el.srcObject.getAudioTracks()[0]?.id : undefined;
      if (track === undefined || w.__heardStreams[track] !== stream) continue;
      const starts = w.__played.filter((p) => p.track === track);
      return { muted: el.muted, volume: el.volume, silentFromTheStart: starts.length > 0 && starts.every((p) => p.silent) };
    }
    return null;
  }, carrying[0]);
}

const silent = { muted: true, volume: 0, silentFromTheStart: true };
const expectPlays = (page: Page, tone: number, what: string) => expect.poll(() => plays(page, tone), { message: what, timeout: 30_000 });

test.describe('Mute for me', () => {
  let vw: VoiceWorld;
  let world: World;
  let stopWorld: (() => void) | undefined;
  let made = 0;

  test.beforeAll(async ({}, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('browser voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the browser voice suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    world = loadWorld();
    vw = await startVoiceWorld(world);
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  // People with sign-ins of their own, in the voice world's channel.
  async function people(...names: readonly string[]): Promise<Member[]> {
    const here = { ...world, origin: vw.origin };
    const { code } = await makeMemberLink(here, vw.operator, { kind: 'member', max_uses: names.length, landing_channels: [vw.channel] });
    vw.addSecret(code);
    const batch = String(++made);
    const out: Member[] = [];
    for (const base of names) {
      const name = `${base}${batch}`;
      const { principal, token } = await ok(here, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
      vw.addSecret(token);
      out.push({ id: principal.id, name, token });
    }
    return out;
  }

  const saved = async (m: Member): Promise<readonly VoiceVolumeV1[]> => {
    const r = await vw.api(m.token, 'GET', '/v1/voice/preferences');
    const document: unknown = JSON.parse(r.text);
    if (r.status !== 200 || voicePreferencesV1(document).length > 0) throw new Error(`voice preferences: status ${String(r.status)}`);
    return (document as { volumes: VoiceVolumeV1[] }).volumes;
  };

  const listener: EnterOptions = {
    before: async (page) => {
      await page.addInitScript(recordHeard);
      await page.addInitScript(recordPlaying);
    },
  };
  // In the open microphone the tone is loud enough to be sent all the time.
  const talker = (frequency: number): EnterOptions => ({
    mode: 'unchosen',
    before: async (page) => {
      await listener.before?.(page);
      await page.addInitScript(syntheticMicrophone, { frequency, on: true });
    },
  });
  const come = async (browser: Browser, m: Member, options: EnterOptions): Promise<Someone> => {
    const p = await enter(browser, vw, m, options);
    await joinVoice(p, 'Join voice');
    return p;
  };

  test('silences one person for bob alone, from their first sound, through a reload, another browser and her return; unmute brings back the volume', async ({ browser }) => {
    test.setTimeout(240_000);
    const [alice, bob, carol] = await people('alice', 'bob', 'carol');
    if (alice === undefined || bob === undefined || carol === undefined) throw new Error('three people were made');
    const open: Someone[] = [];
    const add = (p: Someone) => {
      open.push(p);
      return p;
    };
    try {
      const a = add(await come(browser, alice, talker(tones.alice)));
      const c = add(await come(browser, carol, talker(tones.carol)));
      const b = add(await come(browser, bob, listener));
      await expectPlays(b.page, tones.alice, 'bob hears alice').toMatchObject({ muted: false, volume: 1 });

      // Turned down first: the volume an unmute has to bring back. The slider
      // is saved once it rests.
      const menu = occupantRow(inVoiceList(b.page, vw.channel), alice.name);
      await menu.click();
      await b.page.getByRole('slider', { name: `Volume of ${alice.name}` }).first().fill('35');
      await expect.poll(() => saved(bob), { timeout: 10_000 }).toEqual([{ principal_id: alice.id, volume_percent: 35 }]);

      const muteButton = b.page.getByRole('group', { name: `${alice.name} in voice` }).getByRole('button', { name: `Mute ${alice.name} for you`, exact: true });
      await expect(muteButton).toHaveText('Mute for me');
      await muteButton.click();
      await expect(menu).toHaveAccessibleName(new RegExp(`^${alice.name},.*muted by you$`));
      await expectPlays(b.page, tones.alice, 'bob plays nothing of alice').toMatchObject({ muted: true, volume: 0 });
      await expectPlays(b.page, tones.carol, 'bob hears carol').toMatchObject({ muted: false, volume: 1 });
      await expectPlays(c.page, tones.alice, 'carol still hears alice').toMatchObject({ muted: false, volume: 1 });
      await expect.poll(() => saved(bob), { timeout: 10_000 }).toEqual([{ principal_id: alice.id, volume_percent: 0, unmute_percent: 35 }]);
      // Nobody else is told: alice's own page shows nothing of it.
      await expect(a.page.getByText('muted by you')).toHaveCount(0);

      // After a reload, and the join after it.
      await b.page.reload();
      await openChannel(b.page, vw.channel);
      await joinVoice(b, 'Join voice');
      await expectPlays(b.page, tones.alice, 'after a reload bob plays nothing of alice, from the start').toEqual(silent);
      await expectPlays(b.page, tones.carol, 'after a reload bob hears carol').toMatchObject({ muted: false, volume: 1 });

      // Alice goes and comes back.
      await leaveVoice(a);
      await expect(occupantRow(inVoiceList(b.page, vw.channel), alice.name)).toHaveCount(0, { timeout: 15_000 });
      await joinVoice(a, 'Join voice');
      await expectPlays(b.page, tones.alice, 'alice back, bob plays nothing of her, from the start').toEqual(silent);

      // Another browser of bob's.
      await leaveVoice(b);
      const b2 = add(await come(browser, bob, listener));
      await expectPlays(b2.page, tones.alice, 'in another browser bob plays nothing of alice, from the start').toEqual(silent);
      await expectPlays(b2.page, tones.carol, 'in another browser bob hears carol').toMatchObject({ muted: false, volume: 1 });

      const row = occupantRow(inVoiceList(b2.page, vw.channel), alice.name);
      await row.click();
      const unmute = b2.page.getByRole('group', { name: `${alice.name} in voice` }).getByRole('button', { name: `Unmute ${alice.name}`, exact: true });
      await expect(unmute).toHaveText('Unmute');
      await unmute.click();
      await expectPlays(b2.page, tones.alice, 'unmuted, alice is back at the volume from before').toMatchObject({ muted: false, volume: 0.35 });
      await expect.poll(() => saved(bob), { timeout: 10_000 }).toEqual([{ principal_id: alice.id, volume_percent: 35 }]);

      for (const p of open) await expectClean(vw, p);
    } finally {
      for (const p of open) await leave(p);
    }
  });

  // Both pages have read the settings before either writes: their writes are held
  // until both are on the way, so one of them is made from an outdated document
  // every time.
  test('two pages of one account that mute different people at the same moment keep both mutes, on both', async ({ browser }) => {
    test.setTimeout(120_000);
    const [alice, bob, carol] = await people('alice', 'bob', 'carol');
    if (alice === undefined || bob === undefined || carol === undefined) throw new Error('three people were made');
    const open: Someone[] = [];
    const add = (p: Someone) => {
      open.push(p);
      return p;
    };
    // The page's clock, which later moves on without a wait.
    const shifted: EnterOptions = {
      before: async (page) => {
        await page.addInitScript(() => {
          const now = Date.now;
          Date.now = () => now.call(Date) + ((window as { __later?: number }).__later ?? 0);
        });
      },
    };
    let releaseLastAnswer: () => void = () => undefined;
    const savedBoth = new Promise<void>((resolve) => { releaseLastAnswer = resolve; });
    try {
      add(await come(browser, alice, { mode: 'unchosen' }));
      add(await come(browser, carol, { mode: 'unchosen' }));
      const first = add(await come(browser, bob, shifted));
      // The other page watches beside bob's voice, as another device of his does.
      const second = add(await enter(browser, vw, bob, shifted));
      await voice(second.page).getByRole('button', { name: 'Watch only' }).click({ timeout: 30_000 });

      const writes: Page[] = [];
      const answers: number[] = [];
      let putCount = 0;
      let release: () => void = () => undefined;
      const both = new Promise<void>((resolve) => { release = resolve; });
      for (const { page } of [first, second]) {
        await page.route('**/v1/voice/preferences', async (route) => {
          if (route.request().method() !== 'PUT') return route.continue();
          const write = ++putCount;
          if (!writes.includes(page)) {
            writes.push(page);
            if (writes.length === 2) release();
            await both;
          }
          if (write !== 3) return route.continue();
          // Let the server save both mutes before releasing the last answer.
          const response = await route.fetch();
          await savedBoth;
          await new Promise<void>((resolve) => setTimeout(resolve, 300));
          await route.fulfill({ response });
        });
        page.on('response', (r) => {
          if (r.request().method() === 'PUT' && r.url().endsWith('/v1/voice/preferences')) answers.push(r.status());
        });
      }
      const row = (p: Someone, of: Member) => occupantRow(inVoiceList(p.page, vw.channel), of.name);
      const mute = async (p: Someone, of: Member) => {
        await row(p, of).click();
        await p.page.getByRole('group', { name: `${of.name} in voice` }).getByRole('button', { name: `Mute ${of.name} for you`, exact: true }).click();
        await expect(row(p, of)).toHaveAccessibleName(/muted by you$/);
      };
      await mute(first, alice);
      await mute(second, carol);

      await expect.poll(() => saved(bob), { message: 'both mutes are saved', timeout: 10_000 }).toEqual([
        { principal_id: alice.id, volume_percent: 0 },
        { principal_id: carol.id, volume_percent: 0 },
      ]);
      releaseLastAnswer();
      const statuses = () => [...answers].sort();
      await expect.poll(statuses, { message: 'one page was refused, read again and wrote again' }).toEqual([200, 200, 412]);

      // Each page, shown again a minute later, has the other's mute as well.
      for (const p of [first, second]) {
        await p.page.evaluate(() => {
          (window as { __later?: number }).__later = 61_000;
          document.dispatchEvent(new Event('visibilitychange'));
        });
        for (const of of [alice, carol]) await expect(row(p, of)).toHaveAccessibleName(/muted by you$/);
        await expect(p.page.getByText(/^Not saved/)).toHaveCount(0);
        await expectClean(vw, p);
      }
      expect(statuses(), 'no extra write answered while the pages caught up').toEqual([200, 200, 412]);
    } finally {
      releaseLastAnswer();
      for (const p of open) await leave(p);
    }
  });

  test('a sign-in the operator made mutes on its page, and the page says once that it is not saved', async ({ browser }) => {
    test.setTimeout(90_000);
    const open: Someone[] = [];
    try {
      const a = await come(browser, vw.alice, { mode: 'unchosen' });
      open.push(a);
      const b = await come(browser, vw.bob, {});
      open.push(b);
      const strip = voice(b.page);
      await strip.getByRole('button', { name: 'Voice options' }).click();
      const options = b.page.locator('#voice-options');
      const mute = options.getByRole('button', { name: `Mute ${vw.alice.name} for you`, exact: true });
      await expect(mute).toBeVisible({ timeout: 15_000 });
      await expect(b.page.getByText('Not saved: this sign-in was made for you.')).toHaveCount(0);
      await mute.click();
      await expect(options.getByRole('button', { name: `Unmute ${vw.alice.name}`, exact: true })).toBeVisible();
      await expect(options.getByText('Not saved: this sign-in was made for you.')).toBeVisible();
      await expect(occupantRow(inVoiceList(b.page, vw.channel), vw.alice.name)).toHaveAccessibleName(/muted by you$/);
    } finally {
      for (const p of open) await leave(p);
    }
  });

  for (const picture of ['camera tile', 'shared stream'] as const) {
    test(`keeps Pop out readable on hover in the light theme: ${picture}`, async ({ browser }) => {
      const open: Someone[] = [];
      try {
        const alice = await come(browser, vw.alice, {});
        open.push(alice);
        const bob = await enter(browser, vw, vw.bob);
        open.push(bob);
        const { page } = bob;
        await page.getByRole('button', { name: 'Settings', exact: true }).click();
        const settings = page.getByRole('dialog', { name: 'Settings' });
        await settings.getByLabel('Theme preset').selectOption('light');
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
        await page.keyboard.press('Escape');
        await joinVoice(bob, 'Watch only');

        let frame: Locator;
        if (picture === 'camera tile') {
          await voice(alice.page).getByRole('button', { name: 'Camera', exact: true }).click();
          await page.getByRole('button', { name: /^Show video/ }).click({ timeout: 30_000 });
          frame = page.getByRole('region', { name: 'Video call' }).locator('.call-frame', {
            has: page.getByLabel(`${vw.alice.name}'s camera`, { exact: true }),
          });
        } else {
          await voice(alice.page).getByRole('button', { name: 'Share screen', exact: true }).click();
          await page.getByRole('button', { name: 'Watch stream', exact: true }).click({ timeout: 30_000 });
          frame = page.getByRole('region', { name: 'Shared screen' }).locator('.share-frame');
        }

        await expect.poll(() => frame.locator('video').evaluate((video: HTMLVideoElement) => video.videoWidth)).toBeGreaterThan(0);
        const button = frame.locator('.call-pip, .share-pip');
        await expect(button).toHaveAttribute('aria-pressed', 'false');
        await button.hover();
        // White on 80% black is at least 12.6:1, even on a white picture.
        expect.soft(await popOutColours(button), 'hover keeps the dark square').toEqual({
          icon: 'rgb(255, 255, 255)',
          square: 'rgba(0, 0, 0, 0.8)',
        });

        await button.click();
        await expect(button).toHaveAttribute('aria-pressed', 'true');
        await page.mouse.move(0, 0);
        const pressed = await popOutColours(button);
        expect(pressed).toEqual({ icon: 'rgb(255, 255, 255)', square: 'rgb(20, 108, 58)' });
        await button.hover();
        expect(await popOutColours(button), 'pressed and hovered keeps the accent colours').toEqual(pressed);
      } finally {
        for (const p of open) await leave(p);
      }
    });
  }

  const [, phone] = phones[1];
  for (const [size, context] of [['desktop', { viewport: { width: 1440, height: 900 } }], ['360 px phone', phone]] as const) {
    test(`says the same on the tile and in Voice options, and fits: ${size}`, async ({ browser }, info) => {
      test.setTimeout(120_000);
      const [alice, bob] = await people('alice-with-a-long-name', 'bob');
      if (alice === undefined || bob === undefined) throw new Error('two people were made');
      const open: Someone[] = [];
      try {
        const a = await come(browser, alice, talker(tones.alice));
        open.push(a);
        const b = await come(browser, bob, { ...listener, context });
        open.push(b);
        const { page } = b;
        await voice(a.page).getByRole('button', { name: 'Camera', exact: true }).click();
        await page.getByRole('button', { name: /^Show video/ }).click({ timeout: 30_000 });
        const call = page.getByRole('region', { name: 'Video call' });
        const tile = call.locator('.call-tile', { hasText: alice.name });
        const box = await tile.getByRole('button', { name: `Mute ${alice.name} for you`, exact: true }).boundingBox();
        expect(Math.min(box?.width ?? 0, box?.height ?? 0), 'a target of 44 px').toBeGreaterThanOrEqual(44);
        await page.screenshot({ path: info.outputPath('tile.png') });
        await tile.getByRole('button', { name: `Mute ${alice.name} for you`, exact: true }).click();
        await expect(tile.getByRole('button', { name: `Unmute ${alice.name}`, exact: true })).toBeVisible();
        await expect(tile.locator('figure')).toHaveAccessibleName(`${alice.name}, muted by you`);
        await expect(tile.locator('.call-muted')).toBeVisible();
        await expectPlays(page, tones.alice, 'muted from the tile').toMatchObject({ muted: true, volume: 0 });

        const options = page.locator('#voice-options');
        const optionsButton = voice(page).getByRole('button', { name: 'Voice options' });
        for (const text of ['100%', '200%'] as const) {
          await page.evaluate((t) => { document.documentElement.style.fontSize = t; }, text);
          await showView(page, 'Voice');
          await expectFits(page, `the tile, ${text} text`);
          // Both measured at once: the tiles get narrower when the reader's own joins them.
          const gap = () => tile.evaluate((el) => {
            const name = el.querySelector('.call-name')?.getBoundingClientRect();
            const button = el.querySelector('.call-mute')?.getBoundingClientRect();
            return name === undefined || button === undefined ? null : button.left - name.right;
          });
          await expect.poll(gap, `${text} text: the name ends before the button`).toBeGreaterThanOrEqual(-0.5);
          await page.screenshot({ path: info.outputPath(`tile-muted-${text.slice(0, -1)}.png`) });
          await optionsButton.click();
          const unmute = options.getByRole('button', { name: `Unmute ${alice.name}`, exact: true });
          await unmute.scrollIntoViewIfNeeded();
          await expect(unmute).toHaveText('Unmute');
          await expectFits(page, `Voice options, ${text} text`);
          expect(await options.evaluate((el) => el.scrollWidth - el.clientWidth), `${text} text: Voice options does not scroll sideways`).toBeLessThanOrEqual(1);
          await page.screenshot({ path: info.outputPath(`options-${text.slice(0, -1)}.png`) });
          await page.keyboard.press('Escape');
        }
        await expectClean(vw, b);
      } finally {
        for (const p of open) await leave(p);
      }
    });
  }
});
