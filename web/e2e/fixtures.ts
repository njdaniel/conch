// The test every spec uses. Each person is a browser context of their own
// (never a second tab of one), and every page of every context is checked,
// when the test ends, for a credential in the address bar or in
// performance.getEntries(): the one thing that must hold throughout.
import { expect, test as base, type BrowserContext, type BrowserContextOptions, type Locator, type Page } from '@playwright/test';
import { resolve } from 'node:path';
import type { NativeVoiceView, ProfileView, ProfilesView } from '../src/platform/desktop/bridge';
import type { NativeVoice } from '../src/platform/types';
import { allTokens, loadWorld, repoRoot, type World } from './world';

// leaks lists where in a page a credential shows, none when it does not.
async function leaks(page: Page, tokens: readonly string[]): Promise<string[]> {
  if (page.isClosed()) return [];
  const found: string[] = [];
  const url = page.url();
  // performance.getEntries() is the page's own record of every address it asked
  // for, the web socket's included (it carries a ticket, which is not the credential).
  const entries = await page.evaluate(() => JSON.stringify(performance.getEntries().map((e) => e.name)));
  const visible = await page.evaluate(() => document.documentElement.outerHTML);
  for (const token of tokens) {
    if (url.includes(token)) found.push('the address bar');
    if (entries.includes(token)) found.push('performance.getEntries()');
    if (visible.includes(token)) found.push('the page');
  }
  return found;
}

export interface Person {
  readonly page: Page;
  readonly context: BrowserContext;
}

export const test = base.extend<{
  // meet opens a fresh browser context with a page in it: one person. The
  // options are the context's (a phone's screen, say).
  meet: (options?: BrowserContextOptions) => Promise<Person>;
  // secrets is the credentials a test came by itself (one an invite gave, say),
  // which the end-of-test scan looks for beside the world's.
  secrets: string[];
  world: World;
}>({
  world: async ({}, use) => {
    await use(loadWorld());
  },
  secrets: async ({}, use) => {
    await use([]);
  },
  meet: async ({ browser, world, secrets }, use) => {
    const people: Person[] = [];
    await use(async (options?: BrowserContextOptions) => {
      const context = await browser.newContext(options);
      const person = { context, page: await context.newPage() };
      people.push(person);
      return person;
    });
    // The credential must not have been anywhere visible, in any test. Every
    // context is closed whatever the check finds.
    const found: string[] = [];
    try {
      for (const { page } of people) {
        for (const where of await leaks(page, [...allTokens(world), ...secrets])) found.push(where);
      }
    } finally {
      for (const { context } of people) await closeAll(context);
    }
    expect(found, 'a credential in the address bar, in performance.getEntries() or in the page').toEqual([]);
  },
});

export { expect };

// closeAll closes every page of context, then the context: the only way a spec
// closes a context that has had a page. Each page goes first, as a person closes
// a tab, for two reasons:
//  - its pagehide ends the session the page started. Closing the context alone
//    fires no pagehide and leaves the session live until conchd marks it
//    offline, counted against the credential's budget of live sessions, which
//    a spec run again and again soon spends (issue #802).
//  - Playwright records a page's WebSocket frames live into a trace file, and
//    context.close zips the trace; a socket still busy then makes the zip fail
//    with "file data stream has unexpected number of bytes" or "End of central
//    directory record signature not found" (issues #1660, #1684, seen under
//    load). A closed page has closed its sockets.
// The context closes even if a page fails to. Safe to call twice.
//
// runBeforeUnload runs each page's beforeunload handlers first (issue #1703):
// livekit-client leaves its room from one, which Firefox does not run on a
// plain close. Off by default, as a handler that prompts would hold the close;
// the web client registers none, and only voice leaves (people.ts leave) ask.
export async function closeAll(context: BrowserContext, options: { runBeforeUnload?: boolean } = {}): Promise<void> {
  try {
    for (const page of context.pages()) {
      if (page.isClosed()) continue;
      if (options.runBeforeUnload === true) await closeAsAPerson(page);
      // Waits until the page is gone; returns at once if it is already.
      await page.close();
    }
  } finally {
    await context.close();
  }
}

// How long a page may take to run its beforeunload handlers and close.
const closesWithin = 10_000;

