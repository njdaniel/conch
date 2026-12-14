// The "update available" notice (issue #2905; docs/design/desktop-updates.md
// §8.1, phase 0 of #2895). It fits the manual-update policy (#1595 Q-D6-8):
// it downloads and installs nothing, and its only action is opening a GitHub
// release page in the browser.
//
// Input: GitHub's list of releases at a compiled-in address, this app's
// version, the active server's version as /healthz named it, whether a call or
// a screen share is on, the settings switch, a timer and the person's clicks.
// Output: an UpgradeView for the page, sent when it changes, and the one
// address main opens on a click. Owns: the fetch, the last list it read, the
// tag the person dismissed, and the schedule (30 s after start, then every
// 6 h with up to 30 min of jitter).
//
// What it keeps:
//   - its own fetch, never the API client (which attaches the bearer): no
//     credential, no identifier, a redirect refused, at most MAX_BYTES read
//     and TIMEOUT_MS in all. Any failure, a rate-limit 403 included, is
//     "unknown", never "up to date";
//   - of each release only tag_name, draft and prerelease are read; name,
//     html_url, body and the assets never are. A tag that is not a release
//     tag is ignored, and drafts are skipped;
//   - nothing older than or equal to this app is offered (no downgrade). The
//     newest newer release is always the one shown; the server only adds which
//     release matches it, and only when that tag is in the fetched list;
//   - every address is RELEASES_PAGE, or RELEASES_PAGE/tag/ plus a tag that
//     passed releaseTag. The page asks with verbs and never names one;
//   - the notice is held back (show false) while a call or a share is on;
//   - a test build (0.0.0, 0.0.0-dev+…) never checks, and nor does an app
//     with the setting off.
//
// The trust is GitHub's and the account's, with a wider reach than a person
// visiting the page: a release published from a compromised account would be
// advertised here. What limits it is that the notice only opens the page; a
// person still downloads and installs by hand (§8.1 (d)).
import type { MainLog } from './diagnostics.ts';
import type { DocumentGate } from './document.ts';
import type { UpgradeView } from '../../web/src/platform/desktop/bridge.ts';
import { UPGRADE_EVENTS } from '../shared/bridge-names.ts';

// The one address asked, and the one page prefix opened. Both name
// njdaniel/conch: moving the repository needs a release that names the new
// path first (desktop-updates.md §8.1, the namespace precondition, Q14).
export const RELEASES_API = 'https://api.github.com/repos/njdaniel/conch/releases?per_page=20';
export const RELEASES_PAGE = 'https://github.com/njdaniel/conch/releases';

export const MAX_BYTES = 256 * 1024;
export const TIMEOUT_MS = 15_000;
export const FIRST_CHECK_MS = 30_000;
export const INTERVAL_MS = 6 * 60 * 60 * 1000;
export const JITTER_MS = 30 * 60 * 1000;
// More entries than per_page asks for is not GitHub's answer.
const MAX_RELEASES = 100;

// A release tag: v, three numbers without leading zeros, and an optional
// dotted pre-release (web/src/platform/desktop/ui/text.ts, releaseTag;
// internal/server/download.go). No build metadata, no path characters.
const TAG = /^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$/u;

// releaseTag is the value when it is a release tag, else null. v0.0.0… is a
// development build and -dirty a local one: neither is ever released.
export function releaseTag(value: unknown): string | null {
  if (typeof value !== 'string' || value.length > 64 || !TAG.test(value)) return null;
  if (value.startsWith('v0.0.0') || value.endsWith('-dirty')) return null;
  return value;
}

// tagPage is the release page of a tag that passes releaseTag, else the list.
export function tagPage(tag: string | null): string {
  const checked = releaseTag(tag);
  return checked === null ? RELEASES_PAGE : `${RELEASES_PAGE}/tag/${checked}`;
}

// Numbers without leading zeros compare by length, then as text, so that no
// tag's number has to fit in a double.
function compareNumbers(a: string, b: string): number {
  if (a.length !== b.length) return a.length - b.length;
  return a < b ? -1 : a > b ? 1 : 0;
}

const NUMERIC = /^[0-9]+$/u;

// compareTags orders two release tags as semantic versions: a pre-release is
// below its release, and pre-release fields compare numerically when both are
// numbers, a number below a word, and a shorter list below a longer one.
export function compareTags(a: string, b: string): number {
  const [coreA, preA] = split(a);
  const [coreB, preB] = split(b);
  for (let i = 0; i < 3; i++) {
    const c = compareNumbers(coreA[i] ?? '0', coreB[i] ?? '0');
    if (c !== 0) return c;
  }
  if (preA === null || preB === null) return preA === preB ? 0 : preA === null ? 1 : -1;
  for (let i = 0; i < Math.max(preA.length, preB.length); i++) {
    const x = preA[i];
    const y = preB[i];
    if (x === undefined) return -1;
    if (y === undefined) return 1;
    const xn = NUMERIC.test(x);
    const yn = NUMERIC.test(y);
    const c = xn && yn ? compareNumbers(x, y) : xn ? -1 : yn ? 1 : x < y ? -1 : x > y ? 1 : 0;
    if (c !== 0) return c;
  }
  return 0;
}

