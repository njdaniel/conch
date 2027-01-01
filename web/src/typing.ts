// "X is typing…" (issue #1829): the two halves with no page in them.
//
// TypingBoard holds who is writing in the open channel, from the events
// socket's conch.typing.v1 frames. An entry ends by itself at the expiry the
// server gave, or at once on a "stopped" frame or on the person's message.
//
// TypingSender says that this person is writing, and to whom: the audience the
// message would go to, never a wider one. It is told only of the person's own
// edits, so a draft put back in the box sends nothing. What it sends holds no
// text, and nothing comes back: an answer says nothing of who was told.
//
// The setting "Don't send typing indicators" is kept here too, per browser.
import { useSyncExternalStore } from 'react';
import { platform } from './platform';
import type { TypingV1 } from './schema/generated';
import type { Audience } from './schema/message';
import { audienceScope } from './state/attachments';
import type { Clock } from './state/feed';

export interface TypingClock extends Clock {
  readonly now: () => number;
}

// performance.now does not move with the machine's clock.
export const typingClock: TypingClock = {
  now: () => performance.now(),
  setTimeout: (run, ms) => window.setTimeout(run, ms),
  clearTimeout: (handle) => {
    window.clearTimeout(handle as number);
  },
};

// One empty list, so that a line with nobody on it is not drawn again.
const nobody: readonly number[] = [];
const placeOf = (channelId: number, thread: number | null) => `${String(channelId)}/${String(thread ?? 0)}`;

export class TypingBoard {
  // place → who is writing there, in the order they began, and until when.
  private readonly places = new Map<string, Map<number, number>>();
  private readonly lists = new Map<string, readonly number[]>();
  private readonly listeners = new Set<() => void>();
  private timer: unknown = null;

  constructor(private readonly clock: TypingClock) {}

  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  // typing is who is writing in the channel (thread null) or in one thread.
  // The same list is returned until it changes.
  typing(channelId: number, thread: number | null): readonly number[] {
    return this.lists.get(placeOf(channelId, thread)) ?? nobody;
  }

  receive(frame: TypingV1): void {
    const place = placeOf(frame.channel_id, frame.thread_root_id ?? null);
    if (frame.expires_in_ms <= 0) {
      this.end(place, frame.principal_id);
      return;
    }
    const people = this.places.get(place) ?? new Map<number, number>();
    this.places.set(place, people);
    const known = people.has(frame.principal_id);
    people.set(frame.principal_id, this.clock.now() + frame.expires_in_ms);
    if (!known) this.changed(place);
    this.schedule();
  }

  // said is a message come in: its author is no longer writing it.
  said(channelId: number, thread: number | null, author: number): void {
    this.end(placeOf(channelId, thread), author);
  }

  // clear forgets everyone: another channel, or a sign-out.
  clear(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
    if (this.places.size === 0) return;
    this.places.clear();
    this.lists.clear();
    this.tell();
  }

  private end(place: string, principal: number): void {
    if (this.places.get(place)?.delete(principal) !== true) return;
    this.changed(place);
    this.schedule();
  }

  private schedule(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
    let next = Infinity;
    for (const people of this.places.values()) for (const until of people.values()) next = Math.min(next, until);
    if (next === Infinity) return;
    this.timer = this.clock.setTimeout(() => {
      this.timer = null;
      const now = this.clock.now();
      for (const [place, people] of [...this.places]) {
        let gone = false;
        for (const [principal, until] of [...people]) if (until <= now) gone = people.delete(principal) || gone;
        if (gone) this.changed(place);
      }
      this.schedule();
    }, Math.max(0, next - this.clock.now()));
  }

  private changed(place: string): void {
    const people = this.places.get(place);
    if (people === undefined || people.size === 0) {
      this.places.delete(place);
      this.lists.delete(place);
    } else {
      this.lists.set(place, [...people.keys()]);
    }
    this.tell();
  }

  private tell(): void {
    for (const listener of [...this.listeners]) listener();
  }
}

// The most people named on the line.
export const typersNamed = 3;

// typingWords is the line in two parts: the names, which give way when there is
// no room, and the words after them, which do not. An agent has no mark here
// and no words of its own (issue #1829). Someone this page has no name for is
// "Someone", never a number.
export function typingWords(names: readonly (string | undefined)[]): { readonly who: string; readonly tail: string } | null {
  if (names.length === 0) return null;
  if (names.length > typersNamed) return { who: 'Several people', tail: ' are typing…' };
  const tail = names.length === 1 ? ' is typing…' : ' are typing…';
  const known = names.filter((name) => name !== undefined);
  const strangers = names.length - known.length;
  if (known.length === 0) return { who: strangers === 1 ? 'Someone' : `${String(strangers)} people`, tail };
  const all = strangers === 0 ? known : [...known, strangers === 1 ? 'someone' : `${String(strangers)} others`];
  const last = all[all.length - 1] ?? '';
  return { who: all.length === 1 ? last : `${all.slice(0, -1).join(', ')} and ${last}`, tail };
}

// What is being written: a message to an audience (none is the channel), or a
// reply, whose audience is its thread's and is never named beside it.
export type TypingDraft =
  | { readonly audience?: Audience; readonly threadRootId?: undefined }
  | { readonly audience?: undefined; readonly threadRootId: number };

