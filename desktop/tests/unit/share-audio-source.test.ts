// What the Linux share's sound is (issue #2557, linux-share-audio.md §19):
// the picked window's application by default, never the whole computer unless
// the person chooses it, and the person's choice from the helper's own list.
// The real ShareSound over the fake helper and fake conchd of
// share-audio.support.ts. No network, no browser, no helper process.
import { describe, expect, it } from 'vitest';

import { DOC, consent, expectNeverWholeComputerUnasked, rig, settle, trace, type Rig } from './share-audio.support.ts';

// A share whose pick gave `title` (undefined: none, as the Wayland portal's).
async function picked(r: Rig, title?: string): Promise<void> {
  await r.watch();
  r.sound?.captureGranted(DOC, title);
}

// The helper says the sound is on and what it found.
function helperSays(r: Rig, selection: 'app' | 'no_match' | 'ambiguous' | 'system', apps: string[], app?: string): void {
  r.sup.audio = { state: 'on', muted: false, sources: selection === 'no_match' || selection === 'ambiguous' ? 0 : 1, selection, apps, ...(app === undefined ? {} : { app }) };
  r.sup.emit();
}

describe('the default: the picked window’s application, never the whole computer', () => {
  it('asks the helper to match the title the pick gave, with the application scope', async () => {
    const r = rig();
    await picked(r, 'Big Buck Bunny — Mozilla Firefox');
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ schema: 'conch.voice_control.v5', scope: 'application', window: 'Big Buck Bunny — Mozilla Firefox' }]);
    expect(r.sup.wire[0]).not.toHaveProperty('app');
    expectNeverWholeComputerUnasked(r);
  });

  it('a pick with no title, or one that is not a label, asks for no window and so captures nothing until a choice', async () => {
    for (const title of [undefined, '', ' padded', 'tab\tname', 'Fire\u202efox', 'x'.repeat(513)]) {
      const r = rig();
      await picked(r, title);
      expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
      expect(r.sup.wire).toHaveLength(1);
      expect(r.sup.wire[0], JSON.stringify(title)).not.toHaveProperty('window');
      expect(r.sup.wire[0]).toMatchObject({ scope: 'application' });
      expectNeverWholeComputerUnasked(r);
    }
  });

  it('the title is never logged', async () => {
    const r = rig();
    await picked(r, 'Secret Project Plan — Mozilla Firefox');
    await r.sound?.start(DOC);
    helperSays(r, 'app', ['Firefox', 'Spotify'], 'Firefox');
    expect(r.logs.join('\n')).not.toMatch(/Secret|Firefox|Spotify/);
  });

  it('a helper that cannot name the application (v3) is an old helper: nothing is asked of conchd or the helper', async () => {
    const r = rig({ version: 3 });
    await picked(r, 'Big Buck Bunny — Mozilla Firefox');
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: false, error: 'unavailable' });
    expect(r.seen()).toEqual({ choice: 'system_excluding_call', unavailable: 'old-helper' });
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toEqual([]);
  });

  it('every pick starts again from its own window, whatever was chosen for the one before', async () => {
    const r = rig();
    await picked(r);
    await r.sound?.start(DOC);
    helperSays(r, 'no_match', ['Firefox']);
    r.put.push(consent(undefined, { scope: 'system_excluding_call' }));
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    await r.sound?.shareEnded(DOC);
    // A new pick under the same companion, with no title: its window, not the
    // whole computer chosen for the one before.
    r.sound?.captureGranted(DOC);
    r.put.push(consent());
    r.sup.wire.length = 0;
    r.sends.length = 0;
    await r.sound?.start(DOC);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ scope: 'application' }]);
    expect(r.sup.wire[0]).not.toHaveProperty('window');
    expect(r.sup.wire[0]).not.toHaveProperty('app');
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'window' });
  });
});

