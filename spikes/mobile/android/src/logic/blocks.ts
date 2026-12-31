// Copied from web/src/blocks.tsx at aef390b9 and adapted for the phone (#3332).
//
// The signed-in person's own block list (GET /v1/blocks) and the one filter
// every part of the app applies it with: the inbox, the composer, the people
// picker and, later, ringing. A block is a preference, not a security
// boundary: the server refuses what a block refuses, whatever is shown here.
//
// The list is read again when something says it may have changed. The server
// says so (conch.blocks_changed.v1) only on a channel's events socket, which
// this app does not open, so while the direct message screens are shown the
// app also asks at an interval (app/dm/session.ts).
//
// Input: a read of the list. Output: the ids, and whether they are known.
// Owns: the ids, in memory only. It never logs.
import type { Clock } from './clock';
import type { ListBlocksResponseV1 } from './schema/generated';

export type BlocksRead = { readonly ok: true; readonly value: ListBlocksResponseV1 } | { readonly ok: false };

export interface BlocksState {
  readonly blocked: ReadonlySet<number>;
  // Whether the list has been read since sign-in. Until then nobody can say
  // who is blocked, and the inbox is not shown.
  readonly loaded: boolean;
  // The last read failed. What was held stays.
  readonly failed: boolean;
}

const nothing: BlocksState = { blocked: new Set(), loaded: false, failed: false };

// withoutBlocked is the filter: the items whose person is not blocked.
export function withoutBlocked<T>(blocked: ReadonlySet<number>, items: readonly T[], personOf: (item: T) => number): readonly T[] {
  return blocked.size === 0 ? items : items.filter((item) => !blocked.has(personOf(item)));
}

// How long after a failed read it is tried again.
export const blocksRetry = 5_000;

export class BlockList {
  private readonly read: () => Promise<BlocksRead>;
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

  constructor(read: () => Promise<BlocksRead>, clock: Clock, changed: () => void, live: () => boolean) {
    this.live = live;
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
      this.held = { blocked: new Set(result.value.blocks.map((b) => b.principal_id)), loaded: true, failed: false };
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
