import type { Page } from '@playwright/test';
import { consoleErrors, credentialField, expect, expectFits, signIn, statusLine, test } from './fixtures';
import { enter, joinVoice } from './people';
import { startVoiceWorld } from './voice-world';

const errorMessage = 'test-only error message';
const errorStack = 'test-only error stack';
const heading = (page: Page) => page.getByRole('heading', { name: 'Something went wrong' });
const reload = (page: Page) => page.getByRole('button', { name: 'Reload page' });
const settings = (page: Page) => page.getByRole('button', { name: /^Settings(?:,|$)/ });

async function breakPage(page: Page): Promise<void> {
  // The lobby focuses this heading in an effect after Settings opens.
  await page.evaluate(({ message, stack }) => {
    // The wrapper calls focus with the element it received.
    // eslint-disable-next-line @typescript-eslint/unbound-method
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options) {
      if (this.id === 'settings-heading') {
        const error = new TypeError(message);
        error.stack = stack;
        throw error;
      }
      focus.call(this, options);
    };
  }, { message: errorMessage, stack: errorStack });
  await settings(page).click();
}

for (const { name, ...size } of [
  { name: 'desktop', viewport: { width: 1440, height: 900 } },
  { name: 'phone', viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true },
]) {
  for (const { theme, background } of [
    { theme: 'dark', background: 'rgb(17, 20, 22)' },
    { theme: 'light', background: 'rgb(245, 247, 246)' },
  ]) {
    test(`P3423 reload recovers a signed-in client on ${name} in ${theme} mode`, async ({ meet, world }) => {
      const { page } = await meet(size);
      await signIn(page, world, world.tokens.browser, 'browser-test');
      await settings(page).click();
      const drawer = page.getByRole('dialog', { name: 'Settings' });
      await drawer.getByLabel('Theme preset').selectOption(theme);
      await drawer.getByRole('button', { name: 'Close', exact: true }).click();
      await expect(settings(page)).toBeFocused();

      let leaked = false;
      const watchError = (text: string) => {
        if (text.includes(errorMessage) || text.includes(errorStack)) leaked = true;
      };
      const errors = consoleErrors(page);
      const uncaught: string[] = [];
      page.on('console', (line) => { watchError(line.text()); });
      page.on('pageerror', (error) => {
        uncaught.push(error.name);
        watchError(error.message);
        watchError(error.stack ?? '');
      });
      page.on('request', (request) => { watchError(`${request.url()}${request.postData() ?? ''}`); });
      await breakPage(page);
      await expect(heading(page)).toBeFocused();
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
      await expectFits(page, 'recovery page');
      const recovery = page.getByRole('main', { name: 'Something went wrong' });
      await expect(recovery).toHaveCSS('background-color', background);
      await expect(recovery.getByText('Reload the page to carry on. If you were signed in, you stay signed in.')).toBeVisible();
      await expect(recovery.locator('small')).toHaveText('Error name: TypeError');
      await expect.poll(() => errors).toEqual([expect.stringMatching(/^Conch render error: TypeError(?: https?:\/\/\S+)?$/)]);
      const bounds = await recovery.boundingBox();
      expect(bounds?.y).toBe(0);
      expect(bounds?.height ?? 0).toBeGreaterThanOrEqual(size.viewport.height);
      await expect(recovery).not.toContainText(/test-only error/);
      await page.keyboard.press('Tab');
      await expect(reload(page)).toBeFocused();
      await expect(reload(page)).toBeInViewport({ ratio: 1 });
      await page.keyboard.press('Enter');
      await expect(statusLine(page)).toContainText('browser-test');
      await expect(statusLine(page)).toContainText('Connected');
      await expect(heading(page)).toHaveCount(0);
      expect(leaked).toBe(false);
      expect(uncaught).toEqual([]);
    });
  }
}

