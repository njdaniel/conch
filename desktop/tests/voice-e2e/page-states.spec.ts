// page-states.ts in a real browser page, without LiveKit or a desktop app.
import { readFile } from 'node:fs/promises';
import { expect, test } from '@playwright/test';

import { recordStates, saveStates, type PageState } from './page-states.ts';

test('a page\'s voice line, share line and connections are kept with their times', async ({ page }, info) => {
  await page.evaluate(recordStates);
  await page.evaluate(async () => {
    const show = async (html: string): Promise<void> => {
      document.body.innerHTML = html;
      await new Promise((done) => setTimeout(done, 250));
    };
    await show('<p class="voice-phase">Connecting · #general</p>');
    await show('<p class="voice-phase">Connected · #general</p><p class="sharing-note">Starting your screen share…</p>');
    // Two real connections to each other.
    const [one, two] = [new RTCPeerConnection(), new RTCPeerConnection()];
    one.onicecandidate = ({ candidate }) => { void two.addIceCandidate(candidate); };
    two.onicecandidate = ({ candidate }) => { void one.addIceCandidate(candidate); };
    one.createDataChannel('x');
    const connected = new Promise<void>((done) => { one.onconnectionstatechange = () => { if (one.connectionState === 'connected') done(); }; });
    await one.setLocalDescription();
    if (one.localDescription !== null) await two.setRemoteDescription(one.localDescription);
    await two.setLocalDescription();
    if (two.localDescription !== null) await one.setRemoteDescription(two.localDescription);
    await connected;
    one.close();
    // Nobody listens there: the signal connection fails at once.
    await new Promise((done) => { new WebSocket('ws://127.0.0.1:9/rtc?access_token=fake-secret-value').onclose = done; });
    await show('');
  });
  await saveStates(info, { watcher: page, desktop: undefined });
  const text = await readFile(info.outputPath('page-states.json'), 'utf8');
  expect(text).not.toContain('fake-secret-value');
  const { pages, load } = JSON.parse(text) as { pages: { watcher: PageState[]; desktop: string }; load: number[] };
  expect(load).toHaveLength(3);
  expect(pages.desktop).toBe('never opened');
  const of = (what: string) => pages.watcher.filter((entry) => entry.what === what).map(({ state }) => state);
  expect(of('voice')).toEqual(['Connecting · #general', 'Connected · #general', '(gone)']);
  expect(of('share')).toEqual(['Starting your screen share…', '(gone)']);
  expect(of('peer 1')).toEqual(['made', 'connecting', 'connected', 'closed by the page']);
  expect(of('signal 1')).toEqual(['made', 'closed 1006']);
  const times = pages.watcher.map(({ at }) => Date.parse(at));
  expect(times).toEqual([...times].sort((a, b) => a - b));
  expect((times.at(-1) ?? 0) - (times[0] ?? 0)).toBeGreaterThan(400);
});
