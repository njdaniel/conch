// Walks over a data root for the smoke specs (issue #3102). Input: a
// directory the running app may be changing. Output: its regular files, and
// their bytes. It owns nothing and changes nothing.
//
// The app writes some files under a temporary name and renames them, so a
// listed file can be gone when it is read (ENOENT). Skipping it would let its
// content live on, unlooked at, under the final name. So a walk is repeated
// until a whole pass saw nothing disappear and found no new name after it.
// Every other error is thrown at once.
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const ATTEMPTS = 50;
const PAUSE_MS = 100;

function gone(error: unknown): boolean {
  return error instanceof Error && 'code' in error && error.code === 'ENOENT';
}

interface Listing {
  readonly files: string[];
  // A directory disappeared between being listed and being read.
  readonly lost: boolean;
}

// A missing root is an error, not an empty tree.
function list(dir: string): Listing {
  const files: string[] = [];
  let lost = false;
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      try {
        const inner = list(path);
        files.push(...inner.files);
        lost ||= inner.lost;
      } catch (error) {
        if (!gone(error)) throw error;
        lost = true;
      }
    } else if (entry.isFile()) files.push(path);
  }
  return { files, lost };
}

// Runs pass until it says the tree held still, or gives up and throws.
function settled(root: string, pass: () => string[] | null): string[] {
  for (let attempt = 0; attempt < ATTEMPTS; attempt += 1) {
    const files = pass();
    if (files !== null) return files;
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, PAUSE_MS);
  }
  throw new Error(`${root} never settled: files kept disappearing or appearing in ${String(ATTEMPTS)} passes over it`);
}

export function listFiles(root: string): string[] {
  return settled(root, () => {
    const { files, lost } = list(root);
    return lost ? null : files;
  });
}

// Calls visit with every file's bytes. A file may be visited more than once.
// read is replaced only by this helper's own tests.
export function readEveryFile(root: string, visit: (path: string, bytes: Buffer) => void, read: (path: string) => Buffer = (path) => readFileSync(path)): string[] {
  return settled(root, () => {
    const before = list(root);
    let lost = before.lost;
    for (const file of before.files) {
      let bytes: Buffer;
      try {
        bytes = read(file);
      } catch (error) {
        if (!gone(error)) throw error;
        lost = true;
        continue;
      }
      visit(file, bytes);
    }
    // A name that appeared meanwhile has not been looked at.
    const after = list(root);
    const seen = new Set(before.files);
    return lost || after.lost || after.files.some((file) => !seen.has(file)) ? null : before.files;
  });
}
