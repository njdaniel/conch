// Issue #728: an operator renames a channel in the browser. The page shows the
// new name and address without reloading, and a reload lands on it. A second
// page open on the channel moves too, through its events socket, and a page
// opened later on the old address lands on the fallback channel. A page in
// the channel's voice stays in voice, its presence as it was, and what it asks
// of conchd next (a transmit report, a session) names the new name. A member
// is offered no control, and the server refuses the member anyway.
//
// The channel renamed in the shared world is one this spec makes, the
// operator's alone, so no other spec's channels change name; the voice half
// runs in a voice world of its own (voice-world.ts), whose channel it renames.
import type { Browser, Page, WebSocket } from '@playwright/test';
import { createChannelResponse, createChannelResponseV1, listChannelsResponse, renameChannelResponseV1, type CreateChannelRequest, type CreateChannelRequestV1, type RenameChannelRequestV1 } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { errorV0 } from '../src/schema/error';
import { listMessagesResponseV2 } from '../src/schema/message';
import { post } from './api';
import { inVoiceList, notSendingText, sendingText, closeAll, channelButton, credentialField, expect, messages, rememberPushToTalk, signIn, statusLine, test } from './fixtures';
import { dockerAvailable, startVoiceWorld, watchPage, type Member, type VoiceWorld } from './voice-world';
import { call, ok, type World } from './world';

const nav = (page: Page) => page.getByRole('navigation', { name: 'Channels' });
const panel = (page: Page) => page.getByRole('region', { name: 'Members list' });
const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

// The channel a page lands on when nothing it chose names one it can see
// (issue #556): #general when listed, else the first.
function fallback(names: readonly string[]): string | undefined {
  return names.includes('general') ? 'general' : names[0];
}

// operatorPage signs a new person in as the world's operator, on the address
// given, past the operator warning.
async function operatorPage(meet: () => Promise<{ page: Page }>, world: World, hash = ''): Promise<Page> {
  const { page } = await meet();
  await page.goto(world.appUrl + hash);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  return page;
}

// sockets lists the path of every socket a page opens, from now on: never
// the address, which holds a ticket.
function sockets(page: Page): string[] {
  const opened: string[] = [];
  page.on('websocket', (ws) => {
    opened.push(new URL(ws.url()).pathname);
  });
  return opened;
}

// requests lists the page's API calls as method and path, with the query
// preserved for presence updates that share the transmit report's route.
function requests(page: Page): string[] {
  const seen: string[] = [];
  page.on('request', (req) => {
    const url = new URL(req.url());
    if (url.pathname.startsWith('/v')) seen.push(`${req.method()} ${url.pathname}${url.searchParams.has('presence') ? url.search : ''}`);
  });
  return seen;
}

// showsOpen checks that a page has the channel open by that name: its button
// is the current one, its heading and composer name it, and so does the
// address.
async function showsOpen(page: Page, name: string): Promise<void> {
  await expect(channelButton(page, name)).toHaveAttribute('aria-current', 'true');
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
  await expect(page.getByLabel(`Message #${name}`)).toBeVisible();
  await expect.poll(() => page.evaluate(() => window.location.hash)).toBe(`#/c/${encodeURIComponent(name)}`);
}

