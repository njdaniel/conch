// Issue #3813: an answer lost before or after the server stored the message
// survives a reload without an automatic second post.
import { history } from './api';
import { expect, messages, signIn, test } from './fixtures';

test('@cross #3813 a lost answer comes back once after a reload, and only the undelivered line is retried', async ({ meet, world }) => {
  const { page } = await meet();
  // The message socket is cut until the reload, and so is the history once the
  // channel is open: either would settle the first message's line before.
  await page.routeWebSocket(/\/v2\/ws/, () => undefined);
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const arrived = `answer lost after arrival ${String(Date.now())}`;
  const undelivered = `answer lost before arrival ${String(Date.now())}`;

  const composer = page.getByLabel('Message #general');
  await expect(composer).toBeEnabled();
  await expect(messages(page)).toBeVisible();
  await page.route(/\/v2\/channels\/general\/messages(\?|$)/, async (route) => {
    if (route.request().method() !== 'POST') return route.abort('aborted');
    const body = (route.request().postDataJSON() as { readonly body?: unknown }).body;
    if (body === arrived) {
      await route.fetch();
      await route.abort('aborted');
      return;
    }
    if (body === undelivered) {
      await route.abort('aborted');
      return;
    }
    await route.continue();
  });

  await composer.fill(arrived);
  await composer.press('Enter');
  await expect(messages(page).getByRole('listitem').filter({ hasText: arrived })).toContainText('Not confirmed');
  await composer.fill(undelivered);
  await composer.press('Enter');
  await expect(messages(page).getByRole('listitem').filter({ hasText: undelivered })).toContainText('Not confirmed');
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === arrived)).toHaveLength(1);
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === undelivered)).toHaveLength(0);

  await page.unrouteAll({ behavior: 'wait' });
  await page.routeWebSocket(/\/v2\/ws/, (ws) => { ws.connectToServer(); });
  await page.reload();
  const log = messages(page);
  await expect(log.getByRole('listitem').filter({ hasText: arrived })).toHaveCount(1);
  await expect(log.getByRole('listitem').filter({ hasText: arrived })).not.toContainText('Not confirmed');
  const restored = log.getByRole('listitem').filter({ hasText: undelivered });
  await expect(restored).toHaveCount(1);
  await expect(restored).toContainText('Not confirmed');
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === arrived)).toHaveLength(1);
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === undelivered)).toHaveLength(0);

  await restored.getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(log.getByRole('listitem').filter({ hasText: undelivered })).toHaveCount(1);
  await expect(restored).toContainText('Sent');
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === arrived)).toHaveLength(1);
  expect((await history(world, world.tokens.browser, 'general')).filter((message) => message.body === undelivered)).toHaveLength(1);
});
