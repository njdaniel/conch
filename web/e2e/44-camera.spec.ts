// The camera in the browser (ADR-015, issue #1242; design §11.6, the C6a
// part), against the conchd and pinned LiveKit of voice-world.ts, on
// Chromium's fake camera (--use-fake-device-for-media-stream,
// playwright.config.ts). The owner turns use_camera on for operators and
// members first, through PUT /v1/permissions, so a member can claim.
//
// What it shows: an explicit start, and a second browser receiving frames;
// joining, unmuting and sharing never asking for the camera; the button,
// leaving and signing out ending the local track and releasing the claim by
// name; a denied browser permission leaving voice and chat usable; and one
// person in two contexts (S5), the displaced one stopping its capture while
// the person's claim survives the handoff and ends idle.
//
// What it is not: a real camera, another browser engine, a phone, or a LAN
// or remote deployment. Those are C8's by-hand checks. Without Docker the
// tests fail when CI is set and are skipped otherwise, as in 10-voice.
import { chromium, devices, type Browser, type BrowserContext, type BrowserContextOptions, type Page, type WebSocketRoute } from '@playwright/test';
import type { VoicePresenceV1 } from '../src/schema/voice';
import { closeAll, credentialField, expect, inVoiceList, occupantRow, openChannel, rememberPushToTalk, say, signIn, test } from './fixtures';
import { toneFile } from './tone';
import { dockerAvailable, startVoiceWorld, watchPage, type Member, type VoiceWorld, type Watch } from './voice-world';

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const callView = (page: Page) => page.getByRole('region', { name: 'Video call' });

// Installed before the page's own scripts: keeps every peer connection the
// SDK makes (for getStats), every camera track the browser gives, and counts
// the requests for a camera.
const instrument = () => {
  const w = window as unknown as { __pcs: RTCPeerConnection[]; __cams: MediaStreamTrack[]; __camAsks: number };
  w.__pcs = [];
  w.__cams = [];
  w.__camAsks = 0;
  const Original = window.RTCPeerConnection;
  const Wrapped = function (this: unknown, ...args: ConstructorParameters<typeof RTCPeerConnection>) {
    const pc = new Original(...args);
    w.__pcs.push(pc);
    return pc;
  } as unknown as typeof RTCPeerConnection;
  Wrapped.prototype = Original.prototype;
  Object.setPrototypeOf(Wrapped, Original);
  window.RTCPeerConnection = Wrapped;
  const devices = navigator.mediaDevices;
  const user = devices.getUserMedia.bind(devices);
  devices.getUserMedia = async (constraints?: MediaStreamConstraints) => {
    if (constraints?.video !== undefined && constraints.video !== false) w.__camAsks++;
    const stream = await user(constraints);
    w.__cams.push(...stream.getVideoTracks());
    return stream;
  };
};

const camAsks = (page: Page) => page.evaluate(() => (window as unknown as { __camAsks: number }).__camAsks);
// The readyState of every camera track this page captured.
const camStates = (page: Page) => page.evaluate(() => (window as unknown as { __cams: MediaStreamTrack[] }).__cams.map((t) => t.readyState));

// framesIn sums the video frames this page has decoded.
async function framesIn(page: Page): Promise<number> {
  return page.evaluate(async () => {
    const w = window as unknown as { __pcs: RTCPeerConnection[] };
    let frames = 0;
    for (const pc of w.__pcs) {
      if (pc.signalingState === 'closed') continue;
      const stats = await pc.getStats();
      stats.forEach((r: { type: string; kind?: string; framesDecoded?: number }) => {
        if (r.type === 'inbound-rtp' && r.kind === 'video') frames += r.framesDecoded ?? 0;
      });
    }
    return frames;
  });
}

// brightnessOf is how bright the picture a page plays under that name is, 0 to
// 255; -1 for none.
const brightnessOf = (page: Page, name: string) => callView(page).getByLabel(name).evaluate((v) => {
  const video = v as HTMLVideoElement;
  if (video.videoWidth === 0) return -1;
  const canvas = document.createElement('canvas');
  canvas.width = 16;
  canvas.height = 9;
  const ctx = canvas.getContext('2d');
  if (ctx === null) return -1;
  ctx.drawImage(video, 0, 0, 16, 9);
  const { data } = ctx.getImageData(0, 0, 16, 9);
  return data.reduce((sum, n, i) => (i % 4 === 3 ? sum : sum + n), 0) / (data.length / 4 * 3);
}, undefined, { timeout: 500 }).catch(() => -1);