// closeAsAPerson closes page with its beforeunload handlers and waits until it
// is gone. Playwright's page.close({ runBeforeUnload: true }) does not wait: it
// returns once the browser has been asked, with the page still open and its
// sockets still writing to the trace that context.close then zips (issue
// #3072). A page that crashed, is closing already or does not close in time is
// left to the plain close that follows, so that the test's own error is the one
// reported.
async function closeAsAPerson(page: Page): Promise<void> {
  const gone = page.waitForEvent('close', { timeout: closesWithin }).catch(() => undefined);
  await page.close({ runBeforeUnload: true }).catch(() => undefined);
  await gone;
}

// ---------------------------------------------------------------- the page

// openOperatorSection opens the sign-in page's "Operator or script?"
// disclosure (F24), where operator setup and the credential field are, unless
// it is already open. A page that is signed in has none, and waits in vain.
export async function openOperatorSection(page: Page): Promise<void> {
  const disclosure = page.locator('details.operator-signin');
  await disclosure.waitFor({ state: 'attached' });
  if (!(await disclosure.evaluate((d) => (d as HTMLDetailsElement).open))) await disclosure.locator('summary').click();
}

// credentialField opens that disclosure and returns the credential field.
export async function credentialField(page: Page): Promise<Locator> {
  await openOperatorSection(page);
  return page.getByLabel('Credential');
}

