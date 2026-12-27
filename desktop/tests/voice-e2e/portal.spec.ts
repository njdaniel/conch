// The rig's own portal backend must survive a share that starts while a Wayland
// event is pending (#3442; the reason is in openPattern). Input: the session of
// scripts/ci-wayland-session.sh. This stops the backend for a moment so that the
// event and the request always arrive together. Without openPattern's title
// events it then hangs every time.
import { execFile, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { expect, test } from '@playwright/test';

import { openPattern } from './harness.ts';

const run = promisify(execFile);
const backend = 'org.freedesktop.impl.portal.desktop.wlr';
const portal = '/org/freedesktop/portal/desktop';
const screenCast = 'org.freedesktop.impl.portal.ScreenCast';

const busctl = (...args: string[]) => run('busctl', ['--user', '--timeout=3', ...args]);
const outputScale = (scale: string) => run('swaymsg', ['-q', 'output', 'HEADLESS-1', 'scale', scale]);

test('the portal backend answers after a share starts beside a pending Wayland event', async () => {
  const name = `conch_e2e_${randomBytes(4).toString('hex')}`;
  const pattern = await openPattern();
  try {
    const { stdout } = await busctl('call', 'org.freedesktop.DBus', '/org/freedesktop/DBus', 'org.freedesktop.DBus', 'GetConnectionUnixProcessID', 's', backend);
    const pid = Number(stdout.trim().split(' ')[1]);
    expect(pid, 'the backend is running').toBeGreaterThan(1);
    for (let round = 1; round <= 3; round++) {
      const session = `${portal}/session/${name}/s${String(round)}`;
      const request = (step: string) => `${portal}/request/${name}/${step}${String(round)}`;
      await busctl('call', backend, portal, screenCast, 'CreateSession', 'oosa{sv}', request('create'), session, '', '0');
      await busctl('call', backend, portal, screenCast, 'SelectSources', 'oosa{sv}', request('select'), session, '', '1', 'types', 'u', '1');
      process.kill(pid, 'SIGSTOP');
      let started: Promise<unknown>;
      try {
        await outputScale('2');
        await outputScale('1');
        const start = spawn('busctl', ['--user', '--timeout=8', 'call', backend, portal, screenCast, 'Start', 'oossa{sv}', request('start'), session, '', '', '0'], { stdio: 'ignore' });
        started = once(start, 'close');
        await delay(300);
      } finally {
        process.kill(pid, 'SIGCONT');
      }
      expect(await started, `round ${String(round)}: the share starts`).toEqual([0, null]);
      const answered = await busctl('get-property', backend, portal, screenCast, 'version').then(() => true, () => false);
      // Free a hung backend, so that it fails this test and not the ones after it.
      if (!answered) { await outputScale('2'); await outputScale('1'); }
      expect(answered, `round ${String(round)}: the backend still answers once the share has started`).toBe(true);
      await busctl('call', backend, session, 'org.freedesktop.impl.portal.Session', 'Close');
    }
  } finally {
    // The specs after this one measure the picture at scale 1.
    try {
      await outputScale('1');
    } finally {
      await pattern.close();
    }
  }
});