// soundsIn is the energy of each sound this page is sent, by stream. One that
// ends is no longer listed.
const soundsIn = (page: Page) => page.evaluate(async () => {
  const energy: Record<string, number> = {};
  for (const pc of (window as unknown as { __pcs: RTCPeerConnection[] }).__pcs) {
    if (pc.signalingState === 'closed') continue;
    (await pc.getStats()).forEach((r: { id: string; type: string; kind?: string; totalAudioEnergy?: number }) => {
      if (r.type === 'inbound-rtp' && r.kind === 'audio') energy[r.id] = r.totalAudioEnergy ?? 0;
    });
  }
  return energy;
});

// louder is the most that any one stream has grown by since.
const louder = (now: Record<string, number>, since: Record<string, number>) => Math.max(0, ...Object.entries(now).map(([id, energy]) => energy - (since[id] ?? 0)));

test.describe('the camera with LiveKit', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the camera suite needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the camera suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    // The owner turns the camera on for operators and members, in one PUT:
    // the operator cell must be on with the member cell (admin-roles §4.4.1).
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    expect(read.status).toBe(200);
    const { revision } = JSON.parse(read.text) as { revision: number };
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', {
      revision,
      changes: [
        { permission: 'use_camera', role: 'operator', granted: true },
        { permission: 'use_camera', role: 'member', granted: true },
      ],
    });
    expect(put.status, put.text).toBe(200);
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  interface Someone {
    readonly page: Page;
    readonly watch: Watch;
    readonly member: Member;
    // Every camera request this page made, as its method and query.
    readonly cameraCalls: string[];
    readonly close: () => Promise<void>;
  }

  async function person(browser: Browser, who: 'alice' | 'bob' | 'carol' | Member, options?: BrowserContextOptions, context?: BrowserContext, before?: (page: Page) => Promise<void>): Promise<Someone> {
    const ctx = context ?? (await browser.newContext(options));
    await rememberPushToTalk(ctx);
    const page = await ctx.newPage();
    await before?.(page);
    const watch = await watchPage(page, vw);
    await page.addInitScript(instrument);
    const cameraCalls: string[] = [];
    page.on('request', (req) => {
      const url = new URL(req.url());
      if (!url.pathname.endsWith('/voice/camera')) return;
      // But for the join each claim comes from (#3879), which is random.
      if (req.method() === 'POST') expect(url.searchParams.get('join')).toMatch(/^[0-9a-f]{32}$/);
      url.searchParams.delete('join');
      cameraCalls.push(`${req.method()} ${url.search}`);
    });
    const member = typeof who === 'string' ? vw[who] : who;
    await signIn(page, vw, member.token, member.name);
    await openChannel(page, vw.channel);
    return { page, watch, member, cameraCalls, close: () => closeAll(ctx) };
  }

  async function join(p: Someone): Promise<void> {
    await voiceRegion(p.page).getByRole('button', { name: 'Join voice' }).click();
    await expect(voiceRegion(p.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
  }

  async function cameraOn(p: Someone): Promise<void> {
    const button = voiceRegion(p.page).getByRole('button', { name: 'Camera', exact: true });
    await expect(button).toHaveAttribute('aria-pressed', 'false');
    await button.click();
    await expect(voiceRegion(p.page)).toContainText('Sending video', { timeout: 30_000 });
    await expect(button).toHaveAttribute('aria-pressed', 'true');
  }

  // The page's own presence document, as conchd answers it.
  async function presence(member: Member): Promise<VoicePresenceV1> {
    const r = await vw.api(member.token, 'GET', `/v1/channels/${vw.channel}/voice`);
    expect(r.status).toBe(200);
    return JSON.parse(r.text) as VoicePresenceV1;
  }
  const cameraOf = async (member: Member): Promise<boolean> => {
    const doc = await presence(member);
    return doc.rooms.some((room) => room.audience === undefined && room.participants.some((x) => x.principal_id === member.id && x.camera === true));
  };

  // Nothing refused by a policy: the camera is the page's own.
  async function expectClean(p: Someone): Promise<void> {
    await p.watch.settled();
    const said = p.watch.console.join('\n');
    for (const s of vw.secrets) expect(said, 'a secret in the console').not.toContain(s);
    expect(p.watch.console.filter((l) => /Content Security Policy|Refused to|[Pp]ermissions policy/.test(l))).toEqual([]);
    expect(p.watch.policy, 'Permissions-Policy reports').toEqual([]);
  }

  test('the page is served with the camera its own, and the API with no power at all', async ({ request }) => {
    const app = await request.get(vw.appUrl);
    expect(app.headers()['permissions-policy']).toBe('microphone=(self), camera=(self), display-capture=(self), publickey-credentials-get=(self), publickey-credentials-create=(self)');
    const api = await request.get(`${vw.origin}/healthz`);
    expect(api.headers()['permissions-policy']).toBe('camera=(), microphone=(), display-capture=(), publickey-credentials-get=(), publickey-credentials-create=()');
  });

  test('joining, unmuting and sharing never ask for the camera; the button starts it, and another browser receives its frames; off ends the local track and releases the claim by name', async ({ browser }) => {
    const a = await person(browser, 'alice');
    const b = await person(browser, 'bob');
    try {
      await join(a);
      await join(b);
      const voice = voiceRegion(a.page);
      await voice.getByRole('button', { name: 'Mute' }).click();
      await voice.getByRole('button', { name: 'Unmute' }).click();
      await voice.getByRole('button', { name: 'Share screen' }).click();
      await expect(voice).toContainText('You are sharing your screen', { timeout: 30_000 });
      await voice.getByRole('button', { name: 'Stop sharing' }).click();
      await expect(voice).toContainText('You stopped sharing.');
      expect(await camAsks(a.page)).toBe(0);
      expect(a.cameraCalls).toEqual([]);
      // Nothing opens the other page's call view by itself (O8).
      await cameraOn(a);
      expect(a.cameraCalls).toEqual(['POST ']);
      await expect(callView(a.page)).toBeVisible();
      await expect(callView(b.page)).toHaveCount(0);
      // The other page is told, and opens the view when asked.
      const show = voiceRegion(b.page).getByRole('button', { name: 'Show video (1)' });
      await expect(show).toBeVisible({ timeout: 15_000 });
      // Alice's row in the channel list, who is in voice there (#3365), says
      // her camera, in its name and with the camera glyph.
      const aliceRow = occupantRow(inVoiceList(b.page, vw.channel), vw.alice.name);
      await expect(aliceRow).toHaveAccessibleName(/, camera(,|$)/);
      await expect(aliceRow.locator('.voice-person-camera')).toBeVisible();
      await show.click();
      const tile = callView(b.page).getByLabel("alice's camera");
      await expect.poll(() => tile.evaluate((v) => (v as HTMLVideoElement).videoWidth), { timeout: 30_000 }).toBeGreaterThan(0);
      await expect.poll(() => framesIn(b.page), { timeout: 30_000 }).toBeGreaterThan(10);
      const before = await framesIn(b.page);
      await expect.poll(() => framesIn(b.page), { timeout: 15_000 }).toBeGreaterThan(before);
      // Off: the local track ends, and conchd is asked to end the claim by name.
      await voice.getByRole('button', { name: 'Camera', exact: true }).click();
      await expect(voice).not.toContainText('Sending video');
      await expect.poll(() => camStates(a.page)).toEqual(['ended']);
      await expect.poll(() => a.cameraCalls).toHaveLength(2);
      expect(a.cameraCalls[1]).toMatch(/^DELETE \?started_at=/);
      await expect.poll(() => cameraOf(vw.alice), { timeout: 10_000 }).toBe(false);
      await expect(voiceRegion(b.page).getByRole('button', { name: /Show video/ })).toHaveCount(0);
      for (const p of [a, b]) await expectClean(p);
    } finally {
      await a.close();
      await b.close();
    }
  });

  // Issue #3874. LiveKit tells the page to begin again, as a LiveKit server
  // about to stop does (a SignalResponse, livekit_rtc.proto), and conchd's
  // answer is held back to see what is sent before it. Chromium's fake camera
  // is a bright picture.
  test('a full reconnect to LiveKit sends the same camera again, only once conchd has continued the claim; turned off by an operator meanwhile, it stays off', async ({ browser }) => {
    test.setTimeout(120_000);
    let signal: WebSocketRoute | undefined;
    const startOver = () => { signal?.send(JSON.stringify({ leave: { action: 'RECONNECT' } })); };
    const asked: (() => Promise<void>)[] = [];
    const a = await person(browser, 'alice', undefined, undefined, (page) => page.routeWebSocket(/\/rtc/, (ws) => {
      ws.connectToServer();
      signal = ws;
    }));
    const b = await person(browser, 'bob');
    try {
      await a.page.route(/\/voice\/camera\?started_at=/, (route) => {
        if (route.request().method() === 'POST') asked.push(() => route.continue());
        else void route.continue();
      });
      await join(a);
      await join(b);
      await cameraOn(a);
      await voiceRegion(b.page).getByRole('button', { name: 'Show video (1)' }).click();
      const brightness = () => brightnessOf(b.page, "alice's camera");
      await expect.poll(brightness, { timeout: 30_000 }).toBeGreaterThan(40);
      const voice = voiceRegion(a.page);

      startOver();
      await expect.poll(() => asked.length, { message: 'conchd is asked', timeout: 20_000 }).toBe(1);
      await expect(voice).toContainText('Your camera is held');
      await expect.poll(brightness, { message: 'bob gets black frames', timeout: 15_000 }).toBeLessThan(5);
      expect(await brightness()).toBeGreaterThanOrEqual(0);
      await asked.shift()?.();
      await expect(voice).toContainText('Sending video');
      await expect.poll(brightness, { message: 'bob sees alice again', timeout: 15_000 }).toBeGreaterThan(40);
      expect(await camStates(a.page)).toEqual(['live']);
      expect(await camAsks(a.page)).toBe(1);
      expect(a.cameraCalls).toHaveLength(2);
      expect(a.cameraCalls[1]).toMatch(/^POST \?started_at=/);

      startOver();
      await expect.poll(() => asked.length, { message: 'conchd is asked again', timeout: 20_000 }).toBe(1);
      // An operator turns it off meanwhile.
      expect((await vw.api(vw.operator, 'DELETE', `/v1/channels/${vw.channel}/voice/camera?principal=${String(vw.alice.id)}`)).status).toBe(204);
      await asked.shift()?.();
      await expect(voice).toContainText('An operator turned off your camera.');
      await expect(voice.getByRole('button', { name: 'Camera', exact: true })).toHaveAttribute('aria-pressed', 'false');
      expect(await camStates(a.page)).toEqual(['ended']);
      expect(await camAsks(a.page)).toBe(1);
      await expect.poll(() => vw.sources(vw.alice), { timeout: 10_000 }).toEqual(['MICROPHONE']);
      for (const p of [a, b]) await expectClean(p);
    } finally {
      await a.close();
      await b.close();
    }
  });

  test('leaving voice, and signing out, end the local track and release the claim by name', async ({ browser }) => {
    const leaver = await person(browser, 'carol');
    const member = await vw.addMember('camera-signout');
    const signer = await person(browser, member);
    try {
      await join(leaver);
      await cameraOn(leaver);
      await voiceRegion(leaver.page).getByRole('button', { name: 'Leave voice' }).click();
      await expect(voiceRegion(leaver.page)).toContainText('Not in voice', { timeout: 15_000 });
      await expect.poll(() => camStates(leaver.page)).toEqual(['ended']);
      expect(leaver.cameraCalls.at(-1)).toMatch(/^DELETE \?started_at=/);

      await join(signer);
      await cameraOn(signer);
      await signer.page.getByRole('button', { name: 'Settings' }).click();
      await signer.page.getByRole('button', { name: 'Sign out', exact: true }).click();
      await signer.page.getByRole('button', { name: 'Yes, sign out', exact: true }).click();
      await expect((await credentialField(signer.page))).toBeVisible();
      await expect.poll(() => camStates(signer.page)).toEqual(['ended']);
      // Released by name before the credential was revoked.
      expect(signer.cameraCalls.at(-1)).toMatch(/^DELETE \?started_at=/);
      const stopped = (await vw.audit()).filter((e) => e.action === 'voice_camera_stopped' && e.detail.includes(`principal=${String(member.id)}`));
      expect(stopped.map((e) => /reason=(\w+)/.exec(e.detail)?.[1])).toEqual(['self']);
    } finally {
      await leaver.close();
      await signer.close();
    }
  });

  test('a camera the browser denies is said in words, and voice and chat carry on', async () => {
    // A browser of its own, as the suite's project but for the prompt: the
    // fake devices and no fake prompt, so every prompt is denied
    // (--deny-permission-prompts). The microphone, and the loopback network
    // LiveKit is on, are granted to the page; the camera is not. The full
    // Chromium, not the headless shell, which has no prompt to deny and
    // refuses every capture as NotSupportedError without the fake one.
    const denying = await chromium.launch({
      channel: 'chromium',
      args: ['--use-fake-device-for-media-stream', `--use-file-for-fake-audio-capture=${toneFile()}`, '--deny-permission-prompts', '--disable-features=WebRtcHideLocalIpsWithMdns'],
    });
    try {
      // The suite's desktop Chrome: the SDK reads the user agent, and a
      // headless one is not a browser it sends from.
      const context = await denying.newContext({ ...devices['Desktop Chrome'] });
      await context.grantPermissions(['microphone', 'local-network-access'], { origin: vw.origin });
      const d = await person(denying, 'bob', undefined, context);
      await join(d);
      await voiceRegion(d.page).getByRole('button', { name: 'Camera', exact: true }).click();
      await expect(voiceRegion(d.page)).toContainText("The browser blocked the camera. Allow it in this site's settings.", { timeout: 15_000 });
      await expect(voiceRegion(d.page)).toContainText(/Connected · #voice-room/);
      await expect(voiceRegion(d.page)).not.toContainText('Sending video');
      await expect(voiceRegion(d.page).getByRole('button', { name: 'Camera', exact: true })).toHaveAttribute('aria-pressed', 'false');
      // Nothing was claimed: the browser refused before the claim.
      expect(d.cameraCalls).toEqual([]);
      // Chat still works.
      await say(d.page, vw.channel, 'chat goes on without a camera');
      await expect(d.page.getByRole('log', { name: 'Messages' })).toContainText('chat goes on without a camera');
      await d.close();
    } finally {
      await denying.close();
    }
  });

  test('the camera button works from the keyboard alone: Tab to it, Enter on, Enter off', async ({ browser }) => {
    const a = await person(browser, 'alice');
    try {
      await join(a);
      const button = voiceRegion(a.page).getByRole('button', { name: 'Camera', exact: true });
      await button.focus();
      await expect(button).toBeFocused();
      await a.page.keyboard.press('Enter');
      await expect(voiceRegion(a.page)).toContainText('Sending video', { timeout: 30_000 });
      await button.focus();
      await a.page.keyboard.press('Enter');
      await expect(voiceRegion(a.page)).not.toContainText('Sending video');
      await expect.poll(() => camStates(a.page)).toEqual(['ended']);
      // Show video and Hide video are reachable the same way.
      await voiceRegion(a.page).getByRole('button', { name: 'Leave voice' }).click();
    } finally {
      await a.close();
    }
  });

  test('one person in two contexts (S5): the displaced page stops its capture at once; the other never says it sends; the claim ends idle', async ({ browser }) => {
    const member = await vw.addMember('camera-two-devices');
    const a = await person(browser, member);
    const b = await person(browser, member);
    try {
      await join(a);
      await cameraOn(a);
      await expect.poll(() => cameraOf(member), { timeout: 10_000 }).toBe(true);
      // The same person joins the same channel from the other context.
      await voiceRegion(b.page).getByRole('button', { name: 'Join voice' }).click();
      await expect(voiceRegion(b.page)).toContainText(/Connected · #voice-room/, { timeout: 30_000 });
      // A is displaced: it does not reconnect, its track is ended, and it
      // does not say it sends.
      await expect(voiceRegion(a.page)).toContainText('You joined voice on another device.', { timeout: 15_000 });
      await expect.poll(() => camStates(a.page)).toEqual(['ended']);
      await expect(voiceRegion(a.page)).not.toContainText('Sending video');
      await expect(voiceRegion(a.page)).not.toContainText('Camera in use');
      // B has no camera of its own, whatever presence says of the claim.
      expect(await camAsks(b.page)).toBe(0);
      await expect(voiceRegion(b.page)).not.toContainText('Sending video');
      await expect(voiceRegion(b.page)).not.toContainText('Camera in use');
      // The claim ends idle, and camera leaves presence. An absent participant
      // during the handoff also clears the camera badge, so wait for the stop
      // row before checking the final presence.
      let stopped: string[] = [];
      const principal = `principal=${String(member.id)}`;
      await expect.poll(async () => {
        stopped = (await vw.audit())
          .filter((e) => e.action === 'voice_camera_stopped' && e.detail.split(' ').includes(principal))
          .map((e) => e.detail);
        return stopped.length;
      }, { timeout: 30_000, message: 'S5 camera claim writes a stop row' }).toBeGreaterThan(0);
      expect(stopped, 'S5 camera stop audit details').toHaveLength(1);
      const [detail = ''] = stopped;
      expect(detail, `S5 camera stop audit detail: ${detail}`).toMatch(/\breason=idle$/);
      expect(a.cameraCalls.filter((call) => call.startsWith('DELETE ')), 'the displaced page leaves the claim for the replacement').toEqual([]);
      expect(await cameraOf(member)).toBe(false);
      await expect(voiceRegion(b.page)).not.toContainText('Sending video');
    } finally {
      await a.close();
      await b.close();
    }
  });

  // Issue #3879. LiveKit keeps the connection that came last, and the old
  // page's SDK connects anew by itself. Its new socket is held back until the
  // page the person moved to is in the room, and then for some time more.
  for (const after of [0, 40, 500, 3_000]) {
    test(`moving to another page while the old one reconnects, its new connection ${String(after)} ms after: the page chosen last is in voice, and the old one sends neither sound nor picture`, async ({ browser }) => {
      test.setTimeout(120_000);
      const member = await vw.addMember(`moves-after-${String(after)}`);
      let signal: WebSocketRoute | undefined;
      let hold = false;
      let held: (() => void) | undefined;
      const a = await person(browser, member, undefined, undefined, async (page) => {
        // The open microphone: nobody holds a key, and the fake one beeps.
        await page.addInitScript(() => { window.localStorage.setItem('conch.web.voice.mode.v1', 'open'); });
        await page.routeWebSocket(/\/rtc/, (ws) => {
          const go = () => {
            ws.connectToServer();
            signal = ws;
          };
          if (hold) held = go;
          else go();
        });
      });
      const c = await person(browser, 'carol');
      let inRoom: (() => void) | undefined;
      const answered = new Promise<void>((resolve) => { inRoom = resolve; });
      const b = await person(browser, member);
      b.page.on('websocket', (ws) => {
        if (new URL(ws.url()).pathname.startsWith('/rtc')) ws.on('framereceived', () => inRoom?.());
      });
      try {
        await join(a);
        await join(c);
        await cameraOn(a);
        await voiceRegion(c.page).getByRole('button', { name: 'Show video (1)' }).click();
        const picture = () => brightnessOf(c.page, `${member.name}'s camera`);
        await expect.poll(picture, { timeout: 30_000 }).toBeGreaterThan(40);
        const quiet = await soundsIn(c.page);
        await expect.poll(async () => louder(await soundsIn(c.page), quiet), { message: 'carol hears the old page', timeout: 30_000 }).toBeGreaterThan(1e-5);

        hold = true;
        signal?.send(JSON.stringify({ leave: { action: 'RECONNECT' } }));
        await expect.poll(() => held !== undefined, { timeout: 20_000 }).toBe(true);
        await expect(voiceRegion(a.page)).toContainText('Reconnecting');
        await voiceRegion(b.page).getByRole('button', { name: 'Join voice' }).click();
        await answered;
        if (after > 0) await b.page.waitForTimeout(after);
        // What carol was sent before counts for nothing.
        const before = await soundsIn(c.page);
        hold = false;
        held?.();
        let brightest = -1;
        let loudest = 0;
        const until = Date.now() + 8_000;
        while (Date.now() < until) {
          brightest = Math.max(brightest, await picture());
          loudest = Math.max(loudest, louder(await soundsIn(c.page), before));
          await c.page.waitForTimeout(50);
        }
        expect.soft(brightest, 'the old page sends no picture').toBeLessThan(5);
        expect.soft(loudest, 'the old page sends no sound').toBeLessThan(1e-6);

        await expect(voiceRegion(a.page)).toContainText('You joined voice on another device.');
        await expect(voiceRegion(a.page).getByRole('button', { name: 'Join voice' })).toBeVisible();
        expect(await camStates(a.page)).toEqual(['ended']);
        await expect(voiceRegion(b.page)).toContainText(/Connected · #voice-room/);
        await expect.poll(() => vw.sources(member), { timeout: 10_000 }).toEqual(['MICROPHONE']);
        // It stays so.
        await b.page.waitForTimeout(3_000);
        await expect(voiceRegion(b.page)).toContainText(/Connected · #voice-room/);
        await expect(voiceRegion(a.page)).toContainText('You joined voice on another device.');
        for (const p of [a, b, c]) await expectClean(p);
      } finally {
        await a.close();
        await b.close();
        await c.close();
      }
    });
  }
});
