// Input: the installed APK tag, saved preferences, lifecycle and media state,
// a clock, and a bounded GitHub fetch. Output: a notice view and a checked
// browser URL. Owns release parsing and ordering, check timing and dismissal
// (#2955), following desktop/main/update-notice.ts.
import type { Clock } from './clock';
import type { AppState, LifecycleReason } from './lifecycle';

const RELEASES_PAGE = 'https://github.com/njdaniel/conch/releases';
export const MAX_BYTES = 256 * 1024;
export const TIMEOUT_MS = 15_000;
export const FIRST_CHECK_MS = 30_000;
export const INTERVAL_MS = 6 * 60 * 60 * 1000;
// A guard beyond the 20 entries requested from GitHub.
const MAX_RELEASES = 100;

// A release tag has no build metadata, leading zeros in the core, or path characters.
const TAG = /^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$/u;
const NUMERIC = /^[0-9]+$/u;

export function releaseTag(value: unknown): string | null {
  if (typeof value !== 'string' || value.length > 64 || !TAG.test(value)) return null;
  if (value.startsWith('v0.0.0') || value.endsWith('-dirty')) return null;
  return value;
}

export function tagPage(tag: string): string | null {
  const checked = releaseTag(tag);
  return checked === null ? null : `${RELEASES_PAGE}/tag/${checked}`;
}

// Compare by length and then as text, so the numbers need not fit in a double.
function compareNumbers(a: string, b: string): number {
  if (a.length !== b.length) return a.length - b.length;
  return a < b ? -1 : a > b ? 1 : 0;
}

// A pre-release sorts below its release. Its fields sort numerically when both
// are numbers, a number below a word, and an exhausted list below a longer one.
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

interface Release {
  readonly tag: string;
  readonly prerelease: boolean;
}

// Read only tag_name, draft and prerelease. Skip drafts and malformed entries.
// A malformed list means unknown.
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

// Android previews include GitHub pre-releases. Select the newest strictly
// newer tag, regardless of GitHub's ordering or publication date.
export function select(releases: readonly Release[], running: string): string | null {
  let newest = running;
  for (const release of releases) {
    if (compareTags(release.tag, newest) > 0) newest = release.tag;
  }
  return newest === running ? null : newest;
}

// The transport asks https://api.github.com/repos/njdaniel/conch/releases?per_page=20
// without credentials or redirects. Only an HTTP 200 whose UTF-8 body fits
// maxBytes yields text.
export type Fetch = (signal: AbortSignal, maxBytes: number, timeoutMs: number) => Promise<{ text: string; bytes: number } | null>;

export async function fetchReleases(fetch: Fetch, clock: Clock, controller = new AbortController()): Promise<readonly Release[] | null> {
  const { signal } = controller;
  if (signal.aborted) return null;
  const timeout = clock.setTimeout(() => controller.abort(), TIMEOUT_MS);
  let abort = (): void => undefined;
  const cancelled = new Promise<null>((resolve) => {
    abort = () => resolve(null);
    signal.addEventListener('abort', abort);
  });
  try {
    const answer = await Promise.race([fetch(signal, MAX_BYTES, TIMEOUT_MS), cancelled]);
    if (answer === null || !Number.isSafeInteger(answer.bytes) || answer.bytes < answer.text.length || answer.bytes > MAX_BYTES) return null;
    return parseReleases(answer.text);
  } catch {
    return null;
  } finally {
    signal.removeEventListener('abort', abort);
    clock.clearTimeout(timeout);
  }
}

export interface UpdatePreferences {
  readonly enabled: boolean;
  readonly dismissed: string | null;
}

export interface UpdateView {
  readonly enabled: boolean;
  readonly supported: boolean;
  readonly status: 'off' | 'unknown' | 'current' | 'available';
  readonly tag: string | null;
}

// The OS can stop Android's activity without a matching AppState change.
// Screen shares run within voice rooms, and audio interruptions also hold
// the notice while the activity is still visible.
export function updateActivity(appState: AppState, reasons: readonly LifecycleReason[], inVoiceRoom: boolean): { foreground: boolean; busy: boolean } {
  return {
    foreground: appState === 'active' && !reasons.includes('stopped') && !reasons.includes('lock'),
    busy: inVoiceRoom || reasons.includes('interruption'),
  };
}

