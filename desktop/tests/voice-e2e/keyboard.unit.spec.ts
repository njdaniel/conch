// keyboard.ts's guards for the machine it runs on (issue #2638), without
// uinput, sudo or udev: who may run it, and taking back exactly what a run
// wrote. The undo script is run as this user on files in a temporary
// directory.
import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { expect, test } from '@playwright/test';

import { OPT_IN, UNDO_SCRIPT, allowedHere, appRulesUndo, sha256, trackAppRules, type Undo } from './keyboard.ts';

test('only a GitHub Actions runner or the throwaway-VM opt-in may run it', () => {
  expect(allowedHere({ GITHUB_ACTIONS: 'true' })).toBe(true);
  expect(allowedHere({ [OPT_IN]: '1' })).toBe(true);
  expect(allowedHere({})).toBe(false);
  expect(allowedHere({ CI: 'false' })).toBe(false);
  expect(allowedHere({ CI: 'true' })).toBe(false);
  expect(allowedHere({ CI: '1' })).toBe(false);
  expect(allowedHere({ GITHUB_ACTIONS: 'false' })).toBe(false);
  expect(allowedHere({ GITHUB_ACTIONS: '1' })).toBe(false);
  expect(allowedHere({ [OPT_IN]: 'true' })).toBe(false);
  expect(allowedHere({ [OPT_IN]: '0' })).toBe(false);
});

const lineA = 'ACTION!="remove", SYMLINK=="input/by-id/conch-ptt-e2e-a-event-kbd", RUN+="a"';
const lineB = 'ACTION!="remove", SYMLINK=="input/by-id/conch-ptt-e2e-b-event-kbd", RUN+="b"';

test('the app rules file is taken back only as this run left it', () => {
  // Never touched by this run: nothing, whatever is there now.
  expect(appRulesUndo(null, `${lineA}\n`)).toEqual({ kind: 'none' });
  // Created by the shown commands, unchanged since: deleted.
  const created = trackAppRules(null, null, `\n${lineA}\n`);
  expect(appRulesUndo(created, `\n${lineA}\n`)).toEqual({ kind: 'delete', expected: sha256(`\n${lineA}\n`) });
  // Created, then another writer added to it: left as it is.
  expect(appRulesUndo(created, `\n${lineA}\n# theirs\n`).kind).toBe('foreign');
  // Gone since: nothing to delete, and nothing else is touched.
  expect(appRulesUndo(created, null).kind).toBe('foreign');
  // An existing file, two runs of the shown commands: back to exactly what it was, leading newline included.
  const existing = '# existing\n';
  const both = trackAppRules(trackAppRules(null, existing, `${existing}\n${lineA}\n`), `${existing}\n${lineA}\n`, `${existing}\n${lineA}\n\n${lineB}\n`);
  expect(appRulesUndo(both, `${existing}\n${lineA}\n\n${lineB}\n`)).toEqual({ kind: 'write', expected: sha256(`${existing}\n${lineA}\n\n${lineB}\n`), content: existing });
  // Another writer between the two runs: nothing of it is taken back.
  const between = trackAppRules(trackAppRules(null, existing, `${existing}\n${lineA}\n`), `${existing}\n${lineA}\n# theirs\n`, `${existing}\n${lineA}\n# theirs\n\n${lineB}\n`);
  expect(appRulesUndo(between, `${existing}\n${lineA}\n# theirs\n\n${lineB}\n`).kind).toBe('foreign');
  // Shown commands that added nothing (the line was there): nothing.
  expect(appRulesUndo(trackAppRules(null, `${lineA}\n`, `${lineA}\n`), `${lineA}\n`)).toEqual({ kind: 'none' });
});

test('the undo script changes a file only while its bytes are what this run wrote', () => {
  const dir = mkdtempSync(join(tmpdir(), 'conch-ptt-undo-'));
  const run = (path: string, step: Undo): number | null => {
    if (step.kind !== 'delete' && step.kind !== 'write') throw new Error('not a file step');
    const args = ['-I', '-c', UNDO_SCRIPT, path, step.expected, step.kind];
    return spawnSync('python3', args, { input: step.kind === 'write' ? step.content : '', encoding: 'utf8' }).status;
  };
  try {
    const ours = `\n${lineA}\n`;
    const file = join(dir, '70-conch-voice.rules');
    // Another writer's file with the same keyboard lines, not what this run wrote: kept.
    writeFileSync(file, `${lineA}\n${lineB}\n`);
    expect(run(file, { kind: 'delete', expected: sha256(ours) })).toBe(3);
    expect(readFileSync(file, 'utf8')).toBe(`${lineA}\n${lineB}\n`);
    // Exactly what this run wrote: deleted.
    writeFileSync(file, ours);
    expect(run(file, { kind: 'delete', expected: sha256(ours) })).toBe(0);
    expect(existsSync(file)).toBe(false);
    // A rewrite back to the old contents, only while it is unchanged.
    writeFileSync(file, `# existing\n${ours}`);
    expect(run(file, { kind: 'write', expected: sha256(`# existing\n${ours}`), content: '# existing\n' })).toBe(0);
    expect(readFileSync(file, 'utf8')).toBe('# existing\n');
    writeFileSync(file, `# existing\n${ours}# theirs\n`);
    expect(run(file, { kind: 'write', expected: sha256(`# existing\n${ours}`), content: '# existing\n' })).toBe(3);
    expect(readFileSync(file, 'utf8')).toBe(`# existing\n${ours}# theirs\n`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
