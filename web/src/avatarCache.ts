import type { FileResult } from './api';
import { validateImage } from './image';
import { AVATAR_SIZE, MAX_AVATAR_UPLOAD_BYTES } from './schema/principal';

interface Snapshot {
  readonly generation: number;
  readonly url: string | null;
}

interface Picture extends Snapshot {
  readonly blob: Blob;
  readonly url: string;
}

interface Watch {
  readonly listeners: Set<() => void>;
  // How many of them show the picture beside a message, in a people list or
  // on a card: the rest are small faces that give way to these (#3763).
  first: number;
  empty: Snapshot;
  evicted: boolean;
}

interface Retry {
  readonly after: number;
  timer?: ReturnType<typeof setTimeout>;
}

type Load = (id: number, sha256: string, signal: AbortSignal) => Promise<FileResult<Blob>>;

const retryDelay = 30_000;
const retryCap = 120_000;
// How many small faces are loaded at a time, so that a sidebar with many voice
// channels makes no burst of requests.
const facesAtATime = 4;
const emptyPicture: Snapshot = { generation: 0, url: null };

// The picture map retains at most 200 blobs and object URLs. The attempted
// keys retain neither. Missing and invalid versions cost one fetch per session.
// Evicted versions can be loaded again, and transient failures back off.
// A cleared credential or access scope starts a fresh cache.
//
// A small face (in voice, in the direct messages; #3763) asks with `behind`:
// it waits its turn, takes only a slot nobody is using, and is the first to
// lose its own when a message's picture needs one.
export class AvatarCache {
  private readonly pictures = new Map<string, Picture>();
  private readonly attempted = new Set<string>();
  private readonly pending = new Map<string, AbortController>();
  private readonly watches = new Map<string, Watch>();
  private readonly retries = new Map<string, Retry>();
  private readonly queue = new Map<string, () => void>();
  private readonly faces = new Set<AbortController>();
  private generation = 0;

  constructor(private readonly load: Load, private readonly capacity = 200) {}

  snapshot(key: string): Snapshot {
    return this.pictures.get(key) ?? this.watches.get(key)?.empty ?? emptyPicture;
  }

  subscribe(key: string, listener: () => void, behind = false): () => void {
    const watch = this.watches.get(key) ?? { listeners: new Set(), first: 0, empty: emptyPicture, evicted: false };
    this.watches.set(key, watch);
    watch.listeners.add(listener);
    if (!behind) watch.first++;
    return () => {
      if (!watch.listeners.delete(listener)) return;
      if (!behind) watch.first--;
      if (watch.listeners.size > 0) return;
      this.watches.delete(key);
      const retry = this.retries.get(key);
      if (retry !== undefined) {
        clearTimeout(retry.timer);
        delete retry.timer;
      }
      if (this.pictures.has(key)) this.wakeEvicted();
    };
  }

  private publish(key: string): void {
    this.watches.get(key)?.listeners.forEach((listener) => { listener(); });
  }

  private invalidate(key: string, watch: Watch): void {
    watch.empty = { generation: ++this.generation, url: null };
    this.publish(key);
  }

  private wakeEvicted(): void {
    for (const [key, watch] of this.watches) {
      if (watch.evicted && !this.attempted.has(key)) this.invalidate(key, watch);
    }
  }

  private scheduleRetry(key: string, retry: Retry): void {
    if (retry.timer !== undefined || !this.watches.has(key)) return;
    retry.timer = setTimeout(() => {
      delete retry.timer;
      const watch = this.watches.get(key);
      if (watch !== undefined) this.invalidate(key, watch);
    }, Math.max(0, retry.after - Date.now()));
  }

  private backOff(key: string): void {
    this.attempted.delete(key);
    const delay = this.retries.has(key) ? retryCap : retryDelay;
    const retry = { after: Date.now() + delay };
    this.retries.set(key, retry);
    this.scheduleRetry(key, retry);
  }

  private forgetRetry(key: string): void {
    clearTimeout(this.retries.get(key)?.timer);
    this.retries.delete(key);
  }

  private evictionCandidate(recovering: boolean, behind: boolean): string | undefined {
    if (!behind && (!recovering || [...this.pictures.keys()].every((key) => this.watches.has(key)))) {
      for (const key of this.pictures.keys()) {
        if (this.watches.get(key)?.first === 0) return key;
      }
    }
    // An evicted picture may replace an unused URL. If all slots are in use,
    // wait for one to free up so mounted pictures cannot keep evicting each other.
    for (const key of this.pictures.keys()) {
      if (!(recovering || behind) || !this.watches.has(key)) return key;
    }
    return undefined;
  }

