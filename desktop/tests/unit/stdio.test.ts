import { spawnSync } from 'node:child_process';

import { expect, test } from 'vitest';

const stdio = new URL('../../main/stdio.ts', import.meta.url);

test('ignores errors emitted by stdout and stderr', () => {
  const child = spawnSync(process.execPath, ['--input-type=module', '-e', `
    import ${JSON.stringify(stdio.href)};
    process.stdout.emit('error', new Error('stdout failed'));
    process.stderr.emit('error', new Error('stderr failed'));
  `], { encoding: 'utf8' });

  expect(child.stderr).toBe('');
  expect(child.status).toBe(0);
});

test('an uncaught EPIPE from another emitter still fails the process', () => {
  const child = spawnSync(process.execPath, ['--input-type=module', '-e', `
    import ${JSON.stringify(stdio.href)};
    import { EventEmitter } from 'node:events';
    new EventEmitter().emit('error', Object.assign(new Error('other emitter failed'), { code: 'EPIPE' }));
  `], { encoding: 'utf8' });

  expect(child.stderr).toContain('Error: other emitter failed');
  expect(child.status).toBe(1);
});