// signIn pastes a credential into the sign-in field and waits for the lobby.
export async function signIn(page: Page, world: Pick<World, 'appUrl'>, token: string, name: string): Promise<void> {
  await page.goto(world.appUrl);
  await (await credentialField(page)).fill(token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await expect(statusLine(page)).toContainText(name);
  await expect(statusLine(page)).toContainText('Connected');
}

// The password the suite's new accounts choose (issue #713: an invite or the
// bare address makes an account with a name and a password together). It
// passes the server's policy for every name the specs use.
export const accountPassword = 'a long enough passphrase for the browser suite';

// fillAccount fills the account form, a name and a password together, and
// sends it with the button the form shows ('Create account', or 'Create my
// account' for a guest's). It waits for nothing: the caller says what comes.
export async function fillAccount(page: Page, name: string, password = accountPassword, button = 'Create account'): Promise<void> {
  await page.getByLabel('Your name').fill(name);
  await page.getByLabel('Choose a password').fill(password);
  await page.getByLabel('Type the password again').fill(password);
  await page.getByRole('button', { name: button, exact: true }).click();
}

// signInWithPassword signs a returning member in on the sign-in page.
export async function signInWithPassword(page: Page, name: string, password = accountPassword): Promise<void> {
  await page.getByLabel('Name', { exact: true }).fill(name);
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
}

// drawDesktopStrip puts what the desktop shell draws over the client
// (Shell.tsx, ProfileBar.tsx) at the top of #root, beside the lobby or the
// sign-in card: the strip with the server's host, the account and its
// Desktop app button (issue #1980; the server list moved to the server rail,
// issue #2725, which drawDesktopRail draws). The browser build the e2e lane
// runs has no desktop shell of its own. A reload takes it away. Layout specs can use placeholder
// text; captures use the active server and, once signed in, its account.
export async function drawDesktopStrip(page: Page, identity?: { readonly origin: string; readonly account?: string }): Promise<void> {
  const host = identity === undefined ? 'conch.example.org' : new URL(identity.origin).host;
  const account = identity === undefined ? 'someone' : identity.account ?? 'not signed in yet';
  await page.evaluate(({ host, account }) => {
    const root = document.getElementById('root');
    if (root === null) throw new Error('no #root');
    const bar = document.createElement('header');
    bar.className = 'desktop-bar';
    bar.setAttribute('aria-label', 'Server');
    for (const [cls, text] of [['desktop-bar-host', host], ['desktop-bar-account', account]] as const) {
      const span = document.createElement('span');
      span.className = cls;
      span.textContent = text;
      bar.append(span);
    }
    const settings = document.createElement('button');
    settings.type = 'button';
    settings.className = 'desktop-bar-settings';
    settings.textContent = 'Desktop app';
    bar.append(settings);
    root.prepend(bar);
  }, { host, account });
}

// drawDesktopRail draws the real server rail (ServerRail.tsx, issue #2725) of
// the desktop layout build (useDesktopLayout) with these saved servers, as the
// shell draws it beside the client; null takes it away. The rail switches
// nothing here: the layout build's bridge has no profileSwitch.
export type RailServer = Pick<ProfileView, 'label' | 'account' | 'active' | 'signIn'>;

export async function drawDesktopRail(page: Page, servers: readonly RailServer[] | null): Promise<void> {
  const profiles = servers?.map((server, index): ProfileView => ({
    ...server,
    id: index.toString(16).padStart(32, '0'),
    host: server.label,
    origin: `https://${server.label}`,
  }));
  const view: ProfilesView | null = profiles === undefined ? null : {
    profiles,
    active: profiles.find((p) => p.active)?.id ?? null,
    storage: { kind: 'protected' },
    keep: true,
    keepHelp: null,
    recovery: false,
    notice: null,
    platform: 'linux',
    compat: { state: 'supported', server: null, desktop: '0.0.0', override: false, invalid: null },
  };
  await page.evaluate((detail) => window.dispatchEvent(new CustomEvent('conch-e2e-rail', { detail })), view);
  if (view !== null) await expect(page.locator('#root > nav.desktop-rail')).toHaveCount(1);
}

// The browser and desktop layout builds use different hashes for the script
// and stylesheet referenced by index.html. Match those two by name.
function layoutAssetKey(path: string): string {
  return path.replace(/^(assets\/index)-[\w-]+(\.(?:js|css))$/, '$1$2');
}

// Build the desktop presentation with the browser adapter's transport and
// media support, so the capture can use a real server and LiveKit in Chromium.
// A page that sets window.conchE2eNativeVoice before it loads (fakeNativeVoice)
// gets the desktop app's voice panel over it; any other keeps the browser's.
async function buildDesktopLayout() {
  const { build } = await import('vite');
  const id = 'virtual:conch-e2e-desktop-layout';
  const bundle = await build({
    root: resolve(repoRoot, 'web'),
    mode: 'desktop',
    logLevel: 'silent',
    resolve: { alias: { '#platform-selected': id } },
    plugins: [{
      name: 'conch-e2e-desktop-layout',
      resolveId: (source) => source === id ? '\0' + id : null,
      load: (source) => source === '\0' + id ? `
        import { createElement, useEffect, useState } from 'react';
        import { platform as browser } from '/src/platform/browser/index.ts';
        import { DesktopOS } from '/src/platform/os.ts';
        import { KeepSignIn } from '/src/platform/desktop/ui/KeepSignIn.tsx';
        import { ServerRail } from '/src/platform/desktop/ui/ServerRail.tsx';
        const none = () => undefined;
        // The rail drawDesktopRail asks for: none until then.
        function Rail() {
          const [view, setView] = useState(null);
          useEffect(() => {
            const on = (event) => setView(event.detail);
            window.addEventListener('conch-e2e-rail', on);
            return () => window.removeEventListener('conch-e2e-rail', on);
          }, []);
          return view === null ? null : createElement(ServerRail, { view, manageOpen: false, onAdd: none, onManage: none, onRefused: none });
        }
        export const platform = {
          ...browser,
          ...(window.conchE2eNativeVoice === undefined ? {} : { nativeVoice: window.conchE2eNativeVoice }),
          name: 'desktop',
          services: { ...browser.services, push: undefined, openDesktopApp: undefined },
          Shell: ({ children }) => createElement(DesktopOS.Provider, { value: 'linux' }, createElement(Rail), children),
          SignInKeep: KeepSignIn,
        };
      ` : null,
    }],
    build: { write: false },
  });
  if (Array.isArray(bundle) || !('output' in bundle)) throw new Error('Expected one desktop layout bundle');
  return new Map(bundle.output.filter((file) => file.fileName.startsWith('assets/'))
    .map((file) => [layoutAssetKey(file.fileName), file.type === 'chunk' ? file.code : file.source]));
}

let desktopLayout: ReturnType<typeof buildDesktopLayout> | undefined;

// Substitute only the capture build's assets. conchd serves the document and
// its CSP directly: a Playwright-fulfilled document can make Chromium block
// its loopback WebSockets with ERR_BLOCKED_BY_LOCAL_NETWORK_ACCESS_CHECKS.
// Public assets and API requests still go to the server.
export async function useDesktopLayout(page: Page, appUrl: string, openPage: () => Promise<unknown> = () => page.goto(appUrl)): Promise<void> {
  const app = new URL(appUrl);
  const assets = new URL('assets/', app);
  const files = await (desktopLayout ??= buildDesktopLayout());
  // Give the real sign-in controls a Linux profile with a working keyring.
  await page.addInitScript((initial: ProfilesView) => {
    let keep = initial.keep;
    const profiles = () => Promise.resolve({ ...initial, keep });
    Object.defineProperty(window, 'conchDesktop', { value: {
      profiles,
      profileKeep: (value: boolean) => { keep = value; return profiles(); },
    } });
  }, {
    profiles: [], active: null, storage: { kind: 'protected' }, keep: true,
    keepHelp: 'https://github.com/njdaniel/conch/blob/main/docs/desktop/linux.md#staying-signed-in',
    recovery: false, notice: null, platform: 'linux',
    compat: { state: 'none', server: null, desktop: '0.0.0', override: false, invalid: null },
  } satisfies ProfilesView);
  const substituted = new Set<string>();
  await page.route((url) => url.origin === assets.origin && url.pathname.startsWith(assets.pathname), async (route) => {
    const path = new URL(route.request().url()).pathname.slice(app.pathname.length);
    const key = layoutAssetKey(path);
    const file = files.get(key);
    if (file === undefined) return route.fallback();
    const body = typeof file === 'string' ? file : new TextDecoder().decode(file);
    await route.fulfill({ contentType: path.endsWith('.css') ? 'text/css' : 'text/javascript', body });
    substituted.add(key);
  });
  await openPage();
  for (const entry of ['assets/index.js', 'assets/index.css']) {
    expect(substituted.has(entry), `the desktop layout substituted ${entry}`).toBe(true);
  }
}

// fakeNativeVoice stands in for the desktop app's voice helper in the desktop
// layout build: call it before useDesktopLayout. Join voice starts a session
// that stays at starting; show sends the panel its next view. Nothing joins
// LiveKit, so who is in voice is what the presence socket says.
export async function fakeNativeVoice(page: Page): Promise<{ readonly show: (view: NativeVoiceView) => Promise<void> }> {
  await page.addInitScript(() => {
    let view: NativeVoiceView = { status: 'idle', generation: 0, channel: null, retryable: false };
    const listeners = new Set<() => void>();
    const show = (next: NativeVoiceView) => {
      view = next;
      for (const listener of listeners) listener();
    };
    const done = () => Promise.resolve({ ok: true, view } as const);
    const nativeVoice: NativeVoice = {
      snapshot: () => view,
      subscribe: (listener) => {
        listeners.add(listener);
        return () => { listeners.delete(listener); };
      },
      join: ({ channel }) => {
        show({ status: 'starting', generation: 1, channel, retryable: false });
        return done();
      },
      leave: done,
      retry: done,
      setMute: () => Promise.resolve({ ok: true }),
      setDeafen: () => Promise.resolve({ ok: true }),
      setDevices: () => Promise.resolve({ ok: true }),
      setTalkMode: () => Promise.resolve({ ok: true }),
      devices: () => Promise.resolve({ ok: false, error: 'unsupported' }),
      saveDevice: () => Promise.resolve({ ok: true }),
      // The app always offers the share, so its button is in the panel.
      companion: {
        grant: () => Promise.resolve({ ok: false, error: 'failed' }),
        shareArm: () => Promise.resolve(false),
        end: () => Promise.resolve(false),
        onEnd: () => () => undefined,
        onStopCapture: () => () => undefined,
      },
    };
    Object.assign(window, { conchE2eNativeVoice: nativeVoice, conchE2eShowVoice: show });
  });
  return {
    show: (view) => page.evaluate((next) => {
      (window as unknown as { conchE2eShowVoice: (view: NativeVoiceView) => void }).conchE2eShowVoice(next);
    }, view),
  };
}

export const statusLine = (page: Page) => page.getByRole('status', { name: 'Status' });

export async function openCommunityMembers(within: Page | Locator): Promise<Locator> {
  const directory = within.getByRole('region', { name: 'Community members', exact: true });
  const toggle = directory.getByRole('button', { name: 'Community members', exact: true });
  if (await toggle.getAttribute('aria-expanded') === 'false') await toggle.click();
  return directory;
}

export const channelButton = (page: Page, name: string) => page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name, exact: true });
// The phone layout's bottom navigation (issue #929), present only below 700 px.
export const mainNav = (page: Page) => page.getByRole('navigation', { name: 'Main navigation' });

