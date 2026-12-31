import { EventEmitter } from 'node:events';
import type { IpcMainEvent } from 'electron';
import { describe, expect, it } from 'vitest';

import { PrivateCalls } from '../../main/voice/private-calls.ts';
import type { Feeds } from '../../main/api/feeds.ts';
import type { Files } from '../../main/files.ts';
import type { Service } from '../../main/api/service.ts';
import { Diagnostics, DiagnosticSamples, diagnosticsLogger, LogRing, RING_LINES, type MainLog } from '../../main/diagnostics.ts';
import { DocumentGate } from '../../main/document.ts';
import { Gestures, LINK_GESTURE_MS } from '../../main/gestures.ts';
import { checkCaller, Ipc, parseRequest, plain, type CompanionApi, type DiagnosticsApi, type InstalledApi, type IntegrationsApi, type InvitesApi, type NotificationsApi, type ProfilesApi, type VoiceApi, type SettingsApi, type UpgradeApi, type ContentsLike, type FrameLike, type InvokeEvent } from '../../main/ipc.ts';
import { COMPANION_FUNCTIONS, INVOKED_FUNCTIONS, TAG_MAX, VOICE_EVENTS, VOICE_FUNCTIONS } from '../../shared/bridge-names.ts';
import { ShareAllowance } from '../../main/share-allowance.ts';
import { deliverVoice } from '../../main/voice/events.ts';
import type { NativeVoiceView, SignInOutcome } from '../../../web/src/platform/desktop/bridge.ts';
import { VOICE_CONTROL_MAX_CHANNEL_BYTES, type PrivateCallV1 } from '../../../web/src/schema/generated.ts';

function frame(token = 'frame-1', over: Partial<FrameLike> = {}): FrameLike {
  return { frameToken: token, parent: null, detached: false, url: 'conch-app://ui/', ...over };
}

interface Fixture {
  readonly ipc: Ipc;
  readonly gate: DocumentGate;
  readonly contents: ContentsLike & EventEmitter & { destroyed: boolean };
  readonly main: FrameLike;
  readonly calls: [string, unknown][];
  readonly logs: string[];
  readonly ring: LogRing;
  readonly clock: { now: number };
  // Whether main's compatibility verdict lets a sign-in happen (issue #946).
  readonly permit: { value: boolean };
  readonly protectedStorage: { value: boolean };
  // Whether the active server's /healthz said operators sign in as members
  // (issue #3128).
  readonly asMembers: { value: boolean };
  // What /healthz says when asked again at an own sign-in (issue #3128).
  readonly asMembersNow: { value: boolean };
  readonly signIn: { outcome?: SignInOutcome; binding: Awaited<ReturnType<ProfilesApi['signedIn']>> };
  readonly input: { recent: boolean };
  readonly share: ShareAllowance;
  // The window the sign-in was made in: the credential it put in force.
  readonly activation: { token(): string | null };
  // Whether the sign-in in force is an operator's for this window only.
  readonly windowOnly: { value: boolean };
  event(over?: Partial<InvokeEvent>): InvokeEvent;
  replaceWindow(): InvokeEvent;
}

function fixture(realGestures?: Gestures, makeDiagnostics?: (ring: LogRing, log: MainLog) => DiagnosticsApi, callMedia?: PrivateCalls): Fixture {
  const main = frame();
  const contents = Object.assign(new EventEmitter(), { destroyed: false, mainFrame: main, isDestroyed() { return this.destroyed; } });
  const gate = new DocumentGate();
  gate.begin();
  gate.commit(main);
  const calls: [string, unknown][] = [];
  const record = (name: string) => (...args: unknown[]) => {
    calls.push([name, args]);
    return Promise.resolve({ ran: name });
  };
  const signIn: Fixture['signIn'] = { binding: true };
  const service = new Proxy({} as Service, { get: (_t, name: string) => {
    if ((name === 'signIn' || name === 'replaceCredential') && signIn.outcome !== undefined) {
      return (...args: unknown[]) => {
        calls.push([name, args]);
        return Promise.resolve(signIn.outcome);
      };
    }
    return record(name);
  } });
  const feeds = new Proxy({} as Feeds, { get: (_t, name: string) => record(`feeds.${name}`) });
  const permit = { value: true };
  const protectedStorage = { value: true };
  const asMembers = { value: false };
  const asMembersNow = { value: false };
  const activation = { token: (): string | null => 'tok-minted' };
  const windowOnly = { value: false };
  const profiles = new Proxy({} as ProfilesApi, { get: (_t, name: string) => {
    if (name === 'active') return activation;
    if (name === 'operatorKeepAvailable') return () => {
      calls.push(['profiles.operatorKeepAvailable', []]);
      return Promise.resolve(protectedStorage.value);
    };
    if (name === 'operatorsAsMembers') return () => asMembers.value;
    if (name === 'windowOnlyOperator') return () => windowOnly.value;
    if (name === 'operatorsAsMembersNow') return () => {
      calls.push(['profiles.operatorsAsMembersNow', []]);
      return Promise.resolve(asMembersNow.value);
    };
    if (name === 'signedIn') return (...args: unknown[]) => {
      calls.push(['profiles.signedIn', args]);
      return Promise.resolve(signIn.binding);
    };
    return name === 'signInPermitted' ? () => permit.value : record(`profiles.${name}`);
  } });
  const logs: string[] = [];
  const ring = new LogRing();
  const log = diagnosticsLogger(ring, (line) => logs.push(line));
  const clock = { now: 1_000_000 };
  const input = { recent: false };
  const files = new Proxy({} as Files, { get: (_t, name: string) => record(`files.${name}`) });
  const voice = new Proxy({} as VoiceApi, { get: (_t, name: string) => record(`voice.${name}`) });
  const notifications = new Proxy({} as NotificationsApi, { get: (_t, name: string) => (...args: unknown[]) => {
    calls.push([`notifications.${name}`, args]);
    return true;
  } });
  const invites = new Proxy({} as InvitesApi, { get: (_t, name: string) => record(`invites.${name}`) });
  const settings = new Proxy({} as SettingsApi, { get: (_t, name: string) => record(`settings.${name}`) });
  const integrations = new Proxy({} as IntegrationsApi, { get: (_t, name: string) => record(`integrations.${name}`) });
  const companion = new Proxy({} as CompanionApi, { get: (_t, name: string) => record(`companion.${name}`) });
  realGestures?.attach(contents);
  const gestures = realGestures ?? { take: () => (input.recent ? ('pointer' as const) : null) };
  const installed = new Proxy({} as InstalledApi, { get: (_t, name: string) => record(`installed.${name}`) });
  const upgrade = new Proxy({} as UpgradeApi, { get: (_t, name: string) => record(`upgrade.${name}`) });
  const share = new ShareAllowance({ now: () => clock.now, generation: () => gate.generation });
  let owned: ContentsLike = contents;
  const diagnostics = makeDiagnostics?.(ring, log);
  const keyringQuit = (): void => { calls.push(['keyringQuit', []]); };
  const privateCalls = callMedia ?? { act: record('privateCalls.act') as unknown as PrivateCalls['act'], leaveVoice: voice.leave };
  const ipc = new Ipc({ owned: () => owned, gate, service, feeds, files, gestures, profiles, keyringQuit, voice, privateCalls, invites, notifications, settings, integrations, companion, share, installed, upgrade, ...(diagnostics === undefined ? {} : { diagnostics }), now: () => clock.now, log });
  return {
    ipc, gate, contents, main, calls, logs, ring, clock, permit, protectedStorage, asMembers, asMembersNow, windowOnly, signIn, input, share, activation,
    event: (over = {}) => ({ sender: owned, senderFrame: owned.mainFrame, ...over }),
    replaceWindow: () => {
      const replacement = frame('replacement');
      gate.begin();
      gate.commit(replacement);
      owned = { isDestroyed: () => false, mainFrame: replacement };
      return { sender: owned, senderFrame: replacement };
    },
  };
}

// The alignment, reason masking and flood sequences from refuse.mjs.
const refusalProbes: readonly {
  name: string;
  exercise: (f: Fixture) => Promise<void>;
  total: number;
  reasons: readonly (readonly [reason: string, logged: number])[];
}[] = [
  {
    name: 'silent refusals in the old sampling slots',
    exercise: async (f) => {
      const event = f.event();
      const report = () => f.ipc.invoke(event, 'reportVoiceDiagnostic', ['sdk-warning']);
      for (let i = 0; i < 60; i++) expect((await report()).ok).toBe(true);
      expect((await report()).ok).toBe(false);
      for (let round = 0; round < 50; round++) {
        for (let i = 0; i < (round === 0 ? 98 : 99); i++) {
          await f.ipc.invoke(event, 'diagnosticsSave', ['x'.repeat(i % 7)]);
        }
        await report();
      }
    },
    total: 5_000,
    reasons: [['shape', 10], ['rate', 4_939]],
  },
  {
    name: 'a single reason in all old sampling slots',
    exercise: async (f) => {
      const event = f.event();
      await f.ipc.invoke(event, 'no-such-name', []);
      for (let round = 0; round < 3; round++) {
        for (let i = 0; i < (round === 0 ? 98 : 99); i++) {
          await f.ipc.invoke(event, 'diagnosticsSave', [1]);
        }
        await f.ipc.invoke(event, 'no-such-name', []);
      }
    },
    total: 300,
    reasons: [['name', 4], ['shape', 10], ['rate', 286]],
  },
  {
    name: 'a flood of one reason',
    exercise: async (f) => {
      const event = f.event();
      for (let i = 0; i < 50_100; i++) await f.ipc.invoke(event, 'no-such-name', []);
    },
    total: 50_100,
    reasons: [['name', 50_100]],
  },
];

it.each(refusalProbes)('samples logged refusals by reason with $name', async ({ exercise, total, reasons }) => {
  const f = fixture();
  const history = 'voice: helper 1 lost: ack-timeout';
  f.ring.record(history);
  await exercise(f);

  expect(f.ipc.refusals).toBe(total);
  const local = f.logs.filter((line) => line.includes('refused an IPC call'));
  const exported = f.ring.lines().filter((line) => line.includes('refused an IPC call'));
  const sampled = new Set<string>();
  for (const [reason, count] of reasons) {
    const lines = local.filter((line) => line.includes(`(${reason})`));
    expect(lines).toHaveLength(count);
    for (let n = 1; n <= count; n *= 2) sampled.add(lines[n - 1] ?? '');
  }
  expect(local).toHaveLength(reasons.reduce((sum, [, count]) => sum + count, 0));
  expect(exported).toEqual(local.filter((line) => sampled.has(line)));
  expect(f.ring.lines()[0]).toBe(history);
});

describe('voice renderer diagnostics', () => {
  it('accepts only fixed codes and leaves raw console text, URLs and tokens out of the log', async () => {
    const f = fixture();
    const report = (value: unknown) => f.ipc.invoke(f.event(), 'reportVoiceDiagnostic', [value]);
    expect((await report('WebRTC wss://h/?token=private')).ok).toBe(false);
    expect((await report('constructor')).ok).toBe(false);
    expect((await report('sdp-bundle-collision')).ok).toBe(true);
    expect(f.logs).toEqual([
      'conch-desktop: refused an IPC call (shape); 1 so far',
      'conch-desktop: refused an IPC call (shape); 2 so far',
      'conch-desktop: voice renderer error: LiveKit SDP description rejected due to a BUNDLE codec collision.',
    ]);
  });

  it('rate-limits each diagnostic across window replacement and keeps distinct reports', async () => {
    const f = fixture();
    const report = (event: InvokeEvent, code: string) => f.ipc.invoke(event, 'reportVoiceDiagnostic', [code]);
    expect((await report(f.event(), 'sdk-warning')).ok).toBe(true);
    const next = f.replaceWindow();
    f.clock.now += 9_999;
    expect((await report(next, 'sdk-warning')).ok).toBe(true);
    expect((await report(next, 'encoder-cpu')).ok).toBe(true);
    expect(f.logs).toEqual([
      'conch-desktop: voice renderer warning: LiveKit SDK warning.',
      'conch-desktop: voice renderer warning: Screen share encoder is CPU-limited.',
    ]);
    f.clock.now += 1;
    expect((await report(next, 'sdk-warning')).ok).toBe(true);
    expect(f.logs).toHaveLength(3);
  });
});