// The test does not sign out: that would revoke the world's operator
// credential, which later specs use.
test('C728 an operator renames the open channel; a second page moves too; a reload and a later page land where they should', async ({ meet, world }) => {
  const from = `c728-${String(Date.now())}`;
  const to = `${from}-renamed`;
  const made: CreateChannelRequest = { name: from };
  const channel = (await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, made)).channel;

  const a = await operatorPage(meet, world);
  const b = await operatorPage(meet, world);
  for (const page of [a, b]) {
    await channelButton(page, from).click();
    await showsOpen(page, from);
    // The events socket is live: the panel has its roster.
    await expect(panel(page).getByRole('heading', { name: 'People' })).toBeVisible();
    // The message socket is open: the composer takes a message. Until then
    // its first open could still come, and be counted below as one the
    // rename caused (issue #802).
    await expect(page.getByLabel(`Message #${from}`)).toBeEnabled();
  }
  const opened = { a: sockets(a), b: sockets(b) };
  const asked = requests(a);
  // Set on the page itself: a reload would lose it.
  for (const page of [a, b]) await page.evaluate(() => Object.assign(window, { c728: 'not reloaded' }));

  // A renames from the channel list.
  await nav(a).getByRole('button', { name: `Actions for ${from}` }).click();
  await nav(a).getByRole('menuitem', { name: 'Rename channel…' }).click();
  const form = a.getByRole('form', { name: 'Rename channel' });
  await expect(form.getByLabel('New name')).toHaveValue(from);
  await form.getByLabel('New name').fill(to);
  await form.getByRole('button', { name: 'Rename channel' }).click();
  await expect(form).toHaveCount(0);
  await showsOpen(a, to);
  await expect(channelButton(a, from)).toHaveCount(0);
  expect(asked.filter((r) => r.startsWith('PUT') && r.endsWith('/name'))).toEqual([`PUT /v1/channels/${String(channel.id)}/name`]);

  // B was told by its events socket, and moved without doing anything.
  await showsOpen(b, to);
  await expect(channelButton(b, from)).toHaveCount(0);

  // Neither page reloaded or opened a socket again; both still follow the
  // channel live, under its new name, and A asks nothing by the old one.
  for (const page of [a, b]) expect(await page.evaluate(() => (window as unknown as { c728?: string }).c728)).toBe('not reloaded');
  expect(opened, 'sockets opened after the rename').toEqual({ a: [], b: [] });
  const said = `after the rename ${String(Date.now())}`;
  await post(world, world.tokens.operator, to, said);
  for (const page of [a, b]) await expect(messages(page).getByText(said)).toBeVisible();
  const renameAt = asked.findIndex((r) => r.startsWith('PUT') && r.endsWith('/name'));
  expect(asked.slice(renameAt).filter((r) => r.includes(`/${from}/`) || r.endsWith(`/${from}`))).toEqual([]);

  // The server holds the new name, and the old one is no channel's.
  const list = (await ok(world, world.tokens.operator, 'GET', '/v1/channels', listChannelsResponse)).channels;
  expect(list.filter((c) => c.id === channel.id).map((c) => c.name)).toEqual([to]);
  expect((await call(world, world.tokens.operator, 'GET', `/v1/channels/${encodeURIComponent(from)}/members`)).status).toBe(404);

  // A reload lands on the new name.
  await a.reload();
  await expect(statusLine(a)).toContainText('Connected');
  await showsOpen(a, to);

  // A page opened later on the old address lands where a link to a channel
  // it cannot see lands: the fallback.
  const c = await operatorPage(meet, world, `#/c/${encodeURIComponent(from)}`);
  const landing = fallback(list.map((ch) => ch.name));
  expect(landing).toBeDefined();
  await showsOpen(c, landing ?? '');
  await expect(channelButton(c, from)).toHaveCount(0);
  await expect(channelButton(c, to)).toBeVisible();
});

test('C728 a rename refused because the channel was renamed meanwhile says so, moves the page and keeps the name typed', async ({ meet, world }) => {
  const from = `c728s-${String(Date.now())}`;
  const elsewhere = `${from}-elsewhere`;
  const channel = (await ok(world, world.tokens.operator, 'POST', '/v0/channels', createChannelResponse, { name: from })).channel;
  // This page's events socket reaches nothing (a stand-in that says nothing),
  // as for a page whose socket was down when the rename went out: it learns
  // of the rename only when the server refuses its own.
  const { page } = await meet();
  await page.routeWebSocket(/\/v1\/events\/ws/, () => undefined);
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
  await channelButton(page, from).click();
  await showsOpen(page, from);
  await nav(page).getByRole('button', { name: `Actions for ${from}` }).click();
  await nav(page).getByRole('menuitem', { name: 'Rename channel…' }).click();
  const form = page.getByRole('form', { name: 'Rename channel' });

  // Another operator renames it first, as a script would.
  const request: RenameChannelRequestV1 = { name: elsewhere, from };
  expect((await ok(world, world.tokens.operator, 'PUT', `/v1/channels/${String(channel.id)}/name`, renameChannelResponseV1, request)).channel.name).toBe(elsewhere);

  await form.getByLabel('New name').fill(`${from}-mine`);
  await form.getByRole('button', { name: 'Rename channel' }).click();
  await expect(nav(page).getByText(`The channel was renamed to #${elsewhere} meanwhile; look again.`)).toBeVisible();
  await expect(form.getByLabel('New name')).toHaveValue(`${from}-mine`);
  await showsOpen(page, elsewhere);
  const now = await ok(world, world.tokens.operator, 'GET', '/v1/channels', listChannelsResponse);
  expect(now.channels.filter((c) => c.id === channel.id).map((c) => c.name)).toEqual([elsewhere]);
});

