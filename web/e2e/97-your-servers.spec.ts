// Settings → Your servers (issue #3038, docs/design/web-my-servers.md): the
// list of other Conch servers a person keeps in this browser. The page must
// never contact another origin (conchd's CSP allows its own only, and the
// list is the person's): every request and socket the page opens while the
// list is added to, copied, pasted, reloaded and drawn goes to the page's own
// origin, and none carries an added server's name. The section's controls are
// a finger's size on a phone and nothing scrolls sideways.
import type { Page } from '@playwright/test';
import { expect, expectFits, phones, signIn, test } from './fixtures';

const others = ['other-one.example', 'other-two.example:8443'] as const;

// recordTraffic notes the address of every request and socket the page opens,
// and every request body, from now on.
function recordTraffic(page: Page): { readonly urls: string[]; readonly bodies: string[] } {
  const urls: string[] = [];
  const bodies: string[] = [];
  page.on('request', (request) => {
    urls.push(request.url());
    const body = request.postData();
    if (body !== null) bodies.push(body);
  });
  page.on('websocket', (socket) => {
    urls.push(socket.url());
  });
  return { urls, bodies };
}

// sameOrigin says whether address is the app's own origin; a socket is the
// same server when its host and port are.
function sameOrigin(address: string, app: URL): boolean {
  const url = new URL(address);
  if (url.protocol === 'data:' || url.protocol === 'blob:') return true;
  if (url.protocol === 'ws:' || url.protocol === 'wss:') return url.host === app.host && (url.protocol === 'wss:') === (app.protocol === 'https:');
  return url.origin === app.origin;
}

async function openYourServers(page: Page) {
  await page.getByRole('button', { name: 'Settings' }).click();
  const drawer = page.getByRole('dialog', { name: 'Settings' });
  const section = drawer.getByRole('region', { name: 'Your servers' });
  await section.scrollIntoViewIfNeeded();
  return section;
}

test('Your servers keeps a list and never requests another origin', async ({ meet, world }) => {
  const { page, context } = await meet({ viewport: { width: 1280, height: 800 } });
  const app = new URL(world.appUrl);
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: app.origin });
  const traffic = recordTraffic(page);
  await signIn(page, world, world.tokens.browser, 'browser-test');

  let section = await openYourServers(page);
  const list = section.getByRole('list', { name: 'Your servers' });
  await expect(list.getByRole('listitem')).toHaveCount(1);
  await expect(list.getByRole('listitem').first()).toContainText('This server');

  await section.getByLabel('Add a server').fill(others[0]);
  await section.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(section.getByRole('status')).toHaveText('Added 1 server.');

  await section.getByRole('button', { name: 'Copy or paste a list' }).click();
  await section.getByLabel('Paste a list from another server').fill(`https://${others[1]}/app/#/c/general\n${app.origin}\nhttp://not-https.example\n`);
  await section.getByRole('button', { name: 'Add these' }).click();
  await expect(section.getByRole('status')).toContainText('Added 1 server.');
  await expect(section.getByRole('status')).toContainText('Not a server address: http://not-https.example');

  for (const name of others) {
    const link = list.getByRole('link', { name });
    await expect(link).toHaveAttribute('href', `https://${name}/app/`);
    await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
  }

  await section.getByRole('button', { name: 'Copy list' }).click();
  await expect(section.getByRole('status')).toContainText('Copied.');
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied).toBe([app.origin, ...others.map((name) => `https://${name}`)].join('\n'));

  // Kept across a reload, in this origin's storage.
  await page.reload();
  await expect(page.getByRole('status', { name: 'Status' })).toContainText('Connected');
  section = await openYourServers(page);
  await expect(section.getByRole('list', { name: 'Your servers' }).getByRole('link')).toHaveText([...others]);

  section = page.getByRole('dialog', { name: 'Settings' }).getByRole('region', { name: 'Your servers' });
  await section.getByRole('button', { name: `Remove ${others[0]}` }).click();
  await expect(section.getByRole('list', { name: 'Your servers' }).getByRole('link')).toHaveText([others[1]]);

  expect(traffic.urls.length, 'the page made requests at all').toBeGreaterThan(0);
  const elsewhere = traffic.urls.filter((url) => !sameOrigin(url, app));
  expect(elsewhere, 'requests to another origin').toEqual([]);
  const naming = [...traffic.urls, ...traffic.bodies].filter((text) => others.some((name) => text.includes(name.split(':')[0] ?? name)));
  expect(naming, 'requests that carry an added server').toEqual([]);
});

for (const [size, options] of phones) {
  test(`Your servers fits a ${size} phone with finger-sized controls`, async ({ meet, world }) => {
    const { page } = await meet(options);
    const app = new URL(world.appUrl);
    const traffic = recordTraffic(page);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    const section = await openYourServers(page);
    await section.getByLabel('Add a server').fill(`a-very-long-server-name-that-has-to-wrap-somewhere.${others[0]}`);
    await section.getByRole('button', { name: 'Add', exact: true }).click();
    await section.getByRole('button', { name: 'Copy or paste a list' }).click();
    await expectFits(page, `Your servers at ${size}`);

    const targets = section.locator('a, button, input, textarea');
    const count = await targets.count();
    expect(count).toBeGreaterThan(4);
    for (let i = 0; i < count; i++) {
      const target = targets.nth(i);
      await target.scrollIntoViewIfNeeded();
      const box = await target.boundingBox();
      const name = (await target.getAttribute('aria-label')) ?? (await target.textContent()) ?? '';
      expect(box?.height ?? 0, `${name} is at least 44px high`).toBeGreaterThanOrEqual(44);
    }

    // Focus is visible on the link out.
    const link = section.getByRole('link').first();
    await link.focus();
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Tab');
    await expect(link).toBeFocused();
    const outline = await link.evaluate((el) => getComputedStyle(el).outlineStyle);
    expect(outline).not.toBe('none');

    expect(traffic.urls.filter((url) => !sameOrigin(url, app)), 'requests to another origin').toEqual([]);
  });
}