function split(tag: string): readonly [readonly string[], readonly string[] | null] {
  const body = tag.slice(1);
  const dash = body.indexOf('-');
  return dash === -1 ? [body.split('.'), null] : [body.slice(0, dash).split('.'), body.slice(dash + 1).split('.')];
}

export interface Release {
  readonly tag: string;
  readonly prerelease: boolean;
}

// parseReleases reads GitHub's answer: an array of releases, of which only
// tag_name, draft and prerelease are looked at. An entry with a tag that is not
// a release tag, a draft, or a field of the wrong type is skipped. Anything
// that is not an array is null (unknown).
export function parseReleases(text: string): readonly Release[] | null {
  let doc: unknown;
  try {
    doc = JSON.parse(text);
  } catch {
    return null;
  }
  if (!Array.isArray(doc) || doc.length > MAX_RELEASES) return null;
  const list: Release[] = [];
  for (const entry of doc as unknown[]) {
    if (typeof entry !== 'object' || entry === null || Array.isArray(entry)) continue;
    const record = entry as Record<string, unknown>;
    const tag = releaseTag(record['tag_name']);
    const prerelease = record['prerelease'];
    if (tag === null || record['draft'] !== false || typeof prerelease !== 'boolean') continue;
    list.push({ tag, prerelease });
  }
  return list;
}

export type Fetch = (url: string, init: RequestInit) => Promise<Response>;
// Calls fn once after ms, until the returned function is called.
export type After = (fn: () => void, ms: number) => () => void;

// fetchReleases asks GitHub once. Null is every failure: no answer, a status
// other than 200 (a redirect, a rate-limit 403), a body over MAX_BYTES, no
// whole answer within TIMEOUT_MS, text that is not UTF-8 JSON of releases.
export async function fetchReleases(fetch: Fetch, after: After): Promise<readonly Release[] | null> {
  const controller = new AbortController();
  let cancel = (): void => undefined;
  const timeout = new Promise<null>((resolve) => {
    cancel = after(() => {
      controller.abort();
      resolve(null);
    }, TIMEOUT_MS);
  });
  try {
    return await Promise.race([read(fetch, controller.signal), timeout]);
  } catch {
    return null;
  } finally {
    cancel();
  }
}

async function read(fetch: Fetch, signal: AbortSignal): Promise<readonly Release[] | null> {
  const response = await fetch(RELEASES_API, {
    method: 'GET',
    // No cookie, no credential, no header that names the person, the server
    // or the profile: only what GitHub's API asks of every client.
    credentials: 'omit',
    // A redirect is answered, never followed, and is a failure below.
    redirect: 'manual',
    headers: { accept: 'application/vnd.github+json', 'user-agent': 'conch-desktop' },
    signal,
  });
  const declared = Number(response.headers.get('content-length') ?? '0');
  if (response.type === 'opaqueredirect' || response.redirected || response.status !== 200 || !(declared <= MAX_BYTES) || response.body === null) {
    await response.body?.cancel().catch(() => undefined);
    return null;
  }
  const reader: ReadableStreamDefaultReader<Uint8Array> = (response.body as ReadableStream<Uint8Array>).getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > MAX_BYTES) {
      await reader.cancel().catch(() => undefined);
      return null;
    }
    chunks.push(value);
  }
  return parseReleases(new TextDecoder('utf-8', { fatal: true }).decode(Buffer.concat(chunks)));
}

// The releases offered to this app: the newest newer one, and the one matching
// the server when that tag is in the list and newer. A pre-release is offered
// as the newest to a pre-release app only. The server's match is returned on
// its own, whatever it is (it is the one this app needs to sign in there), and
// never becomes the newest: a stable app with only a pre-release match has no
// newest. Null when neither exists.
export function select(releases: readonly Release[], running: string, server: string | null): { readonly newest: string | null; readonly server: string | null } | null {
  const serverTag = releaseTag(server);
  const newer = releases.filter((r) => compareTags(r.tag, running) > 0);
  const match = serverTag === null ? null : (newer.find((r) => r.tag === serverTag)?.tag ?? null);
  const preApp = running.includes('-');
  let newest: string | null = null;
  for (const r of newer.filter((n) => !n.prerelease || preApp)) if (newest === null || compareTags(r.tag, newest) > 0) newest = r.tag;
  return newest === null && match === null ? null : { newest, server: match };
}

export interface UpdateNoticeDeps {
  readonly fetch: Fetch;
  // app.getVersion(): 0.1.0-alpha.31, or 0.0.0-dev+abc1234 for a test build.
  readonly running: string;
  // The settings switch, "Check for updates".
  readonly enabled: () => boolean;
  // The active server's version as /healthz named it, or null.
  readonly server: () => string | null;
  // A call or a screen share is on.
  readonly busy: () => boolean;
  readonly after: After;
  // In [0, 1): the jitter.
  readonly random: () => number;
  // Opens an https address in the OS browser.
  readonly open: (url: string) => Promise<void>;
  readonly log: MainLog;
}

