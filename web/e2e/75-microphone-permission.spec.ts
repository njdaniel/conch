// The microphone's permission taken away and given back during a call (issue
// #3565): alice speaks with her camera on, and the operator mutes her for
// everyone and lifts it again, through conchd's routes (issue #3607), which
// write her permission in the pinned LiveKit. Bob, a second person on a page of
// his own, measures what arrives. What a share's claim and its end write is
// written straight to LiveKit through its server API, without conchd.
//
// What it asserts: with the camera allowed and the microphone not, her tone
// ends at bob, her camera's frames go on arriving, LiveKit lists her camera
// alone, her page says a moderator muted her and never that it is sending, and
// nothing on it holds the microphone any more. Given back, LiveKit has her microphone,
// muted: the key she held throughout sends nothing, and a fresh press is
// heard, with no new join. A permission that only concerns a share does not
// break into her speech.
//
// Alice's microphone is a synthetic tone (synthetic-mic.ts) and the camera is
// Chromium's fake one. Without Docker it fails when CI is set and is skipped
// otherwise, as in 10-voice.
//
// What it does not prove: a real microphone and the browser's own indicator
// (it reads the state of every capture and copy of one instead), another
// browser, or a share claimed for real.
import type { Page } from '@playwright/test';
import { expect, sendingText, test } from './fixtures';
import { answered } from './livekit-admin';
import { enter, expectClean, inbound, joinVoice, leave, type Someone } from './people';
import { floorOf, recordHeard, syntheticMicrophone, toneLevels, tracksAt } from './synthetic-mic';
import { dockerAvailable, startVoiceWorld, type VoiceWorld } from './voice-world';
import { loadWorld } from './world';

// The tone, and the levels that say it is heard: 65-who-hears-whom's.
const tones = [450] as const;
const marginDb = 20;
const minFloorDb = -60;

const voiceRegion = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });

// Installed after the synthetic microphone: keeps every audio track the page
// captures and every copy it makes of one, and each change of the indicator's
// words (.voice-tx).
const watchMicrophone = () => {
  const w = window as unknown as { __mics: MediaStreamTrack[]; __said: string[] };
  w.__mics = [];
  w.__said = [];
  const devices = navigator.mediaDevices;
  const original = devices.getUserMedia.bind(devices);
  devices.getUserMedia = async (constraints?: MediaStreamConstraints) => {
    const stream = await original(constraints);
    w.__mics.push(...stream.getAudioTracks());
    return stream;
  };
  const prototype = MediaStreamTrack.prototype as { clone: (this: MediaStreamTrack) => MediaStreamTrack };
  const { clone } = prototype;
  prototype.clone = function () {
    const copy = clone.call(this);
    if (copy.kind === 'audio') w.__mics.push(copy);
    return copy;
  };
  let last = '';
  new MutationObserver(() => {
    const text = document.querySelector('.voice-tx')?.textContent ?? '';
    if (text === last) return;
    last = text;
    w.__said.push(text);
  }).observe(document, { subtree: true, childList: true, characterData: true });
};
const capturesOpen = (page: Page) => page.evaluate(() => (window as unknown as { __mics: MediaStreamTrack[] }).__mics.filter((t) => t.readyState === 'live').length);
// What the indicator has said since the last call.
const said = (page: Page) => page.evaluate(() => (window as unknown as { __said: string[] }).__said.splice(0));