// What became of a signal. unsupported is a server without the route.
export type TypingAnswer = 'ok' | 'failed' | 'unsupported';
export type SendTyping = (draft: TypingDraft, stopped: boolean) => Promise<TypingAnswer>;

// How often a person still writing is said to be. The server takes one signal
// every three seconds for a draft, and its expiry is eight.
export const typingResend = 4_000;
// After this long without a signal the others' line is empty: nothing to stop.
export const typingLapse = 8_000;
// After a signal that failed or was refused, none is tried for this long.
export const typingBackoff = 60_000;

interface Writing {
  readonly key: string;
  readonly draft: TypingDraft;
  // When it was last said; whether that has gone out; whether it is over.
  at: number;
  told: boolean;
  ended: boolean;
}

const keyOf = (draft: TypingDraft) => `${String(draft.threadRootId ?? 0)}/${audienceScope(draft.audience)}`;

// TypingSender is one open channel's. The requests go one after another, so a
// "stopped" is never overtaken by the "typing" before it.
export class TypingSender {
  private writing: Writing | null = null;
  private readonly waiting: (() => Promise<void>)[] = [];
  private asking = false;
  private quietUntil = 0;
  private open = true;
  private changes = 0;

  constructor(
    private readonly clock: TypingClock,
    private readonly send: SendTyping,
    private readonly off: () => boolean,
    // Shared by every channel of the page: a server without the route is not
    // asked again until the page is loaded again.
    private readonly server: { unsupported: boolean },
  ) {}

  // connected says whether the page is connected. In a break nothing is said:
  // a message held back then is not on its way, and a signal could only fail.
  // The others' line ends by itself, and after the break the next key counts
  // as the first. A failure from before it says nothing about the server now.
  connected(open: boolean): void {
    if (this.open === open) return;
    this.open = open;
    this.changes++;
    this.quietUntil = 0;
    if (this.writing !== null) this.writing.ended = true;
    this.writing = null;
  }

  // edited is the person changing the text of a draft. A draft with nobody to
  // read it (a whisper to nobody yet) is not one that could be sent.
  edited(draft: TypingDraft, text: string): void {
    const nowhere = draft.audience?.kind === 'principals' && draft.audience.principal_ids.length === 0;
    if (text.trim() === '' || nowhere) {
      this.stop();
      return;
    }
    const key = keyOf(draft);
    if (this.writing !== null && this.writing.key !== key) this.stop();
    if (this.server.unsupported) return;
    const now = this.clock.now();
    if (now < this.quietUntil || this.off()) {
      this.writing = null;
      return;
    }
    if (this.writing !== null && now - this.writing.at < typingResend) return;
    const writing = this.writing ?? { key, draft, at: now, told: false, ended: false };
    writing.at = now;
    this.writing = writing;
    this.queue(async () => {
      // Waited behind a slow request until it is over, or too old to be true.
      if (writing.ended || this.clock.now() - now >= typingResend) return;
      writing.told = true;
      await this.ask(draft, false);
    });
  }

  // stop is the draft sent, emptied, left, or given another audience. With a
  // thread, only a draft in that thread.
  stop(thread?: number): void {
    const writing = this.writing;
    if (writing === null || (thread !== undefined && writing.draft.threadRootId !== thread)) return;
    this.writing = null;
    writing.ended = true;
    this.queue(async () => {
      // Nothing was said, or what was said has lapsed.
      if (!writing.told || this.clock.now() - writing.at >= typingLapse) return;
      await this.ask(writing.draft, true);
    });
  }

  // A request goes out at once when none is under way, so it names the channel
  // as it is called when the person types.
  private queue(run: () => Promise<void>): void {
    this.waiting.push(run);
    if (!this.asking) void this.drain();
  }

  private async drain(): Promise<void> {
    this.asking = true;
    for (let run = this.waiting.shift(); run !== undefined; run = this.waiting.shift()) await run();
    this.asking = false;
  }

  private async ask(draft: TypingDraft, stopped: boolean): Promise<void> {
    if (this.server.unsupported || !this.open || this.clock.now() < this.quietUntil || this.off()) return;
    const { changes } = this;
    const answer = await this.send(draft, stopped).catch((): TypingAnswer => 'failed');
    if (answer === 'unsupported') this.server.unsupported = true;
    if (answer === 'failed' && changes === this.changes) this.quietUntil = this.clock.now() + typingBackoff;
  }
}

// The setting, for every account in this browser. It is read from the store at
// each signal, so turning it off in one tab holds in the others too.
const settingKey = 'conch.web.typing.v1';
let chosen: boolean | undefined;
const settingListeners = new Set<() => void>();

// Off here is off even if the store did not take it.
export function typingOff(): boolean {
  if (chosen === true) return true;
  return platform.credentials.readPreference(settingKey) === 'off';
}

export function setTypingOff(off: boolean): void {
  chosen = off;
  platform.credentials.writePreference(settingKey, off ? 'off' : 'on');
  for (const listener of [...settingListeners]) listener();
}

const watchSetting = (listener: () => void) => {
  settingListeners.add(listener);
  return () => {
    settingListeners.delete(listener);
  };
};

export function useTypingOff(): boolean {
  return useSyncExternalStore(watchSetting, typingOff);
}
