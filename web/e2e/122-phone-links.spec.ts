import { makeChannel, makeMemberLink, memberOf, post, reply } from './api';
import { accountPassword, expect, mainNav, openChannel, phones, showView, signIn, signInWithPassword, statusLine, test } from './fixtures';
import { dockerAvailable, startVoiceWorld } from './voice-world';
import { ok, principalId } from './world';
import { hashForChannel, hashForMessage } from '../src/route';
import { openDMResponseV1, postDMMessageResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import type { Page } from '@playwright/test';

const phone = phones[0][1];
const tab = (page: Page, name: string) => mainNav(page).getByRole('button', { name, exact: true });
const dmList = (page: Page) => page.getByRole('navigation', { name: 'Direct messages' });
const row = (page: Page, id: number) => page.locator(`[data-message-id="${String(id)}"]`);
const settings = (page: Page) => page.getByRole('dialog', { name: 'Settings' });
const goToSettings = (page: Page) => page.getByRole('button', { name: /^Settings, signed in as / }).tap();

async function shownMessage(page: Page, id: number) {
  await expect(row(page, id).filter({ visible: true })).toHaveCount(1);
  await expect(row(page, id).filter({ visible: true })).toBeInViewport();
  await expect(row(page, id).filter({ visible: true })).toBeFocused();
}

const linked = test.extend<{ room: {
  name: string;
  page: Page;
  open: () => Promise<void>;
  navigate: (hash: string) => Promise<unknown>;
  message: number;
  root: number;
  response: number;
  peer: string;
  writeFromPeer: (body: string) => Promise<void>;
} }>({
  room: async ({ meet, secrets, world }, use) => {
    const name = `p3945-${Date.now().toString(36)}`;
    await makeChannel(world, name);
    const { code } = await makeMemberLink(world, world.tokens.operator, { kind: 'member', max_uses: 2, landing_channels: ['general', name] });
    secrets.push(code);
    const redeem = (name: string) => ok(world, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
    const reader = await redeem(`${name}-reader`);
    const peer = await redeem(`${name}-peer`);
    secrets.push(reader.token, peer.token);
    await memberOf(world, name, await principalId(world, world.tokens.guest), true);
    const message = await post(world, peer.token, name, 'A message to open');
    const root = await post(world, peer.token, name, 'A thread to open');
    const response = await reply(world, peer.token, name, root.id, 'A reply to open');
    await ok(world, reader.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: peer.principal.id });
    const { page } = await meet(phone);
    const open = async () => {
      await page.goto(world.appUrl);
      await signInWithPassword(page, reader.principal.name);
      await expect(statusLine(page)).toContainText('Connected');
      await openChannel(page, 'general');
    };
    await use({ name, page, open, navigate: (hash) => page.goto(world.appUrl + hash),
      message: message.id, root: root.id, response: response.id, peer: peer.principal.name,
      writeFromPeer: async (body) => {
        // An empty conversation is hidden from the other person until they open it.
        const { conversation } = await ok(world, peer.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: reader.principal.id });
        await ok(world, peer.token, 'POST', `/v1/dms/${String(conversation.id)}/messages`, postDMMessageResponseV1, { body, client_nonce: crypto.randomUUID() });
      } });
  },
});

linked('Channels follows a message, then respects the next tab choice', async ({ room, world }) => {
  const { page } = room;
  const sockets: (() => void)[] = [];
  await page.routeWebSocket('**/*', (socket) => {
    socket.connectToServer();
    sockets.push(() => { void socket.close(); });
  });
  await room.open();
  const draft = page.getByRole('textbox', { name: 'Message #general' });
  await draft.fill('Finish this later');
  await showView(page, 'Channels');
  await room.navigate(hashForMessage(room.name, room.message));
  await shownMessage(page, room.message);

  await showView(page, 'Channels');

  await page.context().setOffline(true);
  for (const close of sockets) close();
  await expect(statusLine(page)).toContainText(/Reconnecting|Disconnected/);
  await page.context().setOffline(false);
  await expect(statusLine(page)).toContainText('Connected');
  await post(world, world.tokens.guest, room.name, 'An arrival after following the link');
  await expect(page.getByText('An arrival after following the link', { exact: true })).toBeAttached();
  await expect(tab(page, 'Channels')).toHaveAttribute('aria-current', 'page');

  await page.goBack();
  await expect(draft).toBeVisible();
  await expect(draft).toHaveValue('Finish this later');
  await page.goForward();
  await shownMessage(page, room.message);
});

test('A link followed from a running voice session leaves it connected', async ({ meet, secrets, world }) => {
  if (!dockerAvailable() && process.env['CI'] !== undefined) throw new Error('the voice case needs Docker for the pinned LiveKit image');
  test.skip(!dockerAvailable(), 'Docker is not available; the voice case needs it');
  const voiceWorld = await startVoiceWorld(world);
  try {
    secrets.push(...voiceWorld.secrets);
    const local = { ...world, origin: voiceWorld.origin };
    const message = await post(local, voiceWorld.bob.token, voiceWorld.channel, 'A link while in voice');
    const { page } = await meet(phone);
    await signIn(page, voiceWorld, voiceWorld.alice.token, voiceWorld.alice.name);
    await openChannel(page, voiceWorld.channel);
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    await voice.getByRole('button', { name: /^Join voice/ }).tap();
    await expect(voice).toContainText('Connected');
    await page.goto(voiceWorld.appUrl + hashForMessage(voiceWorld.channel, message.id));
    await shownMessage(page, message.id);
    await expect(voice.getByRole('button', { name: /^In voice in / })).toBeVisible();
    await expect(voice.getByRole('button', { name: 'Leave voice', exact: true })).toBeVisible();
  } finally {
    voiceWorld.stop();
  }
});

