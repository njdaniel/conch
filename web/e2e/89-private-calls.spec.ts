// #2036: private 1:1 calls over a real LiveKit, with Cloud unreachable. Two
// humans, a second device of the callee and an outsider are separate browser
// contexts of one voice world (voice-world.ts: conchd plus the pinned LiveKit
// in Docker). The microphone is Chromium's fake one; nothing here is a real
// device. Every measured bound is recorded as a test annotation and printed as
// "#2036 bound <name>: <n> ms"; docs/testing.md holds the observed figures.
//
// The desktop path (the Rust helper) is desktop/tests/e2e/private-call-live.test.ts.
// The tests that wait out a timer (the 40 s ring, the 20 s grace, the SDK's
// 10 s for an answer, twice) are @heavy. Not here: LiveKit restarted (a follow-up),
// camera and screen share in a call (#2053, #2054).
import type { Browser, BrowserContext, Page, WebSocketRoute } from '@playwright/test';
import { call, loadWorld, ok, type World } from './world';
import { makeMemberLink } from './api';
import { accountPassword, closeAll, expect, openChannel, openCommunityMembers, signInWithPassword, statusLine, test } from './fixtures';
import { answered, mustAnswer } from './livekit-admin';
import { expectClean, joinVoice, leaveVoice, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, watchPage, type Member, type VoiceWorld, type Watch } from './voice-world';
import {
  credentialV1, listPrivateCallsResponseV1, notificationPreferencesV1, openDMResponseV1, redeemInviteResponseV1,
  type CredentialV1, type PrivateCallV1, type RedeemInviteRequestV2,
} from '../src/schema/generated';
import { array, fromServer } from '../src/schema/validate';

// A person with an account of their own: invite redemption makes the
// credential, and so is the person's own (the act-as rule refuses an
// operator-issued one on DM and call routes).
interface Human extends Member {
  readonly credential: number;
}

interface Device {
  readonly human: Human;
  readonly page: Page;
  readonly context: BrowserContext;
  readonly watch: Watch;
  // Every call-session grant this page was given, for the stale-token check.
  readonly grants: string[];
  // The status of every call-session answer, for a failed join's message.
  readonly sessions: string[];
  // Chromium's resource error omits the request. Keep the method and path
  // of each conchd conflict for the console assertion.
  readonly conflicts: readonly string[];
  // Resolves once every call-session answer seen so far has been read and its
  // token and room name added to the world's secrets.
  readonly settled: () => Promise<void>;
  // This page's own credential (its password sign-in made it), in the world's
  // secrets so that expectClean scans every page for it.
  readonly credential: string;
  readonly close: () => Promise<void>;
}

const ctl = (page: Page) => page.locator('section[aria-label="Private call"], section[aria-label="Private call controls"]');
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true });
const transcript = (page: Page, peer: string) => page.getByRole('region', { name: `Conversation with ${peer}` });
const joined = (page: Page) => ctl(page).getByRole('button', { name: /^(Mute|Unmute)$/ });

const ringSeconds = 40;
// How long the browser waits for something conchd or LiveKit does on a timer:
// the 20 s reconnect grace plus both sweeps and a stated margin for a loaded
// runner.
const graceWithin = 20_000 + 10_000 + 15_000;

