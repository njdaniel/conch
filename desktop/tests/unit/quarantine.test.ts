import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

describe('desktop test quarantine', () => {
  it.each([
    {
      config: 'vitest.config.ts',
      file: 'tests/unit/quarantine-target.test.ts',
      suite: 'quarantine target',
      listed: 'listed',
      unlisted: 'unlisted',
    },
    {
      config: 'vitest.windows.config.ts',
      file: 'tests/unit/after-pack.test.ts',
      suite: 'afterPack',
      listed: 'removes only the Windows default app and tolerates a missing default app',
      unlisted: 'rejects linked resources and preserves the shared default app',
    },
  ])('skips a listed test and runs an unlisted test in the same file ($config)', ({ config, file, suite, listed, unlisted }) => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-quarantine-'));
    try {
      const output = join(dir, 'report.json');
      const result = spawnSync(process.execPath, [
        join('node_modules', 'vitest', 'vitest.mjs'),
        'run',
        file,
        '--config', config,
        '--reporter=json',
        `--outputFile=${output}`,
      ], {
        cwd: join(import.meta.dirname, '..', '..'),
        env: {
          ...process.env,
          CONCH_QUARANTINE_DESKTOP_VITEST: `${file} > ${suite} > ${listed}`,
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
        testResults: { assertionResults: { title: string; status: string }[] }[];
      };
      expect(report.numTotalTests).toBe(2);
      expect(report.numPassedTests).toBe(1);
      expect(report.numFailedTests).toBe(0);
      expect(report.numPendingTests).toBe(1);
      expect(report.testResults.flatMap(({ assertionResults }) =>
        assertionResults.map(({ title, status }) => [title, status]),
      )).toEqual([
        [listed, 'skipped'],
        [unlisted, 'passed'],
      ]);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }, 40_000);

  it('collects the full title of a Windows-only test even when skipped', () => {
    const file = 'tests/unit/voice-windows.test.ts';
    const result = spawnSync(process.execPath, ['tests/listQuarantineTests.ts', file], {
      cwd: join(import.meta.dirname, '..', '..'),
      env: { ...process.env, CONCH_QUARANTINE_DESKTOP_VITEST: '' },
      encoding: 'utf8',
      timeout: 30_000,
    });
    expect(result.status, result.stderr).toBe(0);
    const tests = JSON.parse(result.stdout) as { file: string; name: string }[];
    const names = tests.map(({ name }) => name);
    const title = 'the helper on Windows > the resources prefix is compared without regard to case';
    expect(names).toContain(title);
    expect(names).not.toContain(`${title} again`);
  }, 40_000);
});
