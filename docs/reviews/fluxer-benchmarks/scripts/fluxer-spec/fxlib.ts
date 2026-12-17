// Shared helpers for the Fluxer side of B9/B10 (issue #3013), inside bench3013-fluxer only.
// Launches the official Fluxer desktop build on the private bus and keyring from
// ./bench-keyring.ts (its HOME and XDG directories are throwaway), with Chromium's
// --remote-debugging-port (Fluxer's own scripts/release-check.mjs drives it the same way).
import { spawn, type ChildProcess } from 'node:child_process';
import { chromium, type Browser, type Page } from '@playwright/test';

export const FLUXER = process.env['BENCH_FLUXER'] ?? '/home/bench/fxdl/Fluxer-2026.1213.22759-linux-x64/fluxer';

export interface App { child: ChildProcess; browser: Browser; output: () => string; stop: () => Promise<void> }

export async function launchFluxer(env: Record<string, string>): Promise<App> {
  const child = spawn(FLUXER, ['--remote-debugging-port=0', '--fluxer-disable-module-updates', '--fluxer-disable-update-check'], { env: { ...env, DISPLAY: process.env['DISPLAY'] ?? ':99', XAUTHORITY: process.env['XAUTHORITY'] ?? '' }, stdio: ['ignore', 'pipe', 'pipe'] });
  let text = '';
  child.stdout?.setEncoding('utf8').on('data', (c: string) => { text += c; });
  child.stderr?.setEncoding('utf8').on('data', (c: string) => { text += c; });
  const closed = new Promise<void>((r) => child.once('close', () => r()));
  let url = '';
  for (let n = 0; n < 600 && url === ''; n++) {
    url = /DevTools listening on (ws:\/\/127\.0\.0\.1:\d+\/devtools\/browser\/[0-9a-f-]+)/.exec(text)?.[1] ?? '';
    if (url === '') await new Promise((r) => setTimeout(r, 100));
  }
  if (url === '') throw new Error(`no DevTools line; output:\n${text.slice(-3000)}`);
  await new Promise((r) => setTimeout(r, 3_000));
  const http = url.replace(/^ws:\/\/([^/]+)\/.*$/u, 'http://$1');
  const browser = await chromium.connectOverCDP(http, { timeout: 120_000 });
  return {
    child, browser, output: () => text,
    stop: async () => {
      await browser.close().catch(() => undefined);
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGTERM');
        const t = setTimeout(() => child.kill('SIGKILL'), 8_000);
        await closed;
        clearTimeout(t);
      }
    },
  };
}

// The app's main window page (not DevTools, not a blank helper page).
export async function mainPage(browser: Browser, ms = 60_000): Promise<Page> {
  const deadline = Date.now() + ms;
  while (Date.now() < deadline) {
    for (const p of browser.contexts().flatMap((c) => c.pages())) {
      const u = p.url();
      if (!p.isClosed() && u !== '' && !u.startsWith('devtools') && u !== 'about:blank') return p;
    }
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error('no Fluxer window');
}