// showView taps the phone navigation's Chat, Channels or Voice. Where there is
// none (700 px and wider) every view is already on screen and it does nothing.
// chooseMicrophone puts a joined voice panel in push to talk or the open
// microphone with the one-tap switch (issue #1244), and waits for it. A browser
// that never chose joins in the open microphone, so a test of Hold to talk
// chooses push to talk explicitly. A phone taps; a desktop clicks.
export async function chooseMicrophone(voice: Locator, mode: 'push to talk' | 'open', how: 'click' | 'tap' = 'click'): Promise<void> {
  const toggle = voice.getByRole('button', { name: 'Open mic', exact: true });
  const want = mode === 'open' ? 'true' : 'false';
  // Right after a join the strip can still be settling, and a press then may
  // not take: press again until the toggle says the mode asked for. A press
  // that did take is never repeated, because the state is read first.
  await expect(async () => {
    await expect(toggle).toBeEnabled({ timeout: 2000 });
    if ((await toggle.getAttribute('aria-pressed')) !== want) {
      if (how === 'tap') await toggle.tap();
      else await toggle.click();
    }
    await expect(toggle).toHaveAttribute('aria-pressed', want, { timeout: 2000 });
  }).toPass({ timeout: 20_000 });
}

// rememberPushToTalk is a browser that chose push to talk before it joined:
// the choice a person's browser keeps (issue #1244), set before each page
// load. A browser that never chose joins in the open microphone, which opens
// the gate on any sound and so reports a transmission nobody held a key for;
// a test that counts what a held key sends starts from this, not from a blip.
export async function rememberPushToTalk(where: BrowserContext | Page): Promise<void> {
  await where.addInitScript(() => {
    try {
      window.localStorage.setItem('conch.web.voice.mode.v1', 'ptt');
    } catch {
      // No storage, no choice: the open microphone.
    }
  });
}

