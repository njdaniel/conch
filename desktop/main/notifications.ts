// Desktop notifications (#1590, D5-04; #1957, W5; linux-desktop.md §4 and
// windows-desktop.md §9.2). Main owns
// each native notification and the activation and document it belongs to. A
// click may reach only that same committed document; sign-out, profile switch,
// quit and lock close the notifications that could expose its message text.
// Access, mute and privacy preferences are applied by the shared renderer
// before notify; main preserves that text and adds the shared lock redaction.
// On Windows, main.ts sets the app's AppUserModelID before any notification.
// Windows controls delivery and lock-screen visibility (including Focus
// Assist); the app can redact its text, but cannot override those OS settings.
import { NOTIFICATION_EVENTS, type NotificationEvent } from '../shared/bridge-names.ts';
import type { NotifyRequest } from '../../web/src/platform/desktop/bridge.ts';
import type { DocumentGate } from './document.ts';

// The fixed native fields; a tag and channel stay in main's ownership record.
export interface NotificationOptions {
  readonly title: string;
  readonly body: string;
  readonly icon: string;
}

// The part of Electron's Notification the registry uses.
export interface NotificationLike {
  on(event: 'click' | 'close', listener: () => void): unknown;
  show(): void;
  close(): void;
}

// A constructible Notification with Electron's support check.
export interface NotificationConstructor {
  new (options: NotificationOptions): NotificationLike;
  isSupported(): boolean;
}

interface WindowLike {
  readonly webContents: {
    send(channel: string, event: NotificationEvent): void;
  };
  isDestroyed(): boolean;
  isMinimized(): boolean;
  restore(): void;
  show(): void;
  focus(): void;
}

interface CurrentActivation {
  readonly activation: object;
  readonly gate: Pick<DocumentGate, 'shows' | 'onEnd'>;
}

// The native API and current window/activation, supplied by the app or fakes.
export interface NotificationsDeps {
  readonly Notification: NotificationConstructor;
  readonly icon: string;
  readonly window: () => WindowLike | null;
  readonly current: () => CurrentActivation | null;
}

// The most notifications main keeps open at once; past it the oldest closes.
const MAX_ENTRIES = 50;

// The fixed words of a locked notification: no channel, no message text.
const LOCKED_TITLE = 'Conch';
const LOCKED_BODY = 'New message';

// Electron 44 hands title and body to libnotify unescaped, and a freedesktop
// server that advertises body-markup, body-hyperlinks or body-images renders
// <b>, <a href> and <img src> in the body (the daemon then opens a link itself,
// past main's link checks). Main cannot read the server's capabilities, so it
// neutralises unconditionally. Entities (&lt; &amp;) would show literally on a
// server without body-markup, so the three markup characters become visible
// look-alikes that no server parses: single angle quotation marks and the
// fullwidth ampersand. Written as escapes so no source character is invisible.
function plain(text: string): string {
  return text.replaceAll('<', '\u2039').replaceAll('>', '\u203A').replaceAll('&', '\uFF06');
}

interface Entry {
  readonly activation: object;
  readonly document: number;
  readonly tag: string;
  readonly channel: string;
}

// Owns the native notifications of every live activation, with no content logging.
export class Notifications {
  readonly #deps: NotificationsDeps;
  readonly #entries = new Map<NotificationLike, Entry>();
  readonly #watched = new WeakSet<object>();
  #locked = false;
  #tearingDown = false;

  constructor(deps: NotificationsDeps) {
    this.#deps = deps;
  }

  // Whether the OS supports Electron notifications.
  supported(): boolean {
    return this.#deps.Notification.isSupported();
  }

  // Lock also closes existing notifications: their bodies cannot be redacted in place.
  setLocked(locked: boolean): void {
    this.#locked = locked;
    if (locked) this.#closeWhere(() => true);
  }

  // Teardown begins: close everything (one activation is live at a time) and
  // refuse new notifications, because the old renderer can still ask for one
  // until its web contents are destroyed.
  beginTeardown(): void {
    this.#tearingDown = true;
    this.closeAll();
  }

  // The old renderer is gone: close what slipped in meanwhile and accept again.
  endTeardown(): void {
    this.closeAll();
    this.#tearingDown = false;
  }

  // Closes every notification; only one activation is ever live.
  closeAll(): void {
    this.#closeWhere(() => true);
  }

