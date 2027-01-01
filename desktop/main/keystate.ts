// Is the key that opens the saved sign-ins on the disk yet? (issue #3820)
// Input: Chromium's `Local State` file, read only, and when the app started.
// Output: whether the file holds the key, asked once or waited for. This
// module owns that answer and nothing else: it never writes the file, and
// neither returns nor logs anything of what it read.
//
// On Windows the key is made at the app's first start, sealed with DPAPI and
// put in Chromium's Local State, whose writer waits 10 s and then writes the
// whole file (ImportantFileWriter's kDefaultCommitInterval). Only a clean quit
// writes it sooner. Nothing in Electron's API does: in the source of Electron
// 44.10.0, apart from a binding of its own debug builds, the quit is the one
// caller of CommitPendingWrite. So an app that is killed in its first seconds
// leaves a sealed sign-in that nothing can open.
//
// Linux and macOS have no such gap, and this is not used there: the key is in
// the keyring or the Keychain, which takes it before Chromium seals with it.
import { readFile, stat } from 'node:fs/promises';
import { join } from 'node:path';

// The file's text, and when it was last written (ms since the epoch).
export interface LocalState {
  readonly text: string;
  readonly writtenAt: number;
}

export interface KeyStateDeps {
  // Rejects when the file is absent or cannot be read.
  readonly read: () => Promise<LocalState>;
  // When this run of the app started, by the clock of writtenAt and now.
  readonly startedAt: number;
  readonly now: () => number;
  readonly everyMs?: number;
  readonly boundMs?: number;
}

export const KEY_EVERY_MS = 500;
// Three times what Chromium's writer waits.
export const KEY_BOUND_MS = 30_000;
// A key that Windows can no longer open (the account's password was reset by
// an administrator) is replaced at the start, and the old one is in the file
// until the writer comes. So a file older than this run counts only once the
// writer would have been there.
export const WRITER_DONE_MS = 15_000;

// holdsKey says whether a Local State holds a key sealed with DPAPI.
export function holdsKey(text: string): boolean {
  let state: unknown;
  try {
    state = JSON.parse(text);
  } catch {
    return false;
  }
  const crypt = typeof state === 'object' && state !== null && 'os_crypt' in state ? state.os_crypt : null;
  const key = typeof crypt === 'object' && crypt !== null && 'encrypted_key' in crypt ? crypt.encrypted_key : null;
  if (typeof key !== 'string') return false;
  const bytes = Buffer.from(key, 'base64');
  return bytes.length > 5 && bytes.subarray(0, 5).toString('latin1') === 'DPAPI';
}

// keyStateFor is the answer for this platform: null where the key is never in
// a file that is written late. sessionData is Electron's folder of that name,
// which holds the Local State.
export function keyStateFor(platform: string, sessionData: string, startedAt: number, now: () => number = Date.now): KeyState | null {
  if (platform !== 'win32') return null;
  const file = join(sessionData, 'Local State');
  return new KeyState({
    read: async () => {
      // The time first: a file replaced in between then looks older, not newer.
      const { mtimeMs } = await stat(file);
      return { text: await readFile(file, 'utf8'), writtenAt: mtimeMs };
    },
    startedAt,
    now,
  });
}

export class KeyState {
  readonly #deps: KeyStateDeps;
  #onDisk = false;
  #waiting: Promise<boolean> | null = null;

  constructor(deps: KeyStateDeps) {
    this.#deps = deps;
  }

  // The last answer. Once true it stays true: the key of a run never changes.
  get onDisk(): boolean {
    return this.#onDisk;
  }

  // opened says that an entry of an earlier run was opened with this run's key,
  // so that key came from the disk.
  opened(): void {
    this.#onDisk = true;
  }

  // check reads the file once.
  async check(): Promise<boolean> {
    if (this.#onDisk) return true;
    const { read, startedAt, now } = this.#deps;
    try {
      const { text, writtenAt } = await read();
      if ((writtenAt >= startedAt || now() - startedAt >= WRITER_DONE_MS) && holdsKey(text)) this.#onDisk = true;
    } catch {
      // Absent, or being replaced just now: not yet.
    }
    return this.#onDisk;
  }

  // wait checks until the key is there, or the bound has passed (false). Those
  // who ask while one wait runs share it. It never keeps the app alive.
  wait(): Promise<boolean> {
    this.#waiting ??= this.#poll().finally(() => {
      this.#waiting = null;
    });
    return this.#waiting;
  }

  async #poll(): Promise<boolean> {
    const until = this.#deps.now() + (this.#deps.boundMs ?? KEY_BOUND_MS);
    while (!(await this.check())) {
      if (this.#deps.now() >= until) return false;
      await new Promise<void>((resolve) => {
        setTimeout(resolve, this.#deps.everyMs ?? KEY_EVERY_MS).unref();
      });
    }
    return true;
  }
}
