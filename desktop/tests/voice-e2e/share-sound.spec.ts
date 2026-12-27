// The wait for a share's sound (#3401), on tracks made in the page: no
// PipeWire, no LiveKit and no capture. An oscillator stands in for the sound.
import { expect, test, type Page } from '@playwright/test';

import { applicationHz, pairSpeakerSamples, readShareTones, toneAmplitudes } from './echo.ts';
import { shareSoundArrived } from './share-sound.ts';
import { keepConnections } from './watcher.ts';

type Stage = Window & {
  // Puts a new track in the share's element after `ms`, in place of the one there.
  arrive: (ms: number, level: number) => void;
  leave: (ms: number) => void;
};

async function stage(page: Page): Promise<void> {
  await page.setContent('<section aria-label="Shared screen"><audio muted></audio></section><button>Play</button>');
  // An AudioContext runs only after the person acted.
  await page.getByRole('button', { name: 'Play' }).click();
  await pairSpeakerSamples(page, () => toneAmplitudes(new Float32Array(16_384)));
  await page.evaluate((hz) => {
    const w = window as unknown as Stage;
    const audio = document.querySelector('audio');
    if (audio === null) throw new Error('no audio element');
    const context = new AudioContext({ sampleRate: 48_000 });
    w.arrive = (ms, level) => {
      setTimeout(() => {
        const tone = new OscillatorNode(context, { frequency: hz });
        const out = context.createMediaStreamDestination();
        tone.connect(new GainNode(context, { gain: level })).connect(out);
        tone.start();
        audio.srcObject = out.stream;
      }, ms);
    };
    w.leave = (ms) => { setTimeout(() => { audio.srcObject = null; }, ms); };
  }, applicationHz);
}

const arrive = (page: Page, ms: number, level = 0.25) => page.evaluate(([ms, level]) => { (window as unknown as Stage).arrive(ms, level); }, [ms, level] as const);
const leave = (page: Page, ms: number) => page.evaluate((ms) => { (window as unknown as Stage).leave(ms); }, ms);
const loudest = async (page: Page) => Math.max(...(await readShareTones(page, 600)).map(({ share }) => share.application));

test('a share sound that reaches the watcher 2 s late is waited for and measured', async ({ page }) => {
  await stage(page);
  await expect(readShareTones(page, 600), 'a measurement does not wait by itself').rejects.toThrow('no decoded share audio track');
  await arrive(page, 2_000);
  await shareSoundArrived(page);
  expect(await loudest(page)).toBeGreaterThan(0.02);
});

test('a share sound that never comes says so and how long it was waited for; a silent one is measured', async ({ page }) => {
  await stage(page);
  await expect(shareSoundArrived(page, { timeout: 2_500 })).rejects.toThrow(/never reached the watcher: no share audio track after \d+\.\d s/);
  await arrive(page, 0, 0);
  await shareSoundArrived(page);
  expect(await loudest(page), 'a track without the tone').toBeLessThan(0.001);
});

test('a share sound that goes away while it is measured fails, and is not waited for again', async ({ page }) => {
  await stage(page);
  await arrive(page, 0);
  await shareSoundArrived(page);
  // The measurement holds the track before the clock for its loss starts.
  const measured = expect(readShareTones(page, 6_000)).rejects.toThrow('went away while the watcher was measuring it');
  await leave(page, 1_500);
  await measured;
  await expect(readShareTones(page, 600)).rejects.toThrow('no decoded share audio track');
});

test('after a change of the sound, the track from before it does not count', async ({ page }) => {
  await stage(page);
  await arrive(page, 0);
  const before = await shareSoundArrived(page);
  await expect(shareSoundArrived(page, { after: before, timeout: 1_000 })).rejects.toThrow('still holds the track from before the change');
  await arrive(page, 1_000);
  expect(await shareSoundArrived(page, { after: before })).not.toBe(before);
});

test('a new publication on a reused WebRTC receiver counts as a new track', async ({ page }) => {
  await page.setContent('<section aria-label="Shared screen"><audio muted></audio></section>');
  await page.evaluate(keepConnections, false);
  // One negotiation: publish a sound, or take the published one down, on the
  // one transceiver, as LiveKit reuses its own.
  await page.evaluate(() => {
    const [from, to] = [new RTCPeerConnection(), new RTCPeerConnection()];
    const audio = document.querySelector('audio');
    to.ontrack = ({ track }) => { if (audio !== null) audio.srcObject = new MediaStream([track]); };
    const track = new AudioContext().createMediaStreamDestination().stream.getAudioTracks()[0];
    if (track === undefined) throw new Error('no track');
    const transceiver = from.addTransceiver(track, { direction: 'inactive' });
    (window as Window & { negotiate?: (publish: boolean) => Promise<void> }).negotiate = async (publish) => {
      transceiver.direction = publish ? 'sendonly' : 'inactive';
      transceiver.sender.setStreams(new MediaStream());
      await from.setLocalDescription();
      if (from.localDescription !== null) await to.setRemoteDescription(from.localDescription);
      await to.setLocalDescription();
      if (to.localDescription !== null) await from.setRemoteDescription(to.localDescription);
    };
  });
  const negotiate = (publish: boolean) => page.evaluate((publish) => (window as Window & { negotiate?: (publish: boolean) => Promise<void> }).negotiate?.(publish), publish);
  await negotiate(true);
  const before = await shareSoundArrived(page);
  await negotiate(false);
  await negotiate(true);
  const next = await shareSoundArrived(page, { after: before });
  expect(next.split('/')[0], 'the receiver was reused').toBe(before.split('/')[0]);
});
