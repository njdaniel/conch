import { makeChannel, memberOf, post } from './api';
import { expect, messages, openChannel, signIn, test } from './fixtures';
import { principalId } from './world';

// Chromium's developer protocol changes the zone of a page that is open, as a
// computer that travels does. No event tells the page.
test('times follow the computer to a new time zone while the page is open', async ({ meet, world }) => {
  const channel = `time-zone-${Date.now().toString(36)}`;
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  const message = await post(world, token, channel, 'Sent before the flight');
  const at = new Date(message.created_at);
  const clock = (timeZone: string) => new Intl.DateTimeFormat('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone }).format(at);

  const { page } = await meet();
  const computer = await page.context().newCDPSession(page);
  const travel = (timezoneId: string) => computer.send('Emulation.setTimezoneOverride', { timezoneId });
  await travel('UTC');
  await signIn(page, world, token, 'browser-test');
  await openChannel(page, channel);
  const time = messages(page).locator(`[data-message-id="${String(message.id)}"] .msg-head time`);
  await expect(time).toHaveText(clock('UTC'));
  const box = page.getByRole('textbox', { name: `Message #${channel}` });
  await box.fill('half typed');

  await travel('Asia/Tokyo');
  await page.evaluate(() => { window.dispatchEvent(new Event('focus')); });
  await expect(time).toHaveText(clock('Asia/Tokyo'));
  await expect(box).toHaveValue('half typed');
});
