// Separate people in a voice world, for every spec that needs more than one
// (issue #1608). A person is a browser context of their own on Chromium's fake
// devices, a principal of their own signed in, and the channel open: the
// plumbing that 10-voice, 12-screen-share, 44-camera and others each wrote for
// themselves. A new multi-user spec starts here.
//
// It owns: building a person (enter), joining and leaving voice (joinVoice,
// leave), reading what a page has received (inbound) and the check that no
// secret shows on a page (expectClean). It owns no world: the caller starts
// one (voice-world.ts) and passes it in. A spec closes a person with leave (or
// Someone.close), never with context.close alone: see closeAll in fixtures.ts.
import type { Browser, BrowserContext, BrowserContextOptions, Locator, Page } from '@playwright/test';
import { closeAll, expect, openChannel, rememberPushToTalk, showView, signIn } from './fixtures';
import { secretLines, withoutJoinTokenInSocketRefusals } from './console-lines';
import { watchPage, type Member, type VoiceWorld, type Watch } from './voice-world';

export interface Someone {
  readonly page: Page;
  readonly context: BrowserContext;
  readonly watch: Watch;
  readonly member: Member;
  // The channel the person opened: the one joinVoice expects to connect in.
  readonly channel: string;
  // leave(p) under the name a person's own: closes the page, then the context.
  readonly close: () => Promise<void>;
}

export interface EnterOptions {
  // The context's own options (a phone's screen, say).
  readonly context?: BrowserContextOptions;
  // Runs on the new page before it loads, to hook it from the start.
  readonly before?: (page: Page) => void | Promise<void>;
  // 'push to talk' (the default) is a browser that chose it before it joined
  // (issue #1244); 'unchosen' is a fresh browser, which joins in the open
  // microphone.
  readonly mode?: 'push to talk' | 'unchosen';
}

// Installed before the page's own scripts: keeps every peer connection the SDK
// makes, for getStats (inbound reads them).
export const keepConnections = () => {
  const w = window as unknown as { __pcs?: RTCPeerConnection[] };
  if (w.__pcs !== undefined) return;
  w.__pcs = [];
  const Original = window.RTCPeerConnection;
  const Wrapped = function (this: unknown, ...args: ConstructorParameters<typeof RTCPeerConnection>) {
    const pc = new Original(...args);
    (w.__pcs ?? []).push(pc);
    return pc;
  } as unknown as typeof RTCPeerConnection;
  Wrapped.prototype = Original.prototype;
  Object.setPrototypeOf(Wrapped, Original);
  window.RTCPeerConnection = Wrapped;
};

// enter makes one person: a context of its own (never a tab of another's), the
// page watched from its first request, member signed in, and vw's channel
// open. Close it with leave, or its close, whatever the test finds.
export async function enter(browser: Browser, vw: VoiceWorld, member: Member, options: EnterOptions = {}): Promise<Someone> {
  const context = await browser.newContext(options.context);
  try {
    if ((options.mode ?? 'push to talk') === 'push to talk') await rememberPushToTalk(context);
    const page = await context.newPage();
    await options.before?.(page);
    const watch = await watchPage(page, vw);
    await page.addInitScript(keepConnections);
    await signIn(page, vw, member.token, member.name);
    await openChannel(page, vw.channel);
    const someone: Someone = { page, context, watch, member, channel: vw.channel, close: () => leave(someone) };
    return someone;
  } catch (err) {
    await closeAll(context);
    throw err;
  }
}

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

// joinVoice joins the channel's voice, with the microphone ('Join voice') or
// without ('Watch only'), and waits for the connection.
export async function joinVoice(p: Someone, how: 'Join voice' | 'Watch only'): Promise<void> {
  await showView(p.page, 'Voice');
  // Watch only beside the person's voice in another client is the viewer
  // (issue #936), which has no Share screen. Presence lingers a few seconds
  // after an earlier page of the same member closed, and reads as that other
  // client; a test that needs the plain Watch only waits for it to clear.
  // (A real page is no longer refused for it: issue #1340.)
  // The button is enabled only once the first presence snapshot is in, so the
  // check below reads the roster and not the empty page before it (issue
  // #1682: it passed vacuously, then presence arrived listing the earlier page
  // and the click joined as the viewer).
  const button = voiceRegion(p.page).getByRole('button', { name: how });
  await expect(button).toBeEnabled({ timeout: 30_000 });
  if (how === 'Watch only') await expect(voiceRegion(p.page)).not.toContainText('You are in voice on another device', { timeout: 30_000 });
  await button.click();
  await expect(voiceRegion(p.page)).toContainText(new RegExp(`Connected · #${p.channel.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`), { timeout: 30_000 });
}

