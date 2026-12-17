// The server rail's badges for a server not in force (issue #2727), in the
// packaged app, against two disposable conchd with a member signed in on
// each: a message posted on B while A is in force shows on B's rail entry as
// "New messages" within one cadence of main's poll (60 s ±20% while the
// window is visible), and the profiles view the renderer gets carries only
// { unread, decisions } for B, and nothing of the message.
//
// Storage is session-only (--password-store=basic, as launch.ts does), so
// both sign-ins are held in main's memory for this run: members' sign-ins,
// which the poll may use.
import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { chromium, expect, test, type Browser, type Page } from '@playwright/test';

import { startConchd, type Disposable } from './conchd.ts';
import { credentialField, fillSecret, launch, livePage, type Launched } from './launch.ts';

const bar = (page: Page) => page.getByRole('banner', { name: 'Server' });

function swap(browser: Browser, from: Page, click: () => Promise<unknown>): Promise<Page> {
  void click().catch(() => undefined);
  return livePage(browser, from);
}

test.describe('rail badges for a server not in force', () => {
  let a: Disposable;
  let b: Disposable;
  let userData: string;
  let app: Launched;
  let browser: Browser;
  let page: Page;

  test.beforeAll(async () => {
    test.setTimeout(300_000);
    a = await startConchd();
    b = await startConchd();
    userData = mkdtempSync(join(existsSync('/tmp') ? '/tmp' : tmpdir(), 'conch-desktop-badges-'));
    app = launch({ debugPort: true, userData });
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    page = await livePage(browser);
  });

  test.afterAll(async () => {
    await browser.close();
    await app.stop();
    await a.stop();
    await b.stop();
    rmSync(userData, { recursive: true, force: true });
  });

  test('a message posted on B while A is in force shows on B’s entry as New messages', async () => {
    test.setTimeout(300_000);
    const hostA = new URL(a.origin).host;
    const hostB = new URL(b.origin).host;
    // A: the member, by credential.
    await page.getByLabel('Server address').fill(a.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostA);
    await fillSecret(await credentialField(page), a.member.token, 'the credential');
    await page.getByRole('button', { name: 'Use credential' }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    // B: the member, by password.
    await page.getByRole('button', { name: 'Manage servers' }).click();
    await page.getByLabel('Server address').fill(b.origin);
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Continue' }).click());
    await expect(bar(page)).toContainText(hostB);
    await page.getByLabel('Name', { exact: true }).fill(b.member.name);
    await fillSecret(page.getByLabel('Password', { exact: true }), b.member.password, 'the password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();
    await expect(bar(page)).toContainText(b.member.name);
    // Back to A: B is now a server not in force.
    await page.getByRole('button', { name: 'Manage servers' }).click();
    page = await swap(browser, page, () => page.getByRole('button', { name: 'Switch to ' + hostA }).click());
    await expect(bar(page)).toContainText(hostA);
    await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();

    // Someone else posts on B.
    const posted = await b.api(b.other.token, 'POST', '/v2/channels/general/messages', { body: 'B-only-message-text' });
    expect(posted.status).toBeLessThan(300);

    const rail = page.getByRole('navigation', { name: 'Servers' });
    const entryB = rail.locator(`button[aria-label^="${hostB} — "]`);
    // Within one cadence: B joins the poll at most one interval (72 s with
    // jitter) after it was left, and the rail reads main's view every few
    // seconds.
    await expect(entryB.locator('[title="New messages"]')).toHaveCount(1, { timeout: 120_000 });
    await expect(entryB.locator('[title="New messages"]')).toHaveAttribute('aria-label', 'New messages');
    // The entry in force shows none.
    await expect(rail.locator('button[aria-current="page"] [title="New messages"]')).toHaveCount(0);

    // What the renderer is given for B: exactly { unread, decisions }.
    const view = await page.evaluate(async () => {
      const desktop = (window as unknown as { conchDesktop?: { profiles(): Promise<unknown> } }).conchDesktop;
      return JSON.stringify(await desktop?.profiles());
    });
    const parsed = JSON.parse(view) as { profiles: { host: string; active: boolean; badges?: Record<string, unknown> }[] };
    const b2 = parsed.profiles.find((p) => p.host === hostB);
    expect(b2?.active).toBe(false);
    expect(Object.keys(b2?.badges ?? {}).sort()).toEqual(['decisions', 'unread']);
    expect(b2?.badges?.['unread']).toBe(true);
    expect(parsed.profiles.find((p) => p.host === hostA)?.badges).toBeUndefined();
    expect(view).not.toContain('B-only-message-text');
    expect(view).not.toContain(b.member.token);
  });
});