  // Shows one notification owned by this activation and document generation.
  show(activation: object | null, document: number, request: NotifyRequest): boolean {
    if (activation === null || this.#tearingDown || !this.supported()) return false;
    this.#watch(activation);
    const notification = new this.#deps.Notification({
      title: this.#locked ? LOCKED_TITLE : plain(request.title),
      body: this.#locked ? LOCKED_BODY : plain(request.body),
      icon: this.#deps.icon,
    });
    const entry: Entry = { activation, document, tag: request.tag, channel: request.channel };
    this.#entries.set(notification, entry);
    // A Map iterates in insertion order, so the first key is the oldest.
    while (this.#entries.size > MAX_ENTRIES) {
      const oldest = this.#entries.keys().next().value;
      if (oldest === undefined) break;
      this.#entries.delete(oldest);
      oldest.close();
    }
    notification.on('close', () => {
      if (this.#entries.get(notification) === entry) this.#entries.delete(notification);
    });
    notification.on('click', () => {
      this.#click(notification);
    });
    notification.show();
    return true;
  }

  // Closes one notification of the caller's activation and document.
  close(activation: object | null, document: number, tag: string): boolean {
    let found = false;
    this.#closeWhere((entry) => {
      const match = activation !== null && entry.activation === activation && entry.document === document && entry.tag === tag;
      found ||= match;
      return match;
    });
    return found;
  }

  // Closes everything an activation owns on sign-out, switch or quit.
  closeActivation(activation: object | null): void {
    if (activation !== null) this.#closeWhere((entry) => entry.activation === activation);
  }

  // When the activation's document ends, its notifications from older
  // documents can no longer be closed by the page that showed them (a close
  // must name the current document), so main closes them. The gate is
  // subscribed once, the first time the activation shows something.
  #watch(activation: object): void {
    const current = this.#deps.current();
    if (current === null || current.activation !== activation || this.#watched.has(current.gate)) return;
    this.#watched.add(current.gate);
    current.gate.onEnd((generation) => {
      this.#closeWhere((entry) => entry.activation === activation && entry.document < generation);
    });
  }

  #closeWhere(matches: (entry: Entry) => boolean): void {
    for (const [notification, entry] of [...this.#entries]) {
      if (!matches(entry)) continue;
      this.#entries.delete(notification);
      notification.close();
    }
  }

  #click(notification: NotificationLike): void {
    const entry = this.#entries.get(notification);
    if (entry === undefined) return;
    this.#entries.delete(notification);
    try {
      // Check ownership before any window action: a late click from a removed
      // or switched-away profile must not even focus the current profile.
      const current = this.#deps.current();
      if (current === null || current.activation !== entry.activation || !current.gate.shows(entry.document)) return;
      const window = this.#deps.window();
      if (window === null || window.isDestroyed()) return;
      if (window.isMinimized()) window.restore();
      window.show();
      window.focus();
      // Focusing can run app callbacks; retain the delivery-time ownership
      // check as well, in case the active document changed while showing it.
      const ready = this.#deps.current();
      if (ready === null || ready.activation !== entry.activation || !ready.gate.shows(entry.document)) return;
      window.webContents.send(NOTIFICATION_EVENTS, { type: 'click', tag: entry.tag });
    } finally {
      notification.close();
    }
  }
}

// What a server notice may say, as main's poll of a server not in force
// reduced it (badges.ts): never message text, a channel name or an approval.
export interface ServerNoticeCounts {
  readonly unread: boolean;
  readonly decisions: number;
}

// The words of a server notice (issue #3037): "New messages", "N decisions
// waiting", or both. The rail says the same (web/src/platform/desktop/ui/text.ts).
export function serverNoticeBody(edge: ServerNoticeCounts): string {
  const parts: string[] = [];
  if (edge.unread) parts.push('New messages');
  if (edge.decisions === 1) parts.push('1 decision waiting');
  else if (edge.decisions > 1) parts.push(`${String(edge.decisions)} decisions waiting`);
  return parts.join(' · ');
}

// The least time between two notices about one profile: one poll cadence
// while a window is visible (badges.ts VISIBLE_EVERY_MS).
export const SERVER_NOTICE_GAP_MS = 60_000;

export interface ServerNoticesDeps {
  readonly Notification: NotificationConstructor;
  readonly icon: string;
  // Both settings: "Check my other servers for new messages" (#2727) and
  // "Notify me about my other servers" (#3037).
  readonly enabled: () => boolean;
  // Whether notices are held back now: the screen is locked, the machine
  // asleep, or the system's do-not-disturb is known to be on. A notice that
  // comes then is dropped, not kept for later; the rail still shows it.
  readonly quiet: () => boolean;
  // The saved profile's name, or null when it is no longer saved.
  readonly label: (id: string) => string | null;
  // The profile's counts now (the poller's view), for a notice held back by
  // the rate: only what is still true is said. Null: nothing known now.
  readonly current: (id: string) => ServerNoticeCounts | null;
  // A click: show the window and switch to the profile.
  readonly open: (id: string) => void;
  readonly now: () => number;
  // A timer; the returned function cancels it.
  readonly after: (fn: () => void, ms: number) => () => void;
  readonly gapMs?: number;
  // Whether a notice starts redacted (the lifecycle rules' state at
  // construction; setRedacted follows it after).
  readonly redacted?: boolean;
}