describe('the person’s choice from the strip', () => {
  async function noMatch(): Promise<Rig> {
    const r = rig();
    await picked(r);
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    helperSays(r, 'no_match', ['Firefox', 'Jellyfin Media Player']);
    r.events.length = 0;
    r.sends.length = 0;
    r.sup.wire.length = 0;
    return r;
  }

  it('an application the helper listed: the same scope, so no new consent, then the command naming it', async () => {
    const r = await noMatch();
    expect(await r.sound?.source({ kind: 'app', name: 'Jellyfin Media Player' }, DOC)).toEqual({ ok: true });
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toMatchObject([{ schema: 'conch.voice_control.v5', scope: 'application', app: 'Jellyfin Media Player' }]);
    expect(r.sup.wire[0]).not.toHaveProperty('window');
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'app', name: 'Jellyfin Media Player' });
  });

  it('an application the helper did not list is refused, and nothing is sent', async () => {
    const r = await noMatch();
    for (const name of ['Spotify', 'firefox', 'Firefox ', '']) {
      expect(await r.sound?.source({ kind: 'app', name }, DOC), name).toEqual({ ok: false, error: 'not-listed' });
    }
    expect(r.sends).toEqual([]);
    expect(r.sup.wire).toEqual([]);
  });

  it('the whole computer: the capture stops, the consent of that scope is recorded, and only then the command', async () => {
    const r = await noMatch();
    r.put.push(consent(undefined, { scope: 'system_excluding_call' }));
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'helper:capture on')).toEqual(['helper:capture off', 'http:PUT audio', 'helper:capture on']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'system_excluding_call', publisher: 'person' }]);
    expect(r.sup.wire).toMatchObject([{ capturing: false }, { capturing: true, scope: 'system_excluding_call' }]);
    expect(r.sup.wire[1]).not.toHaveProperty('app');
    expect(r.sup.wire[1]).not.toHaveProperty('window');
  });

  it('a whole-computer consent that comes back with another scope sends no command and ends the sound', async () => {
    const r = await noMatch();
    // The default answer is the application scope: not the one asked for.
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: false, error: 'failed' });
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
    helperSays(r, 'no_match', ['Firefox']);
    expect(await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC + 1)).toEqual({ ok: false, error: 'not-running' });
    expect(r.sup.targets).toHaveLength(1);
  });

  it('a choice is not written once the helper session is another one, even before the record hears of it (#2557 review)', async () => {
    const r = await noMatch();
    // source() queues the retarget; before it runs, the voice service runs another helper
    // session, and no state has been published to the record yet.
    const asked = r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC);
    r.sup.generation = 4;
    r.sup.state = { status: 'running', generation: 4, helper: r.sup.view() };
    expect(await asked).toEqual({ ok: false, error: 'not-running' });
    expect(r.sup.wire.filter((c) => c['capturing'] === true)).toEqual([]);
  });

  it('back from the whole computer to an application: the application consent first again', async () => {
    const r = await noMatch();
    r.put.push(consent(undefined, { scope: 'system_excluding_call' }));
    await r.sound?.source({ kind: 'system' }, DOC);
    helperSays(r, 'system', ['Firefox', 'Jellyfin Media Player']);
    r.events.length = 0;
    r.sends.length = 0;
    expect(await r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC)).toEqual({ ok: true });
    // The wider capture never runs under the narrower consent.
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'helper:capture on')).toEqual(['helper:capture off', 'http:PUT audio', 'helper:capture on']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
  });
});