interface UpdateNoticeDeps {
  readonly running: string;
  readonly fetch: Fetch;
  readonly clock: Clock;
  readonly now: () => number;
  readonly open: (url: string) => Promise<void>;
  readonly save: (prefs: UpdatePreferences) => void;
  readonly log: (message: string) => void;
}

export class UpdateNotice {
  private readonly running: string | null;
  private prefs: UpdatePreferences;
  private foreground = false;
  private busy = false;
  private status: 'unknown' | 'current' | 'available' = 'unknown';
  private newest: string | null = null;
  private due: number | null = null;
  private stopTimer: (() => void) | null = null;
  private checking: AbortController | null = null;
  private view: UpdateView;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly deps: UpdateNoticeDeps, prefs: UpdatePreferences) {
    this.running = releaseTag(deps.running);
    this.prefs = { ...prefs, dismissed: releaseTag(prefs.dismissed) };
    this.view = this.readView();
  }

  get = (): UpdateView => this.view;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  // Backgrounding cancels the timer and aborts a check. Return to the existing
  // deadline on resume, or retry an interrupted check after the startup delay.
  activityChanged(foreground: boolean, busy: boolean): void {
    if (foreground === this.foreground && busy === this.busy) return;
    const wasForeground = this.foreground;
    this.foreground = foreground;
    this.busy = busy;
    if (wasForeground !== foreground) {
      if (foreground) this.schedule();
      else {
        if (this.checking !== null) this.due = this.deps.now() + FIRST_CHECK_MS;
        this.pause();
      }
    }
    this.refresh();
  }

  setEnabled(enabled: boolean): void {
    if (enabled === this.prefs.enabled || this.running === null) return;
    this.prefs = { ...this.prefs, enabled };
    if (enabled) this.schedule();
    else {
      this.pause();
      this.due = null;
      this.newest = null;
      this.status = 'unknown';
    }
    this.deps.save(this.prefs);
    this.refresh();
  }

  dismiss(tag: string): void {
    if (tag !== this.view.tag) return;
    this.prefs = { ...this.prefs, dismissed: tag };
    this.deps.save(this.prefs);
    this.refresh();
  }

  async open(tag: string): Promise<void> {
    if (tag !== this.view.tag) return;
    const url = tagPage(tag);
    if (url !== null) await this.deps.open(url);
  }

  private async check(): Promise<void> {
    const running = this.running;
    if (running === null || !this.prefs.enabled || !this.foreground || this.checking !== null) return;
    const controller = new AbortController();
    this.checking = controller;
    const releases = await fetchReleases(this.deps.fetch, this.deps.clock, controller);
    if (this.checking !== controller) return;
    this.checking = null;
    this.newest = releases === null ? null : select(releases, running);
    this.status = releases === null ? 'unknown' : this.newest === null ? 'current' : 'available';
    if (releases === null) this.deps.log('Update check failed. Whether an update exists is unknown.');
    this.refresh();
  }

  private readView(): UpdateView {
    const supported = this.running !== null;
    const enabled = this.prefs.enabled;
    const dismissed = this.prefs.dismissed;
    const show = supported && enabled && this.foreground && !this.busy && this.newest !== null && (dismissed === null || compareTags(this.newest, dismissed) > 0);
    return { supported, enabled, status: supported && enabled ? this.status : 'off', tag: show ? this.newest : null };
  }

  private refresh(): void {
    const next = this.readView();
    if (next.enabled === this.view.enabled && next.status === this.view.status && next.tag === this.view.tag) return;
    this.view = next;
    for (const listener of [...this.listeners]) listener();
  }

  private pause(): void {
    this.stopTimer?.();
    this.stopTimer = null;
    this.checking?.abort();
    this.checking = null;
  }

  private schedule(): void {
    if (this.running === null || !this.prefs.enabled || !this.foreground || this.stopTimer !== null) return;
    const now = this.deps.now();
    this.due ??= now + FIRST_CHECK_MS;
    const timer = this.deps.clock.setTimeout(() => {
      this.stopTimer = null;
      this.due = this.deps.now() + INTERVAL_MS;
      void this.check();
      this.schedule();
    }, Math.max(0, this.due - now));
    this.stopTimer = () => this.deps.clock.clearTimeout(timer);
  }
}
