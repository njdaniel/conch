import { describe, expect, it } from 'vitest';
import type { ApiResult } from '../api';
import { backoff, Feed, isHeartbeat, maxDelay, silenceTimeout, type Clock, type FeedSocket, type FeedStatus, type OpenSocket, type SocketEvents } from './feed';

// A clock that only moves when the test says so.
class FakeClock implements Clock {
  now = 0;
  private next = 1;
  private timers = new Map<number, { at: number; run: () => void }>();
  setTimeout(run: () => void, ms: number): unknown {
    const id = this.next++;
    this.timers.set(id, { at: this.now + ms, run });
    return id;
  }
  clearTimeout(handle: unknown): void {
    this.timers.delete(handle as number);
  }
  // pending is the delays still to run, from now.
  get pending(): number[] {
    return [...this.timers.values()].map((t) => t.at - this.now);
  }
  advance(ms: number): void {
    this.now += ms;
    for (const [id, t] of [...this.timers]) {
      if (t.at <= this.now) {
        this.timers.delete(id);
        t.run();
      }
    }
  }
}

interface Attempt {
  after: number;
  events: SocketEvents;
  closed: boolean;
}

// harness: each open() is one ticket + socket; the test decides how it ends.
function harness(after: () => number = () => 0, random?: () => number, onStatus?: (status: FeedStatus, feed: Feed) => void) {
  const clock = new FakeClock();
  const attempts: Attempt[] = [];
  const resolvers: ((r: ApiResult<FeedSocket>) => void)[] = [];
  const statuses: FeedStatus[] = [];
  const frames: unknown[] = [];
  const online = new Set<() => void>();
  const open: OpenSocket = (_channel, a, events) =>
    new Promise((resolve) => {
      const attempt: Attempt = { after: a, events, closed: false };
      attempts.push(attempt);
      resolvers.push(resolve);
    });
  const feed = new Feed({
    channel: 'ops',
    open,
    clock,
    after,
    onFrame: (d) => frames.push(d),
    onStatus: (s) => {
      statuses.push(s);
      onStatus?.(s, feed);
    },
    whenOnline: (tryNow) => {
      online.add(tryNow);
      return () => {
        online.delete(tryNow);
      };
    },
    ...(random === undefined ? {} : { random }),
  });
  const socketFor = (i: number): FeedSocket => ({
    close: () => {
      const attempt = attempts[i];
      if (attempt) attempt.closed = true;
    },
  });
  const settle = async (i: number, result: ApiResult<FeedSocket> = { ok: true, value: socketFor(i) }) => {
    resolvers[i]?.(result);
    await Promise.resolve();
    await Promise.resolve();
  };
  const emitOnline = () => {
    for (const listener of [...online]) listener();
  };
  return { clock, attempts, statuses, frames, feed, settle, emitOnline, onlineCount: () => online.size };
}

