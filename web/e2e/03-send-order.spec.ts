// Issue #3818: one person's quick sends reach everyone in composer order.
import { expect, messages, signIn, test } from './fixtures';

test('@cross #3818 two quick sends stay in order for another person when the first response is slow', async ({ meet, world }) => {
  const sender = (await meet()).page;
  const observer = (await meet()).page;
  await signIn(sender, world, world.tokens.browser, 'browser-test');
  await signIn(observer, world, world.tokens.guest, 'jamie-test');
  const stamp = String(Date.now());
  const first = `3818 quick send first ${stamp}`;
  const second = `3818 quick send second ${stamp}`;
  const posted: string[] = [];

  await sender.route('**/v2/channels/general/messages*', async (route) => {
    if (route.request().method() !== 'POST') return route.continue();
    const body = (route.request().postDataJSON() as { readonly body?: unknown }).body;
    if (typeof body !== 'string') return route.continue();
    posted.push(body);
    if (body === first) await new Promise((resolve) => setTimeout(resolve, 800));
    await route.continue();
  });

  const composer = sender.getByLabel('Message #general');
  await composer.fill(first);
  await composer.press('Enter');
  await composer.fill(second);
  await composer.press('Enter');

  const observed = messages(observer).getByRole('listitem').filter({ hasText: stamp });
  await expect(observed).toHaveCount(2);
  await expect(observed.locator('.body')).toHaveText([first, second]);
  expect(posted).toEqual([first, second]);
});