describe('every invocation is checked before anything else', () => {
  it('runs a call from the owned contents’ live main frame at the app’s own origin', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'serverAddress', [])).toEqual({ ok: true, value: { ran: 'serverAddress' } });
    expect(f.ipc.refusals).toBe(0);
  });

  const cases: [string, (f: Fixture) => InvokeEvent, string][] = [
    ['another web contents', (f) => f.event({ sender: { isDestroyed: () => false, mainFrame: f.main } }), 'sender'],
    ['a subframe', (f) => f.event({ senderFrame: frame('frame-2', { parent: f.main }) }), 'subframe'],
    ['a frame that is not the main frame', (f) => f.event({ senderFrame: frame('other') }), 'frame'],
    ['no frame', (f) => f.event({ senderFrame: null }), 'frame'],
    ['a detached frame', (f) => f.event({ senderFrame: frame('frame-1', { detached: true }) }), 'frame'],
    ['a foreign origin', (f) => f.event({ senderFrame: frame('frame-1', { url: 'https://evil.example/' }) }), 'origin'],
    ['a lookalike origin', (f) => f.event({ senderFrame: frame('frame-1', { url: 'conch-app://ui.evil/' }) }), 'origin'],
    ['a destroyed sender', (f) => { f.contents.destroyed = true; return f.event(); }, 'destroyed'],
    ['a stale document generation', (f) => { f.gate.begin(); return f.event(); }, 'generation'],
  ];

  it.each(cases)('refuses %s, counts it, and executes nothing', async (_name, make, reason) => {
    const f = fixture();
    const event = make(f);
    expect(await f.ipc.invoke(event, 'signOut', [])).toEqual({ ok: false, kind: 'refused' });
    expect(f.ipc.refusals).toBe(1);
    expect(f.calls).toEqual([]);
    expect(f.logs).toEqual([`conch-desktop: refused an IPC call (${reason}); 1 so far`]);
  });

  it('refuses everything when the window is gone', async () => {
    const f = fixture();
    const ipc = new Ipc({
      owned: () => null,
      gate: f.gate,
      service: {} as Service,
      feeds: {} as Feeds,
      files: {} as Files,
      gestures: { take: () => null },
      profiles: {} as ProfilesApi,
      voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      now: () => 0,
      log: () => undefined,
    });
    expect(await ipc.invoke(f.event(), 'serverAddress', [])).toEqual({ ok: false, kind: 'refused' });
  });

  it('accepts the new document only after it commits', async () => {
    const f = fixture();
    f.gate.begin();
    expect((await f.ipc.invoke(f.event(), 'serverAddress', [])).ok).toBe(false);
    f.gate.commit(f.main);
    expect((await f.ipc.invoke(f.event(), 'serverAddress', [])).ok).toBe(true);
  });

  it('checks the caller before the name, the arguments and the rate', async () => {
    const f = fixture();
    const event = f.event({ senderFrame: null });
    await f.ipc.invoke(event, 'no-such-function', [() => 1]);
    expect(f.logs[0]).toContain('(frame)');
  });
});

// The "Keep me signed in on this computer" choice (issue #2077): one boolean,
// handed to the profiles as it is, and nothing else accepted.
it('quits for the keyring only after a gesture in the current document', async () => {
  const f = fixture();
  expect(await f.ipc.invoke(f.event(), 'keyringQuit', [])).toEqual({ ok: false, kind: 'refused' });
  expect(f.calls).toEqual([]);
  f.input.recent = true;
  expect(await f.ipc.invoke(f.event(), 'keyringQuit', ['extra'])).toEqual({ ok: false, kind: 'refused' });
  expect((await f.ipc.invoke(f.event(), 'keyringQuit', [])).ok).toBe(true);
  f.gate.begin();
  expect(await f.ipc.invoke(f.event(), 'keyringQuit', [])).toEqual({ ok: false, kind: 'refused' });
  expect(f.calls).toEqual([['keyringQuit', []]]);
});

describe('profileKeep', () => {
  it.each([true, false])('hands the choice %s to the profiles after the person’s act', async (keep) => {
    const f = fixture();
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'profileKeep', [keep])).ok).toBe(true);
    expect(f.calls).toEqual([['profiles.setKeep', [keep]]]);
  });

  // Off keeps less, so a script may say it; on keeps more, so only a click may.
  it('turns keeping off without an act, and refuses to turn it on without one', async () => {
    const f = fixture();
    f.input.recent = false;
    expect((await f.ipc.invoke(f.event(), 'profileKeep', [false])).ok).toBe(true);
    expect(await f.ipc.invoke(f.event(), 'profileKeep', [true])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([['profiles.setKeep', [false]]]);
    expect(f.logs.join('\n')).toContain('(gesture)');
  });

  it.each([[[]], [['true']], [[1]], [[{ keep: true }]], [[true, false]], [[null]]])('refuses %j', async (args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'profileKeep', args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });
});