export async function showView(page: Page, view: 'Chat' | 'Channels' | 'Voice'): Promise<void> {
  const nav = mainNav(page);
  // Whether there is a navigation is the width's to say, not the page's at this
  // instant: just after a reload the lobby is not drawn yet, and a page with no
  // navigation yet is not a page with none. A phone waits for it (issue #1214).
  if ((page.viewportSize()?.width ?? Infinity) >= 700) return;
  await expect(nav).toBeVisible();
  // The members panel is drawn over the page, the navigation's right end
  // included; a person closes it before moving on, as Escape does.
  const members = page.getByRole('region', { name: 'Members list' });
  if (await members.isVisible()) {
    await page.keyboard.press('Escape');
    await expect(members).toBeHidden();
  }
  await nav.getByRole('button', { name: view, exact: true }).click();
  await expect(nav.getByRole('button', { name: view, exact: true })).toHaveAttribute('aria-current', 'page');
}

// openChannel opens a channel from the channel list, which on a phone is the
// Channels view; the phone then shows its chat.
export async function openChannel(page: Page, name: string): Promise<void> {
  await showView(page, 'Channels');
  await channelButton(page, name).click();
  await showView(page, 'Chat');
}

export const messages = (page: Page) => page.getByRole('log', { name: 'Messages' });
export const conversation = (page: Page) => page.getByRole('region', { name: 'Conversation' });

