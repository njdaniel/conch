import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

describe('desktop test quarantine', () => {
  it('skips a listed test and runs an unlisted test in the same file', () => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-quarantine-'));
    try {
      const output = join(dir, 'report.json');
      const result = spawnSync(process.execPath, [
        join('node_modules', 'vitest', 'vitest.mjs'),
        'run',
        'tests/unit/quarantine-target.test.ts',
        '--reporter=json',
        `--outputFile=${output}`,
      ], {
        cwd: join(import.meta.dirname, '..', '..'),
        env: {
          ...process.env,
          CONCH_QUARANTINE_DESKTOP_VITEST: 'tests/unit/quarantine-target.test.ts > quarantine target > listed',
        },
        encoding: 'utf8',
        timeout: 30_000,
      });
      expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
      const report = JSON.parse(readFileSync(output, 'utf8')) as {
        numTotalTests: number;
        numPassedTests: number;
        numFailedTests: number;
        numPendingTests: number;
      };
      expect(report.numTotalTests).toBe(2);
      expect(report.numPassedTests).toBe(1);
      expect(report.numFailedTests).toBe(0);
      expect(report.numPendingTests).toBe(1);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }, 40_000);
});