linked('Members follows a message in the same channel', async ({ room, world }) => {
  const { page } = room;
  await room.open();
  await openChannel(page, room.name);
  await page.getByRole('button', { name: 'Members', exact: true }).tap();
  await expect(page.getByRole('region', { name: 'Members list' })).toBeVisible();
  await room.navigate(hashForMessage(room.name, room.message));
  await shownMessage(page, room.message);

  const url = world.appUrl + hashForMessage(room.name, room.response);
  const posted = await post(world, world.tokens.guest, room.name, `Read this reply ${url}`);
  const link = row(page, posted.id).getByRole('link');
  await expect(link).toHaveAttribute('href', url);
  const [opened] = await Promise.all([page.context().waitForEvent('page'), link.tap()]);
  await shownMessage(opened, room.response);
});

linked('Voice follows a channel address', async ({ room }) => {
  const { page } = room;
  await room.open();
  await showView(page, 'Voice');
  await room.navigate(hashForChannel(room.name));
  await expect(tab(page, 'Chat')).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('heading', { name: room.name, exact: true })).toBeFocused();
});

linked('Settings keeps unfinished text when a link shows chat', async ({ room }) => {
  const { page } = room;
  await room.open();
  await goToSettings(page);
  const account = settings(page).getByRole('button', { name: 'Change your name', exact: true });
  await account.tap();
  const password = settings(page).getByLabel('New name', { exact: true });
  await password.fill('unfinished settings text');
  await room.navigate(hashForMessage(room.name, room.message));
  await shownMessage(page, room.message);
  await goToSettings(page);
  if (!(await password.isVisible())) await account.tap();
  await expect(password).toHaveValue('unfinished settings text');
});

linked('Direct message list follows a link to a reply', async ({ room }) => {
  const { page } = room;
  await room.open();
  await showView(page, 'Channels');
  await expect(dmList(page).getByRole('button', { name: room.peer, exact: true })).toBeVisible();
  await room.navigate(hashForMessage(room.name, room.response));
  await shownMessage(page, room.response);
  await expect(page.getByRole('region', { name: /^Thread around / })).toBeVisible();
});

linked('A link that cannot be opened says so in Chat, and keeps the draft of the direct message it leaves', async ({ room }) => {
  const { page } = room;
  await room.open();
  await showView(page, 'Channels');
  const peer = dmList(page).getByRole('button', { name: room.peer, exact: true });
  await peer.tap();
  const draft = page.getByRole('region', { name: `Conversation with ${room.peer}` }).getByRole('textbox');
  await draft.fill('Unsent direct message');
  await showView(page, 'Channels');
  await room.navigate(hashForMessage('absent-channel', room.message));
  await expect(page.getByText("This message isn't available", { exact: true })).toBeInViewport();
  await expect(tab(page, 'Chat')).toHaveAttribute('aria-current', 'page');
  await showView(page, 'Channels');
  await peer.tap();
  await expect(draft).toHaveValue('Unsent direct message');
});

linked('A question in Settings stays until it is answered', async ({ room }) => {
  const { page } = room;
  await room.open();
  await goToSettings(page);
  await settings(page).getByRole('button', { name: 'Sign out', exact: true }).tap();
  const cancel = settings(page).getByRole('button', { name: 'Cancel', exact: true });
  await expect(cancel).toBeFocused();
  await room.navigate(hashForMessage(room.name, room.message));
  await expect(page.locator('#conversation-heading')).toHaveText(room.name);
  await expect(cancel).toBeVisible();
  await cancel.tap();
  await settings(page).getByRole('button', { name: 'Close', exact: true }).tap();
  await expect(row(page, room.message).filter({ visible: true })).toBeInViewport();
});

linked('Notification opens its channel from Channels', async ({ room, world }) => {
  const { page } = room;
  await room.open();
  await goToSettings(page);
  await settings(page).getByLabel('Message notifications').selectOption('all');
  await settings(page).getByRole('button', { name: 'Close', exact: true }).tap();
  await showView(page, 'Channels');
  await post(world, world.tokens.guest, room.name, 'Follow this notification');
  const bell = page.getByRole('button', { name: /^Notifications \([1-9]/ });
  await bell.tap();
  await page.getByRole('region', { name: 'Notifications', exact: true }).getByRole('button', { name: /Follow this notification/ }).tap();
  await expect(tab(page, 'Chat')).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('heading', { name: room.name, exact: true })).toBeVisible();
});

linked('Notification of a direct message opens it from Voice, and the focus goes to it', async ({ room }) => {
  const { page } = room;
  await room.open();
  await goToSettings(page);
  await settings(page).getByLabel('Message notifications').selectOption('all');
  await settings(page).getByRole('button', { name: 'Close', exact: true }).tap();
  await showView(page, 'Voice');
  await room.writeFromPeer('Are you there?');
  await page.getByRole('button', { name: /^Notifications \([1-9]/ }).tap();
  await page.getByRole('region', { name: 'Notifications', exact: true }).getByRole('button', { name: new RegExp(room.peer) }).tap();
  const dm = page.getByRole('region', { name: `Conversation with ${room.peer}` });
  await expect(dm).toBeVisible();
  await expect(dm.getByRole('button', { name: 'Back', exact: true })).toBeFocused();
});