test.describe('private calls over real LiveKit', () => {
  let vw: VoiceWorld;
  let local: World;
  let stopWorld: (() => void) | undefined;
  let lkHttp = '';
  let sequence = 0;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the private call suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the private call suite needs it');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    local = { ...loadWorld(), origin: vw.origin, appUrl: vw.appUrl };
    lkHttp = vw.livekitOrigin.replace('ws:', 'http:');
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  function record(name: string, ms: number): void {
    const line = `${name}: ${String(ms)} ms`;
    test.info().annotations.push({ type: 'bound', description: line });
    console.log(`#2036 bound ${line}`);
  }

  // within polls check until it holds and returns the milliseconds since t0.
  async function within(t0: number, what: string, limit: number, check: () => Promise<boolean>): Promise<number> {
    await expect.poll(check, { message: what, timeout: limit, intervals: [100, 200, 300] }).toBe(true);
    return Date.now() - t0;
  }

  const rooms = async (): Promise<number | undefined> => answered(vw.rooms());
  const quiet = (): Promise<number> => within(Date.now(), 'LiveKit lists no room', 30_000, async () => (await rooms()) === 0);

  // people makes n accounts, each with a password and the voice world's
  // channel, from one member link.
  async function people(tag: string, n: number): Promise<Human[]> {
    const { code } = await makeMemberLink(local, vw.operator, { kind: 'member', max_uses: n, landing_channels: [vw.channel] });
    const made: Human[] = [];
    for (let i = 0; i < n; i++) {
      const name = `${tag}${String(++sequence)}x${Math.floor(Math.random() * 0xffff).toString(16)}`;
      const request: RedeemInviteRequestV2 = { code, name, password: accountPassword };
      const joinedAs = await ok(local, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, request);
      vw.addLiveKitToken(joinedAs.token);
      made.push({ id: joinedAs.principal.id, name, token: joinedAs.token, credential: joinedAs.credential.id });
    }
    return made;
  }

  // isolate leaves the context able to reach conchd and this LiveKit only:
  // Cloud, and everything else, is unreachable.
  async function isolate(context: BrowserContext): Promise<void> {
    const allowed = new Set([vw.origin, vw.origin.replace('http:', 'ws:'), lkHttp, vw.livekitOrigin]);
    await context.route((url) => !allowed.has(url.origin), (route) => route.abort('internetdisconnected'));
    await context.routeWebSocket((url) => !allowed.has(url.origin), (ws) => ws.close());
  }

  // Records what capture the page asks for, before its own scripts run.
  const recordCapture = () => {
    const w = window as unknown as { __capture?: string[]; __microphones?: MediaStreamTrack[] };
    w.__capture = [];
    const microphones: MediaStreamTrack[] = w.__microphones = [];
    const devices = navigator.mediaDevices as MediaDevices | undefined;
    if (devices === undefined) return;
    const gum = devices.getUserMedia.bind(devices);
    devices.getUserMedia = (constraints) => {
      w.__capture?.push(`getUserMedia ${JSON.stringify(constraints)}`);
      return gum(constraints).then((stream) => {
        microphones.push(...stream.getAudioTracks());
        return stream;
      });
    };
    const gdm = (devices as { getDisplayMedia?: MediaDevices['getDisplayMedia'] }).getDisplayMedia?.bind(devices);
    if (gdm !== undefined) {
      devices.getDisplayMedia = (constraints) => {
        w.__capture?.push('getDisplayMedia');
        return gdm(constraints);
      };
    }
  };
  const captured = (page: Page): Promise<string[]> => page.evaluate(() => (window as unknown as { __capture?: string[] }).__capture ?? []);

  // loseMicrophone ends the page's latest capture as a browser does when its
  // device goes: the track is over, and says so.
  const loseMicrophone = (page: Page): Promise<void> => page.evaluate(() => {
    const track = (window as unknown as { __microphones?: MediaStreamTrack[] }).__microphones?.at(-1);
    if (track === undefined) throw new Error('nothing was captured');
    track.stop();
    track.dispatchEvent(new Event('ended'));
  });

  // Keeps every element given a stream to play, before the page's own scripts
  // run: a call's are never put in the document.
  const recordSounds = () => {
    const sounds = new Set<HTMLMediaElement>();
    (window as unknown as { __sounds?: typeof sounds }).__sounds = sounds;
    const own = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'srcObject');
    if (own === undefined) throw new Error('no srcObject to follow');
    Object.defineProperty(HTMLMediaElement.prototype, 'srcObject', {
      ...own,
      set(this: HTMLMediaElement, stream: MediaProvider | null) {
        sounds.add(this);
        own.set?.call(this, stream);
      },
    });
  };
  // A voice heard is well over this: the steady test tone starts at about 0.5,
  // and the browser's noise suppression turns it down to under 0.1 in time.
  const audible = 0.01;
  // loudness is the peak of what the page plays aloud over half a second: of
  // each element playing a live stream unmuted, the sound in the stream times
  // the element's volume, which acts after the network (0 to 1).
  const loudness = (page: Page): Promise<number> => page.evaluate(async () => {
    const w = window as unknown as { __sounds?: Set<HTMLMediaElement>; __meter?: AudioContext };
    const context = w.__meter ??= new AudioContext();
    await context.resume();
    const playing = [...(w.__sounds ?? [])].flatMap((el) => {
      if (!(el.srcObject instanceof MediaStream) || el.srcObject.getAudioTracks().length === 0 || el.paused || el.muted) return [];
      const analyser = context.createAnalyser();
      const source = context.createMediaStreamSource(el.srcObject);
      source.connect(analyser);
      return [{ el, analyser, source }];
    });
    const samples = new Float32Array(2048);
    let peak = 0;
    for (const until = performance.now() + 500; performance.now() < until;) {
      await new Promise((resolve) => setTimeout(resolve, 40));
      for (const { el, analyser } of playing) {
        analyser.getFloatTimeDomainData(samples);
        for (const sample of samples) peak = Math.max(peak, Math.abs(sample) * el.volume);
      }
    }
    for (const { source } of playing) source.disconnect();
    return peak;
  });

  // playedOn is the output of each element playing a voice, as the element says.
  const playedOn = (page: Page): Promise<string[]> => page.evaluate(() => {
    const sounds = (window as unknown as { __sounds?: Set<HTMLMediaElement> }).__sounds ?? [];
    return [...sounds].filter((el) => el.srcObject instanceof MediaStream && !el.paused && !el.muted).map((el) => el.sinkId);
  });

  // device is one signed-in browser of human: a context of its own, a password
  // sign-in (so a credential of its own), Cloud unreachable.
  async function device(browser: Browser, human: Human, before?: (page: Page) => Promise<void>): Promise<Device> {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' });
    try {
      await isolate(context);
      const page = await context.newPage();
      await before?.(page);
      await page.addInitScript(recordCapture);
      await page.addInitScript(recordSounds);
      const watch = await watchPage(page, vw);
      const grants: string[] = [];
      const sessions: string[] = [];
      const conflicts: string[] = [];
      const reads: Promise<void>[] = [];
      page.on('response', (res) => {
        const url = new URL(res.url());
        if (url.origin !== vw.origin) return;
        if (res.status() === 409) conflicts.push(`${res.request().method()} ${url.pathname} 409`);
        if (!/^\/v1\/calls\/[^/]+\/session$/.test(url.pathname)) return;
        sessions.push(String(res.status()));
        reads.push(res.json().then((body: unknown) => {
          const { token, room } = body as { token?: unknown; room?: unknown };
          if (typeof token === 'string') {
            vw.addLiveKitToken(token);
            grants.push(token);
          }
          if (typeof room === 'string') vw.addLiveKitToken(room);
        }, () => undefined));
      });
      await page.goto(vw.appUrl);
      await signInWithPassword(page, human.name);
      await expect(statusLine(page)).toContainText(human.name);
      await expect(statusLine(page)).toContainText('Connected');
      const credential = await page.evaluate(() => window.localStorage.getItem('conch.web.token') ?? '');
      expect(credential, 'the signed-in page stores a credential').not.toBe('');
      vw.addLiveKitToken(credential);
      return { human, page, context, watch, credential, grants, sessions, conflicts, settled: async () => { await Promise.all(reads); }, close: () => closeAll(context) };
    } catch (err) {
      await closeAll(context);
      throw err;
    }
  }

  // credentialOf reads the device's own credential from the page.
  const credentialOf = (d: Device): Promise<string> => Promise.resolve(d.credential);

  // scan settles every device, then runs the voice suites' expectClean over
  // each: no credential (any device's), room name or join token in the page,
  // its storage or its console, no console error, policy report or failed
  // request.
  async function scan(devices: readonly Device[]): Promise<void> {
    await Promise.all(devices.map((d) => d.settled()));
    for (const d of devices) {
      await expectClean(vw, { page: d.page, watch: d.watch, member: { token: d.credential } });
      const conflicts = d.conflicts.length === 0 ? '' : ` (HTTP conflicts: ${d.conflicts.join(', ')})`;
      expect(d.watch.console.filter((line) => /^(error|pageerror): /.test(line)), `${d.human.name} console errors${conflicts}`).toEqual([]);
    }
  }

  async function openMessage(page: Page, peer: string): Promise<void> {
    const members = page.getByRole('button', { name: 'Members', exact: true });
    if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
    const directory = await openCommunityMembers(page);
    await directory.getByRole('button', { name: `Message ${peer}`, exact: true }).click();
    await expect(transcript(page, peer)).toBeVisible();
  }

  // ring has caller open the conversation and press Call; every device in
  // listeners then shows Answer.
  async function ring(caller: Device, callee: Human, listeners: readonly Device[]): Promise<number> {
    await openMessage(caller.page, callee.name);
    const t0 = Date.now();
    await button(caller.page, `Call ${callee.name}`).click();
    await expect(button(caller.page, 'Cancel')).toBeVisible();
    for (const d of listeners) await expect(button(d.page, 'Answer')).toBeVisible();
    return Date.now() - t0;
  }

  // joinCall waits until d's page shows the joined call. A page that goes back
  // to "Join call" (its join was abandoned) is clicked
  // again, as a person would; the retries are counted and recorded.
  async function joinCall(d: Device, started: Promise<void>): Promise<number> {
    await started;
    let retries = 0;
    const deadline = Date.now() + 30_000;
    while (Date.now() < deadline) {
      if ((await joined(d.page).count()) > 0) return retries;
      // The label is "Joining…" while a join runs, so "Join call" again means
      // the join was dropped.
      const again = button(d.page, 'Join call');
      if ((await again.count()) > 0 && (await again.isEnabled({ timeout: 1_000 }).catch(() => false))) {
        await d.page.waitForTimeout(500);
        if ((await joined(d.page).count()) === 0 && (await again.count()) > 0) {
          retries++;
          await again.click({ timeout: 2_000 }).catch(() => undefined);
        }
      }
      await d.page.waitForTimeout(250);
    }
    throw new Error(`${d.human.name} never showed the joined call; session answers ${d.sessions.join(',')}`);
  }

  // answerAndJoin has answerer answer and both devices join the media, then
  // waits until LiveKit lists exactly the two people.
  async function answerAndJoin(caller: Device, answerer: Device): Promise<void> {
    await button(answerer.page, 'Answer').click();
    await expect(button(answerer.page, 'Join call')).toBeVisible();
    await expect(button(caller.page, 'Join call')).toBeVisible();
    const clicks = [button(caller.page, 'Join call').click(), button(answerer.page, 'Join call').click()];
    const retries = await Promise.all([joinCall(caller, clicks[0] ?? Promise.resolve()), joinCall(answerer, clicks[1] ?? Promise.resolve())]);
    const total = retries[0] + retries[1];
    if (total > 0) test.info().annotations.push({ type: 'join retries', description: `${String(total)} (a join dropped; see #2302)` });
    const both = [`p${String(caller.human.id)}`, `p${String(answerer.human.id)}`].sort();
    await expect.poll(() => answered(vw.participants()), { timeout: 20_000, message: 'LiveKit lists both people' }).toEqual(both);
  }

  const currentCall = async (token: string): Promise<PrivateCallV1 | undefined> => {
    const r = await call(local, token, 'GET', '/v1/calls/current');
    expect(r.status).toBe(200);
    const doc = (r.body ?? {}) as { call?: unknown };
    return doc.call === undefined || doc.call === null ? undefined : doc.call as PrivateCallV1;
  };
  const history = async (token: string, conversation: number): Promise<PrivateCallV1[]> => {
    const r = await call(local, token, 'GET', `/v1/dms/${String(conversation)}/calls`);
    expect(r.status).toBe(200);
    expect(fromServer(listPrivateCallsResponseV1)(r.body)).toEqual([]);
    return (r.body as { calls: PrivateCallV1[] }).calls;
  };
  async function conversationOf(token: string, peer: Human): Promise<number> {
    const r = await call(local, token, 'POST', '/v1/dms', { peer_id: peer.id });
    expect([200, 201]).toContain(r.status);
    expect(fromServer(openDMResponseV1)(r.body)).toEqual([]);
    return (r.body as { conversation: { id: number } }).conversation.id;
  }

  test('rings both devices, a second answer stops the other ring, and accept, media and hang up are voice only', async ({ browser }) => {
    test.setTimeout(150_000);
    const [alice, bob] = await people('ring', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b1 = await device(browser, bob);
    const b2 = await device(browser, bob);
    try {
      await quiet();
      const ringing = await ring(a, bob, [b1, b2]);
      record('invite to ring on both devices', ringing);

      // Answer on b1: b2's ring stops, and only b1 may join.
      const answered1 = Date.now();
      await button(b1.page, 'Answer').click();
      record('answer to the other device ring stopping', await within(answered1, "the callee's other ring stops", 10_000, async () => (await button(b2.page, 'Answer').count()) === 0));
      await expect(button(b2.page, 'Join call')).toHaveCount(0);
      await expect(button(b2.page, 'Decline')).toHaveCount(0);
      await expect(button(b1.page, 'Join call')).toBeVisible();
      await expect(button(a.page, 'Join call')).toBeVisible();
      // The device that did not answer cannot get a grant by itself: the
      // server hands one to the selected credential only.
      const stray = await call(local, await credentialOf(b2), 'POST', `/v1/calls/${(await currentCall(bob.token))?.id ?? ''}/session`);
      expect(stray.status, 'a grant for the callee device that did not answer').toBe(403);

      const joinStarted = Date.now();
      const clicks = [button(a.page, 'Join call').click(), button(b1.page, 'Join call').click()];
      const tried = await Promise.all([joinCall(a, clicks[0] ?? Promise.resolve()), joinCall(b1, clicks[1] ?? Promise.resolve())]);
      if (tried[0] + tried[1] > 0) test.info().annotations.push({ type: 'join retries', description: `${String(tried[0] + tried[1])} (see the fixme about a join dropped when the call turns active)` });
      const both = [`p${String(alice.id)}`, `p${String(bob.id)}`].sort();
      await expect.poll(() => answered(vw.participants()), { timeout: 20_000 }).toEqual(both);
      record('join to both people listed by LiveKit', Date.now() - joinStarted);
      await expect.poll(() => rooms(), { timeout: 5_000, message: 'one private room' }).toBe(1);
      await expect(ctl(a.page)).toContainText('Call in progress', { timeout: 20_000 });

      // Voice only: LiveKit lists a microphone and nothing else for each
      // person, and the page never asked for a camera or a display.
      for (const member of [alice, bob]) {
        await expect.poll(() => answered(vw.sources(member)), { timeout: 15_000, message: `${member.name} publishes one microphone and nothing else` }).toEqual(['MICROPHONE']);
      }
      for (const d of [a, b1]) {
        const asked = await captured(d.page);
        expect(asked.some((line) => line.startsWith('getUserMedia')), 'the page asked for a microphone').toBe(true);
        expect(asked.filter((line) => line === 'getDisplayMedia'), 'no display capture').toEqual([]);
        expect(asked.filter((line) => /"video"\s*:\s*(true|\{)/.test(line)), 'no camera').toEqual([]);
        expect(await d.page.getByRole('button', { name: /camera|share/i }).count(), 'no camera or share control in a call').toBe(0);
      }
      // Text navigation is independent of the call.
      await b1.page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: vw.channel, exact: true }).click();
      await expect(joined(b1.page)).toBeVisible();

      // Hang up from the caller ends both and removes the room.
      const hung = Date.now();
      await button(a.page, 'Hang up').click();
      record('hang up to the peer UI ended', await within(hung, "the callee's call ends", 15_000, async () => (await joined(b1.page).count()) === 0 && (await button(b1.page, 'Hang up').count()) === 0));
      record('hang up to the room removed', await within(hung, 'the room is gone', 30_000, async () => (await rooms()) === 0));
      await expect(ctl(a.page)).toContainText('Call ended');
      expect((await currentCall(alice.token))).toBeUndefined();
      const calls = await history(alice.token, await conversationOf(alice.token, bob));
      expect(calls[0]).toMatchObject({ state: 'ended', reason: 'hangup' });
      // No page logged an error, a policy violation or a secret (a credential,
      // a room name, a join token): the same scan every voice spec runs. Each
      // page's own credential is the one it stores.
      await scan([a, b1, b2]);
    } finally {
      await Promise.all([a.close(), b1.close(), b2.close()]);
    }
  });

  test('decline and cancel end the ring on both sides', async ({ browser }) => {
    test.setTimeout(90_000);
    const [alice, bob] = await people('dec', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await ring(a, bob, [b]);
      await button(b.page, 'Decline').click();
      await expect(ctl(a.page)).toContainText('Call declined');
      await expect(button(b.page, 'Answer')).toHaveCount(0);

      await button(a.page, `Call ${bob.name}`).click();
      await expect(button(b.page, 'Answer')).toBeVisible();
      await button(a.page, 'Cancel').click();
      await expect(ctl(a.page)).toContainText('Call cancelled');
      await expect(button(b.page, 'Answer')).toHaveCount(0);
      await scan([a, b]);

      const conversation = await conversationOf(alice.token, bob);
      expect((await history(alice.token, conversation)).map((c) => c.state)).toEqual(['cancelled', 'declined']);
      // A declined or cancelled ring leaves no missed-call record.
      expect((await history(bob.token, conversation)).filter((c) => c.state === 'missed')).toEqual([]);
      expect(await mustAnswer(vw.rooms())).toBe(0);
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  test('a ring nobody answers is missed, and the callee sees its alert after a slow first block list', { tag: '@heavy' }, async ({ browser }) => {
    test.setTimeout(150_000);
    const [alice, bob] = await people('mis', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await button(b.page, 'Settings').click();
      await b.page.getByLabel('Message notifications').selectOption('all');
      await button(b.page, 'Close').click();
      await ok(local, b.credential, 'PUT', '/v1/notifications/preferences', notificationPreferencesV1,
        { policy: 'all', muted: [], preview: false, quiet_when_unreachable: false });
      await ring(a, bob, [b]);
      const t0 = Date.now();
      // The callee's browser goes away while it rings and comes back after
      // the deadline: a page of the same context, signed in from storage.
      const gone = b.context;
      await b.page.close();
      const missed = await within(t0, 'the caller sees the ring go unanswered', (ringSeconds + 30) * 1000, async () => (await ctl(a.page).getByText('Call went unanswered').count()) > 0);
      record('invite to missed (ring deadline is 40 s)', missed);
      const page = await gone.newPage();
      let first = true;
      await page.route('**/v1/blocks', async (route) => {
        if (!first) return route.continue();
        first = false;
        const response = await route.fetch();
        await new Promise((resolve) => { setTimeout(resolve, 1_000); });
        await route.fulfill({ response });
      });
      const feed = page.waitForResponse((response) => new URL(response.url()).pathname === '/v2/notifications/pending' && response.ok());
      const blocks = page.waitForResponse((response) => new URL(response.url()).pathname === '/v1/blocks' && response.ok());
      await page.goto(vw.appUrl);
      expect(await Promise.race([feed.then(() => 'feed'), blocks.then(() => 'blocks')])).toBe('feed');
      await blocks;
      await expect(statusLine(page)).toContainText('Connected');
      const notifications = page.getByRole('button', { name: /^Notifications(?: \(\d+\))?$/ });
      await expect(notifications).toHaveText('Notifications (1)');
      await notifications.click();
      await expect(page.getByRole('list', { name: 'Recent notifications' }).getByRole('button', { name: `Missed call from ${alice.name}` })).toHaveCount(1);
      await openMessage(page, alice.name);
      await expect(page.getByRole('list', { name: 'Missed calls' }).getByText(/^Missed call/)).toBeVisible({ timeout: 30_000 });
      await expect(button(page, 'Answer')).toHaveCount(0);
      const conversation = await conversationOf(bob.token, alice);
      expect((await history(bob.token, conversation))[0]).toMatchObject({ state: 'missed', role: 'callee' });
      expect(await mustAnswer(vw.rooms())).toBe(0);
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  test('an outsider sees nothing of a call and cannot get a grant', async ({ browser }) => {
    test.setTimeout(120_000);
    const [alice, bob, carol] = await people('out', 3);
    if (alice === undefined || bob === undefined || carol === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    const c = await device(browser, carol);
    try {
      await ring(a, bob, [b]);
      const id = (await currentCall(alice.token))?.id;
      if (id === undefined) throw new Error('no ringing call');
      const conversation = await conversationOf(alice.token, bob);
      // While it rings the callee has no grant yet, and asking changes nothing.
      const early = await call(local, bob.token, 'POST', `/v1/calls/${id}/session`);
      expect(early.status, 'a grant before the answer').toBe(409);
      expect((await currentCall(alice.token))?.state).toBe('ringing');
      // While it rings the outsider's page shows nothing, and the outsider
      // cannot ring in on the pair's conversation.
      await expect(ctl(c.page)).toHaveCount(0);
      await expect(button(c.page, 'Answer')).toHaveCount(0);
      const butIn = await call(local, carol.token, 'POST', `/v1/dms/${String(conversation)}/calls`, { action_id: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' });
      expect(butIn.status, 'the outsider inviting on the pair conversation').toBe(404);
      expect((await currentCall(alice.token))?.state, 'the pair call is untouched').toBe('ringing');
      await answerAndJoin(a, b);
      // The outsider's page shows no ring, banner or call, and the server
      // answers every call and DM route as if there were none.
      await expect(ctl(c.page)).toHaveCount(0);
      await expect(button(c.page, 'Answer')).toHaveCount(0);
      expect(await currentCall(carol.token)).toBeUndefined();
      for (const [method, path] of [
        ['POST', `/v1/calls/${id}/session`],
        ['POST', `/v1/calls/${id}/accept`],
        ['POST', `/v1/calls/${id}/hangup`],
        ['GET', `/v1/dms/${String(conversation)}`],
        ['GET', `/v1/dms/${String(conversation)}/calls`],
      ] as const) {
        const r = await call(local, carol.token, method, path, method === 'POST' ? { action_id: '0123456789abcdef0123456789abcdef', revision: 1 } : undefined);
        expect(r.status, `${method} ${path} as the outsider`).toBe(404);
      }
      // The outsider cannot ring in on the pair either, and LiveKit lists
      // only the two.
      const carolId = `p${String(carol.id)}`;
      const listed = await mustAnswer(vw.participants());
      expect(listed).not.toContain(carolId);
      expect(listed).toHaveLength(2);
      // LiveKit can list both people before conchd's poller makes the call
      // active. Wait for that revision on the caller's page before hanging up.
      await expect(ctl(a.page)).toContainText('Call in progress', { timeout: 20_000 });
      await button(a.page, 'Hang up').click();
      await within(Date.now(), 'the room is gone', 30_000, async () => (await rooms()) === 0);
      await scan([a, b, c]);
      expect(c.sessions, "call grant responses on the outsider's page").toEqual([]);
    } finally {
      await Promise.all([a.close(), b.close(), c.close()]);
    }
  });

  test.describe('calling is disabled', () => {
    test('a block ends a ring and refuses the next call', async ({ browser }) => {
      test.setTimeout(90_000);
      const [alice, bob] = await people('blk', 2);
      if (alice === undefined || bob === undefined) throw new Error('no people');
      const a = await device(browser, alice);
      const b = await device(browser, bob);
      try {
        await ring(a, bob, [b]);
        const t0 = Date.now();
        const put = await call(local, bob.token, 'PUT', `/v1/blocks/${String(alice.id)}`);
        expect(put.status).toBe(200);
        record('block to both rings stopped', await within(t0, 'the ring stops on both devices', 15_000, async () =>
          (await button(b.page, 'Answer').count()) === 0 && (await button(a.page, 'Cancel').count()) === 0));
        await expect(ctl(a.page)).toContainText('Call cancelled');
        await button(a.page, `Call ${bob.name}`).click();
        await expect(ctl(a.page)).toContainText('Call unavailable');
        await expect(button(b.page, 'Answer')).toHaveCount(0);
        await scan([a, b]);
        await call(local, bob.token, 'DELETE', `/v1/blocks/${String(alice.id)}`);
      } finally {
        await Promise.all([a.close(), b.close()]);
      }
    });

    test('the operator switch for a person and for the server refuse a call', async ({ browser }) => {
      test.setTimeout(90_000);
      const [alice, bob, carol] = await people('sw', 3);
      if (alice === undefined || bob === undefined || carol === undefined) throw new Error('no people');
      const a = await device(browser, alice);
      const b = await device(browser, bob);
      try {
        await openMessage(a.page, bob.name);
        const off = await call(local, vw.operator, 'PUT', `/v1/principals/${String(bob.id)}/dm-permission`, { dm_allowed: false });
        expect(off.status).toBe(200);
        try {
          await button(a.page, `Call ${bob.name}`).click();
          await expect(ctl(a.page)).toContainText('Call unavailable');
          await expect(button(b.page, 'Answer')).toHaveCount(0);
        } finally {
          const on = await call(local, vw.operator, 'PUT', `/v1/principals/${String(bob.id)}/dm-permission`, { dm_allowed: true });
          expect(on.status).toBe(200);
        }
        // The server-wide switch: the server refuses a new conversation and a
        // call invite with dms_off.
        const conversation = await conversationOf(alice.token, bob);
        const settings = await call(local, vw.operator, 'PUT', '/v1/dms/settings', { dms_enabled: false });
        expect(settings.status).toBe(200);
        try {
          const refused = await call(local, carol.token, 'POST', '/v1/dms', { peer_id: alice.id });
          expect(refused.status, 'a new conversation with DMs off for the server').toBe(403);
          expect((refused.body as { code?: string } | null)?.code).toBe('dms_off');
          const invite = await call(local, alice.token, 'POST', `/v1/dms/${String(conversation)}/calls`, { action_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' });
          expect(invite.status, 'a call invite with DMs off for the server').toBe(403);
          expect((invite.body as { code?: string } | null)?.code).toBe('dms_off');
          expect(await currentCall(alice.token), 'no call was made').toBeUndefined();
        } finally {
          const back = await call(local, vw.operator, 'PUT', '/v1/dms/settings', { dms_enabled: true });
          expect(back.status).toBe(200);
        }
        expect(await mustAnswer(vw.rooms())).toBe(0);
      } finally {
        await Promise.all([a.close(), b.close()]);
      }
    });
  });

  test('revoking the callee credential mid-call removes them from the room', async ({ browser }) => {
    test.setTimeout(120_000);
    const [alice, bob] = await people('rev', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await ring(a, bob, [b]);
      await answerAndJoin(a, b);
      await b.settled();
      const grant = b.grants.at(-1);
      if (grant === undefined) throw new Error('the callee was given no grant');
      const listed = await call(local, vw.operator, 'GET', `/v1/principals/${String(bob.id)}/credentials`);
      expect(listed.status).toBe(200);
      const all = (listed.body as { credentials: unknown }).credentials;
      expect(fromServer(array(credentialV1))(all)).toEqual([]);
      const mine = await credentialOf(b);
      // The page's own credential is the newest one: the invite made the first.
      const selected = (all as CredentialV1[]).filter((c) => c.id !== bob.credential && c.revoked_at === undefined).at(-1);
      if (selected === undefined) throw new Error('no credential for the callee page');
      // The probe has a baseline: while the room lives, LiveKit's validate
      // route accepts this very token (200), so a later refusal means the
      // room is gone, not that the probe is malformed.
      const probe = () => fetch(`${lkHttp}/rtc/validate?access_token=${encodeURIComponent(grant)}`, { signal: AbortSignal.timeout(5_000) });
      expect((await probe()).status, 'LiveKit accepts the grant while the call is live').toBe(200);
      const t0 = Date.now();
      const revoked = await call(local, vw.operator, 'DELETE', `/v1/credentials/${String(selected.id)}`);
      expect(revoked.status, 'revoke').toBeLessThan(300);
      record('revocation to the callee left the room', await within(t0, 'the callee is out of the room', 30_000, async () =>
        !((await answered(vw.participants())) ?? [`p${String(bob.id)}`]).includes(`p${String(bob.id)}`)));
      record('revocation to the call UI ended on the caller', await within(t0, 'the caller sees the call end', 30_000, async () => (await joined(a.page).count()) === 0 && (await button(a.page, 'Hang up').count()) === 0));
      record('revocation to the room removed', await within(t0, 'the room is gone', 30_000, async () => (await rooms()) === 0));
      // The revoked credential gets no new grant, and the join token it held is
      // refused by LiveKit: the room is deleted, and this LiveKit never
      // creates one for a token (auto_create is off). The baseline above is the check's meaning.
      const again = await call(local, mine, 'POST', `/v1/calls/${(await history(alice.token, await conversationOf(alice.token, bob)))[0]?.id ?? ''}/session`);
      expect(again.status, 'a grant for the revoked credential').toBe(401);
      const stale = await probe();
      const staleBody = await stale.text();
      record(`stale join token after cleanup answered by LiveKit with status ${String(stale.status)}`, Date.now() - t0);
      expect(stale.status, 'the stale join token is refused: the room does not exist').toBe(404);
      expect(staleBody).toContain('room does not exist');
      const [last] = await history(alice.token, await conversationOf(alice.token, bob));
      expect(last).toMatchObject({ state: 'ended' });
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  // The voice of a call can play on the element a channel's voice left behind
  // (issue #3821), which keeps the volume set there.
  test('somebody turned down to 0 in a channel is heard in full in a call (#3821), on the speakers chosen (#3824)', async ({ browser }) => {
    test.setTimeout(90_000);
    const [alice, bob] = await people('vol', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      const inChannel = (d: Device): Someone => ({ page: d.page, context: d.context, watch: d.watch, member: d.human, channel: vw.channel, close: d.close });
      await Promise.all([a, b].map(async (d) => {
        await openChannel(d.page, vw.channel);
        await joinVoice(inChannel(d), 'Join voice');
      }));
      await expect.poll(() => loudness(a.page), { message: 'the channel is heard before', timeout: 15_000 }).toBeGreaterThan(audible);
      const voice = a.page.getByRole('region', { name: 'Voice', exact: true });
      await voice.getByRole('button', { name: 'Voice options' }).click();
      const volume = voice.getByRole('slider', { name: `Volume of ${bob.name}` });
      await volume.fill('0');
      const speakers = voice.getByRole('combobox', { name: 'Speakers' });
      await speakers.selectOption({ label: 'Fake Audio Output 1' });
      const chosen = await a.page.evaluate(async () =>
        (await navigator.mediaDevices.enumerateDevices()).find((d) => d.kind === 'audiooutput' && d.label === 'Fake Audio Output 1')?.deviceId);
      expect(chosen, 'the browser has the speakers').toBeTruthy();
      await expect.poll(() => loudness(a.page), { message: 'turned down in the channel' }).toBe(0);
      await Promise.all([a, b].map((d) => leaveVoice(inChannel(d))));
      await quiet();

      await ring(a, bob, [b]);
      await answerAndJoin(a, b);
      await expect.poll(() => loudness(a.page), { message: 'the call is heard in full', timeout: 10_000 }).toBeGreaterThan(audible);
      expect(await playedOn(a.page), 'on the speakers chosen').toEqual([chosen]);
      expect(await playedOn(b.page), 'on the default with none chosen').toEqual(['']);
      await button(a.page, 'Hang up').click();

      // The channel's volume is as it was left.
      await Promise.all([a, b].map(async (d) => {
        await openChannel(d.page, vw.channel);
        await joinVoice(inChannel(d), 'Join voice');
      }));
      await expect.poll(() => loudness(b.page), { message: 'both are in the channel again', timeout: 15_000 }).toBeGreaterThan(audible);
      expect(await loudness(a.page)).toBe(0);
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  // Issue #3822: the page says so, captures nothing by itself, and the call
  // goes on with a microphone the person asks for, keeping their mute.
  test('a microphone that goes away in a call is said, and comes back only when asked for (#3822)', async ({ browser }) => {
    test.setTimeout(90_000);
    const [alice, bob] = await people('mic', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await ring(a, bob, [b]);
      await answerAndJoin(a, b);
      const heard = (loud: boolean, message: string) => {
        const level = expect.poll(() => loudness(b.page), { message, timeout: 10_000 });
        return loud ? level.toBeGreaterThan(audible) : level.toBeLessThan(0.001);
      };
      await heard(true, 'heard before');
      const lost = ctl(a.page).getByText("Your microphone was disconnected. The other person can't hear you.");
      await expect(lost).toHaveCount(0);
      await loseMicrophone(a.page);
      await expect(lost).toBeVisible({ timeout: 2_000 });
      await heard(false, 'nothing is heard without one');
      expect(await captured(a.page), 'none is captured by itself').toHaveLength(1);
      await button(a.page, 'Use a microphone').press('Enter');
      await expect(lost).toHaveCount(0);
      await expect(button(a.page, 'Mute'), 'the keyboard focus is kept').toBeFocused();
      await heard(true, 'heard on the new one');

      // Muted when it goes: still muted on the next one.
      await button(a.page, 'Mute').click();
      await heard(false, 'muted');
      await loseMicrophone(a.page);
      await button(a.page, 'Use a microphone').click();
      await expect(lost).toHaveCount(0);
      expect(await captured(a.page)).toHaveLength(3);
      expect(await loudness(b.page), 'the new one is muted').toBeLessThan(0.001);
      await button(a.page, 'Unmute').click();
      await heard(true, 'heard after Unmute');
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  // Issue #3823. LiveKit frozen is a dead line for both pages, each its own; a
  // page that goes without hanging up is the other person's.
  test('an interrupted line is said on the side it is on, and no longer once it is back (#3823)', async ({ browser }) => {
    test.setTimeout(120_000);
    const own = 'Your connection was interrupted. Reconnecting…';
    const peer = "The other person's connection was interrupted. Waiting for them to come back…";
    const [alice, bob] = await people('line', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    let frozen = false;
    try {
      await ring(a, bob, [b]);
      await answerAndJoin(a, b);
      await expect.poll(() => loudness(a.page), { message: 'heard before' }).toBeGreaterThan(audible);
      vw.pauseLiveKit();
      frozen = true;
      const t0 = Date.now();
      await Promise.all([a, b].map((d) => expect(ctl(d.page)).toContainText(own, { timeout: 12_000 })));
      record('dead line to both pages saying so', Date.now() - t0);
      vw.unpauseLiveKit();
      frozen = false;
      await Promise.all([a, b].map((d) => expect(ctl(d.page)).not.toContainText(own, { timeout: 30_000 })));
      for (const d of [a, b]) {
        await expect(joined(d.page)).toBeVisible();
        await expect.poll(() => loudness(d.page), { message: `${d.human.name} hears again`, timeout: 15_000 }).toBeGreaterThan(audible);
        await expect(ctl(d.page)).not.toContainText('interrupted');
      }

      const t1 = Date.now();
      await b.page.close();
      await expect(ctl(a.page)).toContainText(peer, { timeout: 12_000 });
      record('peer gone to the page saying so', Date.now() - t1);
      await button(a.page, 'Hang up').click();
      await expect(ctl(a.page)).toContainText('Call ended');
      await expect(ctl(a.page)).not.toContainText('interrupted');
    } finally {
      if (frozen) vw.unpauseLiveKit();
      await Promise.all([a.close(), b.close()]);
    }
  });

  // LiveKit starting one page's connection over, and slow with its answer to
  // the microphone published again. Its frames (SignalResponse,
  // livekit_rtc.proto; e2e/signal-tokens.ts): a leave that asks for a full
  // reconnect, and a track_published by its first byte.
  class SlowAnswers {
    // How many of the next answers are held back, and those held.
    hold = 0;
    readonly held: (() => void)[] = [];
    answers = 0;
    private signal: WebSocketRoute | undefined;

    readonly install = (page: Page) => page.routeWebSocket(/\/rtc/, (ws) => {
      const server = ws.connectToServer();
      this.signal = ws;
      ws.onMessage((m) => { server.send(m); });
      server.onMessage((m: unknown) => {
        const send = () => { ws.send(m); };
        if (!(m instanceof Uint8Array) || m[0] !== 0x32) {
          send();
          return;
        }
        this.answers++;
        if (this.hold > 0) {
          this.hold--;
          this.held.push(send);
        } else send();
      });
      ws.onClose((code, reason) => { void server.close({ code, reason }); });
      server.onClose((code, reason) => { void ws.close({ code, reason }); });
    });

    startOver(): void {
      this.answers = 0;
      this.signal?.send(JSON.stringify({ leave: { action: 'RECONNECT' } }));
    }

    letGo(): void {
      for (const send of this.held.splice(0)) send();
    }
  }

  // slowCall is a call of two, the first on a page with slow answers.
  async function slowCall(browser: Browser) {
    const [alice, bob] = await people('late', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const slow = new SlowAnswers();
    const a = await device(browser, alice, slow.install);
    const b = await device(browser, bob);
    await ring(a, bob, [b]);
    await answerAndJoin(a, b);
    const heard = (message: string) => expect.poll(() => loudness(b.page), { message, timeout: 15_000 });
    await heard('heard before').toBeGreaterThan(audible);
    const listed = async () => (await mustAnswer(vw.tracks(alice, 'microphone'))).map((t) => t.sid);
    return { slow, page: a.page, heard, listed, close: () => Promise.all([a.close(), b.close()]) };
  }

  // Issue #3830: the person unmutes before the answer comes.
  test('somebody who unmutes while their microphone is being published again is heard (#3830)', async ({ browser }) => {
    test.setTimeout(90_000);
    const { slow, page, heard, close } = await slowCall(browser);
    try {
      await button(page, 'Mute').click();
      await heard('muted').toBeLessThan(0.001);
      slow.hold = 1;
      slow.startOver();
      await expect.poll(() => slow.held.length, { message: 'the microphone is being published again', timeout: 20_000 }).toBe(1);
      await button(page, 'Unmute').click();
      await expect(button(page, 'Mute')).toBeVisible();
      // After LiveKit's first lists of the people (under 0.5 s), which mend the
      // mute where the microphone is published by then.
      await page.waitForTimeout(2_000);
      slow.letGo();
      await heard('heard once it is published').toBeGreaterThan(audible);
      await button(page, 'Mute').click();
      await heard('muted again').toBeLessThan(0.001);
    } finally {
      await close();
    }
  });

  // Issue #3875: the SDK waits 10 s for the answer, and then takes the
  // microphone down.
  const interrupted = 'Your connection was interrupted. Reconnecting…';
  test('a microphone whose answer comes too late is published once more, and is the only one (#3875)', async ({ browser }) => {
    test.setTimeout(90_000);
    const { slow, page, heard, listed, close } = await slowCall(browser);
    try {
      slow.hold = 1;
      slow.startOver();
      await expect(ctl(page)).toContainText(interrupted, { timeout: 10_000 });
      await expect.poll(() => slow.answers, { message: 'published once more', timeout: 20_000 }).toBe(2);
      await expect(ctl(page)).not.toContainText(interrupted);
      await heard('heard again').toBeGreaterThan(audible);
      const again = await listed();
      expect(again).toHaveLength(1);
      slow.letGo();
      await page.waitForTimeout(2_000);
      expect(await listed(), 'the late answer adds none').toEqual(again);
      await heard('still heard').toBeGreaterThan(audible);
      await button(page, 'Mute').click();
      await heard('muted').toBeLessThan(0.001);
      expect(slow.answers).toBe(2);
    } finally {
      await close();
    }
  });

  test('a microphone that cannot be published again is said, and comes back when asked for (#3875)', { tag: '@heavy' }, async ({ browser }) => {
    test.setTimeout(120_000);
    const { slow, page, heard, listed, close } = await slowCall(browser);
    try {
      slow.hold = 99;
      const t0 = Date.now();
      slow.startOver();
      const lost = ctl(page).getByText("Your microphone was disconnected. The other person can't hear you.");
      await expect(lost).toBeVisible({ timeout: 40_000 });
      record('a microphone LiveKit never answers for, to the page saying so', Date.now() - t0);
      await expect(ctl(page)).not.toContainText(interrupted);
      await heard('silent').toBeLessThan(0.001);
      await page.waitForTimeout(11_000);
      expect(slow.answers, 'not tried again by itself').toBe(2);
      expect(await listed()).toEqual([]);
      slow.hold = 0;
      await button(page, 'Use a microphone').click();
      await expect(lost).toHaveCount(0);
      await heard('heard on the new one').toBeGreaterThan(audible);
      slow.letGo();
      await page.waitForTimeout(2_000);
      expect(await listed()).toHaveLength(1);
      await heard('still heard').toBeGreaterThan(audible);
    } finally {
      await close();
    }
  });

  test('one endpoint disappearing ends the call for the peer and removes the room', { tag: '@heavy' }, async ({ browser }) => {
    test.setTimeout(150_000);
    const [alice, bob] = await people('gone', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await ring(a, bob, [b]);
      await answerAndJoin(a, b);
      await expect(ctl(a.page)).toContainText('Call in progress', { timeout: 20_000 });
      const t0 = Date.now();
      // As a closed tab: the page goes, the credential stays good.
      await b.page.close();
      record('callee page closed to the callee left LiveKit', await within(t0, 'the callee is out of the room', graceWithin, async () =>
        !((await answered(vw.participants())) ?? [`p${String(bob.id)}`]).includes(`p${String(bob.id)}`)));
      record('callee page closed to the caller UI ended', await within(t0, 'the caller sees the call end', graceWithin, async () => (await joined(a.page).count()) === 0 && (await button(a.page, 'Hang up').count()) === 0));
      await expect(ctl(a.page)).toContainText('Call ended: the connection was lost');
      record('callee page closed to the room removed', await within(t0, 'the room is gone', graceWithin, async () => (await rooms()) === 0));
      expect((await history(alice.token, await conversationOf(alice.token, bob)))[0]).toMatchObject({ state: 'ended' });
      expect(await currentCall(alice.token)).toBeUndefined();
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  // Regression for #2302, found by this suite (#2036): when the second
  // person's room entry turned the call active before this page's own Join had
  // resolved, the join in progress was aborted. Two simultaneous Join clicks
  // hit it about 1 run in 10.
  test('both people clicking Join together are both joined without a second click (#2302)', async ({ browser }) => {
    test.setTimeout(90_000);
    const [alice, bob] = await people('race', 2);
    if (alice === undefined || bob === undefined) throw new Error('no people');
    const a = await device(browser, alice);
    const b = await device(browser, bob);
    try {
      await ring(a, bob, [b]);
      await button(b.page, 'Answer').click();
      await expect(button(b.page, 'Join call')).toBeVisible();
      await expect(button(a.page, 'Join call')).toBeVisible();
      await Promise.all([button(a.page, 'Join call').click(), button(b.page, 'Join call').click()]);
      await expect(joined(a.page)).toBeVisible({ timeout: 15_000 });
      await expect(joined(b.page)).toBeVisible({ timeout: 15_000 });
      await expect(button(a.page, 'Join call')).toHaveCount(0);
    } finally {
      await Promise.all([a.close(), b.close()]);
    }
  });

  test.describe('conchd restarts', () => {
    test('mid-ring: the ring fails and both pages recover', async ({ browser }) => {
      test.setTimeout(150_000);
      const [alice, bob] = await people('rst', 2);
      if (alice === undefined || bob === undefined) throw new Error('no people');
      const a = await device(browser, alice);
      const b = await device(browser, bob);
      try {
        await ring(a, bob, [b]);
        const conversation = await conversationOf(alice.token, bob);
        const t0 = Date.now();
        await vw.restartConchd();
        record('restart to conchd healthy again', Date.now() - t0);
        record('restart to the ring gone on both pages', await within(t0, 'the ring is gone', graceWithin, async () =>
          (await button(b.page, 'Answer').count()) === 0 && (await button(a.page, 'Cancel').count()) === 0));
        expect(await currentCall(alice.token)).toBeUndefined();
        expect((await history(alice.token, conversation))[0]).toMatchObject({ state: 'failed', reason: 'server_restart' });
        // The pages follow the server: the same pair can call again.
        await expect(button(a.page, `Call ${bob.name}`)).toBeEnabled({ timeout: graceWithin });
        await button(a.page, `Call ${bob.name}`).click();
        await expect(button(b.page, 'Answer')).toBeVisible({ timeout: 30_000 });
        await button(a.page, 'Cancel').click();
        await expect(button(b.page, 'Answer')).toHaveCount(0);
      } finally {
        await Promise.all([a.close(), b.close()]);
      }
    });

    test('mid-call: the call fails, the room is swept and both pages leave it', async ({ browser }) => {
      test.setTimeout(150_000);
      const [alice, bob] = await people('rsc', 2);
      if (alice === undefined || bob === undefined) throw new Error('no people');
      const a = await device(browser, alice);
      const b = await device(browser, bob);
      try {
        await ring(a, bob, [b]);
        await answerAndJoin(a, b);
        const conversation = await conversationOf(alice.token, bob);
        const t0 = Date.now();
        await vw.restartConchd();
        record('mid-call restart to conchd healthy again', Date.now() - t0);
        record('mid-call restart to both UIs ended', await within(t0, 'both pages end the call', graceWithin, async () =>
          (await joined(a.page).count()) === 0 && (await joined(b.page).count()) === 0 &&
          (await button(a.page, 'Hang up').count()) === 0 && (await button(b.page, 'Hang up').count()) === 0));
        record('mid-call restart to the room removed', await within(t0, 'the room is gone', graceWithin, async () => (await rooms()) === 0));
        expect(await currentCall(alice.token)).toBeUndefined();
        expect((await history(alice.token, conversation))[0]).toMatchObject({ state: 'failed', reason: 'server_restart' });
        // After the restart the pair can call again and the media works.
        await button(a.page, `Call ${bob.name}`).click();
        await expect(button(b.page, 'Answer')).toBeVisible({ timeout: 30_000 });
        await answerAndJoin(a, b);
        await button(b.page, 'Hang up').click();
        await within(Date.now(), 'the room is gone', 30_000, async () => (await rooms()) === 0);
      } finally {
        await Promise.all([a.close(), b.close()]);
      }
    });
  });
});
