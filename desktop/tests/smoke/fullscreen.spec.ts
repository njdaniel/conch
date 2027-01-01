// Full screen in the packaged app (#3661): main gives the permission to the
// app's own page right after the person's own input, Escape always leaves and
// the page can't undo it, and the picture going away leaves too. The frame here is the test's own, with the
// class and the call the Full screen button uses; the button itself, on a real
// stream and a real camera, is tests/voice-e2e/fullscreen.spec.ts.
//
// The window is on a virtual X server of its own, without a window manager:
// the size of the screen and the return to a maximized window are not
// checked here. On Windows it is on the desktop the job runs on.
import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { launch, livePage, windows, type Launched } from './launch.ts';
import { windowsDesktop } from './windows-keys.ts';
import { virtualDisplay, type VirtualDisplay } from './xvfb.ts';

test.describe('full screen', () => {
  let display: VirtualDisplay;
  let app: Launched;
  let browser: Browser;
  let page: Page;

  test.beforeAll(async () => {
    display = windows ? windowsDesktop() : await virtualDisplay();
    app = launch({ debugPort: true, env: display.env, args: display.args });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    page = await livePage(browser);
  });

  test.afterAll(async () => {
    await app.stop();
    await browser.close();
    await display.stop();
  });

  test.beforeEach(async () => {
    await page.evaluate(() => {
      document.querySelector('#test-share')?.remove();
      const share = document.createElement('div');
      share.id = 'test-share';
      const frame = document.createElement('div');
      frame.className = 'share-frame';
      frame.append(document.createElement('video'));
      const button = document.createElement('button');
      button.textContent = 'Test full screen';
      button.addEventListener('click', () => { void frame.requestFullscreen(); });
      share.append(frame, button);
      document.body.prepend(share);
    });
  });

  const full = () => page.evaluate(() => document.fullscreenElement?.className ?? null);
  const size = () => page.evaluate(() => [window.innerWidth, window.innerHeight]);
  const button = () => page.getByRole('button', { name: 'Test full screen' });

  // Playwright's evaluate counts as the person's input for the page itself, so
  // what refuses here is main and not the page's own rule.
  test('is refused without the person’s own input', async () => {
    const outcome = await page.evaluate(() => Promise.race([
      document.querySelector('.share-frame')?.requestFullscreen().then(() => 'entered', () => 'refused'),
      new Promise((resolve) => { setTimeout(() => { resolve('no answer'); }, 1_500); }),
    ]));
    expect(outcome).not.toBe('entered');
    expect(await full()).toBeNull();
    // Electron doesn't tell the page it was refused, and the page's later
    // requests wait for that answer: the next test needs a new document.
    await page.reload();
  });

  test('a click opens it, and Escape gives the window back, whatever the page does with the key', async () => {
    const before = await size();
    await page.evaluate(() => {
      const keep = (event: Event) => { event.preventDefault(); event.stopImmediatePropagation(); };
      window.addEventListener('keydown', keep, true);
      window.addEventListener('keyup', keep, true);
      // A page that holds Escape makes Chromium ask for a long press; the
      // permission for that is refused.
      const keyboard = (navigator as unknown as { readonly keyboard: { readonly lock: (keys: string[]) => Promise<void> } }).keyboard;
      void keyboard.lock(['Escape']).catch(() => undefined);
    });
    await button().click();
    await expect.poll(full).toBe('share-frame');
    // The picture has the whole window, and the menu bar is gone.
    const filled = await page.evaluate(() => {
      const r = document.querySelector('.share-frame')?.getBoundingClientRect();
      return [r?.left, r?.top, r?.width, r?.height, window.innerWidth, window.innerHeight];
    });
    expect(filled.slice(0, 4)).toEqual([0, 0, filled[4], filled[5]]);
    await display.press('Escape', app.child.pid);
    await expect.poll(full).toBeNull();
    await expect.poll(size).toEqual(before);
    // The page's grip on the keyboard goes with its document.
    await page.reload();
  });

  for (const key of ['Enter', 'Space']) {
    test(`${key} on the button opens it`, async () => {
      await button().press(key);
      await expect.poll(full).toBe('share-frame');
      await display.press('Escape', app.child.pid);
      await expect.poll(full).toBeNull();
    });
  }

  test('a page that asks again as Escape leaves does not get it back, on a click made in full screen', async () => {
    // Listening starts before the first entry: the page has its full screen
    // element a moment before the event of it, and a listener added between
    // the two would take the first entry for a return.
    await page.evaluate(() => {
      const changes: string[] = [];
      (window as unknown as { __changes: string[] }).__changes = changes;
      document.addEventListener('fullscreenchange', () => {
        if (document.fullscreenElement !== null) {
          changes.push('in');
          return;
        }
        changes.push('out');
        void document.querySelector('.share-frame')?.requestFullscreen().catch(() => undefined);
      });
    });
    const changes = () => page.evaluate(() => (window as unknown as { __changes: string[] }).__changes);
    await button().click();
    await expect.poll(changes).toEqual(['in']);
    await page.mouse.click(200, 200);
    await display.press('Escape', app.child.pid);
    await expect.poll(changes).toContain('out');
    await page.waitForTimeout(1_000);
    expect(await changes()).toEqual(['in', 'out']);
    // The refused request is still waiting for its answer (above).
    await page.reload();
  });

  test('the person can go back in at once, after Escape and after a button in the page', async () => {
    await page.evaluate(() => {
      const leave = document.createElement('button');
      leave.className = 'leave-fullscreen';
      leave.textContent = 'Test leave';
      leave.addEventListener('click', () => { void document.exitFullscreen(); });
      document.querySelector('.share-frame')?.append(leave);
    });
    for (const by of ['Escape', 'button', 'Escape', 'button']) {
      await button().click();
      await expect.poll(full, { message: `full screen before leaving by ${by}` }).toBe('share-frame');
      if (by === 'Escape') await display.press('Escape', app.child.pid);
      else await page.getByRole('button', { name: 'Test leave' }).click();
      await page.waitForFunction(() => document.fullscreenElement === null);
    }
    await button().click();
    await expect.poll(full).toBe('share-frame');
    await display.press('Escape', app.child.pid);
    await expect.poll(full).toBeNull();
  });

  test('ends when the picture goes, as when a share ends', async () => {
    const before = await size();
    await button().click();
    await expect.poll(full).toBe('share-frame');
    await page.evaluate(() => { document.querySelector('.share-frame')?.remove(); });
    await expect.poll(full).toBeNull();
    await expect.poll(size).toEqual(before);
  });

  test('ends with the document, as at a sign-out', async () => {
    const before = await size();
    await button().click();
    await expect.poll(full).toBe('share-frame');
    await page.reload();
    expect(await full()).toBeNull();
    await expect.poll(size).toEqual(before);
  });
});
