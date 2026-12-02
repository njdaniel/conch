import { describe, expect, it } from 'vitest';

import { quitter } from '../../main/quit-action.ts';

describe('quitter', () => {
  it('takes the clean quit path, and never relaunches', () => {
    const calls: string[] = [];
    quitter({ quitting: () => false, quit: () => calls.push('quit') })();
    expect(calls).toEqual(['quit']);
  });

  it('does nothing once the app is already quitting', () => {
    const calls: string[] = [];
    quitter({ quitting: () => true, quit: () => calls.push('quit') })();
    expect(calls).toEqual([]);
  });
});
