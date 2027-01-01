// Full screen in the packaged app on a real stream (#3661): the browser member
// shares, the desktop watches, and the app's own Full screen button opens it,
// by click and by keyboard. Escape and Leave full screen both leave it, and so
// do the end of the share, leaving voice, and signing out. The app shows no
// cameras; an enlarged one in the browser is web/e2e/45-camera-groups.spec.ts.
//
// The window is on a virtual X server of its own (../smoke/xvfb.ts), for a real
// Escape key. That server has no window manager, so the size of the screen is
// not checked.
import { chromium, expect, test, type Browser, type Locator, type Page } from '@playwright/test';

import { launch, livePage } from '../smoke/launch.ts';
import { virtualDisplay } from '../smoke/xvfb.ts';
import { activateDesktopControl, desktopSignIn, joinBrowserVoice, sharedScreen, showVoice, signIn, startServer, stopSharer, voice } from './harness.ts';

// A click with the mouse alone. Playwright's own first waits for the control to
// hold still, which the stream's fading controls and a virtual display can put
// off for ever.
async function mouseClick(page: Page, control: Locator): Promise<void> {
  await control.evaluate((el) => { el.scrollIntoView({ block: 'nearest' }); });
  const box = await control.boundingBox();
  if (box === null) throw new Error('the control has no box');
  await page.mouse.move(box.x + box.width / 2 - 1, box.y + box.height / 2);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await expect.poll(() => control.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return at !== null && el.contains(at);
  }), { message: 'the control takes the pointer' }).toBe(true);
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
}

const fullElement = (page: Page) => page.evaluate(() => document.fullscreenElement?.className ?? null);

test('a watched stream goes full screen in the packaged desktop, and every way out gives the window back', async ({ page: member }, info) => {
  test.setTimeout(180_000);
  const world = await startServer();
  const display = await virtualDisplay();
  const app = launch({ debugPort: true, env: display.env, args: [...display.args, '--disable-features=WebRtcHideLocalIpsWithMdns'] });
  let cdp: Browser | undefined;
  try {
    cdp = await chromium.connectOverCDP(await app.cdpUrl());
    const browser = cdp;
    const desktop = await desktopSignIn(browser, world.server);
    desktop.setDefaultTimeout(15_000);
    const size = (page: Page) => page.evaluate(() => [window.innerWidth, window.innerHeight]);
    // The window's own height is less than full screen's by the menu bar. A new
    // window has its menu bar only from its first frame on, which can come
    // after the sign-in: until then the page has all of the window, as in full
    // screen (#3685).
    await expect.poll(() => desktop.evaluate(() => window.outerHeight - window.innerHeight), { message: 'the menu bar is there' }).toBeGreaterThan(0);
    const before = await size(desktop);

    const isFull = async (): Promise<void> => {
      // The page has all of the window, without the menu bar, and the picture
      // is all of the page. Read together, so that all of it holds at once: at
      // the old size a picture that fills the page says nothing.
      await expect.poll(() => desktop.evaluate(() => {
        const r = document.fullscreenElement?.querySelector('video')?.getBoundingClientRect();
        return {
          element: document.fullscreenElement?.className,
          menuBar: window.outerHeight - window.innerHeight,
          picture: [r?.width === window.innerWidth, r?.height === window.innerHeight],
        };
      })).toEqual({ element: 'share-frame', menuBar: 0, picture: [true, true] });
    };
    const isBack = async (page: Page = desktop): Promise<void> => {
      await expect.poll(() => fullElement(page)).toBeNull();
      await expect.poll(() => size(page)).toEqual(before);
    };
    const leave = desktop.getByRole('button', { name: 'Leave full screen (Esc)' });

    await member.goto(`${world.server.origin}/app/`);
    await signIn(member, world.server.other);
    await showVoice(member);
    await joinBrowserVoice(member, 'Join voice');
    await showVoice(desktop, activateDesktopControl);
    await activateDesktopControl(voice(desktop).getByRole('button', { name: 'Join voice' }));
    const share = voice(member).getByRole('button', { name: 'Share screen' });
    const watch = desktop.getByRole('button', { name: 'Watch stream', exact: true });

    await test.step('a watched stream', async () => {
      await share.click();
      await activateDesktopControl(watch.first());
      const view = sharedScreen(desktop);
      await expect.poll(() => view.locator('video').evaluate((v) => (v as HTMLVideoElement).videoWidth), { timeout: 30_000 }).toBeGreaterThan(0);
      const full = view.getByRole('button', { name: 'Full screen', exact: true });
      // By click, and out by click.
      await mouseClick(desktop, full);
      await isFull();
      await mouseClick(desktop, leave);
      await isBack();
      await activateDesktopControl(full);
      await isFull();
      await display.press('Escape');
      await isBack();
      // By keyboard, both ways.
      await activateDesktopControl(full);
      await isFull();
      await desktop.keyboard.press('Tab');
      await expect(leave).toBeFocused();
      await desktop.keyboard.press('Enter');
      await isBack();
      await expect(full).toBeFocused();
      // The share ends.
      await activateDesktopControl(full, 'Space');
      await isFull();
      await voice(member).getByRole('button', { name: 'Stop sharing' }).click();
      await isBack();
    });

    await test.step('leaving voice, and signing out', async () => {
      const goFull = async (): Promise<void> => {
        await activateDesktopControl(watch.first());
        const view = sharedScreen(desktop);
        await expect.poll(() => view.locator('video').evaluate((v) => (v as HTMLVideoElement).videoWidth), { timeout: 30_000 }).toBeGreaterThan(0);
        await activateDesktopControl(view.getByRole('button', { name: 'Full screen', exact: true }));
        await isFull();
      };
      await share.click();
      await goFull();
      // The two buttons are not in reach in full screen: a script presses them,
      // for a call or a sign-in that ends by itself.
      await voice(desktop).getByRole('button', { name: 'Leave voice' }).evaluate((button) => { (button as HTMLButtonElement).click(); });
      await isBack();
      await activateDesktopControl(voice(desktop).getByRole('button', { name: 'Join voice' }));
      await goFull();
      // Main replaces the window at a sign-out.
      await desktop.evaluate(() => { void (window as unknown as { readonly conchDesktop: { readonly signOut: () => Promise<unknown> } }).conchDesktop.signOut(); });
      const next = await livePage(browser, desktop);
      await isBack(next);
    });
  } finally {
    await stopSharer(app, info, cdp);
    await display.stop();
    await world.stop();
  }
});
