import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createSendLanes } from './sendLane';

function deferred() {
  let resolve: () => void = () => undefined;
  let reject: (error: Error) => void = () => undefined;
  const promise = new Promise<void>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush() {
  await Promise.resolve();
  await Promise.resolve();
}

describe('send lanes', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it('starts an empty lane in the same task and waits for its answer before the next request', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('second');
    });
    expect(started).toEqual(['first']);
    expect(lanes.laneCount).toBe(1);

    first.resolve();
    await flush();
    expect(started).toEqual(['first', 'second']);
    await flush();
    expect(lanes.laneCount).toBe(0);
  });

  it('handles answers out of order after the wait without repeating or holding a later send', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const second = deferred();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('second');
      return second.promise;
    });
    expect(started).toEqual(['first']);

    await vi.advanceTimersByTimeAsync(3000);
    expect(started).toEqual(['first', 'second']);
    second.resolve();
    await flush();
    expect(lanes.laneCount).toBe(0);
    lanes.enqueue(1, 7, () => {
      started.push('third');
    });
    expect(started).toEqual(['first', 'second', 'third']);

    first.resolve();
    await flush();
    expect(started).toEqual(['first', 'second', 'third']);
    expect(lanes.laneCount).toBe(0);
  });

  it('ignores an answer that comes after the wait while the next request is still out', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const second = deferred();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('second');
      return second.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('third');
    });
    await vi.advanceTimersByTimeAsync(3000);
    expect(started).toEqual(['first', 'second']);
    first.resolve();
    await flush();
    expect(started).toEqual(['first', 'second']);
    second.resolve();
    await flush();
    expect(started).toEqual(['first', 'second', 'third']);
  });

  it('starts the next request after a failure and drops the empty lane', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('second');
    });
    expect(started).toEqual(['first']);

    first.reject(new Error('connection dropped'));
    await flush();
    expect(started).toEqual(['first', 'second']);
    await flush();
    expect(lanes.laneCount).toBe(0);
  });

  it('starts the next request after three seconds when the first never settles', async () => {
    const lanes = createSendLanes();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return new Promise<void>(() => undefined);
    });
    lanes.enqueue(1, 7, () => {
      started.push('second');
    });
    expect(started).toEqual(['first']);

    await vi.advanceTimersByTimeAsync(2999);
    expect(started).toEqual(['first']);
    await vi.advanceTimersByTimeAsync(1);
    expect(started).toEqual(['first', 'second']);
    expect(lanes.laneCount).toBe(0);
  });

  it('keeps channels and signed-in generations independent', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const started: string[] = [];
    lanes.enqueue(1, 7, () => {
      started.push('general first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      started.push('general second');
    });
    lanes.enqueue(1, 8, () => {
      started.push('ops');
    });
    lanes.enqueue(2, 7, () => {
      started.push('next account');
    });
    expect(started).toEqual(['general first', 'ops', 'next account']);

    first.resolve();
    await flush();
    expect(started).toEqual(['general first', 'ops', 'next account', 'general second']);
    await flush();
    expect(lanes.laneCount).toBe(0);
  });

  it('asks whether a waiting send is still active after sign-out instead of sending it later', async () => {
    const lanes = createSendLanes();
    const first = deferred();
    const started: string[] = [];
    let active = true;
    lanes.enqueue(1, 7, () => {
      started.push('first');
      return first.promise;
    });
    lanes.enqueue(1, 7, () => {
      if (active) started.push('signed-out send');
    });
    expect(started).toEqual(['first']);

    active = false;
    first.resolve();
    await flush();
    await vi.advanceTimersByTimeAsync(3000);
    expect(started).toEqual(['first']);
    expect(lanes.laneCount).toBe(0);
  });

  it('releases a waiting request when starting its predecessor throws', async () => {
    const lanes = createSendLanes();
    const events: string[] = [];
    expect(() => {
      lanes.enqueue(1, 7, () => {
        events.push('first started');
        lanes.enqueue(1, 7, () => {
          events.push('second started');
        });
        try {
          throw new Error('start failed');
        } finally {
          events.push('first settled');
        }
      });
    }).not.toThrow();
    expect(events).toEqual(['first started', 'first settled', 'second started']);
    await flush();
    expect(lanes.laneCount).toBe(0);
  });
});
