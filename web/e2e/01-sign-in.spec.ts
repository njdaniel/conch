// P3-01: the browser is one of the people, with a credential of its own.
import { channelButton, consoleErrors, credentialField, expect, signIn, statusLine, test } from './fixtures';
import { principalId } from './world';

test('@cross P3-01 browser-test signs in by pasting the credential and sees the fixture channels', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');

  // The channels browser-test is a member of; test-private is not one of them.
  await expect(channelButton(page, 'general')).toBeVisible();
  await expect(channelButton(page, 'nets-demo')).toBeVisible();
  await expect(channelButton(page, 'test-private')).toHaveCount(0);
  await expect(page.getByRole('heading', { name: 'general' })).toBeVisible();

  // The page says who the server says this is, not a name of its own.
  expect(await principalId(world, world.tokens.browser)).toBeGreaterThan(0);
  await expect(statusLine(page)).toContainText(world.origin);
});

test('@cross P3-01 a wrong credential shows the failure line and leaves no token in the page', async ({ meet, world }) => {
  const { page } = await meet();
  const wrong = 'not-a-credential-p3-01-wrong-token';
  await page.goto(world.appUrl);
  const field = (await credentialField(page));
  await field.fill(wrong);
  await page.getByRole('button', { name: 'Use credential' }).click();

  await expect(page.getByRole('alert')).toHaveText('That credential was not accepted');
  // Still the sign-in page, with the field emptied.
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
  await expect(field).toHaveValue('');

  // Nothing of it is left: not in the page, the address, the tab's storage or
  // the requests the page made (performance.getEntries() is checked, for every
  // credential, when the test ends).
  expect(await page.evaluate(() => document.documentElement.outerHTML)).not.toContain(wrong);
  expect(page.url()).not.toContain(wrong);
  expect(await page.evaluate(() => window.sessionStorage.length)).toBe(0);
  expect(await page.evaluate(() => window.localStorage.length)).toBe(0);
});

// A7 (issue #439): an operator's credential is still kept for one tab only,
// after the warning. The test does not sign out: that would revoke the
// world's operator credential, which later specs use.
test('@cross A7 an operator is warned, and the credential stays with that one tab', async ({ meet, world }) => {
  const { context, page } = await meet();
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await expect(page.getByRole('heading', { name: 'This is an operator credential' })).toBeVisible();
  // Nothing is kept until the warning is accepted.
  expect(await page.evaluate(() => window.sessionStorage.length + window.localStorage.length)).toBe(0);
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  expect(await page.evaluate(() => window.localStorage.length)).toBe(0);
  expect(await page.evaluate(() => window.sessionStorage.getItem('conch.web.token') !== null)).toBe(true);

  // Another tab of the same browser is not signed in.
  const other = await context.newPage();
  await other.goto(world.appUrl);
  await expect((await credentialField(other))).toBeVisible();
  await other.close();
});

// G6 (issue #713): the bare address is the front door. With joining off, as
// the server starts, it offers no way to join, says so, and offers a
// returning member the name and password form; a wrong password is the one
// answer and keeps nothing. The credential field stays, apart, for
// operators and scripts.
test('@cross G6 the front door says the server is invite-only, and refuses a wrong password with the one answer', async ({ meet, world }) => {
  const { page } = await meet();
  await page.goto(world.appUrl);
  await expect(page.getByText('You need an invite link or an account to join.')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Join as guest' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Create an account' })).toHaveCount(0);
  // F24: operator setup and the credential field are behind a closed disclosure.
  const operator = page.locator('details.operator-signin');
  await expect(operator).not.toHaveAttribute('open', '');
  await expect(operator.locator('summary')).toHaveText('Operator or script?');
  await expect(page.getByLabel('Credential')).toBeHidden();
  await expect(page.getByRole('button', { name: 'Set up an operator account' })).toBeHidden();
  await expect(page.getByLabel('Name', { exact: true })).toBeVisible();
  await operator.locator('summary').click();
  await expect(page.getByRole('region', { name: 'Operators and scripts' })).toContainText('Paste the credential an operator issued');
  await expect(page.getByLabel('Credential')).toBeVisible();
  await page.getByLabel('Name', { exact: true }).fill('nobody-p3-01');
  await page.getByLabel('Password', { exact: true }).fill('not the password of anyone at all');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByRole('alert')).toHaveText('The name or password is not right.');
  await expect(page.getByLabel('Password', { exact: true })).toHaveValue('');
  await expect(page.getByLabel('Password', { exact: true })).toBeFocused();
  expect(await page.evaluate(() => window.sessionStorage.length + window.localStorage.length)).toBe(0);
});

// Issue #1037 (browser UX audit 3, F12): conchd gzips the client's script, and
// the page shows a loading line, in the HTML itself, until the script runs.
test('@cross F12 the main script arrives gzipped and the raw HTML holds the loading text', async ({ meet, world }) => {
  const { page } = await meet();
  const scripts: { encoding: string | undefined; vary: string | undefined }[] = [];
  page.on('response', (response) => {
    const { pathname } = new URL(response.url());
    if (/\/assets\/index-[^/]*\.js$/.test(pathname)) {
      const headers = response.headers();
      scripts.push({ encoding: headers['content-encoding'], vary: headers['vary'] });
    }
  });

  // The raw HTML, before any script has run (the request context runs none).
  const raw = await page.request.get(world.appUrl);
  expect(raw.ok()).toBe(true);
  expect(await raw.text()).toMatch(/<div id="root">[\s\S]*Loading Conch…/);

  await page.goto(world.appUrl);
  // Once loaded, the sign-in form has taken the loading line's place.
  await expect((await credentialField(page))).toBeVisible();
  await expect(page.getByText('Loading Conch…')).toHaveCount(0);

  expect(scripts.length).toBeGreaterThan(0);
  expect(scripts[0]?.encoding).toBe('gzip');
  expect(scripts[0]?.vary).toContain('Accept-Encoding');
});

// Issue #1084 (browser UX audit 4, F7): a page with no credential has nothing
// to ask whoami, so a signed-out load makes no request that is known to fail
// and the console has no error.
test('@cross F7 a signed-out load asks nothing of whoami and logs no console error', async ({ meet, world, browserName }) => {
  const { page } = await meet({ viewport: { width: 1440, height: 900 } });
  const errors = consoleErrors(page);
  const asked: string[] = [];
  page.on('request', (req) => {
    if (new URL(req.url()).pathname === '/v1/whoami') asked.push(req.method());
  });
  await page.goto(world.appUrl);
  await expect((await credentialField(page))).toBeVisible();
  // Let any late start-up request go out before looking.
  await page.waitForLoadState('networkidle');
  expect(asked, 'requests to whoami').toEqual([]);
  // WebKit logs, as an error, that it does not know the viewport meta key
  // "interactive-widget" (index.html; Chromium and Firefox honour or ignore it
  // quietly). The message is the engine's, about its own feature set, and the
  // page is right to set the key; it is dropped for WebKit only, by its exact
  // text, so any other console error there still fails.
  const engineNoise = (line: string) => browserName === 'webkit' && /^Viewport argument key "interactive-widget" not recognized and ignored\. \S+$/.test(line);
  expect(errors.filter((line) => !engineNoise(line))).toEqual([]);
});