test('C728 a member is offered no control, and the server refuses the member anyway', async ({ meet, world }) => {
  const { page } = await meet();
  await signIn(page, world, world.tokens.browser, 'browser-test');
  await expect(channelButton(page, 'general')).toHaveAttribute('aria-current', 'true');
  await expect(nav(page).getByRole('button', { name: /^Rename/ })).toHaveCount(0);
  await expect(page.getByRole('form', { name: 'Rename channel' })).toHaveCount(0);

  const general = (await ok(world, world.tokens.browser, 'GET', '/v1/channels', listChannelsResponse)).channels.find((c) => c.name === 'general');
  expect(general).toBeDefined();
  const request: RenameChannelRequestV1 = { name: `c728-member-${String(Date.now())}`, from: 'general' };
  const refused = await call(world, world.tokens.browser, 'PUT', `/v1/channels/${String(general?.id ?? 0)}/name`, request);
  expect(refused.status).toBe(403);
  expect(errorV0(refused.body)).toEqual([]);
  expect((refused.body as { code: string }).code).toBe('forbidden');
  const after = (await ok(world, world.tokens.browser, 'GET', '/v1/channels', listChannelsResponse)).channels.map((c) => c.name);
  expect(after).toContain('general');
});

// Issue #3734: the signal of a change goes to the events socket of the channel
// on screen. Between that socket's end and the open of the next channel's there
// is none, and the server does not send the signal again. The gap is kept open
// here by holding the next sockets' tickets back until the change is made.
test('a channel renamed, or one the person is added to, while the next channel is opening shows as it is now', async ({ meet, world, secrets }) => {
  const op = world.tokens.operator;
  const tag = Date.now().toString(36).slice(-6);
  const person = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: `r3734-${tag}` } satisfies CreatePrincipalRequest)).principal;
  const { token } = await ok(world, op, 'POST', `/v1/principals/${String(person.id)}/credentials`, createCredentialResponseV1, { label: 'r3734' } satisfies CreateCredentialRequestV1);
  secrets.push(token);
  // make makes a private channel with the person in it, and a message that
  // tells it from another of the same name.
  const make = async (name: string, says: string): Promise<number> => {
    const { channel } = await ok(world, op, 'POST', '/v1/channels', createChannelResponseV1, { name, visibility: 'private' } satisfies CreateChannelRequestV1);
    expect((await call(world, op, 'PUT', `/v1/channels/${name}/members/${String(person.id)}`)).status).toBeLessThan(300);
    await post(world, op, name, says);
    return channel.id;
  };
  const rename = async (id: number, from: string, to: string): Promise<void> => {
    await ok(world, op, 'PUT', `/v1/channels/${String(id)}/name`, renameChannelResponseV1, { name: to, from } satisfies RenameChannelRequestV1);
  };
  const [one, two, plan] = [`one-${tag}`, `two-${tag}`, `plan-${tag}`];
  await make(one, 'this is one');
  await make(two, 'this is two');
  const planId = await make(plan, 'the first plan');

  const { page } = await meet();
  const asked = requests(page);
  const lists = () => asked.filter((r) => r === 'GET /v1/channels').length;
  const events: WebSocket[] = [];
  page.on('websocket', (ws) => {
    if (new URL(ws.url()).pathname === '/v1/events/ws') events.push(ws);
  });
  // openMeanwhile opens a channel, and makes a change after the last events
  // socket has closed and before the next one gets its ticket.
  const openMeanwhile = async (name: string, change: () => Promise<void>): Promise<void> => {
    let give: () => void = () => undefined;
    const given = new Promise<void>((resolve) => {
      give = resolve;
    });
    await page.route('**/v1/ws-tickets', async (route) => {
      await given;
      await route.continue();
    });
    const sockets = events.length;
    expect(sockets).toBeGreaterThan(0);
    await channelButton(page, name).click();
    await expect.poll(() => events.every((ws) => ws.isClosed())).toBe(true);
    await change();
    expect(events, 'no events socket hears of the change').toHaveLength(sockets);
    give();
    await expect(page.getByLabel(`Message #${name}`)).toBeEnabled();
    await page.unroute('**/v1/ws-tickets');
  };

  await signIn(page, world, token, person.name);
  await channelButton(page, one).click();
  await showsOpen(page, one);
  await expect(panel(page).getByRole('heading', { name: 'People' })).toBeVisible();
  await expect(page.getByLabel(`Message #${one}`)).toBeEnabled();

  // Renamed, and its old name on a new channel the person is added to.
  let before = lists();
  await openMeanwhile(two, async () => {
    await rename(planId, plan, `${plan}-old`);
    await make(plan, 'the second plan');
  });
  await expect(channelButton(page, `${plan}-old`)).toBeVisible();
  await expect(channelButton(page, plan)).toBeVisible();
  expect(lists(), 'one read of the list').toBe(before + 1);
  // Each is what it says.
  await channelButton(page, plan).click();
  await expect(messages(page).getByText('the second plan')).toBeVisible();
  await expect(messages(page).getByText('the first plan')).toHaveCount(0);
  await channelButton(page, `${plan}-old`).click();
  await expect(messages(page).getByText('the first plan')).toBeVisible();
  await expect(page.getByLabel(`Message #${plan}-old`)).toBeEnabled();

  // Renamed alone: the old name is gone.
  before = lists();
  await openMeanwhile(one, () => rename(planId, `${plan}-old`, `${plan}-older`));
  await expect(channelButton(page, `${plan}-older`)).toBeVisible();
  await expect(channelButton(page, `${plan}-old`)).toHaveCount(0);
  expect(lists(), 'one read of the list').toBe(before + 1);
});