test.describe('the microphone\'s permission during a call', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({}, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('browser voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; the browser voice suite needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    // Members may turn a camera on, as in 44-camera.
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    expect(read.status).toBe(200);
    const { revision } = JSON.parse(read.text) as { revision: number };
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', {
      revision,
      changes: [
        { permission: 'use_camera', role: 'operator', granted: true },
        { permission: 'use_camera', role: 'member', granted: true },
      ],
    });
    expect(put.status, put.text).toBe(200);
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  test('taken away, the sound ends and the camera goes on; given back, a fresh press is heard without rejoining', async ({ browser }) => {
    const people: Someone[] = [];
    try {
      const alice = await enter(browser, vw, vw.alice, {
        before: async (page) => {
          await page.addInitScript(syntheticMicrophone, { frequency: tones[0], on: true });
          await page.addInitScript(watchMicrophone);
        },
      });
      people.push(alice);
      const bob = await enter(browser, vw, vw.bob, { before: async (page) => { await page.addInitScript(recordHeard); } });
      people.push(bob);
      let joins = 0;
      alice.page.on('request', (r) => {
        if (r.method() === 'POST' && r.url().endsWith('/voice/session')) joins++;
      });
      await joinVoice(alice, 'Join voice');
      await joinVoice(bob, 'Join voice');
      const voice = voiceRegion(alice.page);
      const indicator = voice.locator('.voice-tx');
      const sources = () => answered(vw.sources(vw.alice));

      // Her camera, which bob opens.
      await voice.getByRole('button', { name: 'Camera', exact: true }).click();
      await expect(voice).toContainText('Sending video', { timeout: 30_000 });
      await voiceRegion(bob.page).getByRole('button', { name: 'Show video (1)' }).click({ timeout: 15_000 });
      const frames = async () => (await inbound(bob.page)).frames;
      await expect.poll(frames, { timeout: 30_000 }).toBeGreaterThan(10);
      const framesGoOn = async () => {
        const before = await frames();
        await expect.poll(frames, { message: "bob gets new frames of alice's camera", timeout: 15_000 }).toBeGreaterThan(before + 10);
      };

      // Bob's floor while nobody talks, and whether he hears her tone over ms.
      const floor = floorOf(await toneLevels(bob.page, tones, 1500), minFloorDb);
      expect(floor, 'something was heard before anyone pressed a key').toBe(minFloorDb);
      const heard = async (ms = 300) => tracksAt(await toneLevels(bob.page, tones, ms), floor, marginDb, 0) > 0;

      await alice.page.getByRole('heading', { name: 'Conch' }).click();
      await alice.page.keyboard.down('Backquote');
      await expect(indicator).toHaveText(sendingText);
      await expect.poll(() => heard(), { timeout: 15_000 }).toBe(true);
      expect(await capturesOpen(alice.page)).toBeGreaterThan(0);

      // A share allowed and withdrawn, as a claim and its end write it: the
      // microphone stays allowed, and she speaks on without a break.
      await said(alice.page);
      const published = await answered(vw.tracks(vw.alice, 'microphone'));
      await vw.allowSources(vw.alice, ['CAMERA', 'MICROPHONE', 'SCREEN_SHARE']);
      expect(await heard(1000)).toBe(true);
      await vw.allowSources(vw.alice, ['CAMERA', 'MICROPHONE']);
      expect(await heard(1000)).toBe(true);
      expect(await said(alice.page), 'the indicator changed').toEqual([]);
      expect(await answered(vw.tracks(vw.alice, 'microphone')), 'her publication').toEqual(published);

      // Taken away, the key still held. By conchd: it would give back a
      // microphone taken in LiveKit alone on its next pass.
      const mute = `/v1/channels/${vw.channel}/voice/participants/${String(vw.alice.id)}/mute`;
      expect((await vw.api(vw.operator, 'PUT', mute)).status).toBe(204);
      await expect(indicator).toHaveText("Muted by a moderator. Others can't hear you.", { timeout: 5_000 });
      await expect.poll(() => heard(), { timeout: 15_000 }).toBe(false);
      expect(await heard(1500), 'her tone after it ended').toBe(false);
      await expect.poll(sources).toEqual(['CAMERA']);
      expect(await capturesOpen(alice.page), 'captures of the microphone still open').toBe(0);
      await framesGoOn();
      // A new press neither sends nor says so.
      await alice.page.keyboard.up('Backquote');
      await alice.page.keyboard.down('Backquote');
      expect(await heard(1500), 'her tone on a press while muted').toBe(false);
      expect((await said(alice.page)).filter((t) => sendingText.test(t)), 'said to be sending while muted').toEqual([]);

      // Given back, the key still held: published, and silent.
      expect((await vw.api(vw.operator, 'DELETE', mute)).status).toBe(204);
      await expect(indicator).toHaveText('You can talk again.', { timeout: 15_000 });
      await expect.poll(sources).toEqual(['CAMERA', 'MICROPHONE']);
      expect(await heard(1500), 'her tone on the key held through both').toBe(false);
      await expect(indicator).not.toHaveText(sendingText);

      // A fresh press is heard, with no new join.
      await alice.page.keyboard.up('Backquote');
      await alice.page.keyboard.down('Backquote');
      await expect(indicator).toHaveText(sendingText);
      await expect.poll(() => heard(), { timeout: 15_000 }).toBe(true);
      await alice.page.keyboard.up('Backquote');
      await expect.poll(() => heard(), { timeout: 15_000 }).toBe(false);
      await framesGoOn();
      expect(joins, 'sessions alice asked for').toBe(1);

      for (const p of people) await expectClean(vw, p);
    } finally {
      for (const p of people) await leave(p);
    }
  });
});