// Who reports a locked screen to the notices: the shared lifecycle rules
// (logind and the idle poll on Linux, powerMonitor and its resume read on
// Windows) or powerMonitor's own lock-screen event (macOS has no rules
// source).
export type ServerNoticeLockSource = 'rules' | 'powerMonitor';

interface Held {
  unread: boolean;
  decisions: number;
  readonly cancel: () => void;
}

// ServerNotices shows the OS notification for activity on a server not in
// force (issue #3037). Input: the edges main's badge poll finds (badges.ts
// badgeEdge), per profile id. Output: at most one open notification per
// profile, titled with the profile's saved name and saying only "New
// messages" and/or "N decisions waiting"; a click switches to that profile.
// Rate: at most one per profile per SERVER_NOTICE_GAP_MS. An edge inside the
// gap is held and merged with any other, and shown once the gap is over if it
// is still true; a new notice replaces the profile's open one. Nothing here
// reaches a renderer: the profile id stays in main, and no text but the
// fixed words and the profile's own name is shown. It never logs.
export class ServerNotices {
  readonly #deps: ServerNoticesDeps;
  readonly #open = new Map<string, NotificationLike>();
  readonly #last = new Map<string, number>();
  readonly #held = new Map<string, Held>();
  readonly #locks = new Map<ServerNoticeLockSource, boolean>();
  #redacted: boolean;

  constructor(deps: ServerNoticesDeps) {
    this.#deps = deps;
    this.#redacted = deps.redacted ?? false;
  }

  // The screen locked or unlocked, as one source says. Locked by any source
  // closes every notice and holds back new ones until every source says
  // unlocked.
  setScreenLocked(source: ServerNoticeLockSource, locked: boolean): void {
    this.#locks.set(source, locked);
    if (locked) this.closeAll();
  }