  // The next small faces, as many as may load at once. One no longer shown is
  // skipped, and asks again when it is.
  private nextFaces(): void {
    for (const [key, ask] of this.queue) {
      if (this.faces.size >= facesAtATime) return;
      this.queue.delete(key);
      if (this.watches.has(key)) ask();
    }
  }

  async request(key: string, id: number, sha256: string, onUnauthorized: (() => void) | null, behind = false): Promise<void> {
    const picture = this.pictures.get(key);
    if (picture !== undefined) {
      this.pictures.delete(key);
      this.pictures.set(key, picture);
      return;
    }
    if (this.attempted.has(key)) return;
    const retry = this.retries.get(key);
    if (retry !== undefined && Date.now() < retry.after) {
      this.scheduleRetry(key, retry);
      return;
    }
    const recovering = this.watches.get(key)?.evicted === true;
    if ((recovering || behind) && this.pictures.size >= this.capacity && this.evictionCandidate(recovering, behind) === undefined) {
      this.waitForSlot(key);
      return;
    }
    if (behind && this.faces.size >= facesAtATime) {
      this.queue.set(key, () => { void this.request(key, id, sha256, onUnauthorized, true); });
      return;
    }
    this.queue.delete(key);
    if (retry?.timer !== undefined) {
      clearTimeout(retry.timer);
      delete retry.timer;
    }
    this.attempted.add(key);
    const controller = new AbortController();
    const { signal } = controller;
    const stopped = () => signal.aborted;
    this.pending.set(key, controller);
    if (behind) this.faces.add(controller);
    try {
      const result = await this.load(id, sha256, signal).catch(() => ({ ok: false, failure: 'network' }) as const);
      if (stopped()) return;
      if (!result.ok && result.failure === 'network') {
        this.backOff(key);
        return;
      }
      this.forgetRetry(key);
      if (!result.ok) {
        if (result.failure === 'unauthorized') {
          this.attempted.delete(key);
          onUnauthorized?.();
        }
        return;
      }
      const blob = result.value;
      if (blob.size > MAX_AVATAR_UPLOAD_BYTES) return;
      const image = await validateImage(blob);
      if (!image.ok || stopped()) return;
      const { width, height } = image.value;
      if (width !== height || width > AVATAR_SIZE) return;
      const oldest = this.pictures.size >= this.capacity ? this.evictionCandidate(recovering, behind) : undefined;
      if (this.pictures.size >= this.capacity && oldest === undefined) {
        this.attempted.delete(key);
        this.waitForSlot(key);
        return;
      }
      const url = URL.createObjectURL(blob);
      const watch = this.watches.get(key);
      if (watch !== undefined) watch.evicted = false;
      this.pictures.set(key, { generation: this.snapshot(key).generation, blob, url });
      if (oldest !== undefined) {
        this.attempted.delete(oldest);
        this.remove(oldest);
        const displaced = this.watches.get(oldest);
        if (displaced !== undefined) {
          displaced.evicted = true;
          this.invalidate(oldest, displaced);
        }
      }
      this.publish(key);
    } catch {
      // An unreadable image or an unavailable object URL leaves the initial.
    } finally {
      if (this.pending.get(key) === controller) this.pending.delete(key);
      if (this.faces.delete(controller)) this.nextFaces();
    }
  }

  // Woken when a picture nobody shows any more leaves its slot.
  private waitForSlot(key: string): void {
    const watch = this.watches.get(key);
    if (watch !== undefined) watch.evicted = true;
  }

  private remove(key: string): void {
    const picture = this.pictures.get(key);
    if (picture === undefined) return;
    this.pictures.delete(key);
    URL.revokeObjectURL(picture.url);
  }

  broken(key: string, url: string): void {
    if (this.pictures.get(key)?.url !== url) return;
    this.remove(key);
    this.publish(key);
    this.wakeEvicted();
  }

  revokeAll(): void {
    for (const controller of this.pending.values()) controller.abort();
    this.pending.clear();
    this.faces.clear();
    this.queue.clear();
    for (const picture of this.pictures.values()) URL.revokeObjectURL(picture.url);
    this.pictures.clear();
    this.attempted.clear();
    for (const key of this.retries.keys()) this.forgetRetry(key);
    for (const [key, watch] of this.watches) {
      watch.evicted = false;
      this.invalidate(key, watch);
    }
  }
}
