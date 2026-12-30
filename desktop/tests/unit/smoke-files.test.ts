// The smoke specs' walk over a data root (tests/smoke/files.ts, issue #3102).
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { listFiles, readEveryFile } from '../smoke/files.ts';

const SECRET = 'the secret';

let root: string;
beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), 'conch-smoke-files-'));
});
afterEach(() => {
  rmSync(root, { recursive: true, force: true });
});

// Walks root, running before(path) ahead of each read, and returns the names
// of the files that held the secret.
function holdingSecret(before: (path: string) => void = () => undefined): string[] {
  const found = new Set<string>();
  readEveryFile(
    root,
    (path, bytes) => {
      if (bytes.includes(SECRET)) found.add(path);
    },
    (path) => {
      before(path);
      return readFileSync(path);
    },
  );
  return [...found];
}

const once = (change: () => void): (() => void) => {
  let done = false;
  return () => {
    if (!done) change();
    done = true;
  };
};

describe('walking a data root that is changing', () => {
  it('reads every file in every directory and lists the same ones', () => {
    mkdirSync(join(root, 'sub'));
    writeFileSync(join(root, 'sub', 'a'), SECRET);
    writeFileSync(join(root, 'b'), 'nothing');
    expect(holdingSecret()).toEqual([join(root, 'sub', 'a')]);
    expect(listFiles(root).sort()).toEqual([join(root, 'b'), join(root, 'sub', 'a')]);
  });

  it('passes over a file removed between listing and reading', () => {
    writeFileSync(join(root, 'tmp'), 'x');
    writeFileSync(join(root, 'kept'), SECRET);
    const remove = once(() => {
      rmSync(join(root, 'tmp'));
    });
    expect(holdingSecret(remove)).toEqual([join(root, 'kept')]);
  });

  it('passes over a directory removed between listing and reading', () => {
    mkdirSync(join(root, 'sub'));
    writeFileSync(join(root, 'sub', 'tmp'), SECRET);
    const remove = once(() => {
      rmSync(join(root, 'sub'), { recursive: true });
    });
    expect(holdingSecret(remove)).toEqual([]);
  });

  it('finds the secret in a file renamed between listing and reading', () => {
    writeFileSync(join(root, 'state.tmp'), SECRET);
    const rename = once(() => {
      renameSync(join(root, 'state.tmp'), join(root, 'state'));
    });
    expect(holdingSecret(rename)).toEqual([join(root, 'state')]);
  });

  it('reads a file that appeared after the listing', () => {
    writeFileSync(join(root, 'a'), 'nothing');
    const add = once(() => {
      writeFileSync(join(root, 'late'), SECRET);
    });
    expect(holdingSecret(add)).toEqual([join(root, 'late')]);
  });

  it('fails on a file it may not read', () => {
    writeFileSync(join(root, 'locked'), SECRET);
    chmodSync(join(root, 'locked'), 0o000);
    expect(() => holdingSecret()).toThrow(/EACCES/u);
  });

  it('fails on a root that is not there', () => {
    rmSync(root, { recursive: true });
    expect(() => holdingSecret()).toThrow(/ENOENT/u);
    expect(() => listFiles(root)).toThrow(/ENOENT/u);
  });

  it('gives up on a directory that never settles, and says so', () => {
    writeFileSync(join(root, '0'), 'x');
    let n = 0;
    const churn = (path: string): void => {
      n += 1;
      renameSync(path, join(root, String(n)));
    };
    expect(() => holdingSecret(churn)).toThrow(`${root} never settled`);
  }, 30_000);
});