describe('the reconnect machine', () => {
  it('opens, reports open, and passes frames on', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.attempts[0]?.events.onFrame('a');
    expect(h.statuses).toEqual(['connecting', 'open']);
    expect(h.frames).toEqual(['a']);
  });

  it('waits 1 s, then doubling to 30 s, a fresh attempt each time', async () => {
    const h = harness();
    h.feed.start();
    const delays: number[] = [];
    for (let i = 0; i < 8; i++) {
      await h.settle(i);
      h.attempts[i]?.events.onClose(1006);
      delays.push(...h.clock.pending);
      h.clock.advance(h.clock.pending[0] ?? 0);
    }
    expect(delays).toEqual([1000, 2000, 4000, 8000, 16000, 30000, 30000, 30000]);
    expect(delays.every((d) => d <= maxDelay)).toBe(true);
    expect(h.attempts).toHaveLength(9);
  });

  // Issue #3810: the pages that lost one server do not all come back at once.
  it('spreads its waits over the second half of each, given a random source', async () => {
    const draws = [0, 0.5, 1, 0];
    const h = harness(undefined, () => draws.shift() ?? 0);
    h.feed.start();
    const delays: number[] = [];
    for (let i = 0; i < 4; i++) {
      await h.settle(i);
      h.attempts[i]?.events.onClose(1006);
      delays.push(...h.clock.pending);
      h.clock.advance(h.clock.pending[0] ?? 0);
    }
    expect(delays).toEqual([500, 1500, 4000, 4000]);
  });

  it.each([
    { tries: 0, least: 500, most: 1000 },
    { tries: 3, least: 4000, most: 8000 },
    { tries: 40, least: 15_000, most: 30_000 },
  ])('spreads a read asked again for the $tries. time the same way', ({ tries, least, most }) => {
    expect([backoff(tries, () => 0), backoff(tries, () => 1)]).toEqual([least, most]);
    const drawn = Array.from({ length: 50 }, () => backoff(tries));
    expect(drawn.every((ms) => ms >= least && ms <= most)).toBe(true);
    expect(new Set(drawn).size).toBeGreaterThan(10);
  });

  it('starts again from one second after a socket has opened', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1006);
    h.clock.advance(1000);
    await h.settle(1);
    h.attempts[1]?.events.onClose(1006);
    expect(h.clock.pending).toEqual([2000]);
    h.clock.advance(2000);
    await h.settle(2);
    h.attempts[2]?.events.onOpen();
    h.attempts[2]?.events.onClose(1006);
    expect(h.clock.pending).toEqual([1000]);
  });

  it('an online event retries at once and starts the backoff over', async () => {
    const h = harness();
    h.feed.start();
    for (const [i, wait] of [1000, 2000, 4000].entries()) {
      await h.settle(i);
      h.attempts[i]?.events.onClose(1006);
      expect(h.clock.pending).toEqual([wait]);
      h.clock.advance(wait);
    }
    await h.settle(3);
    h.attempts[3]?.events.onClose(1006);
    expect(h.clock.pending).toEqual([8000]);
    expect(h.onlineCount()).toBe(1);
    h.emitOnline();
    expect(h.attempts).toHaveLength(5);
    expect(h.onlineCount()).toBe(0);
    for (const [i, wait] of [1000, 2000].entries()) {
      await h.settle(4 + i);
      h.attempts[4 + i]?.events.onClose(1006);
      expect(h.clock.pending).toEqual([wait]);
      h.clock.advance(wait);
      expect(h.attempts).toHaveLength(6 + i);
    }
  });

  it('a network that comes and goes does not make a try each time', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1006);
    for (let i = 0; i < 5; i++) {
      h.emitOnline();
      await h.settle(1);
      if (i === 0) h.attempts[1]?.events.onClose(1006);
    }
    expect(h.attempts).toHaveLength(2);
    expect(h.onlineCount()).toBe(1);
  });

  it('leaves no timer and no listener when the host stops it as it begins to wait', async () => {
    const h = harness(undefined, undefined, (status, feed) => {
      if (status === 'waiting') feed.stop();
    });
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1006);
    expect(h.clock.pending).toEqual([]);
    expect(h.onlineCount()).toBe(0);
  });

  it('an online event while connecting, open, denied or unauthorized does nothing', async () => {
    const h = harness();
    h.feed.start();
    h.emitOnline();
    expect(h.attempts).toHaveLength(1);
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.emitOnline();
    expect(h.attempts).toHaveLength(1);
    h.attempts[0]?.events.onClose(1008);
    expect(h.statuses.at(-1)).toBe('denied');
    h.emitOnline();
    expect(h.attempts).toHaveLength(1);
    h.feed.start();
    await h.settle(1, { ok: false, failure: 'unauthorized' });
    h.emitOnline();
    expect(h.attempts).toHaveLength(2);
    expect(h.onlineCount()).toBe(0);
  });

  it('an online event after stop or a restart does nothing and leaves no listener', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1006);
    expect(h.onlineCount()).toBe(1);
    h.feed.stop();
    expect(h.onlineCount()).toBe(0);
    h.emitOnline();
    expect(h.attempts).toHaveLength(1);
    h.feed.start();
    await h.settle(1);
    h.attempts[1]?.events.onClose(1006);
    expect(h.onlineCount()).toBe(1);
    h.feed.start();
    expect(h.attempts).toHaveLength(3);
    expect(h.onlineCount()).toBe(0);
    h.emitOnline();
    expect(h.attempts).toHaveLength(3);
  });

  it('resumes from the newest id held at the time of each attempt', async () => {
    let held = 5;
    const h = harness(() => held);
    h.feed.start();
    await h.settle(0);
    held = 12;
    h.attempts[0]?.events.onClose(1006);
    h.clock.advance(1000);
    expect(h.attempts.map((a) => a.after)).toEqual([5, 12]);
  });

  it('retries when the ticket cannot be had', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0, { ok: false, failure: 'network' });
    expect(h.statuses).toEqual(['connecting', 'waiting']);
    h.clock.advance(1000);
    expect(h.attempts).toHaveLength(2);
  });

  it('does not retry a 1008 close', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.attempts[0]?.events.onClose(1008);
    expect(h.statuses.at(-1)).toBe('denied');
    expect(h.clock.pending).toEqual([]);
    h.clock.advance(60_000);
    expect(h.attempts).toHaveLength(1);
  });

  it('retries later, through the backoff, and not at once', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1008);
    h.feed.retryLater();
    expect(h.statuses.at(-1)).toBe('waiting');
    expect(h.attempts).toHaveLength(1);
    h.clock.advance(1000);
    expect(h.attempts).toHaveLength(2);
  });

  it('does not retry later once stopped', () => {
    const h = harness();
    h.feed.start();
    h.feed.stop();
    h.feed.retryLater();
    expect(h.clock.pending).toEqual([]);
  });

  it('can be started again after a 1008, at once', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1008);
    h.feed.start();
    expect(h.attempts).toHaveLength(2);
  });

  it('reports a refused ticket as unauthorized and stops', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0, { ok: false, failure: 'unauthorized' });
    expect(h.statuses.at(-1)).toBe('unauthorized');
    expect(h.clock.pending).toEqual([]);
  });

  it('closes its socket and ignores it afterwards when stopped', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.feed.stop();
    expect(h.attempts[0]?.closed).toBe(true);
    h.attempts[0]?.events.onFrame('late');
    h.attempts[0]?.events.onClose(1006);
    expect(h.frames).toEqual([]);
    expect(h.clock.pending).toEqual([]);
  });

  it('closes a socket that arrives after it was stopped', async () => {
    const h = harness();
    h.feed.start();
    h.feed.stop();
    await h.settle(0);
    expect(h.attempts[0]?.closed).toBe(true);
  });

  it('cancels a pending wait when stopped', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onClose(1006);
    h.feed.stop();
    h.clock.advance(60_000);
    expect(h.attempts).toHaveLength(1);
  });
});

