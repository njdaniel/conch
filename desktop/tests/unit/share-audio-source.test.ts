// What the Linux share's sound is (issue #2557 and #3184, linux-share-audio.md
// §19, §19.13): all apps but the call and Conch by default, narrowed to one
// application by the person's choice from the helper's own list or by the
// application the profile remembers, and widened again by choosing all apps.
// The consent scope order is the property under test: a change of scope is stop,
// consent, command; a wider capture never runs under a narrower consent.
// The real ShareSound over the fake helper and fake conchd of
// share-audio.support.ts. No network, no browser, no helper process.
import { describe, expect, it } from 'vitest';

import { DOC, consent, expectNeverNarrowedUnasked, rig, settle, trace, type Rig } from './share-audio.support.ts';

// A share whose pick was answered with a source (its name is not passed on: it no
// longer picks the sound).
async function picked(r: Rig): Promise<void> {
  await r.watch();
  r.sound?.captureGranted(DOC);
}

// The helper says the sound is on and what it found.
function helperSays(r: Rig, selection: 'app' | 'no_match' | 'ambiguous' | 'system', apps: string[], app?: string): void {
  r.sup.audio = { state: 'on', muted: false, sources: selection === 'no_match' || selection === 'ambiguous' ? 0 : 1, selection, apps, ...(app === undefined ? {} : { app }) };
  r.sup.emit();
}

const application = (): ReturnType<typeof consent> => consent(undefined, { scope: 'application' });

describe('the default: all apps but the call (#3184)', () => {
  it('records the system_excluding_call consent, then asks the helper for that scope with no window and no app', async () => {
    const r = rig();
    await picked(r);
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    expect(trace(r, 'http:PUT audio', 'helper:capture on')).toEqual(['http:PUT audio', 'helper:capture on']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'system_excluding_call', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ schema: 'conch.voice_control.v5', scope: 'system_excluding_call' }]);
    expect(r.sup.wire[0]).not.toHaveProperty('window');
    expect(r.sup.wire[0]).not.toHaveProperty('app');
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'system' });
    expectNeverNarrowedUnasked(r);
  });

  it('no application name is logged', async () => {
    const r = rig();
    await picked(r);
    await r.sound?.start(DOC);
    helperSays(r, 'system', ['Firefox', 'Spotify']);
    expect(r.logs.join('\n')).not.toMatch(/Firefox|Spotify/);
  });

  it('a helper older than v5 is an old helper: nothing is asked of conchd or the helper', async () => {
    const r = rig({ version: 3 });
    await picked(r);
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: false, error: 'unavailable' });
    expect(r.seen()).toEqual({ choice: 'system_excluding_call', unavailable: 'old-helper' });
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toEqual([]);
  });

  it('every pick starts again from the default, whatever was chosen for the one before', async () => {
    const r = rig();
    await picked(r);
    await r.sound?.start(DOC);
    helperSays(r, 'system', ['Firefox']);
    r.put.push(application());
    expect(await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC)).toEqual({ ok: true });
    // The person chose Firefox: it is remembered, so the next pick starts narrowed...
    expect(r.prefs.app).toBe('firefox');
    r.prefs.app = null;
    await r.sound?.shareEnded(DOC);
    // ...but with nothing remembered a new pick under the same companion is all apps again.
    r.sound?.captureGranted(DOC);
    r.put.push(consent());
    r.sup.wire.length = 0;
    r.sends.length = 0;
    await r.sound?.start(DOC);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'system_excluding_call', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ scope: 'system_excluding_call' }]);
    expect(r.sup.wire[0]).not.toHaveProperty('app');
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'system' });
  });
});