describe('the application remembered for the profile (#2557, Nick 2026-12-06)', () => {
  // A share started from an untitled pick, the helper on and saying `selection`.
  async function started(app: string | undefined, selection: 'no_match' | 'ambiguous' | 'app', apps: string[], matched?: string): Promise<Rig> {
    const r = rig(app === undefined ? {} : { app });
    await picked(r);
    expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
    r.sup.wire.length = 0;
    r.events.length = 0;
    helperSays(r, selection, apps, matched);
    await settle();
    return r;
  }

  const captures = (r: Rig) => r.sup.wire.filter((c) => c['capturing'] === true);

  it('is preselected while it plays and nothing decided the window: the same scope, so no new consent', async () => {
    const r = await started('jellyfinmediaplayer', 'no_match', ['Firefox', 'Jellyfin Media Player']);
    expect(captures(r)).toMatchObject([{ scope: 'application', app: 'Jellyfin Media Player' }]);
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'app', name: 'Jellyfin Media Player' });
    // The one consent of the start, in the application scope; nothing stopped, nothing widened.
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(r.events).not.toContain('helper:capture off');
    expect(r.sup.targets).not.toContainEqual({ kind: 'system' });
    // Preselecting is no new choice: nothing is written to the profile.
    expect(r.prefs.apps).toEqual([]);
  });

  it('is never preselected over a pick that gave a title: the helper may hold the lone app back for that window (#2557 review D2)', async () => {
    for (const [selection, apps] of [['no_match', ['mpv']], ['ambiguous', ['MPV', 'Firefox']]] as const) {
      const r = rig({ app: 'mpv' });
      await picked(r, 'Video — Mozilla Firefox');
      expect(await r.sound?.start(DOC)).toMatchObject({ ok: true });
      r.sup.wire.length = 0;
      helperSays(r, selection, [...apps]);
      await settle();
      expect(captures(r)).toEqual([]);
    }
  });

  it('has one chance per share: the first undecided state listing an app, so a remembered app that starts later is not asked for (#2557 review D1)', async () => {
    const r = await started('spotify', 'no_match', ['Firefox', 'mpv']);
    expect(captures(r)).toEqual([]);
    for (let i = 0; i < 3; i++) {
      helperSays(r, 'no_match', ['Firefox', 'mpv']);
      await settle();
    }
    helperSays(r, 'no_match', ['Firefox', 'Spotify', 'mpv']);
    await settle();
    expect(captures(r)).toEqual([]);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
  });

  it('waits past a state with nothing playing, and a decided state ends the chance', async () => {
    const waited = await started('mpv', 'no_match', []);
    expect(captures(waited)).toEqual([]);
    helperSays(waited, 'no_match', ['Firefox', 'mpv']);
    await settle();
    expect(captures(waited)).toMatchObject([{ scope: 'application', app: 'mpv' }]);
    // The helper took a lone app first: later, with the remembered one playing, nothing changes.
    const decided = await started('mpv', 'app', ['Firefox'], 'Firefox');
    helperSays(decided, 'no_match', ['Firefox', 'mpv']);
    await settle();
    expect(captures(decided)).toEqual([]);
  });

  it('a remembered key never asks for the whole computer, nor for an app that is not listed (#2557 review D3)', async () => {
    for (const [key, want] of [['system', ['System']], ['wholecomputerexceptthecall', []], ['conch', []], ['firefox', []], ['mozillafirefox', ['Mozilla Firefox']]] as const) {
      const r = await started(key, 'no_match', ['Mozilla Firefox', 'mpv', 'System']);
      expect(captures(r).map((c) => c['app']), key).toEqual(want);
      expect(captures(r).every((c) => c['scope'] === 'application'), key).toBe(true);
      expect(r.sup.targets.filter((t) => t.kind === 'system'), key).toEqual([]);
    }
  });

  it('is ignored when it is not playing, and when the window or the lone application already decided', async () => {
    const notPlaying = await started('spotify', 'no_match', ['Firefox', 'mpv']);
    expect(captures(notPlaying)).toEqual([]);
    // A unique match of the window, or the helper's lone application, is an app selection.
    const decided = await started('mpv', 'app', ['Firefox', 'mpv'], 'Firefox');
    expect(captures(decided)).toEqual([]);
    const none = await started(undefined, 'no_match', ['Firefox', 'mpv']);
    expect(captures(none)).toEqual([]);
  });

  it('is asked for once, and never over the person’s own choice', async () => {
    const r = await started('mpv', 'no_match', ['Firefox', 'mpv']);
    expect(captures(r)).toHaveLength(1);
    helperSays(r, 'no_match', ['Firefox', 'mpv']);
    await settle();
    expect(captures(r)).toHaveLength(1);
    // The person chooses Firefox; a later undecided state does not bring mpv back.
    const chosen = await started(undefined, 'no_match', ['Firefox', 'mpv']);
    expect(await chosen.sound?.source({ kind: 'app', name: 'Firefox' }, DOC)).toEqual({ ok: true });
    chosen.prefs.app = 'mpv';
    helperSays(chosen, 'no_match', ['Firefox', 'mpv']);
    await settle();
    expect(captures(chosen).map((c) => c['app'])).toEqual(['Firefox']);
  });

  it('a state that arrives while the person’s choice is still queued does not bring the remembered one after it', async () => {
    const r = await started(undefined, 'no_match', ['Firefox', 'mpv']);
    r.prefs.app = 'mpv';
    const asked = r.sound?.source({ kind: 'app', name: 'Firefox' }, DOC);
    helperSays(r, 'no_match', ['Firefox', 'mpv']);
    expect(await asked).toEqual({ ok: true });
    await settle();
    expect(captures(r).map((c) => c['app'])).toEqual(['Firefox']);
  });

  it('from a decided sound (the lone app), Change’s choice of another app retargets and is remembered; the whole computer is stop, consent, command, and is not', async () => {
    const r = await started(undefined, 'app', ['Firefox', 'mpv'], 'Firefox');
    expect(await r.sound?.source({ kind: 'app', name: 'mpv' }, DOC)).toEqual({ ok: true });
    expect(captures(r).map((c) => c['app'])).toEqual(['mpv']);
    expect(r.sends.map((s) => s.body)).toEqual([{ scope: 'application', publisher: 'person' }]);
    expect(r.prefs.apps).toEqual(['mpv']);
    helperSays(r, 'app', ['Firefox', 'mpv'], 'mpv');
    r.events.length = 0;
    r.put.push(consent(undefined, { scope: 'system_excluding_call' }));
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    expect(trace(r, 'helper:capture off', 'http:PUT audio', 'helper:capture on')).toEqual(['helper:capture off', 'http:PUT audio', 'helper:capture on']);
    expect(r.sup.targets.at(-1)).toEqual({ kind: 'system' });
    expect(r.prefs.apps).toEqual(['mpv']);
  });

  it('the person’s choice of an application is remembered by its key; the whole computer never is', async () => {
    const r = await started(undefined, 'no_match', ['Mozilla Firefox', 'mpv']);
    expect(await r.sound?.source({ kind: 'app', name: 'Mozilla Firefox' }, DOC)).toEqual({ ok: true });
    expect(r.prefs.apps).toEqual(['mozillafirefox']);
    r.put.push(consent(undefined, { scope: 'system_excluding_call' }));
    expect(await r.sound?.source({ kind: 'system' }, DOC)).toEqual({ ok: true });
    expect(r.prefs.apps).toEqual(['mozillafirefox']);
    expect(r.prefs.app).toBe('mozillafirefox');
  });
});