describe('profileSwitch (issue #2724)', () => {
  const ID = 'a'.repeat(32);
  it('switches without an act, and passes no confirmation on', async () => {
    const f = fixture();
    f.input.recent = false;
    expect((await f.ipc.invoke(f.event(), 'profileSwitch', [ID])).ok).toBe(true);
    expect((await f.ipc.invoke(f.event(), 'profileSwitch', [null])).ok).toBe(true);
    expect(f.calls).toEqual([['profiles.switchTo', [ID]], ['profiles.switchTo', [null]]]);
  });

  // Ending an operator's window-only sign-in is the person's act only: a
  // script in the page cannot confirm it.
  it('refuses the confirmation without the person’s act, and passes a fresh copy on with one', async () => {
    const f = fixture();
    f.input.recent = false;
    expect(await f.ipc.invoke(f.event(), 'profileSwitch', [ID, { endOperatorSignIn: true }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls).toEqual([]);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'profileSwitch', [ID, { endOperatorSignIn: true }])).ok).toBe(true);
    expect(f.calls).toEqual([['profiles.switchTo', [ID, { endOperatorSignIn: true }]]]);
  });

  // Leaving a live call (issue #2726) is the person's act too, alone or with
  // the operator confirmation, and nothing else is accepted.
  it('needs the person’s act to leave a call, and passes a fresh copy on', async () => {
    const f = fixture();
    f.input.recent = false;
    expect(await f.ipc.invoke(f.event(), 'profileSwitch', [ID, { leaveCall: true }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'profileSwitch', [ID, { leaveCall: true, endOperatorSignIn: true }])).ok).toBe(true);
    expect((await f.ipc.invoke(f.event(), 'profileSwitch', [ID, { leaveCall: true }])).ok).toBe(true);
    expect(f.calls).toEqual([['profiles.switchTo', [ID, { endOperatorSignIn: true, leaveCall: true }]], ['profiles.switchTo', [ID, { leaveCall: true }]]]);
  });

  it.each([
    [[]],
    [['short']],
    [[ID, { leaveCall: false }]],
    [[ID, { leaveCall: 'true' }]],
    [[ID, { leaveCall: true, extra: 1 }]],
    [[ID, {}]],
    [[ID, { endOperatorSignIn: false }]],
    [[ID, { endOperatorSignIn: 'true' }]],
    [[ID, { endOperatorSignIn: true, extra: 1 }]],
    [[ID, true]],
    [[ID, { endOperatorSignIn: true }, 'extra']],
  ])('refuses %j', async (args) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'profileSwitch', args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('passes an invite’s confirmation on only after the person’s act, and refuses a malformed one', async () => {
    const f = fixture();
    const handle = `invite-${'0'.repeat(32)}`;
    f.input.recent = true;
    await f.ipc.invoke(f.event(), 'inviteAccept', [handle, { add: true }, { endOperatorSignIn: true }]);
    expect(f.calls).toEqual([['invites.accept', [handle, { add: true }, { endOperatorSignIn: true }]]]);
    for (const options of [{}, { endOperatorSignIn: false }, { endOperatorSignIn: true, more: 1 }, true]) {
      expect(await f.ipc.invoke(f.event(), 'inviteAccept', [handle, { add: true }, options])).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toHaveLength(1);
  });
});

describe('arguments', () => {
  it('refuses a name that is not a bridge function', async () => {
    const f = fixture();
    for (const name of ['constructor', '__proto__', 'subscribe', 'login', 5, undefined]) {
      expect(await f.ipc.invoke(f.event(), name, [])).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toEqual([]);
  });

  it.each([
    ['serverAddress', [1]],
    ['signOut', ['x']],
    ['profileAdd', []],
    ['profileAdd', [5]],
    ['profileAdd', ['a', 'b']],
    ['signInWithCredential', ['has space']],
    ['signInWithCredential', ['']],
    ['signInWithCredential', ['x'.repeat(5000)]],
    ['keepCredential', ['has space']],
    ['keepCredential', ['conch_pasted_credential']],
    ['keepCredential', ['paste-xyz']],
    ['keepCredential', ['']],
    ['keepCredential', [7]],
    ['signInWithPassword', [{ name: 'a' }]],
    ['signInWithPassword', [{ name: 'a', password: 1 }]],
    ['signInWithPassword', ['a']],
    ['signInWithPassword', [null]],
    ['signInWithPassword', [[]]],
    ['signInWithCode', [{ challenge: 'c' }]],
    ['redeemInvite', [{ code: 'c' }]],
    ['request', []],
    ['request', [null]],
    ['request', [{}]],
    ['request', [{ operation: 'nope' }]],
    ['request', [{ operation: 'toString' }]],
    ['request', [{ operation: 'whoami', extra: 1 }]],
    ['request', [{ operation: 'whoami', body: {} }]],
    ['request', [{ operation: 'whoami', params: { x: 'y' } }]],
    ['request', [{ operation: 'listMessages' }]],
    ['request', [{ operation: 'listMessages', params: { channel: 'a/b' } }]],
    ['request', [{ operation: 'listMessages', params: { channel: '..' } }]],
    ['request', [{ operation: 'listMessages', params: { channel: 'a%2fb' } }]],
    ['request', [{ operation: 'listMessages', params: { channel: 'a' }, query: 5 }]],
    ['request', [{ operation: 'listMessages', params: { channel: 'a' }, query: '?x=1' }]],
    ['request', [{ operation: 'postMessage', params: { channel: 'a' } }]],
    ['request', [{ operation: 'postMessage', params: { channel: 'a' }, body: { wrong: true } }]],
    ['request', [{ operation: 'whoami', keepalive: 'yes' }]],
    ['request', [{ operation: 'whoami' }, 'extra']],
    ['request', [{ operation: 'whoami', toString: () => 'x' }]],
    ['feedSubscribe', [1]],
    ['feedSubscribe', [{ kind: 'occupancy' }]],
    ['feedSubscribe', [0, { kind: 'occupancy' }]],
    ['feedSubscribe', [-1, { kind: 'occupancy' }]],
    ['feedSubscribe', [1.5, { kind: 'occupancy' }]],
    ['feedSubscribe', ['1', { kind: 'occupancy' }]],
    ['feedSubscribe', [1, { kind: 'occupancy' }, 'extra']],
    ['feedSubscribe', [1, { kind: 'tickets' }]],
    ['feedSubscribe', [1, { kind: 'occupancy', channel: 'general' }]],
    ['feedSubscribe', [1, { kind: 'messages', channel: 'general' }]],
    ['feedSubscribe', [1, { kind: 'messages', channel: 'general', after: -1 }]],
    ['feedSubscribe', [1, { kind: 'messages', channel: 'general', after: 0, url: 'wss://evil.example/' }]],
    ['feedSubscribe', [1, { kind: 'events', channel: 'general' }]],
    ['feedSubscribe', [1, { kind: 'events', channel: 'general', session: 0 }]],
    ['feedSubscribe', [1, { kind: 'voice', channel: '' }]],
    ['feedSubscribe', [1, { kind: 'voice', channel: 'a\nb' }]],
    ['feedSubscribe', [1, { kind: 'voice', channel: 'x'.repeat(300) }]],
    ['feedAck', []],
    ['feedAck', ['1']],
    ['feedUnsubscribe', [0]],
    ['feedUnsubscribe', [1, 2]],
    ['notify', []],
    ['notify', [{ tag: 't', title: 'title', body: 'body', channel: 'general', extra: true }]],
    ['notify', [{ tag: 't', title: 'x'.repeat(129), body: 'body', channel: 'general' }]],
    ['notify', [{ tag: 't', title: 'title', body: 'x'.repeat(201), channel: 'general' }]],
    ['notify', [{ tag: 'x'.repeat(513), title: 'title', body: 'body', channel: 'general' }]],
    ['notify', [{ tag: '', title: 'title', body: 'body', channel: 'general' }]],
    ['notify', [{ tag: 't', title: 'title', body: 'body', channel: '   ' }]],
    ['notifyClose', [{ tag: 't', body: 'must not cross' }]],
    ['notifyClose', [{ tag: 'x'.repeat(513) }]],
  ])('refuses a bad shape: %s %j', async (name, args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('refuses every operation the renderer may not invoke, and a socket, and logout', async () => {
    const f = fixture();
    for (const operation of ['login', 'loginTotp', 'redeemInvite', 'resetPassword', 'redeemRecoveryCode', 'generateRecoveryCodes', 'setupRedeem', 'wsTicket', 'voiceSession', 'createMemberLink', 'createSignInLink', 'totpEnroll', 'createPrincipalSignInLink', 'issueRecoveryResetLink', 'createPrincipalCredential', 'createHook', 'reauth', 'changePassword', 'messagesSocket', 'eventsSocket', 'logout']) {
      expect(await f.ipc.invoke(f.event(), 'request', [{ operation, params: operation === 'voiceSession' ? { channel: 'a' } : undefined }]), operation).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toEqual([]);
    expect(f.ipc.refusals).toBe(21);
  });

  it('passes a good request to the service, and the sign-in family to signIn with the operation fixed by the function', async () => {
    const f = fixture();
    await f.ipc.invoke(f.event(), 'request', [{ operation: 'listMessages', params: { channel: 'general' }, query: 'limit=5' }]);
    await f.ipc.invoke(f.event(), 'signInWithPassword', [{ name: 'ada', password: 'pw' }]);
    await f.ipc.invoke(f.event(), 'createAccount', [{ name: 'ada', password: 'pw' }]);
    expect(f.calls).toEqual([
      ['request', [{ operation: 'listMessages', params: { channel: 'general' }, query: 'limit=5' }]],
      ['signIn', ['login', { name: 'ada', password: 'pw' }]],
      ['signIn', ['joinAccount', { name: 'ada', password: 'pw' }]],
    ]);
  });

  it.each([
    ['signInWithPassword', [{ name: 'ada', password: 'pw' }]],
    ['signInWithCode', [{ challenge: 'c', code: '123456' }]],
    ['redeemInvite', [{ code: 'abc', name: 'ada', password: 'pw' }]],
    ['joinAsGuest', [{ label: 'ada' }]],
    ['createAccount', [{ name: 'ada', password: 'pw' }]],
    ['signInWithCredential', ['conch_pasted']],
    ['keepCredential', ['paste-00000000000000000000000000000000']],
  ] as const)('does not carry %s when the server is not one the app may sign in to (issue #946)', async (name, args) => {
    const f = fixture();
    f.permit.value = false;
    const outcome = await f.ipc.invoke(f.event(), name, args);
    if (name === 'keepCredential') expect(outcome).toEqual({ ok: true, value: false });
    else expect(outcome).toEqual({ ok: true, value: { ok: false, kind: 'network', reason: 'incompatible' } });
    expect(f.calls).toEqual([]);
  });

  it.each([
    ['an invite preview', { operation: 'previewInvite', body: { code: 'secret-invite-code' } }],
    ['a sign-in link preview', { operation: 'previewSignInLink', body: { code: 'secret-link-code' } }],
    ['a channel list', { operation: 'listChannels' }],
  ] as const)('sends no request but the health check when the server is not one the app may sign in to: %s (issue #946)', async (_name, request) => {
    const f = fixture();
    f.permit.value = false;
    expect(await f.ipc.invoke(f.event(), 'request', [request])).toEqual({ ok: true, value: { kind: 'none', reason: 'incompatible' } });
    expect(f.calls).toEqual([]);
    expect(await f.ipc.invoke(f.event(), 'request', [{ operation: 'health' }])).toEqual({ ok: true, value: { ran: 'request' } });
    expect(f.calls).toEqual([['request', [{ operation: 'health' }]]]);
  });

  // The secrets made for someone else (issue #1768): one function each, the
  // operation fixed by the function, the body checked against its validator.
  it.each([
    ['createMemberLink', [{ kind: 'member' }], ['display', ['createMemberLink', undefined, { kind: 'member' }]]],
    ['createSignInLink', [{ label: 'phone' }], ['display', ['createSignInLink', undefined, { label: 'phone' }]]],
    ['totpEnroll', [], ['display', ['totpEnroll', undefined, undefined]]],
    ['generateRecoveryCodes', [], ['display', ['generateRecoveryCodes', undefined, undefined]]],
    ['createPrincipalSignInLink', [{ id: 12, body: { purpose: 'sign_in' } }], ['display', ['createPrincipalSignInLink', { id: 12 }, { purpose: 'sign_in' }]]],
    ['issueRecoveryResetLink', [12], ['display', ['issueRecoveryResetLink', { id: 12 }, undefined]]],
    ['createPrincipalCredential', [{ id: 12, body: { label: 'ci' } }], ['display', ['createPrincipalCredential', { id: 12 }, { label: 'ci' }]]],
    ['createHook', [{ channel: 'general', principal: 12 }], ['display', ['createHook', undefined, { channel: 'general', principal: 12 }]]],
  ] as const)('runs %s as its own operation and nothing else, right after the person’s own click', async (name, args, call) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: true, value: { ran: 'display' } });
    expect(f.calls).toEqual([call]);
  });

  it.each([
    ['createMemberLink', []],
    ['createMemberLink', [{}]],
    ['createMemberLink', [{ kind: 'member' }, 'extra']],
    ['createMemberLink', ['member']],
    ['createSignInLink', [{ label: 5 }]],
    ['totpEnroll', [{}]],
    ['generateRecoveryCodes', [{}]],
    ['createPrincipalSignInLink', [{ body: { purpose: 'sign_in' } }]],
    ['createPrincipalSignInLink', [{ id: '12', body: { purpose: 'sign_in' } }]],
    ['createPrincipalSignInLink', [{ id: -1, body: { purpose: 'sign_in' } }]],
    ['createPrincipalSignInLink', [{ id: 1.5, body: {} }]],
    ['createPrincipalSignInLink', [{ id: 12, body: { purpose: 'sign_in' }, operation: 'login' }]],
    ['createPrincipalCredential', [{ id: 12 }]],
    ['createPrincipalCredential', [{ id: 12, body: { label: 5 } }]],
    ['createHook', [{ channel: 'general' }]],
    ['createHook', [{ channel: 'general', principal: 'x' }]],
    ['createMemberLink', [{ kind: 'member', extra: 1 }]],
    ['createPrincipalCredential', [{ id: 12, body: { label: 'ci', token: 'x' } }]],
    ['createPrincipalCredential', [{ id: 2 ** 53, body: { label: 'ci' } }]],
    ['createPrincipalSignInLink', [{ id: 2 ** 53, body: { purpose: 'sign_in' } }]],
    ['issueRecoveryResetLink', ['12']],
    ['issueRecoveryResetLink', [0]],
    ['issueRecoveryResetLink', [12, { approval_id: 1 }]],
  ] as const)('refuses a bad shape: %s %j', async (name, args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it.each([
    ['createMemberLink', [{ kind: 'member' }]],
    ['createSignInLink', [{}]],
    ['totpEnroll', []],
    ['generateRecoveryCodes', []],
    ['createPrincipalSignInLink', [{ id: 12, body: {} }]],
    ['issueRecoveryResetLink', [12]],
    ['createPrincipalCredential', [{ id: 12, body: { label: 'ci' } }]],
    ['createHook', [{ channel: 'general', principal: 12 }]],
  ] as const)('refuses %s from a script with no click or key just before it, and sends nothing (issue #1768)', async (name, args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls).toEqual([]);
  });

  it('keeps what a failing display function was given out of the log and the answer', async () => {
    const f = fixture();
    const marker = 'display-marker-canary-7731';
    const logs: string[] = [];
    const throwing = { display: () => Promise.reject(new Error(`boom ${marker}`)) } as unknown as Service;
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: throwing, feeds: {} as Feeds, files: {} as Files, gestures: { take: () => 'pointer' as const },
      profiles: { signInPermitted: () => true } as unknown as ProfilesApi, voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi,
      notifications: {} as NotificationsApi, invites: {} as InvitesApi, now: () => 0, log: (line) => logs.push(line),
    });
    const answer = await ipc.invoke(f.event(), 'createHook', [{ channel: 'general', principal: 12, label: marker }]);
    expect(answer).toEqual({ ok: false, kind: 'refused' });
    expect(JSON.stringify([answer, logs])).not.toContain(marker);
  });

  it.each([
    ['createMemberLink', [{ kind: 'member' }]],
    ['createSignInLink', [{}]],
    ['totpEnroll', []],
    ['generateRecoveryCodes', []],
    ['createPrincipalSignInLink', [{ id: 12, body: {} }]],
    ['createPrincipalCredential', [{ id: 12, body: { label: 'ci' } }]],
    ['createHook', [{ channel: 'general', principal: 12 }]],
  ] as const)('sends nothing for %s when the server is not one the app may sign in to', async (name, args) => {
    const f = fixture();
    f.input.recent = true;
    f.permit.value = false;
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: true, value: { kind: 'none', reason: 'incompatible' } });
    expect(f.calls).toEqual([]);
  });

  it('passes a feed call to the feeds with the caller’s document generation, and the parameters it parsed', async () => {
    const f = fixture();
    const document = f.gate.generation;
    await f.ipc.invoke(f.event(), 'feedSubscribe', [3, { kind: 'messages', channel: 'general', after: 41 }]);
    await f.ipc.invoke(f.event(), 'feedSubscribe', [4, { kind: 'events', channel: 'general', session: 9 }]);
    await f.ipc.invoke(f.event(), 'feedSubscribe', [5, { kind: 'occupancy' }]);
    await f.ipc.invoke(f.event(), 'feedAck', [3]);
    await f.ipc.invoke(f.event(), 'feedUnsubscribe', [3]);
    expect(f.calls).toEqual([
      ['feeds.subscribe', [document, 3, { kind: 'messages', channel: 'general', after: 41 }]],
      ['feeds.subscribe', [document, 4, { kind: 'events', channel: 'general', session: 9 }]],
      ['feeds.subscribe', [document, 5, { kind: 'occupancy' }]],
      ['feeds.ack', [document, 3]],
      ['feeds.unsubscribe', [document, 3]],
    ]);
  });

  it('checks a feed call’s caller like any other: a stale document subscribes nothing', async () => {
    const f = fixture();
    f.gate.begin();
    expect(await f.ipc.invoke(f.event(), 'feedSubscribe', [1, { kind: 'occupancy' }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('refuses arguments that are not plain data: functions, class instances, cycles-by-depth, huge arrays', async () => {
    const f = fixture();
    const deep: Record<string, unknown> = {};
    let cursor = deep;
    for (let i = 0; i < 40; i++) {
      const next: Record<string, unknown> = {};
      cursor['n'] = next;
      cursor = next;
    }
    for (const arg of [() => 1, new Map(), new Date(), new Uint8Array(2), Symbol('s'), 10n, Number.NaN, deep, new Array<number>(20_000).fill(1)]) {
      expect(await f.ipc.invoke(f.event(), 'profileAdd', [arg]), typeof arg).toEqual({ ok: false, kind: 'refused' });
    }
    expect(plain({ a: [1, 'b', null, true] })).toBe(true);
    expect(plain(Object.create(null))).toBe(true);
    expect(plain(new (class X { value = 1; })())).toBe(false);
  });

  it('refuses an argument over its byte cap', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'profileAdd', ['a'.repeat(5000)])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(size)');
    expect(await f.ipc.invoke(f.event(), 'signInWithPassword', [{ name: 'a', password: 'p'.repeat(20_000) }])).toEqual({ ok: false, kind: 'refused' });
  });

  it('limits each function’s rate per minute, and starts again in the next', async () => {
    const f = fixture();
    let accepted = 0;
    for (let i = 0; i < 40; i++) if ((await f.ipc.invoke(f.event(), 'signInWithPassword', [{ name: 'a', password: 'b' }])).ok) accepted++;
    expect(accepted).toBe(30);
    expect(f.logs.at(-1)).toContain('(rate)');
    // Another function has its own budget.
    expect((await f.ipc.invoke(f.event(), 'serverAddress', [])).ok).toBe(true);
    f.clock.now += 60_001;
    expect((await f.ipc.invoke(f.event(), 'signInWithPassword', [{ name: 'a', password: 'b' }])).ok).toBe(true);
  });

  it('says only "refused" when a function throws, and logs no argument', async () => {
    const f = fixture();
    const ipc = new Ipc({
      owned: () => f.contents,
      gate: f.gate,
      service: {} as Service,
      feeds: {} as Feeds,
      files: {} as Files,
      gestures: { take: () => null },
      profiles: { add: () => { throw new Error('boom secret-arg'); } } as unknown as ProfilesApi,
      voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      now: () => 0,
      log: (line) => f.logs.push(line),
    });
    expect(await ipc.invoke(f.event(), 'profileAdd', ['secret-arg'])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.join('\n')).not.toContain('secret-arg');
  });
});

describe('the credential-replacing writes (issue #1422)', () => {
  const change = { operation: 'changePassword', body: { current: 'old-pw', password: 'new-pw' } };

  it('passes a good request to replaceCredential with the operation and body, and nothing else', async () => {
    const f = fixture();
    await f.ipc.invoke(f.event(), 'replaceCredential', [change]);
    await f.ipc.invoke(f.event(), 'replaceCredential', [{ operation: 'setPassword', body: { password: 'new-pw', proof: 'code' } }]);
    await f.ipc.invoke(f.event(), 'replaceCredential', [{ operation: 'convertGuest', body: { name: 'ada', password: 'new-pw' } }]);
    await f.ipc.invoke(f.event(), 'replaceCredential', [{ operation: 'reauth', body: { password: 'pw', code: '123456' } }]);
    expect(f.calls).toEqual([
      ['replaceCredential', ['changePassword', { current: 'old-pw', password: 'new-pw' }]],
      ['replaceCredential', ['setPassword', { password: 'new-pw', proof: 'code' }]],
      ['replaceCredential', ['convertGuest', { name: 'ada', password: 'new-pw' }]],
      ['replaceCredential', ['reauth', { password: 'pw', code: '123456' }]],
    ]);
  });

  it.each([
    ['no argument', []],
    ['a second argument', [change, 'x']],
    ['a bare body', [{ current: 'a', password: 'b' }]],
    ['a string', ['changePassword']],
    ['an extra key', [{ ...change, token: 'conch_x' }]],
    ['a missing body', [{ operation: 'changePassword' }]],
    ['a missing operation', [{ body: change.body }]],
    ['an extra key in the body', [{ operation: 'changePassword', body: { current: 'a', password: 'b', admin: true } }]],
    ['a body of the wrong type', [{ operation: 'changePassword', body: { current: 1, password: 'b' } }]],
    ['a body of another operation', [{ operation: 'changePassword', body: { name: 'ada', password: 'b' } }]],
    ['an array body', [{ operation: 'reauth', body: [] }]],
    ['an operation outside the family', [{ operation: 'login', body: { name: 'ada', password: 'b' } }]],
    ['an operation that is not one', [{ operation: 'constructor', body: {} }]],
    ['a non-string operation', [{ operation: 7, body: {} }]],
    ['an oversize password', [{ operation: 'changePassword', body: { current: 'a', password: 'p'.repeat(20_000) } }]],
  ])('refuses %s, executes nothing, and logs no password', async (_name, args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'replaceCredential', args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
    expect(f.logs.join('\n')).not.toContain('old-pw');
    expect(f.logs.join('\n')).not.toContain('new-pw');
  });

  it('limits its rate like the sign-in steps', async () => {
    const f = fixture();
    let accepted = 0;
    for (let i = 0; i < 40; i++) if ((await f.ipc.invoke(f.event(), 'replaceCredential', [change])).ok) accepted++;
    expect(accepted).toBe(30);
    expect(f.logs.at(-1)).toContain('(rate)');
  });

  it('sends nothing when the server is not one the app may sign in to', async () => {
    const f = fixture();
    f.permit.value = false;
    expect(await f.ipc.invoke(f.event(), 'replaceCredential', [change])).toEqual({ ok: true, value: { ok: false, kind: 'network', reason: 'incompatible' } });
    expect(f.calls).toEqual([]);
  });

  it('keeps the rotated credential where the old one was kept, and answers the account without a token', async () => {
    const f = fixture();
    const who = { id: 7, kind: 'human', name: 'ada', role: 'member' } as const;
    const bound: unknown[] = [];
    const ipc = new Ipc({
      owned: () => f.contents,
      gate: f.gate,
      service: { replaceCredential: () => Promise.resolve({ ok: true, who, answer: { revoked: 1 } }) } as unknown as Service,
      feeds: {} as Feeds,
      files: {} as Files,
      gestures: { take: () => null },
      profiles: { signInPermitted: () => true, windowOnlyOperator: () => false, active: null, signedIn: (account: unknown) => { bound.push(account); return Promise.resolve(true); } } as unknown as ProfilesApi,
      voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      now: () => 0,
      log: () => undefined,
    });
    const answer = await ipc.invoke(f.event(), 'replaceCredential', [change]);
    expect(answer).toEqual({ ok: true, value: { ok: true, who, answer: { revoked: 1 } } });
    expect(JSON.stringify(answer)).not.toContain('token');
    expect(bound).toEqual([{ id: 7, name: 'ada', lasting: true, guest: false }]);
  });
});

describe('kept operator sign-in requests', () => {
  it.each([
    [true, true],
    [true, false],
    [false, true],
  ])('requires protected storage (%s) and opt-in (%s) before sending keep', async (protectedStorage, keep) => {
    const f = fixture();
    f.protectedStorage.value = protectedStorage;
    const code = { challenge: 'challenge', code: '123456' };
    await f.ipc.invoke(f.event(), 'signInWithCode', [{ ...code, client: 'desktop', keep, device_name: 'renderer-name' }]);
    const request = protectedStorage && keep
      ? { ...code, client: 'desktop', keep: true, device_name: expect.stringMatching(/^[a-zA-Z0-9.-]{1,100}$/) as unknown }
      : code;
    expect(f.calls.filter(([name]) => name === 'signIn')).toEqual([['signIn', ['loginTotp', request]]]);
    expect(JSON.stringify(f.calls)).not.toContain('renderer-name');
  });

  // Issue #3128: where the server said operators sign in as members, the
  // code step has no keep of its own. The code goes alone, storage is not
  // asked, and the sign-in is bound with no operator keep intent: main keeps
  // it as a member's.
  it.each([true, false])('sends the code alone where operators sign in as members (page asked keep: %s)', async (keep) => {
    const f = fixture();
    f.asMembers.value = true;
    f.signIn.outcome = { ok: true, who: { id: 7, kind: 'human', name: 'op', role: 'operator',
      auth: { scope: 'full', password_set: true, setup_complete: true, totp_enrolled: true },
    }, answer: {} };
    const code = { challenge: 'challenge', code: '123456' };
    await f.ipc.invoke(f.event(), 'signInWithCode', [{ ...code, keep, client: 'desktop', device_name: 'renderer-name' }]);
    expect(f.calls.filter(([name]) => name === 'signIn')).toEqual([['signIn', ['loginTotp', code]]]);
    expect(f.calls.map(([name]) => name)).not.toContain('profiles.operatorKeepAvailable');
    expect(f.calls.at(-1)).toEqual(['profiles.signedIn', [{ id: 7, name: 'op', lasting: false, guest: false, operator: 'totp' }, undefined, undefined, f.activation, 'tok-minted']]);
  });

  // Issue #3128 with #3161's rule: an operator's credential is handed on as a
  // member's (memberShaped) only from the operator's own password sign-in,
  // with a member sign-in's shape, where the window's verdict and /healthz
  // asked again both say operators_as_members. Anything else is today's
  // operator: no shape, so main never puts it in the keyring.
  describe('the member shape of an operator sign-in (issue #3128)', () => {
    const shaped: SignInOutcome = { ok: true, who: { id: 7, kind: 'human', name: 'op', role: 'operator',
      auth: { scope: 'full', password_set: true, setup_complete: true, expires_at: '2027-01-01T00:00:00Z' },
    }, answer: {} };
    const OPERATOR = { id: 7, name: 'op', lasting: false, guest: false, operator: 'password' };
    const bound = (f: Fixture): unknown => f.calls.filter(([name]) => name === 'profiles.signedIn').at(-1)?.[1];
    const password = ['signInWithPassword', [{ name: 'op', password: 'pw' }]] as const;

    it.each([
      ['the password step', password, 'password'],
      ['the code step', ['signInWithCode', [{ challenge: 'c', code: '123456' }]], undefined],
      ['a password change', ['replaceCredential', [{ operation: 'changePassword', body: { current: 'old-pw', password: 'new-pw' } }]], undefined],
    ] as const)('keeps it from %s where both answers say so', async (_name, [channel, args], intent) => {
      const f = fixture();
      f.asMembers.value = true;
      f.asMembersNow.value = true;
      f.signIn.outcome = shaped;
      await f.ipc.invoke(f.event(), channel, args);
      expect(bound(f)).toEqual([{ ...OPERATOR, memberShaped: true }, undefined, intent, f.activation, 'tok-minted']);
    });

    // The server keeps the replaced credential's class: a window-only one
    // (a pasted script credential with an expiry) is never promoted by a
    // password change, whatever its shape (security review of #3128).
    it('drops it from a password change over a window-only credential', async () => {
      const f = fixture();
      f.asMembers.value = true;
      f.asMembersNow.value = true;
      f.windowOnly.value = true;
      f.signIn.outcome = shaped;
      await f.ipc.invoke(f.event(), 'replaceCredential', [{ operation: 'changePassword', body: { current: 'old-pw', password: 'new-pw' } }]);
      expect(bound(f)).toEqual([OPERATOR, undefined, undefined, f.activation, 'tok-minted']);
      expect(f.calls.map(([name]) => name)).not.toContain('profiles.operatorsAsMembersNow');
    });

    it.each([
      ['the window\'s verdict does not say so', false, true],
      ['/healthz asked again does not say so (or cannot be reached)', true, false],
    ])('drops it where %s', async (_name, verdict, now) => {
      const f = fixture();
      f.asMembers.value = verdict;
      f.asMembersNow.value = now;
      f.signIn.outcome = shaped;
      await f.ipc.invoke(f.event(), ...password);
      expect(bound(f)).toEqual([OPERATOR, undefined, 'password', f.activation, 'tok-minted']);
      // No second question without the first answer.
      expect(f.calls.some(([name]) => name === 'profiles.operatorsAsMembersNow')).toBe(verdict);
    });

    it.each([
      ['a sign-in link', ['redeemSignInLink', [{ code: 'abc' }]]],
      ['an invite', ['redeemInvite', [{ code: 'abc', name: 'op', password: 'pw' }]]],
      ['a guest conversion', ['replaceCredential', [{ operation: 'convertGuest', body: { name: 'op', password: 'pw' } }]]],
    ] as const)('drops it from %s, which is not the operator\'s own password sign-in', async (_name, [channel, args]) => {
      const f = fixture();
      f.asMembers.value = true;
      f.asMembersNow.value = true;
      f.signIn.outcome = shaped;
      await f.ipc.invoke(f.event(), channel, args);
      expect(bound(f)).toEqual([OPERATOR, undefined, undefined, f.activation, 'tok-minted']);
      expect(f.calls.map(([name]) => name)).not.toContain('profiles.operatorsAsMembersNow');
    });

    it('never gives it to a credential without the shape (a script\'s), whatever the server says', async () => {
      const f = fixture();
      f.asMembers.value = true;
      f.asMembersNow.value = true;
      f.signIn.outcome = { ok: true, who: { id: 7, kind: 'human', name: 'op', role: 'operator',
        auth: { scope: 'full', password_set: true, setup_complete: true, expires_at: '2027-01-01T00:00:00Z', idle_expires_at: '2026-12-20T00:00:00Z' },
      }, answer: {} };
      await f.ipc.invoke(f.event(), ...password);
      expect(bound(f)).toEqual([OPERATOR, undefined, 'password', f.activation, 'tok-minted']);
    });
  });

  it('leaves the password challenge free of operator keep fields', async () => {
    const f = fixture();
    const password = { name: 'op', password: 'password' };
    await f.ipc.invoke(f.event(), 'signInWithPassword', [{ ...password, keep: true, client: 'desktop', device_name: 'test' }]);
    expect(f.calls).toEqual([['signIn', ['login', password]]]);
  });

  it.each([
    ['signInWithPassword', { name: 'op', password: 'password' }, true, 'password', 'password'],
    ['signInWithCode', { challenge: 'challenge', code: '123456', keep: true }, true, 'kept', 'requested'],
    ['signInWithCode', { challenge: 'challenge', code: '123456', keep: true }, false, 'totp', 'unavailable'],
    ['signInWithCode', { challenge: 'challenge', code: '123456' }, true, 'totp', undefined],
  ] as const)('binds %s with the main process’s keep intent (%s, storage %s, %s, %s)', async (channel, body, storage, operator, intent) => {
    const f = fixture();
    f.protectedStorage.value = storage;
    f.signIn.outcome = { ok: true, who: { id: 7, kind: 'human', name: 'op', role: 'operator',
      auth: { scope: 'full', password_set: true, setup_complete: true, kept: operator === 'kept', totp_enrolled: operator !== 'password' },
    }, answer: {} };
    expect(await f.ipc.invoke(f.event(), channel, [body])).toEqual({ ok: true, value: f.signIn.outcome });
    // With the window in force when the page asked (issue #3109).
    expect(f.calls.at(-1)).toEqual(['profiles.signedIn', [{ id: 7, name: 'op', lasting: false, guest: false, operator }, undefined, intent, f.activation, 'tok-minted']]);
  });

  it.each([
    ['ended', 'operator_keep_save_failed'],
    ['unsent', 'operator_keep_save_unconfirmed'],
    ['unconfirmed', 'operator_keep_save_unconfirmed'],
  ] as const)('reports a failed operator seal when revocation is %s', async (keepFailure, code) => {
    const f = fixture();
    f.signIn.outcome = { ok: true, who: { id: 7, kind: 'human', name: 'op', role: 'operator' }, answer: {} };
    f.signIn.binding = { keepFailure };
    expect(await f.ipc.invoke(f.event(), 'signInWithCode', [{ challenge: 'challenge', code: '123456', keep: true }]))
      .toEqual({ ok: true, value: { ok: false, kind: 'invalid', status: 409, code } });
  });
});

describe('desktop notifications (issue #1590)', () => {
  const request = { tag: 'private-tag', title: 'private title', body: 'private body', channel: 'general' };

  it('passes only the parsed fields with the caller’s activation and document', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'notify', [request])).toEqual({ ok: true, value: true });
    expect(await f.ipc.invoke(f.event(), 'notifyClose', [{ tag: request.tag }])).toEqual({ ok: true, value: true });
    expect(f.calls).toEqual([
      ['notifications.show', [f.activation, f.gate.generation, request]],
      ['notifications.close', [f.activation, f.gate.generation, request.tag]],
    ]);
  });

  it('accepts the largest valid request, every character escaped, and closes it by its tag', async () => {
    const f = fixture();
    const big = { tag: '"'.repeat(TAG_MAX), title: '"'.repeat(128), body: '"'.repeat(200), channel: '"'.repeat(VOICE_CONTROL_MAX_CHANNEL_BYTES) };
    expect(await f.ipc.invoke(f.event(), 'notify', [big])).toEqual({ ok: true, value: true });
    expect(await f.ipc.invoke(f.event(), 'notifyClose', [{ tag: big.tag }])).toEqual({ ok: true, value: true });
    expect(f.calls.map(([name]) => name)).toEqual(['notifications.show', 'notifications.close']);
  });

  it.each([
    ['a subframe', (f: Fixture) => f.event({ senderFrame: frame('subframe', { parent: f.main }) })],
    ['a stale generation', (f: Fixture) => { f.gate.begin(); return f.event(); }],
  ])('refuses notify from %s before the native service', async (_name, event) => {
    const f = fixture();
    expect(await f.ipc.invoke(event(f), 'notify', [request])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('drops and counts a storm past 30 a minute without logging its content', async () => {
    const f = fixture();
    let accepted = 0;
    for (let i = 0; i < 35; i++) if ((await f.ipc.invoke(f.event(), 'notify', [request])).ok) accepted++;
    expect(accepted).toBe(30);
    expect(f.calls).toHaveLength(30);
    expect(f.ipc.refusals).toBe(5);
    expect(f.logs.at(-1)).toContain('(rate)');
    expect(f.logs.join('\n')).not.toContain('private');
  });

  it('gates the synchronous OS support check and returns only a boolean', () => {
    const f = fixture();
    expect(f.ipc.notificationSupported(f.event(), [])).toEqual({ ok: true, value: true });
    expect(f.calls).toEqual([['notifications.supported', []]]);
    expect(f.ipc.notificationSupported(f.event(), ['extra'])).toEqual({ ok: false, kind: 'refused' });
    expect(f.ipc.notificationSupported(f.event({ senderFrame: null }), [])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toHaveLength(1);
  });
});

describe('the registry', () => {
  it('registers one handler per invoked function and no other channel', () => {
    const f = fixture();
    const channels: string[] = [];
    f.ipc.register({ handle: (channel) => void channels.push(channel) });
    expect(channels.sort()).toEqual(INVOKED_FUNCTIONS.map((n) => `conch:${n}`).sort());
    expect(channels).toHaveLength(INVOKED_FUNCTIONS.length);
  });

  it('accepts a notification tag for a long origin, up to 512 characters', async () => {
    const f = fixture();
    const tag = `https://${'a'.repeat(240)}.example:8443:7:123456`;
    expect((await f.ipc.invoke(f.event(), 'notify', [{ tag, title: 't', body: 'b', channel: 'general' }])).ok).toBe(true);
  });

  it('registers exactly the synchronous support channel and answers it with an Envelope', () => {
    const f = fixture();
    const handlers = new Map<string, (event: IpcMainEvent, ...args: unknown[]) => void>();
    f.ipc.registerNotificationSupport({ on: (channel, listener) => (handlers.set(channel, listener), undefined as never) });
    expect([...handlers.keys()]).toEqual(['conch:notificationSupported']);
    const holder: { returnValue: unknown } = Object.assign(f.event(), { returnValue: undefined });
    handlers.get('conch:notificationSupported')?.(holder as unknown as IpcMainEvent);
    expect(holder.returnValue).toEqual({ ok: true, value: true });
  });

  it('parses a request the way the table says', () => {
    expect(parseRequest({ operation: 'whoami' })).toEqual({ operation: 'whoami' });
    expect(parseRequest({ operation: 'login', body: {} })).toBeNull();
  });

  it('lets ifMatch through on the voice preferences’ write, as a tag, and on nothing else (issue #3581)', () => {
    const ifMatch = `"${'a'.repeat(64)}"`;
    const write = { operation: 'putVoicePreferences', body: { volumes: [] } };
    expect(parseRequest({ ...write, ifMatch })).toEqual({ ...write, ifMatch });
    for (const bad of ['', '*', 'a', `W/${ifMatch}`, `${ifMatch}, ${ifMatch}`, `${ifMatch}\r\nX: y`, `${ifMatch}\n`, 7, null]) {
      expect(parseRequest({ ...write, ifMatch: bad })).toBeNull();
    }
    expect(parseRequest({ operation: 'getVoicePreferences', ifMatch })).toBeNull();
    const other = { operation: 'putNotificationPreferences', body: { policy: 'all', muted: [], preview: true, quiet_when_unreachable: false } };
    expect(parseRequest(other)).not.toBeNull();
    expect(parseRequest({ ...other, ifMatch })).toBeNull();
  });

  it('lets previewAs through on the five previewable reads, and on nothing else (issue #1540)', () => {
    const params = { listMembers: { channel: 'general' } } as const;
    for (const operation of ['preview', 'listChannels', 'channelDirectory', 'directoryMembers', 'listMembers'] as const) {
      const p = operation === 'listMembers' ? params.listMembers : undefined;
      expect(parseRequest({ operation, ...(p === undefined ? {} : { params: p }), previewAs: 7 })).toEqual({ operation, ...(p === undefined ? {} : { params: p }), previewAs: 7 });
    }
    // Operations main's own table does not mark previewable: a read, a write,
    // an open one. The renderer's word is not asked.
    expect(parseRequest({ operation: 'whoami', previewAs: 7 })).toBeNull();
    expect(parseRequest({ operation: 'listMessages', params: { channel: 'a' }, previewAs: 7 })).toBeNull();
    expect(parseRequest({ operation: 'postMessage', params: { channel: 'a' }, body: { body: 'x' }, previewAs: 7 })).toBeNull();
    expect(parseRequest({ operation: 'health', previewAs: 7 })).toBeNull();
    // A claim of being previewable changes nothing: there is no such key.
    expect(parseRequest({ operation: 'whoami', previewAs: 7, previewable: true })).toBeNull();
    // The target is a positive whole number.
    for (const bad of [0, -1, 1.5, '7', null, Number.NaN, Number.MAX_SAFE_INTEGER + 1]) {
      expect(parseRequest({ operation: 'listChannels', previewAs: bad })).toBeNull();
    }
  });
});

describe('the caller check alone', () => {
  it('is null for the one document', () => {
    const f = fixture();
    expect(checkCaller(f.event(), f.contents, f.gate)).toBeNull();
  });
});

describe('the voice family (issue #1374)', () => {
  const join = { channel: 'general', muted: false, deafened: false };

  it('has no function whose name says press, release, transmit, gate or ptt', () => {
    for (const name of [...VOICE_FUNCTIONS, ...INVOKED_FUNCTIONS]) expect(name).not.toMatch(/press|release|transmit|gate|ptt/i);
  });

  it('passes the parsed arguments to the service and gives its answer back', async () => {
    const f = fixture();
    f.input.recent = true;
    await f.ipc.invoke(f.event(), 'voiceState', []);
    await f.ipc.invoke(f.event(), 'voiceJoin', [join]);
    await f.ipc.invoke(f.event(), 'voiceLeave', []);
    await f.ipc.invoke(f.event(), 'voiceRetry', []);
    await f.ipc.invoke(f.event(), 'voiceRejoin', [2]);
    await f.ipc.invoke(f.event(), 'voiceSetMute', [true]);
    await f.ipc.invoke(f.event(), 'voiceSetDeafen', [false]);
    await f.ipc.invoke(f.event(), 'voiceSetDevices', [{ output: 'Speakers' }]);
    await f.ipc.invoke(f.event(), 'voiceSetDevices', [{ input: 'Mic', output: 'Speakers' }]);
    await f.ipc.invoke(f.event(), 'voiceSetTalkMode', ['open']);
    await f.ipc.invoke(f.event(), 'voiceSetTalkMode', ['push_to_talk']);
    await f.ipc.invoke(f.event(), 'voiceSetVolumes', [[]]);
    await f.ipc.invoke(f.event(), 'voiceSetVolumes', [[{ principal: 7, percent: 0 }, { principal: Number.MAX_SAFE_INTEGER, percent: 100 }]]);
    await f.ipc.invoke(f.event(), 'voiceCallQuality', []);
    await f.ipc.invoke(f.event(), 'voiceDevices', []);
    await f.ipc.invoke(f.event(), 'voiceSaveDevice', [{ key: 'audio.output', value: 'default' }]);
    await f.ipc.invoke(f.event(), 'voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'open' }]);
    await f.ipc.invoke(f.event(), 'voiceKeyDevices', []);
    await f.ipc.invoke(f.event(), 'voiceSaveTalkBinding', [{ deviceId: 'abc-123', code: 275 }]);
    await f.ipc.invoke(f.event(), 'voiceSaveTalkBinding', [{ windowsCode: 'Mouse5', generation: 7 }]);
    await f.ipc.invoke(f.event(), 'voiceSaveTalkBinding', [{ deviceId: 'abc-123', code: 30, binding: 'mute' }]);
    expect(f.calls).toEqual([
      ['voice.state', []],
      ['voice.join', [join]],
      // The person's Leave ends the screen companion first (issue #1579).
      ['companion.end', ['leave']],
      ['voice.leave', []],
      ['voice.retry', []],
      ['voice.rejoin', [2, expect.any(Function), expect.any(Function)]],
      ['voice.setMute', [true]],
      ['voice.setDeafen', [false]],
      ['voice.setDevices', [{ output: 'Speakers' }]],
      ['voice.setDevices', [{ input: 'Mic', output: 'Speakers' }]],
      ['voice.setTalkMode', ['open']],
      ['voice.setTalkMode', ['push_to_talk']],
      ['voice.setVolumes', [new Map()]],
      ['voice.setVolumes', [new Map([[7, 0], [Number.MAX_SAFE_INTEGER, 100]])]],
      ['voice.callQuality', []],
      ['voice.devices', []],
      ['voice.saveDevice', [{ key: 'audio.output', value: 'default' }]],
      ['voice.saveDevice', [{ key: 'audio.talk_mode', value: 'open' }]],
      ['voice.keyDevices', []],
      ['voice.saveTalkBinding', [{ deviceId: 'abc-123', code: 275 }]],
      ['voice.saveTalkBinding', [{ windowsCode: 'Mouse5', generation: 7 }]],
      ['voice.saveTalkBinding', [{ deviceId: 'abc-123', code: 30, binding: 'mute' }]],
    ]);
    expect(f.ipc.refusals).toBe(0);
  });

  it.each([
    ['voiceSaveTalkBinding', [{ windowsCode: 'KeyA', generation: -1 }]],
    ['voiceSaveTalkBinding', [{ windowsCode: 'KeyA', generation: 1, binding: 'deafen' }]],
    ['voiceSaveTalkBinding', [{ windowsCode: 'KeyA', generation: 1, text: 'private' }]],
    ['voiceSaveTalkBinding', [{ windowsCode: 'private text', generation: 1 }]],
    ['voiceSaveTalkBinding', [{ windowsCode: 'KeyA' }]],
    ['voiceState', [1]],
    ['voiceCallQuality', [7]],
    ['voiceLeave', ['x']],
    ['voiceRetry', [{}]],
    ['voiceRejoin', []],
    ['voiceRejoin', [-1]],
    ['voiceRejoin', [1.5]],
    ['voiceRejoin', ['2']],
    ['voiceJoin', []],
    ['voiceJoin', ['general']],
    ['voiceJoin', [null]],
    ['voiceJoin', [[]]],
    ['voiceJoin', [{ channel: 'general', muted: false }]],
    // The protocol's own rules (validChannel, validDeviceName): a blank
    // channel, a lone surrogate, and a quote or backslash in a device name.
    ['voiceJoin', [{ channel: '   ', muted: false, deafened: false }]],
    ['voiceJoin', [{ channel: 'gen\ud800eral', muted: false, deafened: false }]],
    ['voiceSetDevices', [{ input: 'Mic "USB"' }]],
    ['voiceSetDevices', [{ output: 'Speakers\\1' }]],
    ['voiceJoin', [{ muted: false, deafened: false }]],
    ['voiceJoin', [{ ...join, extra: 1 }]],
    ['voiceJoin', [{ ...join, token: 't' }]],
    ['voiceJoin', [{ ...join, helperPath: '/bin/sh' }]],
    ['voiceJoin', [{ ...join, channel: '' }]],
    ['voiceJoin', [{ ...join, channel: 5 }]],
    ['voiceJoin', [{ ...join, channel: 'a\nb' }]],
    ['voiceJoin', [{ ...join, channel: 'a\u0000b' }]],
    ['voiceJoin', [{ ...join, channel: 'x'.repeat(401) }]],
    ['voiceJoin', [{ ...join, channel: '\u00e9'.repeat(201) }]],
    ['voiceJoin', [{ ...join, muted: 'no' }]],
    ['voiceJoin', [{ ...join, deafened: 0 }]],
    ['voiceJoin', [join, 'extra']],
    ['voiceSetMute', []],
    ['voiceSetMute', ['true']],
    ['voiceSetMute', [1]],
    ['voiceSetMute', [{ muted: true }]],
    ['voiceSetMute', [true, false]],
    ['voiceSetDeafen', [null]],
    ['voiceSetDeafen', ['false']],
    ['voiceSetDevices', []],
    ['voiceSetDevices', [{}]],
    ['voiceSetDevices', ['Mic']],
    ['voiceSetDevices', [{ input: '' }]],
    ['voiceSetDevices', [{ input: 5 }]],
    ['voiceSetDevices', [{ input: 'a\nb' }]],
    ['voiceSetDevices', [{ input: 'x'.repeat(256) }]],
    ['voiceSetDevices', [{ output: 'x'.repeat(256) }]],
    ['voiceSetDevices', [{ input: 'Mic', path: '/dev/snd' }]],
    ['voiceSetDevices', [{ other: 'Mic' }]],
    ['voiceSetDevices', [{ input: 'Mic' }, 'extra']],
    ['voiceSetTalkMode', []],
    ['voiceSetTalkMode', ['hold']],
    ['voiceSetTalkMode', ['press']],
    ['voiceSetTalkMode', ['OPEN']],
    ['voiceSetTalkMode', [{ mode: 'open' }]],
    ['voiceSetTalkMode', ['open', 'extra']],
    ['voiceSetTalkMode', ['open', false]],
    ['voiceSetTalkMode', ['open', { save: true }]],
    ['voiceSetTalkMode', ['open', true, 'extra']],
    ['voiceSetTalkMode', ['hold', true]],
    ['voiceSetTalkMode', ['toString']],
    // How loud each person is (issue #3576): the protocol's own bounds, each
    // person once, and nothing but the two.
    ['voiceSetVolumes', []],
    ['voiceSetVolumes', [null]],
    ['voiceSetVolumes', [{ 7: 0 }]],
    ['voiceSetVolumes', [[7, 0]]],
    ['voiceSetVolumes', [[null]]],
    ['voiceSetVolumes', [[{ principal: 7 }]]],
    ['voiceSetVolumes', [[{ percent: 0 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: -1 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: 101 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: 0.5 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: '50' }]]],
    ['voiceSetVolumes', [[{ principal: 0, percent: 50 }]]],
    ['voiceSetVolumes', [[{ principal: -7, percent: 50 }]]],
    ['voiceSetVolumes', [[{ principal: 1.5, percent: 50 }]]],
    ['voiceSetVolumes', [[{ principal: 2 ** 53, percent: 50 }]]],
    ['voiceSetVolumes', [[{ principal: 'p7', percent: 50 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: 50, name: 'ada' }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: 0 }, { principal: 7, percent: 100 }]]],
    ['voiceSetVolumes', [[{ principal: 7, percent: 0 }], 'extra']],
    ['voiceSetVolumes', [Array.from({ length: 2049 }, (_, i) => ({ principal: i + 1, percent: 0 }))]],
    ['voiceKeyDevices', [1]],
    ['voiceSaveTalkBinding', []],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc' }]],
    ['voiceSaveTalkBinding', [{ code: 275 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 275, extra: 1 }]],
    ['voiceSaveTalkBinding', [{ deviceId: '/dev/input/by-id/x-event-kbd', code: 275 }]],
    ['voiceSaveTalkBinding', [{ deviceId: '', code: 275 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'x'.repeat(65), code: 275 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 5, code: 275 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 0 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 768 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 1.5 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: -1 }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: '275' }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 'KEY_F13' }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: Number.NaN }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 275 }, 'extra']],
    ['voiceDevices', [1]],
    ['voiceDevices', ['--json']],
    ['voiceSaveDevice', []],
    ['voiceSaveDevice', ['audio.input']],
    ['voiceSaveDevice', [{ key: 'audio.input' }]],
    ['voiceSaveDevice', [{ value: 'Mic' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'Mic', extra: 1 }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'Mic' }, 'extra']],
    // Only the keys D3-7 saves; the key bindings are D3-10.
    ['voiceSaveDevice', [{ key: 'keys.talk', value: 'KEY_F13' }]],
    ['voiceSaveDevice', [{ key: 'keys.device', value: '/dev/input/by-id/x' }]],
    ['voiceSaveDevice', [{ key: 'server', value: 'http://evil.example' }]],
    ['voiceSaveDevice', [{ key: 'audio.release_tail_ms', value: '100' }]],
    ['voiceSaveDevice', [{ key: '--help', value: 'Mic' }]],
    ['voiceSaveDevice', [{ key: 'toString', value: 'Mic' }]],
    ['voiceSaveDevice', [{ key: 5, value: 'Mic' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 5 }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: '' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'a"b' }]],
    ['voiceSaveDevice', [{ key: 'audio.output', value: 'a\\b' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'a\nb' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'a\u2028b' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'a\ud800b' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'x'.repeat(256) }]],
    ['voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'hold' }]],
    ['voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'default' }]],
    ['voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'OPEN' }]],
  ])('refuses a bad argument before the service is called: %s %j', async (name, args) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('accepts a channel of exactly the byte cap and refuses one byte over', async () => {
    const f = fixture();
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: 'x'.repeat(400) }])).ok).toBe(true);
    expect((await f.ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: 'x'.repeat(401) }])).ok).toBe(false);
    // Two bytes a character: 200 fit, 201 do not.
    expect((await f.ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: '\u00e9'.repeat(200) }])).ok).toBe(true);
    expect((await f.ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: '\u00e9'.repeat(201) }])).ok).toBe(false);
  });

  it('refuses an oversized or non-plain argument before it is parsed', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: 'x'.repeat(5000) }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(size)');
    expect(await f.ipc.invoke(f.event(), 'voiceSetMute', [new Boolean(true)])).toEqual({ ok: false, kind: 'refused' });
    expect(await f.ipc.invoke(f.event(), 'voiceJoin', [Object.assign(Object.create({ inherited: 1 }) as object, join)])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it.each([
    ['voiceJoin', [{ channel: 'general', muted: false, deafened: false }]],
    ['voiceRetry', []],
    ['voiceRejoin', [2]],
    ['voiceSetTalkMode', ['open']],
    ['voiceSetTalkMode', ['open', true]],
    ['voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'open' }]],
    ['voiceSaveDevice', [{ key: 'audio.input', value: 'Mic' }]],
    ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 275 }]],
  ] as const)('refuses %s without a recent gesture and executes nothing', async (name, args) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls).toEqual([]);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), name, args)).ok).toBe(true);
    expect(f.calls).toHaveLength(1);
  });

  it('consumes one gesture for switching to open mic and saving it (issue #1993)', async () => {
    const gestures = new Gestures(() => 0);
    const f = fixture(gestures);
    f.contents.emit('input-event', {}, { type: 'rawKeyDown', key: 'Enter', code: 'Enter' });
    expect(await f.ipc.invoke(f.event(), 'voiceSetTalkMode', ['open', true])).toEqual({ ok: true, value: { ran: 'voice.setAndSaveTalkMode' } });
    expect(await f.ipc.invoke(f.event(), 'voiceSetTalkMode', ['open', true])).toEqual({ ok: false, kind: 'refused' });
    expect(await f.ipc.invoke(f.event(), 'voiceSaveDevice', [{ key: 'audio.talk_mode', value: 'open' }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([['voice.setAndSaveTalkMode', ['open']]]);
  });

  it('switches and saves push-to-talk when a radio arrow key follows an expired gesture', async () => {
    let now = 0;
    const gestures = new Gestures(() => now);
    const f = fixture(gestures);
    f.contents.emit('input-event', {}, { type: 'mouseUp' });
    now += LINK_GESTURE_MS + 1;
    f.contents.emit('input-event', {}, { type: 'rawKeyDown', key: 'ArrowUp', code: 'ArrowUp' });

    // The selected radio sends the same request on a keyboard change.
    expect(await f.ipc.invoke(f.event(), 'voiceSetTalkMode', ['push_to_talk', true])).toEqual({ ok: true, value: { ran: 'voice.setAndSaveTalkMode' } });
    expect(f.calls).toEqual([['voice.setAndSaveTalkMode', ['push_to_talk']]]);
    expect(gestures.take(f.contents, LINK_GESTURE_MS)).toBeNull();
  });

  it('saves push-to-talk without a gesture when no live switch is requested', async () => {
    const f = fixture();
    const choice = { key: 'audio.talk_mode', value: 'push_to_talk' };
    expect((await f.ipc.invoke(f.event(), 'voiceSaveDevice', [choice])).ok).toBe(true);
    expect(f.calls).toEqual([['voice.saveDevice', [choice]]]);
  });

  it('needs no gesture to leave, mute, deafen, set devices or choose push-to-talk, nor to read the state', async () => {
    const f = fixture();
    for (const [name, args] of [
      ['voiceState', []],
      ['voiceCallQuality', []],
      ['voiceDevices', []],
      ['voiceKeyDevices', []],
      ['voiceLeave', []],
      ['voiceSetMute', [true]],
      ['voiceSetDeafen', [true]],
      ['voiceSetDevices', [{ input: 'Mic' }]],
      ['voiceSetTalkMode', ['push_to_talk']],
    ] as const) {
      expect((await f.ipc.invoke(f.event(), name, args)).ok, name).toBe(true);
    }
    expect(f.ipc.refusals).toBe(0);
  });

  it('does not ask for a gesture of an open-mic request that is refused for its shape', async () => {
    const f = fixture();
    const asked: number[] = [];
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: {} as Service, feeds: {} as Feeds, files: {} as Files, profiles: {} as ProfilesApi, voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      gestures: { take: (_c, within) => { asked.push(within); return 'pointer'; } }, now: () => 0, log: () => undefined,
    });
    await ipc.invoke(f.event(), 'voiceSetTalkMode', ['bogus']);
    await ipc.invoke(f.event(), 'voiceSetTalkMode', ['open', 'save']);
    expect(asked).toEqual([]);
  });

  const callerCases: [string, (f: Fixture) => InvokeEvent][] = [
    ['a subframe', (f) => f.event({ senderFrame: frame('frame-2', { parent: f.main }) })],
    ['another window', (f) => f.event({ sender: { isDestroyed: () => false, mainFrame: f.main } })],
    ['a destroyed sender', (f) => { f.contents.destroyed = true; return f.event(); }],
    ['a stale document generation', (f) => { f.gate.begin(); return f.event(); }],
    ['a foreign origin', (f) => f.event({ senderFrame: frame('frame-1', { url: 'https://evil.example/' }) })],
  ];

  it.each(callerCases)('refuses every voice function from %s and calls the service for none', async (_name, make) => {
    const f = fixture();
    f.input.recent = true;
    const event = make(f);
    const calls: [string, unknown[]][] = [
      ['voiceState', []], ['voiceJoin', [join]], ['voiceLeave', []], ['voiceRetry', []], ['voiceRejoin', [2]], ['voiceSetMute', [true]],
      ['voiceSetDeafen', [true]], ['voiceSetDevices', [{ input: 'Mic' }]], ['voiceSetTalkMode', ['open']], ['voiceSetVolumes', [[{ principal: 7, percent: 0 }]]],
      ['voiceCallQuality', []], ['voiceDevices', []], ['voiceSaveDevice', [{ key: 'audio.input', value: 'Mic' }]],
      ['voiceKeyDevices', []], ['voiceSaveTalkBinding', [{ deviceId: 'abc', code: 275 }]],
      ['reportVoiceDiagnostic', ['encoder-cpu']],
      ['privateCall', [{ action: 'arm-answer', call: 'k3Jx9dQ0mT7vB2nYw5LcRg', permit: '0'.repeat(32), leaveChannel: true }]],
    ];
    expect(calls.map(([name]) => name).sort()).toEqual([...VOICE_FUNCTIONS].sort());
    for (const [name, args] of calls) expect(await f.ipc.invoke(event, name, args), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('says only "refused" when the service throws, and logs no argument', async () => {
    const f = fixture();
    f.input.recent = true;
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: {} as Service, feeds: {} as Feeds, files: {} as Files, profiles: {} as ProfilesApi,
      voice: { join: () => { throw new Error('boom secret-channel'); } } as unknown as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi,
      notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      gestures: { take: () => 'pointer' }, now: () => 0, log: (line) => f.logs.push(line),
    });
    expect(await ipc.invoke(f.event(), 'voiceJoin', [{ ...join, channel: 'secret-channel' }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.join('\n')).not.toContain('secret-channel');
  });

  it.each([
    ['voiceState', [], 600],
    ['voiceCallQuality', [], 120],
    ['voiceJoin', [join], 20],
    ['voiceLeave', [], 60],
    ['voiceRetry', [], 20],
    ['voiceRejoin', [2], 20],
    ['voiceSetMute', [true], 120],
    ['voiceSetDeafen', [true], 120],
    ['voiceSetDevices', [{ input: 'Mic' }], 30],
    ['voiceSetTalkMode', ['open'], 30],
  ] as const)('limits %s to its own budget a minute', async (name, args, limit) => {
    const f = fixture();
    f.input.recent = true;
    let accepted = 0;
    for (let i = 0; i < limit + 5; i++) if ((await f.ipc.invoke(f.event(), name, args)).ok) accepted++;
    expect(accepted).toBe(limit);
    expect(f.logs.at(-1)).toContain('(rate)');
    f.clock.now += 60_001;
    expect((await f.ipc.invoke(f.event(), name, args)).ok).toBe(true);
  });
});

describe('the companion family (issue #1579)', () => {
  const grant = { channel: 'general' };

  it('passes the parsed arguments to the companion and gives its answer back', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: true, value: { ran: 'companion.grant' } });
    expect(await f.ipc.invoke(f.event(), 'companionEnd', [])).toEqual({ ok: true, value: { ran: 'companion.stop' } });
    expect(f.calls).toEqual([
      ['companion.grant', [grant]],
      ['companion.stop', []],
    ]);
    expect(f.ipc.refusals).toBe(0);
  });

  it.each([
    ['companionGrant', []],
    ['companionGrant', ['general']],
    ['companionGrant', [null]],
    ['companionGrant', [[]]],
    ['companionGrant', [{}]],
    ['companionGrant', [{ ...grant, extra: 1 }]],
    ['companionGrant', [{ ...grant, token: 't' }]],
    ['companionGrant', [{ ...grant, publish: 'screen' }]],
    ['companionGrant', [{ ...grant, subscribe: true }]],
    ['companionGrant', [{ ...grant, livekitUrl: 'wss://evil.example' }]],
    ['companionGrant', [{ channel: '' }]],
    ['companionGrant', [{ channel: '   ' }]],
    ['companionGrant', [{ channel: 5 }]],
    ['companionGrant', [{ channel: 'a\nb' }]],
    ['companionGrant', [{ channel: 'a\u2028b' }]],
    ['companionGrant', [{ channel: 'gen\ud800eral' }]],
    ['companionGrant', [{ channel: 'x'.repeat(401) }]],
    ['companionGrant', [grant, 'extra']],
    ['companionEnd', [1]],
    ['companionEnd', [{}]],
    ['companionEnd', ['general']],
    // The page's reason (issue #1992) is a closed kind and one short word:
    // nothing that could carry an address, a message or a token reaches the log.
    ['companionEnd', [{ kind: 'gone' }]],
    ['companionEnd', [{ kind: 'connect-failed', detail: 'wss://lk.example/rtc?access_token=t' }]],
    ['companionEnd', [{ kind: 'connect-failed', detail: 'could not connect' }]],
    ['companionEnd', [{ kind: 'connect-failed', detail: 'x'.repeat(65) }]],
    ['companionEnd', [{ kind: 'connect-failed', detail: '' }]],
    ['companionEnd', [{ kind: 'connect-failed', detail: 5 }]],
    ['companionEnd', [{ kind: 'left', token: 't' }]],
    ['companionEnd', [{ kind: 'left' }, 'extra']],
  ])('refuses a bad argument before the companion is called: %s %j', async (name, args) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('refuses an oversized or non-plain argument before it is parsed', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [{ channel: 'x'.repeat(5000) }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(size)');
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [Object.assign(Object.create({ inherited: 1 }) as object, grant)])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('refuses a grant without a recent gesture and executes nothing', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls).toEqual([]);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
    expect(f.calls).toHaveLength(1);
  });

  it.each([['companionEnd'], ['shareArm']])('%s: extra arguments are refused', async (name) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), name, ['x'])).toEqual({ ok: false, kind: 'refused' });
  });

  it.each([
    [{ kind: 'left' }],
    [{ kind: 'connect-failed', detail: 'ConnectionError:WebSocket' }],
    [{ kind: 'disconnected', detail: 'room_deleted' }],
    [{ kind: 'insecure-address', detail: 'csp:connect-src:ws' }],
    [{ kind: 'cannot-share', detail: 'capture-unsupported' }],
  ])('passes the page’s reason for ending the companion on to it, for the log (issue #1992): %j', async (why) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'companionEnd', [why])).toEqual({ ok: true, value: { ran: 'companion.stop' } });
    expect(f.calls).toEqual([['companion.stop', [why]]]);
  });

  it('replaces an unknown short companion detail before it can be logged', async () => {
    const f = fixture();
    const why = { kind: 'connect-failed', detail: 'Payroll-West' };
    expect((await f.ipc.invoke(f.event(), 'companionEnd', [why])).ok).toBe(true);
    expect(f.calls).toEqual([['companion.stop', [{ kind: 'connect-failed', detail: 'other' }]]]);
  });

  it('needs no gesture to end the companion', async () => {
    const f = fixture();
    expect((await f.ipc.invoke(f.event(), 'companionEnd', [])).ok).toBe(true);
    expect(f.ipc.refusals).toBe(0);
  });

  const callerCases: [string, (f: Fixture) => InvokeEvent][] = [
    ['a subframe', (f) => f.event({ senderFrame: frame('frame-2', { parent: f.main }) })],
    ['another window', (f) => f.event({ sender: { isDestroyed: () => false, mainFrame: f.main } })],
    ['a destroyed sender', (f) => { f.contents.destroyed = true; return f.event(); }],
    ['a stale document generation', (f) => { f.gate.begin(); return f.event(); }],
    ['a foreign origin', (f) => f.event({ senderFrame: frame('frame-1', { url: 'https://evil.example/' }) })],
  ];

  it.each(callerCases)('refuses every companion function from %s and calls the companion for none', async (_name, make) => {
    const f = fixture();
    f.input.recent = true;
    const event = make(f);
    const calls: [string, unknown[]][] = [['companionGrant', [grant]], ['companionEnd', []], ['shareArm', []]];
    expect(calls.map(([name]) => name).sort()).toEqual([...COMPANION_FUNCTIONS].sort());
    for (const [name, args] of calls) expect(await f.ipc.invoke(event, name, args), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it.each([
    ['companionGrant', [grant], 20],
    ['companionEnd', [], 60],
    ['shareArm', [], 20],
  ] as const)('limits %s to its own budget a minute', async (name, args, limit) => {
    const f = fixture();
    f.input.recent = true;
    let accepted = 0;
    for (let i = 0; i < limit + 5; i++) if ((await f.ipc.invoke(f.event(), name, args)).ok) accepted++;
    expect(accepted).toBe(limit);
    expect(f.logs.at(-1)).toContain('(rate)');
    f.clock.now += 60_001;
    expect((await f.ipc.invoke(f.event(), name, args)).ok).toBe(true);
  });

  it('refuses every grant as failed, and holds nothing, when no companion is wired', async () => {
    const f = fixture();
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: {} as Service, feeds: {} as Feeds, files: {} as Files, profiles: {} as ProfilesApi, voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      gestures: { take: () => 'pointer' }, now: () => 0, log: () => undefined,
    });
    expect(await ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: true, value: { ok: false, error: 'failed' } });
    expect(await ipc.invoke(f.event(), 'companionEnd', [])).toEqual({ ok: true, value: false });
  });

  it('says only "refused" when the companion throws, and logs no argument', async () => {
    const f = fixture();
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: {} as Service, feeds: {} as Feeds, files: {} as Files, profiles: {} as ProfilesApi, voice: {} as VoiceApi, settings: {} as SettingsApi, installed: {} as InstalledApi, notifications: {} as NotificationsApi, invites: {} as InvitesApi,
      companion: { grant: () => { throw new Error('boom secret-channel'); } } as unknown as CompanionApi,
      gestures: { take: () => 'pointer' }, now: () => 0, log: (line) => f.logs.push(line),
    });
    expect(await ipc.invoke(f.event(), 'companionGrant', [{ channel: 'secret-channel' }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.join('\n')).not.toContain('secret-channel');
  });
});

