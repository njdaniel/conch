import { describe, expect, it } from 'vitest';

import { restarter } from '../../main/restart.ts';

describe('restarter', () => {
  it('schedules the relaunch, then takes the clean quit path', () => {
    const calls: string[] = [];
    restarter({ quitting: () => false, relaunch: () => calls.push('relaunch'), quit: () => calls.push('quit') })();
    expect(calls).toEqual(['relaunch', 'quit']);
  });

  it('does nothing once the app is already quitting', () => {
    const calls: string[] = [];
    restarter({ quitting: () => true, relaunch: () => calls.push('relaunch'), quit: () => calls.push('quit') })();
    expect(calls).toEqual([]);
  });
});