// The same gap at sign-in: the page has read its list and has no events socket
// yet. The page is given its sockets' tickets only after the change is made.
test('a channel the person is added to while they sign in shows without a reload', async ({ meet, world, secrets }) => {
  const op = world.tokens.operator;
  const tag = Date.now().toString(36).slice(-6);
  const person = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: `first-${tag}` } satisfies CreatePrincipalRequest)).principal;
  const { token } = await ok(world, op, 'POST', `/v1/principals/${String(person.id)}/credentials`, createCredentialResponseV1, { label: 'first open' } satisfies CreateCredentialRequestV1);
  secrets.push(token);
  const make = async (name: string): Promise<void> => {
    await ok(world, op, 'POST', '/v1/channels', createChannelResponseV1, { name, visibility: 'private' } satisfies CreateChannelRequestV1);
    expect((await call(world, op, 'PUT', `/v1/channels/${name}/members/${String(person.id)}`)).status).toBeLessThan(300);
  };
  const [held, added] = [`held-${tag}`, `added-${tag}`];
  await make(held);

  const { page } = await meet();
  const opened = sockets(page);
  let give: () => void = () => undefined;
  const given = new Promise<void>((resolve) => {
    give = resolve;
  });
  await page.route('**/v1/ws-tickets', async (route) => {
    await given;
    await route.continue();
  });
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await expect(channelButton(page, held)).toBeVisible();
  await make(added);
  expect(opened, 'no socket hears of the change').toEqual([]);
  await expect(channelButton(page, added)).toHaveCount(0);
  give();
  await expect(channelButton(page, added)).toBeVisible();
});

