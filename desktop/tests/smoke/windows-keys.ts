// Real key presses on Windows (issue #3784), as xvfb.ts has them on a virtual X
// server: a key sent over DevTools goes straight to the page, but Escape in full
// screen is the browser process's. Windows gives a program no display of its
// own, so the key goes to the desktop the tests run on, and only once the app's
// window is in front of it: it is for CI's throwaway computer.
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createInterface } from 'node:readline';

import type { VirtualDisplay } from './xvfb.ts';

// One PowerShell for all presses: starting it takes longer than a test may
// wait. Each line it reads is a process id; it answers True when that app was
// in front and got the key.
const SCRIPT = `
$shell = New-Object -ComObject WScript.Shell
while ($null -ne ($id = [Console]::In.ReadLine())) {
  $front = $shell.AppActivate([int]$id)
  if ($front) { $shell.SendKeys('{ESC}') }
  [Console]::Out.WriteLine($front)
}`;

export function windowsDesktop(): VirtualDisplay {
  const shell = spawn('powershell', ['-NoProfile', '-NonInteractive', '-Command', SCRIPT], { stdio: ['pipe', 'pipe', 'inherit'], windowsHide: true });
  const answers = createInterface({ input: shell.stdout });
  return {
    env: {},
    args: [],
    press: async (_key, pid) => {
      if (pid === undefined) throw new Error('the app has no pid');
      const answer = once(answers, 'line', { signal: AbortSignal.timeout(20_000) }) as Promise<[string]>;
      shell.stdin.write(`${String(pid)}\n`);
      const [front] = await answer;
      if (front.trim() !== 'True') throw new Error('the app’s window could not be brought to the front, so no key was pressed');
    },
    stop: async () => {
      const exited = once(shell, 'exit');
      shell.stdin.end();
      await exited;
    },
  };
}
