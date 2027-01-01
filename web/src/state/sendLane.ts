// Requests of one signed-in generation and channel start in composer order.
// App draws every optimistic line at once; only the request waits here.

// Three seconds bounds head-of-line blocking on an uneven network while giving
// an ordinary request time to answer before the next one starts (issue #3818).
const releaseAfterMs = 3000;

type StartSend = () => void | Promise<void>;

interface QueuedSend {
  readonly start: StartSend;
  released: boolean;
  timer?: ReturnType<typeof setTimeout>;
}

interface Lane {
  readonly queue: QueuedSend[];
}

// SendLanes holds the requests waiting for each account generation and channel.
export interface SendLanes {
  readonly laneCount: number;
  enqueue: (generation: number, channelId: number, start: StartSend) => void;
}

// createSendLanes makes independent FIFO request lanes with a bounded wait.
export function createSendLanes(): SendLanes {
  const lanes = new Map<string, Lane>();

  const release = (key: string, lane: Lane, send: QueuedSend): void => {
    if (send.released) return;
    send.released = true;
    if (send.timer !== undefined) clearTimeout(send.timer);
    lane.queue.shift();
    if (lane.queue.length === 0) {
      if (lanes.get(key) === lane) lanes.delete(key);
      return;
    }
    start(key, lane);
  };

  const start = (key: string, lane: Lane): void => {
    const send = lane.queue[0];
    if (send === undefined) return;
    send.timer = setTimeout(() => {
      release(key, lane, send);
    }, releaseAfterMs);
    try {
      void Promise.resolve(send.start()).then(
        () => { release(key, lane, send); },
        () => { release(key, lane, send); },
      );
    } catch {
      release(key, lane, send);
    }
  };

  return {
    get laneCount() {
      return lanes.size;
    },
    enqueue(generation, channelId, run) {
      const key = `${String(generation)}:${String(channelId)}`;
      let lane = lanes.get(key);
      if (lane === undefined) {
        lane = { queue: [] };
        lanes.set(key, lane);
      }
      lane.queue.push({ start: run, released: false });
      if (lane.queue.length === 1) start(key, lane);
    },
  };
}