// How long LiveKit may take to drop someone whose Leave reached it. The page
// sends Leave and LiveKit removes the participant at once, so 5 s is generous
// (a delivered leave measured 4 to 7 ms over 5 runs); a leave that did not
// arrive is removed only by LiveKit's dead-connection window (about 20 s, see
// vanishedWithin in 67-voice-recovery), so 5 s tells the two apart.
export const leaveWithin = 5_000;

// leaveVoice leaves voice by the page's own button (the person leaves; the
// page stays) and waits for "Join voice". That shows once the client is out of
// voice and has started closing its room, which sends LiveKit its leave
// (issue #1764): it does not say LiveKit has been told. A test that needs that
// polls LiveKit's own list within leaveWithin.
export async function leaveVoice(p: Someone): Promise<void> {
  await voiceRegion(p.page).getByRole('button', { name: 'Leave voice' }).click();
  await expect(voiceRegion(p.page).getByRole('button', { name: 'Join voice' })).toBeVisible();
}

// leave closes the person's pages and then their context (closeAll in
// fixtures.ts says why in that order), the context even if a page will not
// close. Safe to call twice.
//
// runBeforeUnload (issue #1703): Playwright's plain page.close() fires neither
// beforeunload nor, in Firefox, a pagehide that livekit-client's page-leave
// handler (disconnectOnPageLeave) acts on, so no "leave" reaches LiveKit; it
// then lists the person until it times their connection out, about 20 s: on
// Firefox about 1 run in 20 idle and 4 in 10 under load, longer than
// emptiesWithin. Closing with runBeforeUnload runs that handler, as a person
// closing the tab does, and LiveKit lists nobody within milliseconds. The web
// client registers no beforeunload of its own, so none can prompt and hang the
// close.
export async function leave(p: Pick<Someone, 'context'>): Promise<void> {
  await closeAll(p.context, { runBeforeUnload: true });
}

export interface Inbound {
  // Video frames decoded, and the width of the latest video frame.
  readonly frames: number;
  readonly width: number;
  // Audio bytes received.
  readonly audioBytes: number;
  // With perTrack: one entry per received stream, in the order the browser
  // lists them; the counters above are the sums of these.
  readonly tracks?: readonly { readonly kind: string; readonly id: string; readonly frames: number; readonly width: number; readonly bytes: number }[];
}

// inbound sums what the page has received, from the peer connections the SDK
// made. A connection that has closed (a room renewed, issue #516) has no
// stats to give and counts for nothing.
export async function inbound(page: Page, options: { perTrack?: boolean } = {}): Promise<Inbound> {
  return page.evaluate(async (perTrack) => {
    const w = window as unknown as { __pcs?: RTCPeerConnection[] };
    let frames = 0;
    let width = 0;
    let audioBytes = 0;
    const tracks: { kind: string; id: string; frames: number; width: number; bytes: number }[] = [];
    for (const pc of w.__pcs ?? []) {
      if (pc.signalingState === 'closed') continue;
      const stats = await pc.getStats();
      stats.forEach((r: { type: string; id: string; kind?: string; framesDecoded?: number; frameWidth?: number; bytesReceived?: number }) => {
        if (r.type !== 'inbound-rtp') return;
        const entry = { kind: r.kind ?? '?', id: r.id, frames: r.framesDecoded ?? 0, width: r.frameWidth ?? 0, bytes: r.bytesReceived ?? 0 };
        if (r.kind === 'video') {
          frames += entry.frames;
          width = Math.max(width, entry.width);
        } else if (r.kind === 'audio') {
          audioBytes += entry.bytes;
        }
        tracks.push(entry);
      });
    }
    return perTrack ? { frames, width, audioBytes, tracks } : { frames, width, audioBytes };
  }, options.perTrack === true);
}

// nextPicture says whether another picture comes on video within five seconds.
// The sharer's own preview is paused between its pictures (#2878), so
// "not paused" doesn't tell a live one from a frozen one.
export function nextPicture(video: Locator): Promise<boolean> {
  return video.evaluate((el: HTMLVideoElement) => new Promise<boolean>((resolve) => {
    const late = window.setTimeout(() => { resolve(false); }, 5000);
    el.requestVideoFrameCallback(() => {
      window.clearTimeout(late);
      resolve(el.videoWidth > 0);
    });
  }));
}

// What a secret is, for expectClean's message (issue #1955), never the secret
// itself: one of this page's own tokens, a credential, or another page's
// token or a room name.
function secretKind(vw: VoiceWorld, p: Pick<Someone, 'watch'> & { readonly member: Pick<Member, 'token'> }, s: string): string {
  if (p.watch.conchdTokens.includes(s)) return 'a room token conchd gave this page';
  if (p.watch.livekitTokens.includes(s)) return 'a token LiveKit gave this page';
  if (s === p.member.token) return "this page's credential";
  if (s === vw.operator || [vw.alice, vw.bob, vw.carol].some((m) => m.token === s)) return 'a credential';
  return "another page's token, a room name, or a member's credential";
}