describe('the person’s choice from the strip', () => {
  async function allApps(): Promise<Rig> {
    const r = rig();
    await picked(r);
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    helperSays(r, 'system', ['Firefox', 'Jellyfin Media Player']);
    r.events.length = 0;
    r.sends.length = 0;
    r.sup.wire.length = 0;
    return r;
  }

  it('narrowing to an application the helper listed: the capture stops, the application consent is recorded, and only then the command naming it', async () => {
    const r = await allApps();
    r.put.push(application());
    expect(await r.sound?.source({ kind: 'app', name: 'Jellyfin Media Player' }, DOC)).toEqual({ ok: true });
    // The wider capture never runs under the narrower consent.
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'helper:capture on')).toEqual(['helper:capture off', 'http:PUT audio', 'helper:capture on']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ capturing: false }, { schema: 'conch.voice_control.v5', capturing: true, scope: 'application', app: 'Jellyfin Media Player' }]);
    expect(r.sup.wire[1]).not.toHaveProperty('window');
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'app', name: 'Jellyfin Media Player' });
  });

  it('an application the helper did not list is refused, and nothing is sent', async () => {
    const r = await allApps();
    for (const name of ['Spotify', 'firefox', 'Firefox ', '']) {
      expect(await r.sound?.source({ kind: 'app', name }, DOC), name).toEqual({ ok: false, error: 'not-listed' });
    }
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toEqual([]);
  });

  it('widening to all apps: stop, the system_excluding_call consent, then the command', async () => {
    const r = await allApps();
    r.put.push(application());
    await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC);
    helperSays(r, 'app', ['Firefox', 'mpv'], 'Firefox');
    r.events.length = 0;
    r.sends.length = 0;
    r.sup.wire.length = 0;
    r.put.push(consent());
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'helper:capture on')).toEqual(['helper:capture off', 'http:PUT audio', 'helper:capture on']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'system_excluding_call', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ capturing: false }, { capturing: true, scope: 'system_excluding_call' }]);
    expect(r.sup.wire[1]).not.toHaveProperty('app');
    expect(r.sup.wire[1]).not.toHaveProperty('window');
  });

  it('an application consent that comes back with another scope sends no command and ends the sound', async () => {
    const r = await allApps();
    // The default answer is the system scope: not the one asked for.
    expect(await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC)).toEqual({ ok: false, error: 'failed' });
    await settle();
    expect(trace(r, 'helper:capture on')).toEqual([]);
    // Stopped before the consent was asked, withdrawn once it was refused.
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'http:DELETE audio')).toEqual(['helper:capture off', 'http:PUT audio', 'http:DELETE audio']);
    expect(r.seen()).toEqual({ choice: 'system_excluding_call', unavailable: 'consent-failed' });
  });

  it('nothing is chosen for a share with no sound commanded, or of another document', async () => {
    const r = rig();
    await picked(r);
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: false, error: 'not-running' });
    await r.sound?.start(DOC);
    helperSays(r, 'system', ['Firefox']);
    expect(await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC + 1)).toEqual({ ok: false, error: 'not-running' });
    expect(r.sup.targets).toHaveLength(1);
  });

  it('a choice is not written once the helper session is another one, even before the record hears of it (#2557 review)', async () => {
    const r = await allApps();
    // source() queues the retarget; before it runs, the voice service runs another helper
    // session, and no state has been published to the record yet.
    const asked = r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC);
    r.sup.generation = 4;
    r.sup.state = { status: 'running', generation: 4, helper: r.sup.view() };
    expect(await asked).toEqual({ ok: false, error: 'not-running' });
    expect(r.sup.wire.filter((c) => c['capturing'] === true)).toEqual([]);
  });

  it('between two applications the scope is the same: no new consent, just the command', async () => {
    const r = await allApps();
    r.put.push(application());
    await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC);
    helperSays(r, 'app', ['Firefox', 'Jellyfin Media Player'], 'Firefox');
    r.sends.length = 0;
    r.sup.wire.length = 0;
    expect(await r.sound?.source({ kind: 'app', name: 'Jellyfin Media Player' }, DOC)).toEqual({ ok: true });
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toMatchObject([{ capturing: true, scope: 'application', app: 'Jellyfin Media Player' }]);
  });
});