describe('voice events (issue #1374)', () => {
  const view: NativeVoiceView = { status: 'idle', generation: 1, channel: null, retryable: false };

  function target(committed: boolean, present = true) {
    const sent: [string, unknown][] = [];
    const gate = new DocumentGate();
    gate.begin();
    if (committed) gate.commit({ frameToken: 'f' });
    return { sent, gate, target: { contents: () => (present ? { send: (c: string, v: NativeVoiceView) => void sent.push([c, v]) } : null), gate: () => gate } };
  }

  it('sends the view on the voice channel to the owned contents while its document is committed', () => {
    const t = target(true);
    deliverVoice(t.target, view);
    expect(t.sent).toEqual([[VOICE_EVENTS, view]]);
  });

  it('sends nothing to a document that has begun but not committed, or after it ends, or with no window', () => {
    const uncommitted = target(false);
    deliverVoice(uncommitted.target, view);
    const ended = target(true);
    ended.gate.begin();
    deliverVoice(ended.target, view);
    const gone = target(true, false);
    deliverVoice(gone.target, view);
    expect([uncommitted.sent, ended.sent, gone.sent]).toEqual([[], [], []]);
  });
});

describe('the update family (issue #1600)', () => {
  it('state is a plain read; restart runs only after a gesture and only with a recent one', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'updateState', [])).toEqual({ ok: true, value: { ran: 'installed.view' } });
    expect(await f.ipc.invoke(f.event(), 'updateRestart', [])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls.map(([name]) => name)).toEqual(['installed.view']);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'updateRestart', [])).ok).toBe(true);
    expect(f.calls.map(([name]) => name)).toEqual(['installed.view', 'installed.restart']);
  });

  it('takes no argument', async () => {
    const f = fixture();
    f.input.recent = true;
    for (const name of ['updateState', 'updateRestart'] as const) expect(await f.ipc.invoke(f.event(), name, ['x']), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('is refused from a stale document', async () => {
    const f = fixture();
    f.input.recent = true;
    f.gate.begin();
    for (const name of ['updateState', 'updateRestart'] as const) expect(await f.ipc.invoke(f.event(), name, []), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });
});

describe('the upgrade family (issue #2905)', () => {
  const verbs = ['upgradeState', 'upgradeOpen', 'upgradeOpenServer', 'upgradeDismiss'] as const;

  it('state is a plain read; opening a page and dismissing run only after a gesture', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'upgradeState', [])).toEqual({ ok: true, value: { ran: 'upgrade.view' } });
    for (const name of ['upgradeOpen', 'upgradeOpenServer', 'upgradeDismiss'] as const) expect(await f.ipc.invoke(f.event(), name, []), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls.map(([name]) => name)).toEqual(['upgrade.view']);
    f.input.recent = true;
    for (const name of ['upgradeOpen', 'upgradeOpenServer', 'upgradeDismiss'] as const) expect((await f.ipc.invoke(f.event(), name, [])).ok, name).toBe(true);
    expect(f.calls.map(([name]) => name)).toEqual(['upgrade.view', 'upgrade.open', 'upgrade.openServer', 'upgrade.dismiss']);
  });

  // Verbs only: a tag, an address or anything else from the page is refused
  // before main looks at it.
  it('takes no argument: not a tag, not an address', async () => {
    const f = fixture();
    f.input.recent = true;
    for (const name of verbs) {
      for (const args of [['v9.9.9'], ['https://evil.example/'], [{ url: 'https://evil.example/' }], [null]]) expect(await f.ipc.invoke(f.event(), name, args), name).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toEqual([]);
  });

  it('is refused from a stale document', async () => {
    const f = fixture();
    f.input.recent = true;
    f.gate.begin();
    for (const name of verbs) expect(await f.ipc.invoke(f.event(), name, []), name).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('takes the "Check for updates" setting as a boolean only', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ checkForUpdates: false }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ checkForUpdates: 'no' }])).toEqual({ ok: false, kind: 'refused' });
  });

  it('takes the "Check my other servers" setting as a boolean only (issue #2727)', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ checkOtherServers: false }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ checkOtherServers: 'off' }])).toEqual({ ok: false, kind: 'refused' });
  });

  it('takes the "Notify me about my other servers" setting as a boolean only (issue #3037)', async () => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ notifyOtherServers: false }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ notifyOtherServers: 1 }])).toEqual({ ok: false, kind: 'refused' });
  });
});