// Issue #3736: a page asks by name, and a name that moved to another channel is
// that channel's on the server at once. The page sends the id of the channel it
// means with the name, so nothing of one channel reaches the other.
test.describe('a channel renamed, and its name taken by another', () => {
  // The words of a message in a channel, as the server holds them now.
  const held = async (world: World, name: string): Promise<string[]> =>
    (await ok(world, world.tokens.operator, 'GET', `/v2/channels/${name}/messages?limit=100`, listMessagesResponseV2)).messages.map((m) => m.body);

  // setUp signs a new person in, on a channel of their own; swap renames
  // `name` to `name`-old and makes another channel of that name, which the
  // person is in too; passOn gives the name to the one they are on instead.
  async function setUp(world: World, secrets: string[], page: Page) {
    const op = world.tokens.operator;
    const tag = Date.now().toString(36).slice(-6);
    const person = (await ok(world, op, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: `r3736-${tag}` } satisfies CreatePrincipalRequest)).principal;
    const { token } = await ok(world, op, 'POST', `/v1/principals/${String(person.id)}/credentials`, createCredentialResponseV1, { label: 'r3736' } satisfies CreateCredentialRequestV1);
    secrets.push(token);
    const make = async (name: string, says: string): Promise<number> => {
      const { channel } = await ok(world, op, 'POST', '/v1/channels', createChannelResponseV1, { name, visibility: 'private' } satisfies CreateChannelRequestV1);
      expect((await call(world, op, 'PUT', `/v1/channels/${name}/members/${String(person.id)}`)).status).toBeLessThan(300);
      await post(world, op, name, says);
      return channel.id;
    };
    const [home, plan, old] = [`home-${tag}`, `plan-${tag}`, `plan-${tag}-old`];
    const homeId = await make(home, 'this is home');
    const planId = await make(plan, 'the first plan');
    const rename = async (id: number, from: string, to: string): Promise<void> => {
      await ok(world, op, 'PUT', `/v1/channels/${String(id)}/name`, renameChannelResponseV1, { name: to, from } satisfies RenameChannelRequestV1);
    };
    const swap = async (): Promise<void> => {
      await rename(planId, plan, old);
      await make(plan, 'the second plan');
    };
    // passOn gives the name to the channel the person is on.
    const passOn = async (): Promise<void> => {
      await rename(planId, plan, old);
      await rename(homeId, home, plan);
    };
    await signIn(page, world, token, person.name);
    await channelButton(page, home).click();
    await showsOpen(page, home);
    await expect(page.getByLabel(`Message #${home}`)).toBeEnabled();
    return { home, plan, old, swap, passOn };
  }

  test('before its sockets open: the page follows the channel it opened, and its live messages', async ({ meet, world, secrets }) => {
    const { page } = await meet();
    const { plan, old, swap } = await setUp(world, secrets, page);
    let give: () => void = () => undefined;
    const given = new Promise<void>((resolve) => {
      give = resolve;
    });
    await page.route('**/v1/ws-tickets', async (route) => {
      await given;
      await route.continue();
    });
    await channelButton(page, plan).click();
    await expect(messages(page).getByText('the first plan')).toBeVisible();
    await swap();
    give();

    await showsOpen(page, old);
    await expect(channelButton(page, plan)).toBeVisible();
    await expect(page.getByLabel(`Message #${old}`)).toBeEnabled();
    // A message of the channel that took the name does not reach this page;
    // one of the channel it opened, posted after it, does.
    await post(world, world.tokens.operator, plan, 'live in the second');
    await post(world, world.tokens.operator, old, 'live in the first');
    await expect(messages(page).getByText('live in the first')).toBeVisible();
    await expect(messages(page).getByText('live in the second')).toHaveCount(0);
    await expect(messages(page).getByText('the second plan')).toHaveCount(0);

    await page.getByLabel(`Message #${old}`).fill('mine');
    await page.getByRole('button', { name: 'Send' }).click();
    await expect.poll(() => held(world, old)).toContain('mine');
    expect(await held(world, plan)).not.toContain('mine');
  });

  test('just before Send: nothing is sent, the text stays, and Retry sends it to the right channel', async ({ meet, world, secrets }) => {
    const { page } = await meet();
    // The page's events socket reaches nothing, as in the moment before the
    // rename's frame arrives: it learns of the rename from the refusal.
    await page.routeWebSocket(/\/v1\/events\/ws/, () => undefined);
    let lists = 0;
    page.on('response', (r) => {
      if (r.request().method() === 'GET' && new URL(r.url()).pathname === '/v1/channels') lists++;
    });
    const { plan, old, swap } = await setUp(world, secrets, page);
    const before = lists;
    await channelButton(page, plan).click();
    await expect(page.getByLabel(`Message #${plan}`)).toBeEnabled();
    // The read of the list that goes with the opening is over.
    await expect.poll(() => lists).toBeGreaterThan(before);
    await expect(messages(page).getByText('the first plan')).toBeVisible();
    await page.getByLabel(`Message #${plan}`).fill('for the first plan only');
    const posts: string[] = [];
    page.on('request', (r) => {
      if (r.method() === 'POST' && r.url().includes('/messages')) posts.push(new URL(r.url()).pathname);
    });
    await swap();
    await page.getByRole('button', { name: 'Send' }).click();

    await expect(page.getByText("This channel's name changed. Your message was not sent; press Retry to send it.")).toBeVisible();
    await showsOpen(page, old);
    await expect(messages(page).getByText('for the first plan only')).toBeVisible();
    for (const name of [plan, old]) expect(await held(world, name)).not.toContain('for the first plan only');
    expect(posts).toEqual([`/v2/channels/${plan}/messages`]);

    await messages(page).getByRole('button', { name: 'Retry' }).click();
    await expect.poll(() => held(world, old)).toContain('for the first plan only');
    expect(await held(world, plan)).not.toContain('for the first plan only');
    expect(posts).toEqual([`/v2/channels/${plan}/messages`, `/v2/channels/${old}/messages`]);
    await expect(messages(page).getByRole('button', { name: 'Retry' })).toHaveCount(0);
  });
  // By the frame that the open channel's events socket gets, which names it
  // alone, or by the list read again, which has both names at once.
  for (const told of ['its events socket', 'the list'] as const) {
    test(`by the channel on screen, told by ${told}: each keeps its own draft, and sends it to itself`, async ({ meet, world, secrets }) => {
      const { page } = await meet();
      if (told === 'the list') await page.routeWebSocket(/\/v1\/events\/ws/, () => undefined);
      const { home, plan, old, passOn } = await setUp(world, secrets, page);
      await channelButton(page, plan).click();
      await page.getByLabel(`Message #${plan}`).fill('for the plan');
      await channelButton(page, home).click();
      await page.getByLabel(`Message #${home}`).fill('for home');
      await expect(messages(page).getByText('this is home')).toBeVisible();
      if (told === 'its events socket') await expect(panel(page).getByRole('heading', { name: 'People' })).toBeVisible();
      await expect(page.getByLabel(`Message #${home}`)).toBeEnabled();

      await passOn();
      if (told === 'the list') await page.evaluate(() => window.dispatchEvent(new Event('focus')));
      await showsOpen(page, plan);
      await expect(channelButton(page, old)).toBeVisible();
      await expect(channelButton(page, home)).toHaveCount(0);
      await expect(messages(page).getByText('this is home')).toBeVisible();
      await expect(page.getByLabel(`Message #${plan}`)).toHaveValue('for home');
      await page.getByRole('button', { name: 'Send' }).click();
      await expect.poll(() => held(world, plan)).toEqual(expect.arrayContaining(['this is home', 'for home']));
      expect(await held(world, old)).toEqual(['the first plan']);

      await channelButton(page, old).click();
      await expect(messages(page).getByText('the first plan')).toBeVisible();
      await expect(page.getByLabel(`Message #${old}`)).toHaveValue('for the plan');
    });
  }
});