const heartbeat = '{"schema":"conch.heartbeat.v1"}';

describe('the silence watchdog', () => {
  it('reconnects after 60 s with no frame, once, through the backoff', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.clock.advance(silenceTimeout - 1);
    expect(h.statuses).toEqual(['connecting', 'open']);
    h.clock.advance(1);
    expect(h.statuses).toEqual(['connecting', 'open', 'waiting']);
    expect(h.attempts[0]?.closed).toBe(true);
    // The dead socket's own close event, whenever it comes, changes nothing.
    h.attempts[0]?.events.onClose(1006);
    expect(h.statuses).toEqual(['connecting', 'open', 'waiting']);
    expect(h.clock.pending).toEqual([1000]);
    h.clock.advance(1000);
    expect(h.attempts).toHaveLength(2);
  });

  it('resumes from the newest id held, and loses nothing', async () => {
    let held = 3;
    const h = harness(() => held);
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    held = 9;
    h.clock.advance(silenceTimeout);
    h.clock.advance(1000);
    expect(h.attempts.map((a) => a.after)).toEqual([3, 9]);
  });

  it('is restarted by a heartbeat, which is not passed on', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    for (let i = 0; i < 5; i++) {
      h.clock.advance(silenceTimeout - 1);
      h.attempts[0]?.events.onFrame(heartbeat);
    }
    expect(h.statuses).toEqual(['connecting', 'open']);
    expect(h.frames).toEqual([]);
    h.clock.advance(silenceTimeout);
    expect(h.statuses.at(-1)).toBe('waiting');
  });

  it('is restarted by any frame, which is passed on', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.clock.advance(silenceTimeout - 1);
    h.attempts[0]?.events.onFrame('{"schema":"conch.message.v2"}');
    h.clock.advance(silenceTimeout - 1);
    expect(h.statuses).toEqual(['connecting', 'open']);
    expect(h.frames).toHaveLength(1);
  });

  it('also covers a connection that never opens', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.clock.advance(silenceTimeout);
    expect(h.statuses).toEqual(['connecting', 'waiting']);
    expect(h.attempts[0]?.closed).toBe(true);
  });

  it('is off while waiting, after a close, and after stop', async () => {
    const h = harness();
    h.feed.start();
    await h.settle(0);
    h.attempts[0]?.events.onOpen();
    h.attempts[0]?.events.onClose(1006);
    expect(h.clock.pending).toEqual([1000]);
    h.clock.advance(1000);
    await h.settle(1);
    h.feed.stop();
    expect(h.clock.pending).toEqual([]);
  });
});

describe('isHeartbeat', () => {
  it.each([
    ['the frame', heartbeat, true],
    ['another schema', '{"schema":"conch.run.v1"}', false],
    ['no schema', '{}', false],
    ['not JSON', 'x', false],
    ['binary', new ArrayBuffer(2), false],
    ['extra fields', '{"schema":"conch.heartbeat.v1","x":1}', true],
  ])('%s', (_name, data, want) => {
    expect(isHeartbeat(data)).toBe(want);
  });
});