describe('the share allowance through the companion family (issue #1580)', () => {
  const grant = { channel: 'general' };

  // arm is the page's shareArm() on a click: the act is taken, then gone.
  async function arm(f: Fixture): Promise<unknown> {
    f.input.recent = true;
    const result = await f.ipc.invoke(f.event(), 'shareArm', []);
    f.input.recent = false;
    return result;
  }

  it('shareArm needs the person’s act and arms nothing without it', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'shareArm', [])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.share.takeGrant(f.contents)).toBe(false);
    expect(f.share.peekCapture(f.contents)).toBe(false);
  });

  it('the cold path: shareArm, then a grant and a capture, from one click', async () => {
    const f = fixture();
    expect(await arm(f)).toEqual({ ok: true, value: true });
    // No click of its own: the grant rides on the allowance.
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: true, value: { ran: 'companion.grant' } });
    expect(f.share.peekCapture(f.contents)).toBe(true);
    expect(f.share.takeCapture(f.contents)).toBe(true);
  });

  it('a grant with neither a fresh act nor an allowance is refused', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('Watch still gets a grant from a fresh click, and keeps an armed allowance', async () => {
    const f = fixture();
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
    await arm(f);
    f.input.recent = true;
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
    f.input.recent = false;
    expect(f.share.takeGrant(f.contents)).toBe(true);
  });

  it('the grant use is single: a second grant needs a new act', async () => {
    const f = fixture();
    await arm(f);
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toHaveLength(1);
  });

  it('the allowance expires', async () => {
    const f = fixture();
    await arm(f);
    f.clock.now += 10_001;
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: false, kind: 'refused' });
  });

  it('a new document finds no allowance', async () => {
    const f = fixture();
    await arm(f);
    f.gate.begin();
    f.gate.commit(f.main);
    expect(await f.ipc.invoke(f.event(), 'companionGrant', [grant])).toEqual({ ok: false, kind: 'refused' });
    expect(f.share.peekCapture(f.contents)).toBe(false);
  });

  it('arming again replaces the allowance with a fresh one', async () => {
    const f = fixture();
    await arm(f);
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
    await arm(f);
    expect((await f.ipc.invoke(f.event(), 'companionGrant', [grant])).ok).toBe(true);
  });

  it.each([
    ['a subframe', (f: Fixture) => f.event({ senderFrame: frame('frame-2', { parent: f.main }) })],
    ['another window', (f: Fixture) => f.event({ sender: { isDestroyed: () => false, mainFrame: f.main } })],
  ])('%s cannot arm', async (_name, make) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(make(f), 'shareArm', [])).toEqual({ ok: false, kind: 'refused' });
    expect(f.share.takeGrant(f.contents)).toBe(false);
    expect(f.share.takeCapture(f.contents)).toBe(false);
  });

  it('answers false and arms nothing when no share allowance is wired', async () => {
    const f = fixture();
    const ipc = new Ipc({
      owned: () => f.contents, gate: f.gate, service: {} as Service, feeds: {} as Feeds, files: {} as Files, profiles: {} as ProfilesApi, voice: {} as VoiceApi, invites: {} as InvitesApi, notifications: {} as NotificationsApi, settings: {} as SettingsApi, installed: {} as InstalledApi,
      gestures: { take: () => 'pointer' }, now: () => 0, log: () => undefined,
    });
    expect(await ipc.invoke(f.event(), 'shareArm', [])).toEqual({ ok: true, value: false });
  });
});