test.describe('in voice, with LiveKit', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('browser voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the browser voice suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  async function person(browser: Browser, who: 'alice' | Member) {
    const context = await browser.newContext();
    // Not about the mode: push to talk, chosen before joining (issue #1244).
    await rememberPushToTalk(context);
    const page = await context.newPage();
    const watch = await watchPage(page, vw);
    const opened = sockets(page);
    const asked = requests(page);
    const m = typeof who === 'string' ? vw[who] : who;
    await signIn(page, vw, m.token, m.name);
    await channelButton(page, vw.channel).click();
    return { context, page, watch, opened, asked, member: m };
  }

  test('a page in voice stays in voice, its presence as it was, and asks conchd by the new name from then on', async ({ browser }) => {
    const dave = await vw.addMember('dave');
    const a = await person(browser, 'alice');
    const d = await person(browser, dave);
    try {
      for (const p of [a, d]) {
        await voiceRegion(p.page).getByRole('button', { name: 'Join voice' }).click();
        await expect(voiceRegion(p.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      }
      const inVoice = inVoiceList(a.page);
      await expect(inVoice).toContainText(a.member.name);
      await expect(inVoice).toContainText('dave');
      await expect(panel(a.page).getByRole('heading', { name: 'People' })).toBeVisible();
      // Its message socket is open too, so a late first open is not counted
      // as one the rename caused (issue #802).
      await expect(a.page.getByLabel(`Message #${vw.channel}`)).toBeEnabled();
      const roster = await inVoice.textContent();
      const socketsBefore = a.opened.length;
      const sessionsBefore = a.asked.filter((r) => r.endsWith('/voice/session')).length;

      // An operator renames the channel, as a script would.
      const id = (await vw.api(vw.operator, 'GET', '/v1/channels').then((r) => JSON.parse(r.text) as { channels: { id: number; name: string }[] })).channels.find(
        (c) => c.name === vw.channel,
      )?.id;
      expect(id).toBeDefined();
      const to = 'voice-lounge';
      const request: RenameChannelRequestV1 = { name: to, from: vw.channel };
      expect((await vw.api(vw.operator, 'PUT', `/v1/channels/${String(id ?? 0)}/name`, request)).status).toBe(200);

      // The page moves, and voice does not: still connected, the same people,
      // no socket opened again and no new session asked for.
      await expect(channelButton(a.page, to)).toHaveAttribute('aria-current', 'true');
      await expect(voiceRegion(a.page)).toContainText(`Connected · #${to}`);
      await expect(inVoice).toHaveText(roster ?? '');
      expect(a.opened.slice(socketsBefore), 'sockets opened after the rename').toEqual([]);
      expect(a.asked.filter((r) => r.endsWith('/voice/session'))).toHaveLength(sessionsBefore);
      const renamedAt = a.asked.length;

      // A press and a release report under the new name.
      await a.page.getByRole('heading', { name: 'Conch' }).click();
      await a.page.keyboard.down('Backquote');
      await expect(voiceRegion(a.page).locator('.voice-tx')).toHaveText(sendingText);
      await a.page.keyboard.up('Backquote');
      await expect(voiceRegion(a.page).locator('.voice-tx')).toHaveText(notSendingText);
      await expect.poll(() => a.asked.slice(renamedAt).filter((r) => r.endsWith('/voice/transmit'))).toEqual([
        `POST /v1/channels/${to}/voice/transmit`,
        `POST /v1/channels/${to}/voice/transmit`,
      ]);

      // The room renewed (another holder disabled): the page asks for its
      // next session by the new name and is back in voice by itself.
      await vw.disable(dave);
      await expect.poll(() => a.asked.slice(renamedAt).filter((r) => r.endsWith('/voice/session')), { timeout: 30_000 }).toEqual([`POST /v1/channels/${to}/voice/session`]);
      await expect(voiceRegion(a.page)).toContainText(`Connected · #${to}`, { timeout: 30_000 });
      expect(a.asked.slice(renamedAt).filter((r) => r.includes(`/${vw.channel}/`))).toEqual([]);
      await a.watch.settled();
    } finally {
      await closeAll(a.context);
      await closeAll(d.context);
    }
  });
});
