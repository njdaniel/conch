// Copied from web/src/blocks.tsx at aef390b9 and adapted for the phone (#3332).
//
// The signed-in person's own block list (GET /v1/blocks) and the one filter
// every part of the app applies it with: the inbox, the composer, the people
// picker and, later, ringing. A block is a preference, not a security
// boundary: the server refuses what a block refuses, whatever is shown here.
//
// The list is read again when something says it may have changed. The server
// says so (conch.blocks_changed.v1) on the person stream since #3710, without
// saying who: that is only in this list. A change made while the stream was
// not open is not sent again, so the list is also read each time it opens. An
// older server sends the signal only to a channel's events socket, which this
// app does not open. The app does not ask which kind of server it talks to:
// while the direct message screens are shown it reads the list once a minute
// with either (app/dm/session.ts, blocksEvery).
//
// Blocking and unblocking (#3336) change what is held only with the server's
// answer. Without an answer the list is read again, and what it says is shown.
// A change belongs to the sign-in, not to a screen: it goes on when the screen
// that asked is left, and why it failed is kept until a screen has shown it.
//
// Input: a read of the list, and the two changes. Output: the list, whether it
// is known, and what is being changed. Owns: the list, in memory only. It
// never logs.
import type { Clock } from './clock';
import type { DmRefusal, DmResult } from './dm';
import type { BlockV1, ListBlocksResponseV1 } from './schema/generated';

export type BlocksRead = { readonly ok: true; readonly value: ListBlocksResponseV1 } | { readonly ok: false };

export interface BlocksWrite {
  block(principal: number): Promise<DmResult<BlockV1>>;
  unblock(principal: number): Promise<DmResult<null>>;
}

// A person as the screens name them.
export interface Named {
  readonly id: number;
  readonly name: string;
}

export interface BlocksState {
  readonly blocked: ReadonlySet<number>;
  // The list as the server holds it, oldest first.
  readonly list: readonly BlockV1[];
  // Whether the list has been read since sign-in. Until then nobody can say
  // who is blocked, and the inbox is not shown.
  readonly loaded: boolean;
  // The last read failed. What was held stays.
  readonly failed: boolean;
  // Who is being blocked (true) or unblocked (false) now.
  readonly changing: ReadonlyMap<number, boolean>;
  // Why the last change was not made, until it is made after all.
  readonly problem: BlockProblem | null;
}

export interface BlockProblem {
  readonly person: Named;
  // What was asked: blocked, or not.
  readonly block: boolean;
  readonly line: string;
}

const nothing: BlocksState = { blocked: new Set(), list: [], loaded: false, failed: false, changing: new Map(), problem: null };

// What a block does, said before it is made: only what the server does
// (docs/design/blocks.md §4, ADR-017 Decision 3) and what this app shows.
export const blockExplanation = [
  'You can no longer write to or call each other, and a call between you ends.',
  'Their messages no longer alert you, except requests for a decision.',
  'This conversation leaves your list until you unblock them.',
  'They are not told. They stay in the channels you share and can read what you write there. In this app you still hear them in voice channels.',
] as const;

// blockLine is why a block or an unblock was not made.
export function blockLine(name: string, block: boolean, refusal: DmRefusal): string {
  const not = `${name} was not ${block ? 'blocked' : 'unblocked'}.`;
  if (refusal.failure === 'network') return `No answer from the server, so ${name} may not be ${block ? 'blocked' : 'unblocked'}. Check, then try again.`;
  if (refusal.code === 'block_limit_reached') return `${not} Your block list is full. Unblock someone first.`;
  if (refusal.failure === 'rate_limited') return `${not} You changed your block list many times. Wait a few minutes, then try again.`;
  if (refusal.failure === 'not_found') return `${not} The server cannot find this person.`;
  return `${not} The server refused it.`;
}

// withoutBlocked is the filter: the items whose person is not blocked.
export function withoutBlocked<T>(blocked: ReadonlySet<number>, items: readonly T[], personOf: (item: T) => number): readonly T[] {
  return blocked.size === 0 ? items : items.filter((item) => !blocked.has(personOf(item)));
}

// How long after a failed read it is tried again.
export const blocksRetry = 5_000;

export class BlockList {
  private readonly read: () => Promise<BlocksRead>;
  private readonly write: BlocksWrite;
  private readonly clock: Clock;
  private readonly changed: () => void;
  // Whether a failed read may be tried again: signed in and in front.
  private readonly live: () => boolean;
  private held: BlocksState = nothing;
  // The sign-in the reads belong to; an answer to an older one is dropped.
  private run = 0;
  private running = false;
  private again = false;
  private timer: unknown = null;

  constructor(read: () => Promise<BlocksRead>, clock: Clock, changed: () => void, live: () => boolean, write: BlocksWrite) {
    this.live = live;
    this.write = write;
    this.read = read;
    this.clock = clock;
    this.changed = changed;
  }

  get state(): BlocksState {
    return this.held;
  }

  // refresh reads the list. One asked for while a read is out follows it,
  // since that read may have been answered before the change.
  async refresh(): Promise<void> {
    this.pause();
    if (this.running) {
      this.again = true;
      return;
    }
    const { run } = this;
    this.running = true;
    let result: BlocksRead;
    do {
      this.again = false;
      result = await this.read();
      if (run !== this.run) return;
    } while (this.again);
    this.running = false;
    if (result.ok) {
      this.hold(result.value.blocks);
    } else {
      this.held = { ...this.held, failed: true };
      if (this.live()) {
        this.timer = this.clock.setTimeout(() => {
          this.timer = null;
          void this.refresh();
        }, blocksRetry);
      }
    }
    this.changed();
  }

  // hold takes the list as the server has it. A change it shows as made was
  // made, whatever became of its answer.
  private hold(list: readonly BlockV1[]): void {
    const blocked = new Set(list.map((b) => b.principal_id));
    const { problem } = this.held;
    this.held = { ...this.held, list, blocked, loaded: true, failed: false, problem: problem !== null && blocked.has(problem.person.id) === problem.block ? null : problem };
  }

  // set blocks a person, or unblocks them. One change at a time for each
  // person: asked again while it is on its way, it does nothing.
  async set(person: Named, block: boolean): Promise<void> {
    if (this.held.changing.has(person.id)) return;
    const { run } = this;
    this.held = { ...this.held, changing: new Map(this.held.changing).set(person.id, block), problem: null };
    this.changed();
    const result = block ? await this.write.block(person.id) : await this.write.unblock(person.id);
    if (run !== this.run) return;
    const { list } = this.held;
    this.held = { ...this.held, changing: new Map([...this.held.changing].filter(([id]) => id !== person.id)) };
    if (!result.ok) this.held = { ...this.held, problem: { person, block, line: blockLine(person.name, block, result) } };
    else if (result.value === null) this.hold(list.filter((b) => b.principal_id !== person.id));
    else this.hold([...list.filter((b) => b.principal_id !== person.id), result.value]);
    // The list is read again in every case, and a read already under way may
    // be older than the change, so it is made again too.
    if (this.running || this.live()) void this.refresh();
    this.changed();
  }

  // seen: a screen that showed why a change failed was left.
  seen(): void {
    if (this.held.problem === null) return;
    this.held = { ...this.held, problem: null };
    this.changed();
  }

  // pause drops a retry that is waiting: the app left the front.
  pause(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
  }

  // clear forgets the list: signed out.
  clear(): void {
    this.pause();
    this.run++;
    this.running = false;
    this.again = false;
    this.held = nothing;
  }
}