describe('the invite functions (issue #1591)', () => {
  const HANDLE = `invite-${'0'.repeat(32)}`;
  const PROFILE = 'a'.repeat(32);

  it('checks, cancels and takes without the person’s act, and passes the parsed arguments on', async () => {
    const f = fixture();
    await f.ipc.invoke(f.event(), 'inviteCheck', ['https://chat.example.org/app/#/invite/abc']);
    await f.ipc.invoke(f.event(), 'inviteCancel', [HANDLE]);
    await f.ipc.invoke(f.event(), 'inviteTake', []);
    expect(f.calls).toEqual([
      ['invites.check', ['https://chat.example.org/app/#/invite/abc']],
      ['invites.cancel', [HANDLE]],
      ['invites.take', []],
    ]);
    expect(f.ipc.refusals).toBe(0);
  });

  it('accepts only after a click or key in the window, and only a handle with one target', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'inviteAccept', [HANDLE, { profile: PROFILE }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.logs.at(-1)).toContain('(gesture)');
    expect(f.calls).toEqual([]);
    f.input.recent = true;
    await f.ipc.invoke(f.event(), 'inviteAccept', [HANDLE, { profile: PROFILE }]);
    await f.ipc.invoke(f.event(), 'inviteAccept', [HANDLE, { add: true }]);
    expect(f.calls).toEqual([
      ['invites.accept', [HANDLE, { profile: PROFILE }]],
      ['invites.accept', [HANDLE, { add: true }]],
    ]);
  });

  const malformed: [string, unknown[]][] = [
    ['inviteCheck', []],
    ['inviteCheck', [42]],
    ['inviteCheck', ['a', 'b']],
    ['inviteCheck', ['x'.repeat(5000)]],
    ['inviteAccept', [HANDLE]],
    ['inviteAccept', ['not-a-handle', { add: true }]],
    ['inviteAccept', [HANDLE, { add: false }]],
    ['inviteAccept', [HANDLE, { profile: 'short' }]],
    ['inviteAccept', [HANDLE, { profile: PROFILE, add: true }]],
    ['inviteAccept', [HANDLE, { add: true, code: 'secret' }]],
    ['inviteAccept', [HANDLE, null]],
    ['inviteCancel', ['invite-zz']],
    ['inviteTake', ['extra']],
  ];

  it.each(malformed)('refuses %s with %j', async (name, args) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), name, args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('logs no link or code when it refuses one', async () => {
    const f = fixture();
    await f.ipc.invoke(f.event(), 'inviteCheck', ['https://chat.example.org/app/#/invite/CANARY', 'x']);
    expect(f.logs.join('\n')).not.toContain('CANARY');
  });
});