test('P3423 reload keeps a sign-in held only for this tab', async ({ meet, world }) => {
  const { page } = await meet();
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  expect(await page.evaluate(() => ({
    tab: sessionStorage.getItem('conch.web.token') !== null,
    lasting: localStorage.getItem('conch.web.token') !== null,
  }))).toEqual({ tab: true, lasting: false });

  let loads = 0;
  page.on('framenavigated', (frame) => { if (frame === page.mainFrame()) loads++; });
  await breakPage(page);
  await expect(heading(page)).toBeFocused();
  expect(loads).toBe(0);
  await reload(page).click();
  await expect(statusLine(page)).toContainText('Connected');
  expect(loads).toBe(1);
});

test('P3423 an error that recurs on startup waits for another click', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await breakPage(page);
  await expect(heading(page)).toBeFocused();

  await page.addInitScript(() => {
    const matchMedia = window.matchMedia.bind(window);
    window.matchMedia = (query) => {
      // The signed-in lobby reads this while rendering.
      if (query === '(max-width: 699px)') throw new Error('the same startup fault');
      return matchMedia(query);
    };
  });
  let loads = 0;
  page.on('framenavigated', (frame) => { if (frame === page.mainFrame()) loads++; });
  await reload(page).click();
  await expect(heading(page)).toBeFocused();
  await expect(reload(page)).toBeVisible();
  expect(loads).toBe(1);
});

test('P3423 event and promise errors leave the client visible', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const eventError = page.waitForEvent('pageerror', (error) => error.message === 'test event error');
  const promiseError = page.waitForEvent('pageerror', (error) => error.message === 'test promise error');
  await page.evaluate(() => {
    window.addEventListener('test-event', () => { throw new Error('test event error'); }, { once: true });
    window.dispatchEvent(new Event('test-event'));
    void Promise.reject(new Error('test promise error'));
  });
  await Promise.all([eventError, promiseError]);
  await expect(statusLine(page)).toContainText('Connected');
  await expect(heading(page)).toHaveCount(0);
});

test('P3423 a browser call releases its microphone before reload', { tag: '@voice' }, async ({ browser, world }) => {
  const voice = await startVoiceWorld(world);
  try {
    const person = await enter(browser, voice, voice.alice, {
      mode: 'unchosen',
      before: async (page) => {
        await page.addInitScript(() => {
          const tracks: MediaStreamTrack[] = [];
          Object.defineProperty(window, 'recoveryTestTracks', { value: tracks });
          const getUserMedia = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
          navigator.mediaDevices.getUserMedia = async (constraints) => {
            const stream = await getUserMedia(constraints);
            tracks.push(...stream.getAudioTracks());
            return stream;
          };
        });
      },
    });
    try {
      const { page } = person;
      const liveTracks = () => page.evaluate(() => {
        const { recoveryTestTracks } = window as typeof window & { readonly recoveryTestTracks?: MediaStreamTrack[] };
        if (recoveryTestTracks === undefined) throw new Error('Missing microphone track probe');
        return recoveryTestTracks.filter((track) => track.readyState === 'live').length;
      });
      await joinVoice(person, 'Join voice');
      await expect.poll(liveTracks).toBeGreaterThan(0);
      await expect.poll(async () => {
        const tracks = await voice.tracks(person.member, 'microphone');
        return Array.isArray(tracks) && tracks.length > 0;
      }).toBe(true);

      await breakPage(page);
      await expect(heading(page)).toBeFocused();
      await expect(page.getByText('If you were in a call, you left it.')).toBeVisible();
      await expect.poll(liveTracks).toBe(0);
      await expect.poll(voice.participants).toEqual([]);

      await reload(page).click();
      await expect(statusLine(page)).toContainText(person.member.name);
      await expect(statusLine(page)).toContainText('Connected');
      await expect(page.getByRole('button', { name: `Join voice in #${person.channel}`, exact: true })).toBeVisible();
    } finally {
      await person.close();
    }
  } finally {
    voice.stop();
  }
});