describe('the application remembered for the profile (#2557, #3184)', () => {
  const captures = (r: Rig) => r.sup.wire.filter((c) => c['capturing'] === true);

  it('narrows the share from its start: the application consent is the first and only one, the command names the key', async () => {
    const r = rig({ app: 'jellyfinmediaplayer' });
    await picked(r);
    r.put.push(application());
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(captures(r)).toMatchObject([{ scope: 'application', app: 'jellyfinmediaplayer' }]);
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'app', name: 'jellyfinmediaplayer' });
    // Using the remembered application is no new choice: nothing is written to the profile.
    expect(r.prefs.apps).toEqual([]);
    expect(r.prefs.forgets).toBe(0);
  });

  it('is never the whole computer: a remembered key only ever names an application', async () => {
    for (const key of ['system', 'allappsexceptthecall', 'conch']) {
      const r = rig({ app: key });
      await picked(r);
      r.put.push(application());
      await r.sound?.start(DOC);
      expect(captures(r).every((c) => c['scope'] === 'application' && c['app'] === key), key).toBe(true);
      expect(r.sup.targets.filter((t) => t.kind === 'system'), key).toEqual([]);
    }
  });

  it('the person’s choice of an application is remembered by its key', async () => {
    const r = rig();
    await picked(r);
    await r.sound?.start(DOC);
    helperSays(r, 'system', ['Mozilla Firefox', 'mpv']);
    r.put.push(application());
    expect(await r.sound?.source({ kind: 'app', name: 'Mozilla Firefox' }, DOC)).toEqual({ ok: true });
    expect(r.prefs.apps).toEqual(['mozillafirefox']);
    expect(r.prefs.app).toBe('mozillafirefox');
  });

  it('choosing all apps again widens the share and forgets the remembered application', async () => {
    const r = rig({ app: 'mpv' });
    await picked(r);
    r.put.push(application());
    await r.sound?.start(DOC);
    helperSays(r, 'app', ['Firefox', 'mpv'], 'mpv');
    r.sends.length = 0;
    r.put.push(consent());
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'system_excluding_call', publisher: 'person' }]);
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'system' });
    expect(r.prefs.app).toBeNull();
    expect(r.prefs.forgets).toBe(1);
    // The next share starts from the default.
    await r.sound?.shareEnded(DOC);
    r.sound?.captureGranted(DOC);
    r.put.push(consent());
    r.sup.wire.length = 0;
    await r.sound?.start(DOC);
    expect(captures(r)).toMatchObject([{ scope: 'system_excluding_call' }]);
    expect(captures(r)[0]).not.toHaveProperty('app');
  });

  it('a refused widening forgets nothing', async () => {
    const r = rig({ app: 'mpv' });
    await picked(r);
    r.put.push(application());
    await r.sound?.start(DOC);
    helperSays(r, 'app', ['mpv'], 'mpv');
    // The default answer is the system scope; the refusal here is another scope.
    r.put.push(application());
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: false, error: 'failed' });
    expect(r.prefs.forgets).toBe(0);
    expect(r.prefs.app).toBe('mpv');
  });

  it('an application whose name folds to no key is not remembered, and forgets nothing either', async () => {
    const r = rig({ app: 'mpv' });
    await picked(r);
    r.put.push(application());
    await r.sound?.start(DOC);
    helperSays(r, 'app', ['mpv', '♪ ♪'], 'mpv');
    // Already narrowed: the same scope needs no new consent.
    expect(await r.sound?.source({ kind: 'app', name: '♪ ♪' }, DOC)).toEqual({ ok: true });
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'app', name: '♪ ♪' });
    // Only the choice of all apps forgets; a name with no letter or digit has no key to keep.
    expect(r.prefs.apps).toEqual([]);
    expect(r.prefs.forgets).toBe(0);
    expect(r.prefs.app).toBe('mpv');
  });
});