describe('what works on this desktop (issue #1593)', () => {
  it('reads without a gesture, takes no arguments, and passes nothing on', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event(), 'integrations', [])).toEqual({ ok: true, value: { ran: 'integrations.view' } });
    expect(f.calls).toEqual([['integrations.view', []]]);
    expect(await f.ipc.invoke(f.event(), 'integrations', ['x'])).toEqual({ ok: false, kind: 'refused' });
  });
});

describe('the settings family (issue #1587)', () => {
  it('reads without a gesture and passes a change on only after one', async () => {
    const f = fixture();
    expect((await f.ipc.invoke(f.event(), 'settings', [])).ok).toBe(true);
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ launchAtLogin: true }])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls.map(([name]) => name)).toEqual(['settings.view']);
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ closeToTray: false, launchAtLogin: true }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(f.calls[1]).toEqual(['settings.set', [{ closeToTray: false, launchAtLogin: true }]]);
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ trayConfirmed: true }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(f.calls[2]).toEqual(['settings.set', [{ trayConfirmed: true }]]);
    // The server rail's expanded state (issue #2725), the same way.
    expect(await f.ipc.invoke(f.event(), 'settingsSet', [{ serverRailExpanded: true }])).toEqual({ ok: true, value: { ran: 'settings.set' } });
    expect(f.calls[3]).toEqual(['settings.set', [{ serverRailExpanded: true }]]);
  });

  it.each([
    ['no change', [{}]],
    ['no argument', []],
    ['an unknown key', [{ launchAtLogin: true, theme: 'dark' }]],
    ['a non-boolean', [{ launchAtLogin: 'yes' }]],
    ['a non-boolean confirmation', [{ trayConfirmed: 1 }]],
    ['a non-boolean rail state', [{ serverRailExpanded: 'yes' }]],
    ['a null', [{ closeToTray: null }]],
    ['an array', [[true]]],
    ['two arguments', [{ launchAtLogin: true }, {}]],
  ])('refuses %s as a shape, even with a gesture', async (_name, args) => {
    const f = fixture();
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event(), 'settingsSet', args)).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });
});

