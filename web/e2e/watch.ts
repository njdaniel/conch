// What a page is sent, for the specs that look for a leak (A14, issue #447;
// C991, issue #991): every frame on every socket it opens (LiveKit's included)
// and the body of every answer from the API, each with where it came from. An
// answer a navigation cut off is not waited for (issue #2821).
import type { Frame, Page, Request, Route } from '@playwright/test';
import { expect } from '@playwright/test';

// A binary frame (LiveKit's) is bytes; decoded one character per byte, a name
// in it reads as itself.
const latin1 = new TextDecoder('latin1');

// The statuses whose answers carry no body (Fetch: null body status).
const noBody = new Set([101, 103, 204, 205, 304]);

// How long a check waits for the answers still downloading.
const settleMs = 15_000;

// settled waits for every read, failing by name after settleMs rather than
// hanging the test until its own timeout.
async function settled(reads: readonly Promise<void>[]): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      reject(new Error(`watchTraffic: an answer was still unsettled after ${String(settleMs)} ms`));
    }, settleMs);
  });
  try {
    await Promise.race([Promise.all(reads), late]);
  } finally {
    clearTimeout(timer);
  }
}

interface Entry {
  // The API path an answer came from; empty for a socket frame.
  readonly path: string;
  readonly text: string;
}

export interface Traffic {
  // Everything received so far, joined.
  readonly text: () => Promise<string>;
  // Everything except the answers of one API path: where a name is allowed to
  // be, so that it turning up anywhere else is a leak.
  readonly textExcept: (path: string) => Promise<string>;
  // Reloads the page with nothing lost: a reload throws away the bodies not
  // read yet, so every open answer is read first, and what the page asks for
  // from then until it is gone is refused, as the reload would cut it off.
  // Its writes too: not for a spec about what a page sends as it leaves.
  readonly reload: () => Promise<void>;
}

// The API's paths; the client's own files are the same for everyone.
const api = /^\/v[0-9]+\//;
const isApi = (url: URL) => api.test(url.pathname);

// watchTraffic records what page is sent from now on. Call it before the page
// loads.
export function watchTraffic(page: Page): Traffic {
  const seen: Entry[] = [];
  const reads: Promise<void>[] = [];
  // Finished answers whose body could not be read: a check reports them.
  const unread: string[] = [];
  // An answer's body is read once its request has finished downloading
  // (requestfinished). One a reload cuts off before it finishes fails instead
  // (requestfailed) and is let go: it never fully reached the page, and
  // waiting on its text() hung A14 until its timeout (issue #2821). An answer
  // that never settles either way within settleMs fails the check by name
  // instead of hanging it, and so does a finished answer whose body cannot be
  // read: neither is skipped.
  const settle = new Map<Request, (finished: boolean) => void>();
  // Asked and neither finished nor failed, answered or not.
  const open = new Set<Request>();
  page.on('request', (req) => {
    if (isApi(new URL(req.url()))) open.add(req);
  });
  page.on('requestfinished', (req) => {
    open.delete(req);
    settle.get(req)?.(true);
  });
  page.on('requestfailed', (req) => {
    open.delete(req);
    settle.get(req)?.(false);
  });
  page.on('websocket', (ws) => {
    ws.on('framereceived', (frame) => {
      const payload: unknown = frame.payload;
      seen.push({ path: '', text: typeof payload === 'string' ? payload : latin1.decode(payload as Uint8Array) });
    });
  });
  page.on('response', (res) => {
    const path = new URL(res.url()).pathname;
    if (!api.test(path)) return;
    // A status that carries no body has nothing to read; the answer A14 hung
    // on was a 204 a reload cut off (issue #2821).
    if (noBody.has(res.status())) return;
    const req = res.request();
    reads.push(
      new Promise<boolean>((resolve) => { settle.set(req, resolve); })
        .then(async (finished) => {
          settle.delete(req);
          if (!finished) return;
          const body = await res.text().catch(() => undefined);
          if (body === undefined) {
            unread.push(path);
            return;
          }
          seen.push({ path, text: body });
        }),
    );
  });
  return {
    text: async () => {
      await settled(reads);
      if (unread.length > 0) throw new Error(`watchTraffic: finished answers whose body could not be read: ${unread.join(', ')}`);
      return seen.map((e) => e.text).join('\n');
    },
    textExcept: async (path) => {
      await settled(reads);
      if (unread.length > 0) throw new Error(`watchTraffic: finished answers whose body could not be read: ${unread.join(', ')}`);
      return seen.filter((e) => e.path !== path).map((e) => e.text).join('\n');
    },
    reload: async () => {
      let leaving = true;
      const refuse = (route: Route) => (leaving ? route.abort() : route.fallback());
      // The new page is there: from here on its requests are answered.
      const arrived = (frame: Frame) => {
        if (frame === page.mainFrame()) leaving = false;
      };
      await page.route(isApi, refuse);
      try {
        await expect.poll(() => open.size, { message: 'watchTraffic: requests still open before a reload', timeout: settleMs }).toBe(0);
        await settled(reads);
        page.on('framenavigated', arrived);
        await page.reload();
      } finally {
        page.off('framenavigated', arrived);
        await page.unroute(isApi, refuse);
      }
    },
  };
}