// expectClean checks that no secret of the world, no join token or room name
// the page was given, and no token LiveKit refreshed it with (read from its
// signalling frames by watchPage, issue #1948), is in anything the page said
// or kept: its console, its DOM and address, its storage and cookies, and its
// resource timing entries; that no policy violation is in the console; and
// that the browser reports nothing wrong that the person never sees (a
// Permissions-Policy report, a failed request to conchd, issue #595).
//
// The one secret a page keeps by design is its own credential, under
// conch.web.token: a member's in localStorage (issue #439), an operator's in
// sessionStorage. Each must be exactly the member's, and the rest of storage
// is checked without it. The one named exception: on a failed LiveKit
// connection, livekit-client sends the join token in the access_token query of
// its /rtc/v1/validate request and the resource timing records that URL
// (docs/manual.md, "Voice in the browser"); that parameter, in a URL on
// LiveKit's origin with exactly that path, is left out of the timing entries.
//
// allowLiveKitRefusals is for a test that stops LiveKit while the page is
// joined (issue #1760): the SDK's retries then make Chromium log "WebSocket
// connection to 'ws://<livekit>/rtc/v1?access_token=<join token>...' failed:
// ... net::ERR_CONNECTION_REFUSED", and once LiveKit is back, without the
// room, "... failed: Error during WebSocket handshake: Unexpected response
// code: 404" (issue #1915); whether either lands is timing. Lines of exactly
// those shapes, and only those the browser's network source logged itself
// (Watch.browserLog; a page's own console.error of the same text is not
// allowed), lose the join token before the check (console-lines.ts); every
// other line, and every other secret, is checked as always.
export async function expectClean(
  vw: VoiceWorld,
  p: Pick<Someone, 'page' | 'watch'> & { readonly member: Pick<Member, 'token'>; readonly allowLiveKitRefusals?: boolean },
): Promise<void> {
  await p.watch.settled();
  const livekit = new URL(vw.livekitOrigin.replace(/^ws/, 'http')).origin;
  const { kept, credentials } = await p.page.evaluate((livekitHttp) => {
    const timingName = (name: string) => {
      try {
        const url = new URL(name);
        if (url.origin === livekitHttp && url.pathname === '/rtc/v1/validate') url.searchParams.delete('access_token');
        return url.href;
      } catch {
        return name;
      }
    };
    const without = (storage: Storage) => {
      const rest: Record<string, string | null> = {};
      for (let i = 0; i < storage.length; i++) {
        const key = storage.key(i);
        if (key !== null && key !== 'conch.web.token') rest[key] = storage.getItem(key);
      }
      return JSON.stringify(rest);
    };
    return {
      credentials: [sessionStorage.getItem('conch.web.token'), localStorage.getItem('conch.web.token')],
      kept: [
        document.documentElement.outerHTML,
        location.href,
        without(sessionStorage),
        without(localStorage),
        document.cookie,
        JSON.stringify(performance.getEntries().map((e) => timingName(e.name))),
      ].join('\n'),
    };
  }, livekit);
  for (const credential of credentials) {
    expect(credential === null || credential === p.member.token, "the stored credential is the member's own").toBe(true);
  }
  const lines = p.allowLiveKitRefusals === true ? withoutJoinTokenInSocketRefusals(p.watch.console, p.watch.browserLog, vw.livekitOrigin) : p.watch.console;
  const said = lines.join('\n');
  // Asserted as booleans: a failing not.toContain would print the secret
  // and the whole page text into the report and the CI log.
  // A secret in the console is reported with the lines that hold it, each
  // with the secrets written as their numbers and where it came from
  // (secretLines, issue #1955), so that a failure says which line it was.
  vw.secrets.forEach((s, i) => {
    expect(kept.includes(s), `secret #${String(i)} in the page, its storage or its cookies`).toBe(false);
    expect(said.includes(s), `secret #${String(i)} (${secretKind(vw, p, s)}) in the console${said.includes(s) ? `:\n${secretLines(lines, p.watch.browserLog, vw.secrets).join('\n')}` : ''}`).toBe(false);
  });
  expect(p.watch.console.filter((l) => /Content Security Policy|Refused to|[Pp]ermissions policy/.test(l))).toEqual([]);
  expect(p.watch.policy, 'Permissions-Policy reports').toEqual([]);
  expect(p.watch.failed, 'requests to conchd that failed').toEqual([]);
}