// The phone sizes the lobby must fit (issue #467): mobile Chromium, with touch
// and a phone's pixel density, at the two widths most phones have.
export const phones = [
  ['390×844', { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
  ['360×740', { viewport: { width: 360, height: 740 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
] as const satisfies readonly (readonly [string, BrowserContextOptions])[];

// The four phone sizes of the phone layout (issue #929): the narrowest still
// in use, two common ones and a large one. A portrait phone is under 700 px
// wide; turned on its side it is wider, and has the tablet layout.
export const phoneSizes = [
  ['320×640', { viewport: { width: 320, height: 640 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }],
  ['360×740', { viewport: { width: 360, height: 740 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
  ['390×844', { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
  ['430×932', { viewport: { width: 430, height: 932 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
] as const satisfies readonly (readonly [string, BrowserContextOptions])[];

// expectFits checks that the page is no wider than the window: nothing scrolls
// sideways, and the window is still the screen's width. A phone browser shown
// a page wider than its screen zooms out to fit it, which is what made taps
// land below where they were aimed (issue #467).
export async function expectFits(page: Page, view: string): Promise<void> {
  const { scroll, inner } = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, inner: window.innerWidth }));
  const screen = page.viewportSize()?.width;
  expect(inner, `${view}: the window is ${String(inner)} px wide on a ${String(screen)} px screen`).toBe(screen);
  expect(scroll, `${view}: the page is ${String(scroll)} px wide in a ${String(inner)} px window`).toBeLessThanOrEqual(inner);
}

// say types into the composer and sends with the Send button.
export async function say(page: Page, channel: string, body: string): Promise<void> {
  await page.getByLabel(`Message #${channel}`).fill(body);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
}

// consoleErrors collects what a page writes to its console as an error (issue
// #1084). The browser logs a failed request there ("Failed to load resource")
// whatever the page does with the answer, so a page that handles a state
// without asking for what is known to fail leaves the list empty. Call it
// before the page loads; each line is the message and, for a failed request,
// the address it was for.
export function consoleErrors(page: Page): string[] {
  const found: string[] = [];
  page.on('console', (m) => {
    if (m.type() === 'error') found.push(`${m.text()} ${m.location().url}`.trim());
  });
  page.on('pageerror', (err) => {
    found.push(`pageerror: ${err.message}`);
  });
  return found;
}

// expectStateReadable checks a phone status label (the connection by default).
// The label fits its box, and hit testing across it detects overlapping controls.
export async function expectStateReadable(page: Page, word: string, state = statusLine(page).locator('.conn')): Promise<void> {
  await expect(state).toHaveText(word);
  await expect(state).toBeVisible();
  const found = await state.evaluate((el) => {
    const box = el.getBoundingClientRect();
    const buttons = [...document.querySelectorAll('header.topbar button')].map((b) => {
      const r = b.getBoundingClientRect();
      return { name: b.getAttribute('aria-label') ?? b.textContent, hit: r.left < box.right && r.right > box.left && r.top < box.bottom && r.bottom > box.top };
    });
    const topAt = (x: number) => {
      const top = document.elementFromPoint(x, box.top + box.height / 2);
      return top !== null && el.contains(top);
    };
    return { scroll: el.scrollWidth, client: el.clientWidth, width: box.width, buttons, covered: [box.left + 2, box.left + box.width / 2, box.right - 2].map((x) => !topAt(x)) };
  });
  expect(found.width, `${word} has a box`).toBeGreaterThan(0);
  expect(found.scroll, `${word} is cut`).toBeLessThanOrEqual(found.client);
  expect(found.buttons.filter((b) => b.hit), `${word} meets a button`).toEqual([]);
  expect(found.covered, `${word} is covered`).toEqual([false, false, false]);
}

// What the voice strip's status phrase says (issue #2198, UI-talk-3), for
// `.voice-tx`: "Sending" only while audio leaves the page, and one of the
// "not sending" phrases otherwise (push to talk, open mic or muted).
export const sendingText = /^(Sending|Open mic: sending)$/;
export const notSendingText = /^(Push to talk|Open mic|Muted): not sending$/;

// rosterChip is the person's chip in the In voice list when it says they
// send audio: one badge, "speaking" when the level says so, else "sending"
// (issue #2198, UI-talk-4). It is the chip whose name is exactly theirs, so
// another name that ends in theirs is not matched; assert it with
// toHaveCount(1), or toHaveCount(0) for no badge. The list may be the channel
// list's rows of who is in voice (inVoiceList, issue #3365): there it is the
// row whose name is theirs, then that state.
export const rosterChip = (list: Locator, name: string): Locator => {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const exact = new RegExp(`^${escaped}(\\s|$)`);
  const chip = list
    .getByRole('listitem')
    .filter({ has: list.page().locator('.who', { hasText: exact }) })
    .filter({ has: list.page().locator('.said', { hasText: /\b(sending|speaking)\b/ }) });
  const row = list.getByRole('button', { name: new RegExp(`^${escaped}(, [^,]+)*, (sending|speaking)(,|$)`) });
  return chip.or(row);
};

// inVoiceList is who is in voice as the page shows it (issue #3365): at
// 700 px and wider the channel list's rows under the voice channel, the
// voice section having no roster there; on a phone the Voice view's roster.
// Name the channel where another one may list people too.
export const inVoiceList = (where: Page | Locator, channel?: string): Locator => {
  const page = 'goto' in where ? where : where.page();
  return page.getByRole('navigation', { name: 'Channels' }).getByRole('list', { name: channel === undefined ? /^In voice in #/ : `In voice in #${channel}`, exact: true })
    .or(page.getByRole('region', { name: 'Voice', exact: true }).getByRole('list', { name: / in voice$/ }))
    .filter({ visible: true });
};

// Match the person's name in either a channel row or a phone roster chip.
export const voiceRosterItem = (list: Locator, name: string): Locator =>
  list.getByRole('listitem').filter({ has: list.page().getByText(name, { exact: true }) });

// occupantRow is someone's row in the channel list's In voice list, by the
// start of its name: the name, then what is said of them (", speaking").
export const occupantRow = (list: Locator, name: string): Locator =>
  list.getByRole('button', { name: new RegExp(`^${name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(,|$)`) });