  // The lifecycle rules' redaction: on while locked or while the lock cannot
  // be observed. Turning on closes every notice (their titles name a
  // server); while on, a notice is titled with the fixed "Conch" in place of
  // the server's name, and still says the fixed words and switches on a click.
  setRedacted(redacted: boolean): void {
    if (redacted && !this.#redacted) this.closeAll();
    this.#redacted = redacted;
  }

  // A poll of a server not in force found something new.
  arrived(id: string, edge: ServerNoticeCounts): void {
    if (!edge.unread && edge.decisions <= 0) return;
    if (this.#blocked()) return;
    const held = this.#held.get(id);
    if (held !== undefined) {
      // Coalesced with the one already waiting for the gap to end.
      held.unread ||= edge.unread;
      held.decisions = Math.max(held.decisions, edge.decisions);
      return;
    }
    const gap = this.#deps.gapMs ?? SERVER_NOTICE_GAP_MS;
    const last = this.#last.get(id);
    const wait = last === undefined ? 0 : last + gap - this.#deps.now();
    if (wait <= 0) {
      this.#show(id, edge);
      return;
    }
    const entry: Held = {
      unread: edge.unread,
      decisions: edge.decisions,
      cancel: this.#deps.after(() => {
        if (this.#held.get(id) !== entry) return;
        this.#held.delete(id);
        this.#flush(id, entry);
      }, wait),
    };
    this.#held.set(id, entry);
  }

  // The profile is no longer one to notify about: it became the one in
  // force, its sign-in ended, it was removed or is no longer polled. Its
  // notice closes and a held one is dropped.
  forget(id: string): void {
    const held = this.#held.get(id);
    if (held !== undefined) {
      this.#held.delete(id);
      held.cancel();
    }
    const open = this.#open.get(id);
    if (open !== undefined) {
      this.#open.delete(id);
      open.close();
    }
  }

  // A setting may have changed: off closes every notice.
  settingsChanged(): void {
    if (!this.#deps.enabled()) this.closeAll();
  }

  // Lock, quit or the setting off: every notice closes and nothing is held.
  closeAll(): void {
    for (const id of new Set([...this.#open.keys(), ...this.#held.keys()])) this.forget(id);
  }

  // How many notices are open (tests).
  get openCount(): number {
    return this.#open.size;
  }

  #blocked(): boolean {
    return !this.#deps.enabled() || this.#deps.quiet() || [...this.#locks.values()].some(Boolean);
  }

  #flush(id: string, held: Held): void {
    if (this.#blocked()) return;
    // Only what is still true: a server read meanwhile says nothing.
    const now = this.#deps.current(id);
    if (now === null) return;
    const edge = { unread: held.unread && now.unread, decisions: held.decisions > 0 && now.decisions > 0 ? now.decisions : 0 };
    if (!edge.unread && edge.decisions <= 0) return;
    this.#show(id, edge);
  }

  #show(id: string, edge: ServerNoticeCounts): void {
    const label = this.#deps.label(id);
    if (label === null || !this.#deps.Notification.isSupported()) return;
    // A new notice replaces the profile's open one.
    const previous = this.#open.get(id);
    if (previous !== undefined) {
      this.#open.delete(id);
      previous.close();
    }
    const notification = new this.#deps.Notification({ title: this.#redacted ? LOCKED_TITLE : plain(label), body: serverNoticeBody(edge), icon: this.#deps.icon });
    this.#open.set(id, notification);
    this.#last.set(id, this.#deps.now());
    notification.on('close', () => {
      if (this.#open.get(id) === notification) this.#open.delete(id);
    });
    notification.on('click', () => {
      // A notice already replaced or closed by main routes nowhere.
      if (this.#open.get(id) !== notification) return;
      this.#open.delete(id);
      notification.close();
      this.#deps.open(id);
    });
    notification.show();
  }
}

// The lifecycle rules' hooks for both kinds of notification (issue #3037):
// the message notifications' redaction as before, and for the notices about
// other servers the same redaction plus the lock itself, so that a lock from
// any rules source (logind, the idle poll, Windows' resume read) closes them.
export function lifecycleNoticeHooks(messages: { setLocked(locked: boolean): void }, server: () => ServerNotices | null): {
  readonly notifications: { setLocked(locked: boolean): void };
  readonly lockChanged: (locked: boolean) => void;
} {
  return {
    notifications: {
      setLocked: (locked) => {
        messages.setLocked(locked);
        server()?.setRedacted(locked);
      },
    },
    lockChanged: (locked) => {
      server()?.setScreenLocked('rules', locked);
    },
  };
}

// The part of the profiles service a notice's click uses.
export interface ServerNoticeProfiles {
  badgeTargets(): readonly string[];
  switchTo(id: string, options?: { readonly leaveCall: true }): Promise<unknown>;
}

// Whether the person chose to leave the live call for the server clicked
// (issue #2726): asked by main, in its own dialog, since a click has no page
// to ask in. Only ever false when they stayed.
export type ConfirmLeaveCall = (id: string, where: string, sharing: boolean) => Promise<boolean>;

// serverNoticeOpener is what a click on a notice does (issue #3037). Only a
// profile the poll may still ask about is acted on: one in force, being
// removed, signed out or ended is not a target, and its click does nothing at
// all, not even raise the window. Otherwise the window is shown and the
// profiles service's own switch runs, with no options: a switch away from an
// operator's window-only sign-in is refused there, never ended by a click.
// A switch refused because a call is live (issue #2726) is never silent: the
// person is asked (confirmLeave) and the switch runs again with leaveCall
// only if they chose to leave. A refusal that would also end an operator's
// sign-in is not offered here: a click never ends one.
export function serverNoticeOpener(deps: { readonly profiles: ServerNoticeProfiles; readonly showWindow: () => void; readonly log: (line: string) => void; readonly confirmLeave?: ConfirmLeaveCall }): (id: string) => void {
  return (id) => {
    if (!deps.profiles.badgeTargets().includes(id)) return;
    deps.showWindow();
    void (async () => {
      const answer = await deps.profiles.switchTo(id);
      if (typeof answer !== 'object' || answer === null || !('refusal' in answer) || answer.refusal !== 'in-call') return;
      if (deps.confirmLeave === undefined || !('where' in answer) || typeof answer.where !== 'string' || 'endsOperatorSignIn' in answer) return;
      if (await deps.confirmLeave(id, answer.where, 'sharing' in answer)) await deps.profiles.switchTo(id, { leaveCall: true });
    })().catch(() => {
      deps.log('notifications: the switch to another server failed');
    });
  };
}

// What main does with the badge poll and the notices when a profile becomes
// the one in force (its badge and notice go: its own client takes over) and
// at quit (every poll stops and every notice closes). Both are read late:
// the profiles service exists before either is made.
export function serverNoticeHooks(
  server: () => ServerNotices | null,
  poller: () => { activated(id: string | null): void; stop(): void } | null,
): { readonly activated: (id: string | null) => void; readonly quit: () => void } {
  return {
    activated: (id) => {
      poller()?.activated(id);
      if (id !== null) server()?.forget(id);
    },
    quit: () => {
      poller()?.stop();
      server()?.closeAll();
    },
  };
}