function diagnosticsFor(ring: LogRing, log: MainLog, written?: [string, string][]): Diagnostics {
  return new Diagnostics({
    ring,
    samples: new DiagnosticSamples(),
    versions: {},
    now: () => new Date(0),
    chooseSavePath: () => Promise.resolve('/tmp/chosen.txt'),
    writeFile: (path, bytes) => {
      written?.push([path, new TextDecoder().decode(bytes)]);
      return Promise.resolve();
    },
    downloadsDir: () => '/tmp',
    join: (...parts) => parts.join('/'),
    isAbsolute: (path) => path.startsWith('/'),
    log,
  });
}

describe('the diagnostics bundle (issue #2084)', () => {
  // burn.mjs exhausted two sampling sequences, then churn removed their
  // earlier samples. The preview still needs the count for each reason.
  it.each([
    { laterRate: 60_000, total: 130_060, rate: 130_000, rateLines: [] },
    { laterRate: 62_000, total: 132_060, rate: 132_000, rateLines: ['conch-desktop: refused an IPC call (rate); 131132 so far'] },
  ])('shows refusal totals after eviction and $laterRate more rate refusals', async ({ laterRate, total, rate, rateLines }) => {
    const f = fixture(undefined, diagnosticsFor);
    const event = f.event();
    const preview = () => f.ipc.invoke(event, 'diagnosticsPreview', []);
    const refusalLines = () => f.ring.lines().filter((line) => line.includes('refused an IPC call'));

    for (let n = 0; n < 30 + 70_000; n++) await preview();
    expect(refusalLines()).toHaveLength(22);
    for (let n = 0; n < RING_LINES; n++) f.ring.record('conch-desktop: intervening log line');
    expect(refusalLines()).toEqual([]);

    f.clock.now += 61_000;
    for (let n = 0; n < 30 + laterRate; n++) await preview();
    f.clock.now += 61_000;
    f.input.recent = true;
    const result = await preview();
    if (!result.ok) throw new Error('preview refused');
    const shown = result.value as ReturnType<Diagnostics['preview']>;
    expect(refusalLines()).toEqual(['conch-desktop: refused an IPC call (gesture); 70032 so far', ...rateLines]);
    expect(shown.text).toContain(`IPC refusals since start: ${String(total)} (rate ${String(rate)}, gesture 60)\n`);
  });

  it('saves the preview selected by ID only after the person’s own input', async () => {
    const written: [string, string][] = [];
    const f = fixture(new Gestures(() => 0), (ring, log) => diagnosticsFor(ring, log, written));
    const { ring } = f;
    ring.record('first preview');
    const refusedPreview = { ok: false, kind: 'refused' };
    // The preview is main's log: no page script reads it without the person's input.
    expect(await f.ipc.invoke(f.event(), 'diagnosticsPreview', [])).toEqual(refusedPreview);
    f.contents.emit('input-event', {}, { type: 'mouseUp' });
    const first = await f.ipc.invoke(f.event(), 'diagnosticsPreview', []);
    if (!first.ok) throw new Error('preview refused');
    const shown = first.value as ReturnType<Diagnostics['preview']>;
    expect(shown.text).toContain('first preview');
    expect(shown.text).toContain('IPC refusals since start: 1 (gesture 1)\n');
    expect(shown.text).toContain('Renderer diagnostics since start: 0\n');
    ring.record('second preview');
    // Even a silent rate refusal contributes to the live header.
    for (let i = 0; i < 60; i++) expect((await f.ipc.invoke(f.event(), 'reportVoiceDiagnostic', ['sdk-warning'])).ok).toBe(true);
    expect((await f.ipc.invoke(f.event(), 'reportVoiceDiagnostic', ['sdk-warning'])).ok).toBe(false);
    f.contents.emit('input-event', {}, { type: 'mouseUp' });
    const second = await f.ipc.invoke(f.event(), 'diagnosticsPreview', []);
    if (!second.ok) throw new Error('second preview refused');
    const newer = second.value as ReturnType<Diagnostics['preview']>;
    expect(newer.id).not.toBe(shown.id);
    expect(newer.text).toContain('second preview');
    expect(newer.text).toContain('IPC refusals since start: 2 (gesture 1, rate 1)\n');
    expect(newer.text).toContain('Renderer diagnostics since start: 60 (sdk-warning 60)\n');
    expect(ring.lines().filter((line) => line.includes('voice renderer'))).toHaveLength(1);

    const refused = { ok: false, kind: 'refused' };
    expect(await f.ipc.invoke(f.event(), 'diagnosticsPreview', ['x'])).toEqual(refused);
    expect(await f.ipc.invoke(f.event(), 'diagnosticsSave', [shown.id])).toEqual(refused);
    f.contents.emit('input-event', {}, { type: 'mouseUp' });
    for (const args of [[], ['/tmp/evil'], [shown.id, 'extra']]) {
      expect(await f.ipc.invoke(f.event(), 'diagnosticsSave', args)).toEqual(refused);
    }
    expect(written).toEqual([]);
    expect(await f.ipc.invoke(f.event(), 'diagnosticsSave', [shown.id])).toEqual({ ok: true, value: 'saved' });
    expect(written).toEqual([['/tmp/chosen.txt', shown.text]]);
    expect(shown.text).not.toContain('second preview');
    expect(await f.ipc.invoke(f.event(), 'diagnosticsSave', [newer.id])).toEqual(refused);
  });
});

it('gates the private-call media permit on a gesture and accepts only an attempt id', async () => {
  const f = fixture();
  const answer = { action: 'arm-answer', call: 'k3Jx9dQ0mT7vB2nYw5LcRg', permit: '0'.repeat(32), leaveChannel: true };
  expect((await f.ipc.invoke(f.event(), 'privateCall', [answer])).ok).toBe(false);
  f.input.recent = true;
  expect((await f.ipc.invoke(f.event(), 'privateCall', [{ ...answer, token: 'not-an-ipc-field' }])).ok).toBe(false);
  expect((await f.ipc.invoke(f.event(), 'privateCall', [{ ...answer, call: 'ops' }])).ok).toBe(false);
  expect((await f.ipc.invoke(f.event(), 'privateCall', [answer])).ok).toBe(true);
  expect(f.calls).toEqual([['privateCalls.act', [answer, expect.any(Function)]]]);
});

it('stops the private-call helper without a gesture after the arm and start bucket is exhausted', async () => {
  const call: PrivateCallV1 = {
    schema: 'conch.private_call.v1', id: 'c4Kq9ZxT2mWb7LpR1vNs3A', conversation_id: 12,
    caller_id: 3, callee_id: 5, role: 'callee', state: 'active', revision: 3,
    created_at: '2026-11-19T10:00:00.000Z', selected_here: true,
  };
  let helperCall: string | undefined;
  const client = { send: () => { throw new Error('unexpected request'); } };
  const media = new PrivateCalls({
    voice: {
      joinCall: (id) => { helperCall = id; return Promise.resolve(true); },
      leaveCall: (id) => {
        if (helperCall === id) helperCall = undefined;
        return Promise.resolve();
      },
      leave: () => { throw new Error('unexpected channel leave'); },
    },
    client: () => client,
    confirmSwitch: () => Promise.resolve(true),
    endCompanion: () => Promise.resolve(),
  });
  media.observe({ kind: 'call', frame: { schema: 'conch.private_call_snapshot.v1', taken_at: call.created_at, call } });
  const f = fixture(undefined, undefined, media);
  const permit = '0'.repeat(32);
  const invoke = (request: unknown) => f.ipc.invoke(f.event(), 'privateCall', [request]);
  f.input.recent = true;
  expect(await invoke({ action: 'arm-join', call: call.id, permit, leaveChannel: false })).toEqual({ ok: true, value: { ok: true } });
  f.input.recent = false;
  const start = { action: 'start', call: call.id, permit };
  expect(await invoke(start)).toEqual({ ok: true, value: { ok: true } });
  for (let i = 0; i < 28; i++) expect((await invoke(start)).ok).toBe(true);
  expect(await invoke(start)).toEqual({ ok: false, kind: 'refused' });
  expect(f.logs.at(-1)).toContain('(rate)');
  expect(helperCall).toBe(call.id);

  expect(await invoke({ action: 'stop', permit })).toEqual({ ok: true, value: { ok: true } });
  expect(helperCall).toBeUndefined();
  expect(await invoke({ action: 'stop', permit })).toEqual({ ok: true, value: { ok: false } });
});
