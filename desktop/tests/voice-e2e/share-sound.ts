// Waits for a share's sound to reach the watcher (#3401).
//
// The picture and the sound of a Linux share are two publications of two
// clients: the app sends the picture, the voice helper sends the sound. The
// sharer's strip says "Sound: ..." once the helper's publish is answered; the
// watcher gets the track some time after that. Changing between all apps and
// one app ends the sound's publication and starts another, because the consent
// changes, so the watcher then keeps the old track for a moment, may have none,
// and gets the new one.
import { setTimeout as delay } from 'node:timers/promises';
import type { Page } from '@playwright/test';

// The sharer has confirmed the sound by the time a test waits, so this covers
// only its way to the watcher.
export const shareSoundWaitMs = 10_000;

// Waits until the watcher holds the share's sound track and returns which one.
// With `after`, the one an earlier call returned, it waits for the next one.
// A share whose sound never comes fails here, with the time waited; a track
// that came and carries no tone fails later, in the measurement. A track that
// goes away afterwards is not waited for again: readShareTones fails.
export async function shareSoundArrived(page: Page, { after, timeout = shareSoundWaitMs }: { readonly after?: string; readonly timeout?: number } = {}): Promise<string> {
  const started = performance.now();
  for (;;) {
    const track = await page.evaluate(() => {
      const audio = document.querySelector<HTMLAudioElement>('[aria-label="Shared screen"] audio');
      const held = audio?.srcObject instanceof MediaStream ? audio.srcObject.getAudioTracks()[0] : undefined;
      if (held === undefined) return undefined;
      // WebRTC can hand a later publication the same track object, so its id
      // alone does not say which one this is: count its arrivals too.
      const { voiceTestArrivals } = window as Window & { voiceTestArrivals?: WeakMap<MediaStreamTrack, number> };
      return `${held.id}/${String(voiceTestArrivals?.get(held) ?? 0)}`;
    });
    const waited = performance.now() - started;
    if (track !== undefined && track !== after) {
      // In the job's log, so that a sound that comes later and later is seen.
      console.log(`share sound: ${after === undefined ? 'the' : 'a new'} track was there after ${(waited / 1_000).toFixed(1)} s`);
      return track;
    }
    if (waited >= timeout) {
      const seconds = (waited / 1_000).toFixed(1);
      throw new Error(track === undefined
        ? `The share's sound never reached the watcher: no share audio track after ${seconds} s`
        : `The share's new sound never reached the watcher: after ${seconds} s it still holds the track from before the change`);
    }
    await delay(50);
  }
}
