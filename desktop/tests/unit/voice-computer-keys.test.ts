// The adoption of the computer's keys (issue #2632): tried once before the
// key directory is first used, and again only if it never ran.
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';

import type { VoiceSaveResult } from '../../../web/src/platform/desktop/bridge.ts';
import { createKeysAdoption } from '../../main/voice/computer-keys.ts';
import { OneShot } from '../../main/voice/oneshot.ts';

function rig(answers: VoiceSaveResult[]): { adopt: ReturnType<typeof createKeysAdoption>; runs: (readonly string[])[] } {
  const runs: (readonly string[])[] = [];
  const adopt = createKeysAdoption((from) => {
    runs.push(from);
    return Promise.resolve(answers.shift() ?? { ok: true });
  });
  return { adopt, runs };
}

describe('the adoption of the computer\'s keys', () => {
  it('does not start adoption for an overtaken caller or reserve its profile order', async () => {
    const r = rig([]);
    await r.adopt(['/nonexistent/a', '/nonexistent/b'], () => false);
    await r.adopt(['/nonexistent/b', '/nonexistent/a']);
    expect(r.runs).toEqual([['/nonexistent/b', '/nonexistent/a']]);
  });

  it('lets a current caller waiting on a cancelled run adopt with its own profile first', async () => {
    let finish: (result: VoiceSaveResult) => void = () => undefined;
    const pending = new Promise<VoiceSaveResult>((resolve) => { finish = resolve; });
    const runs: (readonly string[])[] = [];
    const adopt = createKeysAdoption((dirs) => {
      runs.push(dirs);
      return runs.length === 1 ? pending : Promise.resolve({ ok: true });
    });
    const first = adopt(['/nonexistent/a', '/nonexistent/b']);
    const second = adopt(['/nonexistent/b', '/nonexistent/a']);
    finish({ ok: false, error: 'cancelled' });
    await Promise.all([first, second]);
    expect(runs).toEqual([['/nonexistent/a', '/nonexistent/b'], ['/nonexistent/b', '/nonexistent/a']]);
  });

  it('checks the adoption fence after locating the helper, immediately before spawn', async () => {
    const dir = mkdtempSync(join(tmpdir(), 'conch-adoption-fence-'));
    try {
      writeFileSync(join(dir, 'conch-voice'), '', { mode: 0o700 });
      let current = true;
      const spawn = vi.fn(() => { throw new Error('unexpected spawn'); });
      const oneShot = new OneShot({
        resources: dir,
        env: {},
        log: () => undefined,
        spawn,
        find: { platform: 'linux', ancestorStat: () => {
          current = false;
          return Promise.resolve({ uid: 0, gid: 0, mode: 0o700, isDirectory: () => true });
        } },
      });
      expect(await oneShot.adoptKeys(dir, ['/nonexistent/profiles/a'], () => current)).toEqual({ ok: false, error: 'cancelled' });
      expect(spawn).not.toHaveBeenCalled();
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it('runs once, with the directories of the first caller, however many wait on it', async () => {
    const r = rig([]);
    await Promise.all([r.adopt(['/nonexistent/a', '/nonexistent/b']), r.adopt(['/nonexistent/b']), r.adopt([])]);
    await r.adopt(['/nonexistent/c']);
    expect(r.runs).toEqual([['/nonexistent/a', '/nonexistent/b']]);
  });

  it.each(['failed', 'unsupported', 'timed-out', 'not-installed'] as const)('a refused adoption (%s) is not tried again, and the caller goes on', async (error) => {
    const r = rig([{ ok: false, error }]);
    await r.adopt(['/nonexistent/a']);
    await r.adopt(['/nonexistent/a']);
    expect(r.runs).toHaveLength(1);
  });

  it.each(['busy', 'cancelled'] as const)('one that never ran (%s) is tried again by the next caller', async (error) => {
    const r = rig([{ ok: false, error }]);
    await r.adopt(['/nonexistent/a']);
    await r.adopt(['/nonexistent/b']);
    await r.adopt(['/nonexistent/c']);
    expect(r.runs).toEqual([['/nonexistent/a'], ['/nonexistent/b']]);
  });
});
