// The talk key's name ("Mouse 5", "Right Ctrl"), one for the computer as the
// key itself is (issues #2632, #2767), for the dock of every saved server.
//
// Input: the computer's key directory, and the helper's `config get
// keys.talk` (OneShot.talkBinding). Output: the name of the saved key, or why
// there is none. Owns: the last answer, in memory, with the fingerprint of the
// voice.toml it was given for. It writes nothing.
//
// The helper alone reads and checks bindings: main never parses voice.toml. An
// answer holds only while the file is the one it was given for, so a key set,
// changed or removed by anything else has no name until the helper is asked
// again. It is asked when refresh is called and the file is another one, never
// on a timer. Nothing waits for it: until it answers the key is "your talk key".
import { createHash } from 'node:crypto';
import { lstatSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { labelForEvdev } from '../../../web/src/platform/desktop/evdev.ts';
import { windowsKeys } from '../../../web/src/platform/desktop/windows-keys.ts';
import type { NativeTalkKey } from '../../../web/src/platform/desktop/bridge.ts';
import type { MainLog } from '../diagnostics.ts';
import type { TalkBindingRead } from './oneshot.ts';

// A larger file is told apart by its size and time, not by its bytes.
const MAX_HASHED_BYTES = 64 * 1024;

const MISSING = 'missing';

// What the view says of the saved key: its name, or why it has none, or
// nothing where no key is set.
export type SavedTalkKey = Omit<NativeTalkKey, 'session'>;

// fingerprint tells one voice.toml in dir from another: by its bytes, and by
// the owner and the mode, which the helper checks too. A session's snapshot is
// a hard link of the file and has the same one.
export function fingerprint(dir: string): string {
  const file = join(dir, 'voice.toml');
  try {
    const st = lstatSync(file);
    const kept = `${String(st.uid)}:${String(st.mode)}`;
    if (st.isFile() && st.size <= MAX_HASHED_BYTES) {
      try {
        return `${kept}:${createHash('sha256').update(readFileSync(file)).digest('hex')}`;
      } catch {
        // Not readable: told apart as below.
      }
    }
    return `${kept}:${String(st.ino)}:${String(st.size)}:${String(st.mtimeMs)}`;
  } catch {
    return MISSING;
  }
}

// labelForBinding is the name of a binding as `config get` prints it, from the
// closed key tables, or undefined with no row.
export function labelForBinding(binding: string): string | undefined {
  return windowsKeys.find((key) => key.value === binding)?.label ?? labelForEvdev(Number(binding));
}

export class TalkKeyName {
  #answer: { readonly of: string; readonly saved: SavedTalkKey } | null = null;
  #running: Promise<void> | null = null;
  #again = false;
  #told: () => void = () => undefined;

  constructor(private readonly dir: string, private readonly read: (dir: string) => Promise<TalkBindingRead>, private readonly log: MainLog) {}

  // onAnswer names the one listener told each time the helper was asked.
  onAnswer(told: () => void): void {
    this.#told = told;
  }

  // of is the name of the talk key in the voice.toml with this fingerprint.
  of(print: string): string | undefined {
    return this.#answer?.of === print ? this.#answer.saved.saved : undefined;
  }

  // saved is what is known of the key the next session will have.
  saved(): SavedTalkKey {
    const now = fingerprint(this.dir);
    if (now === MISSING) return {};
    return this.#answer?.of === now ? this.#answer.saved : { state: 'unknown' };
  }

  // refresh asks the helper if voice.toml is not the one it answered for, or if
  // it refused that one: the reason may be the directory's. One run at a time; a call during a run is answered by one more after it.
  refresh(): Promise<void> {
    if (this.#running !== null) {
      this.#again = true;
      return this.#running;
    }
    this.#running = this.#answerAll().finally(() => {
      this.#running = null;
    });
    return this.#running;
  }

  async #answerAll(): Promise<void> {
    await this.#ask();
    if (!this.#again) return;
    this.#again = false;
    await this.#answerAll();
  }

  async #ask(): Promise<void> {
    const before = fingerprint(this.dir);
    if (before === MISSING || (before === this.#answer?.of && this.#answer.saved.state !== 'refused')) return;
    const read = await this.read(this.dir);
    // An answer about a file replaced meanwhile belongs to neither.
    if (fingerprint(this.dir) === before) {
      if (read.ok) {
        const label = read.binding === undefined ? undefined : labelForBinding(read.binding);
        const named: SavedTalkKey = label === undefined ? { state: 'unnamed' } : { saved: label };
        this.#answer = { of: before, saved: read.binding === undefined ? {} : named };
        this.log('voice: config get: read', { ring: true });
      } else if (read.error === 'refused') {
        this.#answer = { of: before, saved: { state: 'refused' } };
      }
    }
    this.#told();
  }
}