export class UpdateNotice {
  readonly #deps: UpdateNoticeDeps;
  // This app as a release tag, or null for a test build (never checks).
  readonly #running: string | null;
  #releases: readonly Release[] | null = null;
  // The last check failed: a list with nothing newer then reads as unknown.
  #failed = false;
  #dismissed: string | null = null;
  #checking: Promise<void> | null = null;
  #stopTimer: (() => void) | null = null;
  #sent = '';
  readonly #listeners = new Set<(view: UpgradeView) => void>();

  constructor(deps: UpdateNoticeDeps) {
    this.#deps = deps;
    this.#running = releaseTag(`v${deps.running}`);
  }

  // start schedules the first check, FIRST_CHECK_MS from now.
  start(): void {
    if (this.#on()) this.#schedule(FIRST_CHECK_MS);
  }

  stop(): void {
    this.#stopTimer?.();
    this.#stopTimer = null;
  }

  // settingsChanged follows the switch: off stops the schedule and forgets the
  // list; on schedules a check as at start.
  settingsChanged(): void {
    if (!this.#on()) {
      this.stop();
      this.#releases = null;
      this.#failed = false;
    } else if (this.#stopTimer === null) {
      this.#schedule(FIRST_CHECK_MS);
    }
    this.refresh();
  }

  // check asks GitHub now. Overlapping checks share one request.
  check(): Promise<void> {
    if (this.#checking !== null) return this.#checking;
    if (!this.#on()) return Promise.resolve();
    const p = (async () => {
      const list = await fetchReleases(this.#deps.fetch, this.#deps.after);
      // The switch may have been turned off while the request ran.
      if (!this.#on()) return;
      if (list === null) {
        this.#failed = true;
        this.#deps.log('update-notice: the release check failed; whether an update exists is unknown', { ring: true });
      } else {
        this.#releases = list;
        this.#failed = false;
      }
      this.refresh();
    })().finally(() => {
      this.#checking = null;
    });
    this.#checking = p;
    return p;
  }

  view(): UpgradeView {
    if (!this.#on()) return { status: 'off' };
    const running = this.#running;
    if (this.#releases === null || running === null) return { status: 'unknown' };
    const chosen = select(this.#releases, running, this.#deps.server());
    if (chosen === null) return { status: this.#failed ? 'unknown' : 'current' };
    const show = (chosen.newest ?? chosen.server) !== this.#dismissed && !this.#deps.busy();
    return { status: 'available', newest: chosen.newest, server: chosen.server, show };
  }

  // refresh tells the listeners when the view changed: after a check, a call
  // or share starting or ending, a dismissal or the switch.
  refresh(): void {
    const view = this.view();
    const text = JSON.stringify(view);
    if (text === this.#sent) return;
    this.#sent = text;
    for (const l of [...this.#listeners]) {
      try {
        l(view);
      } catch {
        // A listener's failure is its own.
      }
    }
  }

  subscribe(listener: (view: UpgradeView) => void): () => void {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  }

  // open is the person's click on the notice: the newest release's page.
  open(): Promise<void> {
    const view = this.view();
    return this.#deps.open(tagPage(view.status === 'available' ? view.newest : null));
  }

  // openServer is the click on "Get Conch <S> for this server": its page only
  // when that tag is in the fetched list and newer than this app, else the
  // releases list.
  openServer(): Promise<void> {
    const view = this.view();
    return this.#deps.open(tagPage(view.status === 'available' ? view.server : null));
  }

  // dismiss hides the notice until a newer release than the one shown appears.
  dismiss(): void {
    const view = this.view();
    if (view.status === 'available') this.#dismissed = view.newest ?? view.server;
    this.refresh();
  }

  #on(): boolean {
    return this.#running !== null && this.#deps.enabled();
  }

  #schedule(ms: number): void {
    this.stop();
    this.#stopTimer = this.#deps.after(() => {
      this.#stopTimer = null;
      void this.check().finally(() => {
        if (this.#on() && this.#stopTimer === null) this.#schedule(INTERVAL_MS + Math.floor(this.#deps.random() * JITTER_MS));
      });
    }, ms);
  }
}

export interface UpgradeTarget {
  // The owned web contents' send, or null when there is no live window.
  readonly contents: () => { send(channel: string, view: UpgradeView): void } | null;
  readonly gate: () => DocumentGate;
}

// deliverUpgrade sends the view to the owned page, only while its current
// document has committed (as the installed state is).
export function deliverUpgrade(target: UpgradeTarget, view: UpgradeView): void {
  const contents = target.contents();
  const gate = target.gate();
  if (contents === null || !gate.shows(gate.generation)) return;
  contents.send(UPGRADE_EVENTS, view);
}
