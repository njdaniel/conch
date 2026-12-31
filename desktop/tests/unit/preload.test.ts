import { describe, expect, it, vi } from 'vitest';

import type {
  CompanionEvent,
  ConchDesktopBridge,
  DesktopCompanionBridge,
  DesktopInviteBridge,
  DesktopProfilesEventsBridge,
  DesktopSettingsBridge,
  DesktopShareSoundBridge,
  DesktopUpdateBridge,
  DesktopUpgradeBridge,
  DesktopDiagnosticsBridge,
  DesktopVoiceBridge,
  NativeVoiceView,
} from '../../../web/src/platform/desktop/bridge.ts';
import type { FeedHandlers } from '../../../web/src/platform/desktop/bridge.ts';
import { createBridge, type Invoke } from '../../preload/bridge.ts';
import {
  BRIDGE_FUNCTIONS,
  COMPANION_EVENTS,
  COMPANION_STOP_CAPTURE,
  COMPANION_FUNCTIONS,
  INVITE_FUNCTIONS,
  NOTIFY_FUNCTIONS,
  PROFILE_FUNCTIONS,
  SHARE_SOUND_FUNCTIONS,
  VOICE_FUNCTIONS,
  SETTINGS_FUNCTIONS,
  UPDATE_FUNCTIONS,
  UPGRADE_FUNCTIONS,
  DIAGNOSTICS_FUNCTIONS,
  FEED_EVENTS,
  INVITE_EVENTS,
  NOTIFICATION_EVENTS,
  PROFILES_CHANGED,
  PROFILES_EVENTS,
  UPDATE_EVENTS,
  UPGRADE_EVENTS,
  VOICE_EVENTS,
  INVOKED_FUNCTIONS,
} from '../../shared/bridge-names.ts';

const { exposeInMainWorld, invoke, on, sendSync } = vi.hoisted(() => ({ exposeInMainWorld: vi.fn(), invoke: vi.fn(), on: vi.fn(), sendSync: vi.fn() }));
vi.mock('electron', () => ({ contextBridge: { exposeInMainWorld }, ipcRenderer: { invoke, on, sendSync } }));

const noListen = (): void => undefined;

// Checked by the compiler against the interface: a function added to the
// bridge and not listed here, or listed and not declared, fails tsc.
const named: Record<
  keyof ConchDesktopBridge | keyof DesktopVoiceBridge | keyof DesktopInviteBridge | keyof DesktopSettingsBridge | keyof DesktopCompanionBridge | keyof DesktopUpdateBridge | keyof DesktopUpgradeBridge | keyof DesktopShareSoundBridge | keyof DesktopDiagnosticsBridge | keyof DesktopProfilesEventsBridge,
  true
> = {
  shareSoundStart: true,
  shareSoundChoose: true,
  shareSoundSource: true,
  shareSoundMute: true,
  shareSoundEnd: true,
  shareSoundShareEnded: true,
  serverAddress: true,
  request: true,
  subscribe: true,
  restore: true,
  signInWithCredential: true,
  keepCredential: true,
  signInWithPassword: true,
  signInWithCode: true,
  redeemInvite: true,
  redeemInviteAsGuest: true,
  redeemSignInLink: true,
  redeemSetupToken: true,
  resetPassword: true,
  redeemRecoveryCode: true,
  generateRecoveryCodes: true,
  joinAsGuest: true,
  createAccount: true,
  signOut: true,
  replaceCredential: true,
  createMemberLink: true,
  createSignInLink: true,
  totpEnroll: true,
  createPrincipalSignInLink: true,
  issueRecoveryResetLink: true,
  createPrincipalCredential: true,
  createHook: true,
  profiles: true,
  profileAdd: true,
  profileRename: true,
  profileRemove: true,
  profileSwitch: true,
  storageRetry: true,
  keyringQuit: true,
  profileKeep: true,
  profilesRecover: true,
  onProfilesChanged: true,
  uploadFile: true,
  downloadFile: true,
  saveFile: true,
  avatarBytes: true,
  putAvatar: true,
  deleteAvatar: true,
  notify: true,
  notifyClose: true,
  notificationSupported: true,
  onNotification: true,
  voiceState: true,
  voiceJoin: true,
  privateCall: true,
  voiceLeave: true,
  voiceRetry: true,
  voiceRejoin: true,
  voiceSetMute: true,
  voiceSetDeafen: true,
  voiceSetDevices: true,
  voiceSetTalkMode: true,
  voiceSetVolumes: true,
  voiceCallQuality: true,
  voiceDevices: true,
  voiceSaveDevice: true,
  voiceKeyDevices: true,
  voiceSaveTalkBinding: true,
  reportVoiceDiagnostic: true,
  inviteCheck: true,
  inviteAccept: true,
  inviteCancel: true,
  inviteTake: true,
  inviteArrived: true,
  onInviteArrived: true,
  onVoiceState: true,
  settings: true,
  settingsSet: true,
  integrations: true,
  companionGrant: true,
  companionEnd: true,
  shareArm: true,
  onCompanion: true,
  onCompanionStopCapture: true,
  updateState: true,
  updateRestart: true,
  onUpdateState: true,
  upgradeState: true,
  upgradeOpen: true,
  upgradeOpenServer: true,
  upgradeDismiss: true,
  onUpgradeState: true,
  diagnosticsPreview: true,
  diagnosticsSave: true,
};

describe('the preload', () => {
  it('exposes one frozen conchDesktop whose keys are exactly the functions of bridge.ts, and nothing else', async () => {
    await import('../../preload/index.ts');
    expect(exposeInMainWorld).toHaveBeenCalledOnce();
    const [name, api] = exposeInMainWorld.mock.calls[0] as [string, Record<string, unknown>];
    expect(name).toBe('conchDesktop');
    expect(Object.isFrozen(api)).toBe(true);
    expect(Reflect.ownKeys(api).sort()).toEqual(Object.keys(named).sort());
    expect([...BRIDGE_FUNCTIONS, ...PROFILE_FUNCTIONS, ...VOICE_FUNCTIONS, ...INVITE_FUNCTIONS, ...NOTIFY_FUNCTIONS, ...SETTINGS_FUNCTIONS, 'notificationSupported', 'onNotification', 'onVoiceState', 'onInviteArrived', 'onProfilesChanged', ...COMPANION_FUNCTIONS, 'onCompanion', 'onCompanionStopCapture', ...UPDATE_FUNCTIONS, 'onUpdateState', ...UPGRADE_FUNCTIONS, 'onUpgradeState', ...SHARE_SOUND_FUNCTIONS, ...DIAGNOSTICS_FUNCTIONS].sort()).toEqual(Object.keys(named).sort());
    for (const key of Reflect.ownKeys(api)) expect(typeof api[key as string], String(key)).toBe('function');
    for (const forbidden of ['ipcRenderer', 'invoke', 'send', 'on', 'sendSync', 'electron', 'require', 'process']) expect(forbidden in api).toBe(false);
    // It listens on the feed, voice, companion, notification, update, upgrade,
    // invite and profiles channels, and passes on the message, not the event.
    expect((on.mock.calls as unknown[][]).map((call) => call[0])).toEqual([FEED_EVENTS, VOICE_EVENTS, COMPANION_EVENTS, NOTIFICATION_EVENTS, COMPANION_STOP_CAPTURE, UPDATE_EVENTS, UPGRADE_EVENTS, INVITE_EVENTS, PROFILES_EVENTS]);
    // No exposed or invoked name says press, release, transmit, gate or ptt.
    for (const name of [...Reflect.ownKeys(api).map(String), ...INVOKED_FUNCTIONS]) expect(name).not.toMatch(/press|release|transmit|gate|ptt/i);
  });

  it('exposes exactly one fixed argument-free capture-stop command, and no new page-invoked command', () => {
    let deliver: (message: unknown) => void = () => undefined;
    const bridge = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, undefined, noListen, noListen, (callback) => {
      deliver = callback;
    });
    const stop = vi.fn();
    const off = bridge.onCompanionStopCapture(stop);
    deliver(undefined);
    expect(stop.mock.calls).toEqual([[]]);
    expect(COMPANION_STOP_CAPTURE).toBe('conch:companion-stop-capture');
    expect(COMPANION_FUNCTIONS).toEqual(['companionGrant', 'companionEnd', 'shareArm']);
    off();
    deliver(undefined);
    expect(stop).toHaveBeenCalledOnce();
  });

  it('sends each function on its own channel with its arguments and unwraps the answer', async () => {
    invoke.mockResolvedValue({ ok: true, value: { origin: 'https://x.example' } });
    const bridge = createBridge(invoke as Invoke, noListen, noListen, noListen);
    await expect(bridge.serverAddress()).resolves.toEqual({ origin: 'https://x.example' });
    expect(invoke).toHaveBeenLastCalledWith('conch:serverAddress');
    await bridge.signInWithPassword({ name: 'a', password: 'b' });
    expect(invoke).toHaveBeenLastCalledWith('conch:signInWithPassword', { name: 'a', password: 'b' });
    await bridge.replaceCredential({ operation: 'changePassword', body: { current: 'a', password: 'b' } });
    expect(invoke).toHaveBeenLastCalledWith('conch:replaceCredential', { operation: 'changePassword', body: { current: 'a', password: 'b' } });
    await bridge.createPrincipalCredential({ id: 12, body: { label: 'ci' } });
    expect(invoke).toHaveBeenLastCalledWith('conch:createPrincipalCredential', { id: 12, body: { label: 'ci' } });
    await bridge.totpEnroll();
    expect(invoke).toHaveBeenLastCalledWith('conch:totpEnroll');
    await bridge.notify({ tag: 't', title: 'title', body: 'body', channel: 'general' });
    expect(invoke).toHaveBeenLastCalledWith('conch:notify', { tag: 't', title: 'title', body: 'body', channel: 'general' });
    await bridge.notifyClose({ tag: 't' });
    expect(invoke).toHaveBeenLastCalledWith('conch:notifyClose', { tag: 't' });
    await bridge.settingsSet({ launchAtLogin: true });
    expect(invoke).toHaveBeenLastCalledWith('conch:settingsSet', { launchAtLogin: true });
    await bridge.profileKeep(false);
    expect(invoke).toHaveBeenLastCalledWith('conch:profileKeep', false);
    await bridge.keyringQuit();
    expect(invoke).toHaveBeenLastCalledWith('conch:keyringQuit');
    await bridge.generateRecoveryCodes();
    expect(invoke).toHaveBeenLastCalledWith('conch:generateRecoveryCodes');
    const recovery = { name: 'ada', code: 'recovery-code', password: 'new-password', totp: '123456' };
    await bridge.redeemRecoveryCode(recovery);
    expect(invoke).toHaveBeenLastCalledWith('conch:redeemRecoveryCode', recovery);
    const v = 'a'.repeat(64);
    await bridge.avatarBytes(7, v);
    expect(invoke).toHaveBeenLastCalledWith('conch:avatarBytes', 7, v);
    await bridge.putAvatar(7, 'AQI=');
    expect(invoke).toHaveBeenLastCalledWith('conch:putAvatar', 7, 'AQI=');
    await bridge.deleteAvatar(7);
    expect(invoke).toHaveBeenLastCalledWith('conch:deleteAvatar', 7);
    await bridge.voiceSetVolumes?.([{ principal: 7, percent: 0 }]);
    expect(invoke).toHaveBeenLastCalledWith('conch:voiceSetVolumes', [{ principal: 7, percent: 0 }]);
    await bridge.voiceCallQuality?.();
    expect(invoke).toHaveBeenLastCalledWith('conch:voiceCallQuality');
    expect(INVOKED_FUNCTIONS).toHaveLength(87);
  });

  it('rejects with a bare "refused" when main refuses, or answers anything but an envelope', async () => {
    const bridge = createBridge(() => Promise.resolve({ ok: false, kind: 'refused' }), noListen, noListen, noListen);
    await expect(bridge.signOut()).rejects.toThrow(/^refused$/);
    const odd = createBridge(() => Promise.resolve('<script>'), noListen, noListen, noListen);
    await expect(odd.restore()).rejects.toThrow(/^refused$/);
    const nothing = createBridge(() => Promise.resolve(undefined), noListen, noListen, noListen);
    await expect(nothing.restore()).rejects.toThrow(/^refused$/);
  });

  it('reads notification support only from a valid synchronous envelope', () => {
    const bridge = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, () => ({ ok: true, value: true }));
    expect(bridge.notificationSupported()).toBe(true);
    const odd = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, () => ({ ok: true, value: 'yes' }));
    expect(() => odd.notificationSupported()).toThrow(/^refused$/);
  });

});

// A preload wired to a fake main: every invoke is recorded and answered ok,
// and send() delivers a feed event as main would.
function wired(answer: (channel: string, args: unknown[]) => unknown = () => true) {
  const calls: [string, unknown[]][] = [];
  let deliver: (message: unknown) => void = () => undefined;
  let deliverVoice: (message: unknown) => void = () => undefined;
  let deliverCompanion: (message: unknown) => void = () => undefined;
  let deliverNotification: (message: unknown) => void = () => undefined;
  let deliverUpdate: (message: unknown) => void = () => undefined;
  const bridge = createBridge(
    (channel, ...args) => {
      calls.push([channel, args]);
      return Promise.resolve({ ok: true, value: answer(channel, args) });
    },
    (callback) => {
      deliver = callback;
    },
    (callback) => {
      deliverVoice = callback;
    },
    (callback) => {
      deliverCompanion = callback;
    },
    (callback) => {
      deliverNotification = callback;
    },
    undefined,
    (callback) => {
      deliverUpdate = callback;
    },
  );
  const send = (event: unknown): void => {
    deliver(event);
  };
  const sendVoice = (message: unknown): void => {
    deliverVoice(message);
  };
  const sendCompanion = (message: unknown): void => {
    deliverCompanion(message);
  };
  const sendNotification = (message: unknown): void => {
    deliverNotification(message);
  };
  const sendUpdate = (message: unknown): void => {
    deliverUpdate(message);
  };
  return { bridge, calls, send, sendVoice, sendCompanion, sendNotification, sendUpdate };
}

function handlers(): FeedHandlers & { seen: string[] } {
  const seen: string[] = [];
  return {
    seen,
    onOpen: () => seen.push('open'),
    onFrame: (frame) => seen.push(`frame ${frame}`),
    onClose: (code, reason) => seen.push(`close ${String(code)} ${reason}`),
  };
}

describe('the preload’s feeds', () => {
  it('numbers each subscription itself and asks main to open it with the request as given', async () => {
    const { bridge, calls } = wired();
    bridge.subscribe({ kind: 'messages', channel: 'general', after: 4 }, handlers());
    bridge.subscribe({ kind: 'occupancy' }, handlers());
    await Promise.resolve();
    expect(calls).toEqual([
      ['conch:feedSubscribe', [1, { kind: 'messages', channel: 'general', after: 4 }]],
      ['conch:feedSubscribe', [2, { kind: 'occupancy' }]],
    ]);
  });

  it('hands each frame of a batch to the page in order, then acknowledges the batch', () => {
    const { bridge, calls, send } = wired();
    const h = handlers();
    bridge.subscribe({ kind: 'occupancy' }, h);
    send({ id: 1, type: 'open' });
    send({ id: 1, type: 'frames', frames: ['a', 'b'] });
    expect(h.seen).toEqual(['open', 'frame a', 'frame b']);
    expect(calls.at(-1)).toEqual(['conch:feedAck', [1]]);
    send({ id: 1, type: 'close', code: 1006, reason: '' });
    expect(h.seen.at(-1)).toBe('close 1006 ');
    // A close is the last word: nothing after it reaches the page.
    send({ id: 1, type: 'frames', frames: ['late'] });
    expect(h.seen).toHaveLength(4);
  });

  it('drops what main sent for a feed the page has unsubscribed, and tells main once', () => {
    const { bridge, calls, send } = wired();
    const h = handlers();
    const stop = bridge.subscribe({ kind: 'occupancy' }, h);
    send({ id: 1, type: 'open' });
    stop();
    stop();
    send({ id: 1, type: 'frames', frames: ['late'] });
    send({ id: 1, type: 'close', code: 1000, reason: '' });
    expect(h.seen).toEqual(['open']);
    expect(calls.filter(([channel]) => channel === 'conch:feedUnsubscribe')).toEqual([['conch:feedUnsubscribe', [1]]]);
    // No acknowledgement for a batch it did not take.
    expect(calls.some(([channel]) => channel === 'conch:feedAck')).toBe(false);
  });

  it('stops a batch where the page unsubscribes in the middle of it, and does not acknowledge it', () => {
    const { bridge, calls, send } = wired();
    const seen: string[] = [];
    const stop = bridge.subscribe({ kind: 'occupancy' }, {
      onOpen: () => undefined,
      onFrame: (frame) => {
        seen.push(frame);
        stop();
      },
      onClose: () => undefined,
    });
    send({ id: 1, type: 'frames', frames: ['a', 'b'] });
    expect(seen).toEqual(['a']);
    expect(calls.some(([channel]) => channel === 'conch:feedAck')).toBe(false);
  });

  it('closes a subscription main refuses with 1013, which the page retries', async () => {
    const { bridge } = wired(() => false);
    const h = handlers();
    bridge.subscribe({ kind: 'occupancy' }, h);
    await Promise.resolve();
    await Promise.resolve();
    expect(h.seen).toEqual(['close 1013 refused']);
    const rejected = createBridge(() => Promise.resolve({ ok: false, kind: 'refused' }), noListen, noListen, noListen);
    const r = handlers();
    rejected.subscribe({ kind: 'occupancy' }, r);
    await Promise.resolve();
    await Promise.resolve();
    expect(r.seen).toEqual(['close 1013 refused']);
  });

  it('ignores a message that is not a feed event, or is for no feed it holds', () => {
    const { bridge, send } = wired();
    const h = handlers();
    bridge.subscribe({ kind: 'occupancy' }, h);
    for (const odd of [null, 'open', { id: '1', type: 'open' }, { id: 1, type: 'frames', frames: [1] }, { id: 1, type: 'close', code: '1000' }, { id: 1, type: 'other' }, { id: 2, type: 'open' }]) send(odd);
    expect(h.seen).toEqual([]);
  });
});

describe('the preload’s notifications (issue #1590)', () => {
  it('delivers exact click tags and drops malformed or extra-field events', () => {
    const { bridge, sendNotification } = wired();
    const seen: string[] = [];
    const stop = bridge.onNotification((event) => seen.push(event.tag));
    for (const odd of [null, 'click', {}, { type: 'open', tag: 't' }, { type: 'click', tag: 5 }, { type: 'click', tag: 't', body: 'secret' }]) sendNotification(odd);
    expect(seen).toEqual([]);
    sendNotification({ type: 'click', tag: 'one' });
    stop();
    sendNotification({ type: 'click', tag: 'two' });
    expect(seen).toEqual(['one']);
  });
});

describe('the preload’s voice family', () => {
  const view: NativeVoiceView = { status: 'idle', generation: 1, channel: null, retryable: false };
  const running: NativeVoiceView = {
    status: 'running',
    generation: 2,
    channel: 'general',
    retryable: false,
    helper: { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], talkMode: 'push_to_talk', ptt: 'ready' },
  };

  it('sends each voice function on its own channel with the argument it was given', async () => {
    const { bridge, calls } = wired();
    await bridge.voiceState();
    await bridge.voiceJoin({ channel: 'general', muted: true, deafened: false });
    await bridge.voiceLeave();
    await bridge.voiceRetry();
    await bridge.voiceRejoin?.(2);
    await bridge.voiceSetMute(true);
    await bridge.voiceSetDeafen(false);
    await bridge.voiceSetDevices({ input: 'Mic' });
    await bridge.voiceSetTalkMode('open');
    await bridge.voiceDevices();
    await bridge.voiceSaveDevice({ key: 'audio.input', value: 'Mic' });
    await bridge.voiceKeyDevices();
    await bridge.voiceSaveTalkBinding({ deviceId: 'abc', code: 275 });
    await bridge.reportVoiceDiagnostic('encoder-cpu');
    expect(calls).toEqual([
      ['conch:voiceState', []],
      ['conch:voiceJoin', [{ channel: 'general', muted: true, deafened: false }]],
      ['conch:voiceLeave', []],
      ['conch:voiceRetry', []],
      ['conch:voiceRejoin', [2]],
      ['conch:voiceSetMute', [true]],
      ['conch:voiceSetDeafen', [false]],
      ['conch:voiceSetDevices', [{ input: 'Mic' }]],
      ['conch:voiceSetTalkMode', ['open']],
      ['conch:voiceDevices', []],
      ['conch:voiceSaveDevice', [{ key: 'audio.input', value: 'Mic' }]],
      ['conch:voiceKeyDevices', []],
      ['conch:voiceSaveTalkBinding', [{ deviceId: 'abc', code: 275 }]],
      ['conch:reportVoiceDiagnostic', ['encoder-cpu']],
    ]);
  });

  it('rejects with a bare "refused" when main refuses a voice call', async () => {
    const bridge = createBridge(() => Promise.resolve({ ok: false, kind: 'refused' }), noListen, noListen, noListen);
    await expect(bridge.voiceJoin({ channel: 'a', muted: false, deafened: false })).rejects.toThrow(/^refused$/);
  });

  it('hands a well-formed view to each listener, and the view alone', () => {
    const { bridge, sendVoice } = wired();
    const a: NativeVoiceView[] = [];
    const b: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => a.push(v));
    const stopB = bridge.onVoiceState((v) => b.push(v));
    sendVoice(view);
    sendVoice(running);
    stopB();
    sendVoice(view);
    expect(a).toEqual([view, running, view]);
    expect(b).toEqual([view, running]);
  });

  it('delivers only pending talk and mute actions for running channel voice', () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const keys = { ...running, keyBindings: { pending: ['talk', 'mute'] } };
    sendVoice(keys);
    sendVoice({ ...keys, status: 'starting' });
    sendVoice({ ...keys, channel: null });
    sendVoice({ ...keys, call: 'private-call' });
    sendVoice({ ...keys, keyBindings: { talk: 29, pending: [] } });
    sendVoice({ ...keys, keyBindings: { pending: ['mute', 'mute'] } });
    sendVoice({ ...keys, keyBindings: { pending: ['deafen'] } });
    sendVoice({ ...keys, keyBindings: { pending: Array<unknown>(1) } });
    sendVoice({ ...keys, keyBindings: { pending: ['device'] } });
    sendVoice({ ...keys, keyBindings: { pending: [], device: '/dev/input/event0' } });
    expect(seen).toEqual([keys]);
  });

  it('delivers a talk key name only from the key tables (issue #2767)', () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const named = [{}, { saved: 'Mouse 4' }, { session: 'Right Ctrl' }, { saved: 'F12', session: 'Mouse 5' }, { state: 'refused' }, { state: 'unnamed' }, { session: 'F12', state: 'unknown' }].map((talkKey) => ({ ...running, talkKey }));
    for (const v of named) sendVoice(v);
    for (const talkKey of [null, 'F12', ['F12'], { saved: '' }, { saved: 'press here to win' }, { saved: 'toString' }, { session: 97 }, { saved: 'F12', session: null }, { saved: 'F12', device: '/dev/input/event0' }, { state: 'press here' }, { saved: 'F12', state: 'refused' }]) {
      sendVoice({ ...running, talkKey });
    }
    expect(seen).toEqual(named);
  });

  it.each([5, 6])('delivers the v%i connected state with its LiveKit participant SID', (version) => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const helper = {
      ...running.helper,
      version,
      shareAudio: { state: 'off', muted: false, sources: 0 },
    };
    const connecting = { ...running, helper: { ...helper, phase: 'connecting', capture: 'off', blocked: ['not_connected'] } };
    const connected = { ...running, helper: { ...helper, participantSid: 'PA_mic' } };
    sendVoice(connecting);
    sendVoice(connected);
    for (const invalid of [
      { ...connected.helper, participantSid: '' },
      { ...connected.helper, participantSid: 42 },
      { ...connected.helper, phase: 'reconnecting' },
      { ...connected.helper, version: 4 },
      { ...connected.helper, version: 7 },
    ]) sendVoice({ ...running, helper: invalid });
    expect(seen).toEqual([connecting, connected]);
  });

  it('delivers a v4 private-call view with a single valid destination', () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const call = {
      ...running, channel: null, call: 'k3Jx9dQ0mT7vB2nYw5LcRg',
      helper: { ...running.helper, version: 4, shareAudio: { state: 'off', muted: false, sources: 0 } },
    };
    sendVoice({ ...call, channel: 'general' });
    sendVoice({ ...call, call: 'general' });
    sendVoice(call);
    expect(seen).toEqual([call]);
  });

  it('passes the lock-mute marker only as true', () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const marked = { ...running, mutedByLock: true };
    sendVoice(marked);
    for (const odd of [{ ...running, mutedByLock: false }, { ...running, mutedByLock: 'yes' }, { ...running, mutedByLock: 1 }]) sendVoice(odd);
    expect(seen).toEqual([marked]);
  });

  it('passes the closed cause and a bounded printable detail, and drops anything else (issue #1850)', () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const unavailable = { status: 'unavailable', generation: 1, channel: null, retryable: false, problem: 'untrusted', cause: 'folder-writable' };
    const ended = { ...running, status: 'ended', detail: 'could not reach <redacted>' };
    sendVoice(unavailable);
    sendVoice(ended);
    for (const odd of [
      { ...unavailable, cause: '/home/x/code' },
      { ...ended, detail: 'line\nbreak' },
      { ...ended, detail: 'x'.repeat(202) },
      { ...ended, detail: 7 },
    ]) sendVoice(odd);
    expect(seen).toEqual([unavailable, ended]);
  });

  it('drops a message that is not exactly a NativeVoiceView', () => {
    const { bridge, sendVoice } = wired();
    const seen: unknown[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const helper = running.helper;
    for (const odd of [
      null, 'idle', 5, [], {}, { ...view, status: 'transmitting' }, { ...view, status: 5 }, { ...view, generation: '1' }, { ...view, generation: -1 },
      { ...view, channel: 5 }, { ...view, channel: undefined }, { ...view, retryable: 'no' }, { ...view, problem: 5 }, { ...view, token: 'secret' },
      { ...view, helperPath: '/x' }, { ...running, helper: 'on' }, { ...running, helper: { ...helper, phase: 'nope' } },
      { ...running, helper: { ...helper, transmitting: 'yes' } }, { ...running, helper: { ...helper, blocked: ['nope'] } },
      { ...running, helper: { ...helper, blocked: 'none' } }, { ...running, helper: { ...helper, version: 3 } },
      { ...running, helper: { ...helper, pid: 4 } }, { ...running, helper: { ...helper, ptt: 'press' } }, { ...running, helper: { ...helper, talkMode: 'hold' } },
    ]) sendVoice(odd);
    expect(seen).toEqual([]);
  });

  it('keeps delivering after a listener throws, and the error still reaches the console', async () => {
    const { bridge, sendVoice } = wired();
    const seen: NativeVoiceView[] = [];
    bridge.onVoiceState(() => {
      throw new Error('listener');
    });
    bridge.onVoiceState((v) => seen.push(v));
    const caught = new Promise<unknown>((resolve) => process.once('uncaughtException', resolve));
    sendVoice(view);
    expect(seen).toEqual([view]);
    expect(await caught).toEqual(new Error('listener'));
  });
});

describe('the update family (issue #1600)', () => {
  it('invokes the state and the restart on their own channels', async () => {
    const w = wired(() => ({ updated: false, version: null }));
    await expect(w.bridge.updateState()).resolves.toEqual({ updated: false, version: null });
    await w.bridge.updateRestart();
    expect(w.calls).toEqual([['conch:updateState', []], ['conch:updateRestart', []]]);
  });

  it('hands the page each exact InstalledView and drops anything else', () => {
    const w = wired();
    const seen: unknown[] = [];
    const off = w.bridge.onUpdateState((v) => seen.push(v));
    w.sendUpdate({ updated: true, version: '0.1.0-alpha.18' });
    w.sendUpdate({ updated: false, version: null });
    for (const bad of [null, 'x', {}, { updated: true }, { updated: 'yes', version: null }, { updated: true, version: 5 }, { updated: true, version: 'x'.repeat(65) }, { updated: true, version: null, extra: 1 }]) w.sendUpdate(bad);
    expect(seen).toEqual([{ updated: true, version: '0.1.0-alpha.18' }, { updated: false, version: null }]);
    off();
    w.sendUpdate({ updated: true, version: '1.0.0' });
    expect(seen).toHaveLength(2);
  });
});

describe('the upgrade family (issue #2905)', () => {
  it('sends verbs only: every function on its own channel with no argument', async () => {
    const w = wired((channel) => (channel === 'conch:upgradeState' ? { status: 'current' } : undefined));
    await expect(w.bridge.upgradeState()).resolves.toEqual({ status: 'current' });
    await w.bridge.upgradeOpen();
    await w.bridge.upgradeOpenServer();
    await w.bridge.upgradeDismiss();
    expect(w.calls).toEqual([['conch:upgradeState', []], ['conch:upgradeOpen', []], ['conch:upgradeOpenServer', []], ['conch:upgradeDismiss', []]]);
  });

  it('hands the page each exact UpgradeView and drops anything else', () => {
    let deliver: (message: unknown) => void = () => undefined;
    const bridge = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, undefined, noListen, noListen, noListen, (callback) => {
      deliver = callback;
    });
    const seen: unknown[] = [];
    const off = bridge.onUpgradeState((v) => seen.push(v));
    const good = [{ status: 'off' }, { status: 'unknown' }, { status: 'current' }, { status: 'available', newest: 'v0.1.0-alpha.32', server: null, show: true }, { status: 'available', newest: 'v0.2.0', server: 'v0.1.0-alpha.32', show: false }, { status: 'available', newest: null, server: 'v0.2.0-rc.1', show: true }];
    for (const view of good) deliver(view);
    for (const bad of [
      null,
      'current',
      { status: 'up-to-date' },
      { status: 'current', newest: 'v1.0.0' },
      { status: 'available', newest: 'v1.0.0', server: null },
      { status: 'available', newest: null, server: null, show: true },
      { status: 'available', newest: 'v1.0.0', server: null, show: 'yes' },
      { status: 'available', newest: 'https://evil.example/', server: null, show: true },
      { status: 'available', newest: 'v1.0.0/../../x', server: null, show: true },
      { status: 'available', newest: 'v1.0.0', server: 'v1.0.0?x', show: true },
      { status: 'available', newest: 'v1.0.0', server: null, show: true, url: 'https://evil.example/' },
    ]) deliver(bad);
    expect(seen).toEqual(good);
    off();
    deliver({ status: 'current' });
    expect(seen).toHaveLength(good.length);
  });
});

describe('the profiles’ changed word (issue #3444)', () => {
  it('is its own channel, which no invoke answers on', () => {
    expect(PROFILES_EVENTS).toBe('conch:profiles-changed');
    expect(INVOKED_FUNCTIONS.map((name) => `conch:${name}`)).not.toContain(PROFILES_EVENTS);
    expect([FEED_EVENTS, VOICE_EVENTS, COMPANION_EVENTS, NOTIFICATION_EVENTS, COMPANION_STOP_CAPTURE, UPDATE_EVENTS, UPGRADE_EVENTS, INVITE_EVENTS]).not.toContain(PROFILES_EVENTS);
  });

  it('tells each listener that the profiles changed, with nothing, and drops any other message', () => {
    let deliver: (message: unknown) => void = () => undefined;
    const bridge = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, undefined, noListen, noListen, noListen, noListen, (callback) => {
      deliver = callback;
    });
    const first = vi.fn();
    const second = vi.fn();
    const off = bridge.onProfilesChanged(first);
    bridge.onProfilesChanged(second);
    deliver(PROFILES_CHANGED);
    deliver({ type: 'changed' });
    // The listener is told nothing: not the message, not a profile.
    expect(first.mock.calls).toEqual([[], []]);
    expect(second).toHaveBeenCalledTimes(2);
    for (const bad of [
      null,
      undefined,
      'changed',
      ['changed'],
      {},
      { type: 'arrived' },
      { type: 'changed', id: 'a'.repeat(32) },
      { type: 'changed', profiles: [] },
      { type: 'changed', label: 'x' },
    ]) deliver(bad);
    expect(first).toHaveBeenCalledTimes(2);
    expect(second).toHaveBeenCalledTimes(2);
    off();
    deliver(PROFILES_CHANGED);
    expect(first).toHaveBeenCalledTimes(2);
    expect(second).toHaveBeenCalledTimes(3);
  });

  it('keeps telling the other listeners after one throws, and the error still reaches the console', async () => {
    let deliver: (message: unknown) => void = () => undefined;
    const bridge = createBridge(() => Promise.resolve({ ok: true, value: true }), noListen, noListen, noListen, noListen, undefined, noListen, noListen, noListen, noListen, (callback) => {
      deliver = callback;
    });
    const thrown: unknown[] = [];
    const queued = vi.spyOn(globalThis, 'queueMicrotask').mockImplementation((task) => {
      try {
        task();
      } catch (error) {
        thrown.push(error);
      }
    });
    const after = vi.fn();
    bridge.onProfilesChanged(() => {
      throw new Error('page');
    });
    bridge.onProfilesChanged(after);
    deliver(PROFILES_CHANGED);
    queued.mockRestore();
    await Promise.resolve();
    expect(after).toHaveBeenCalledOnce();
    expect(thrown).toEqual([new Error('page')]);
  });
});

describe('the preload’s companion (issue #1579)', () => {
  it('sends the grant request and the end on their own channels, with the argument given', async () => {
    const { bridge, calls } = wired((channel) => (channel === 'conch:companionEnd' ? true : { ok: false, error: 'not-in-voice' }));
    await expect(bridge.companionGrant({ channel: 'general' })).resolves.toEqual({ ok: false, error: 'not-in-voice' });
    await expect(bridge.companionEnd()).resolves.toBe(true);
    expect(calls).toEqual([
      ['conch:companionGrant', [{ channel: 'general' }]],
      ['conch:companionEnd', []],
    ]);
  });

  it('sends shareArm with no argument on its own channel', async () => {
    const { bridge, calls } = wired(() => true);
    await expect(bridge.shareArm()).resolves.toBe(true);
    expect(calls).toEqual([['conch:shareArm', []]]);
  });

  it('rejects with a bare "refused" when main refuses a companion call (a subframe, another window, a stale document, no gesture, extra keys)', async () => {
    const bridge = createBridge(() => Promise.resolve({ ok: false, kind: 'refused' }), noListen, noListen, noListen);
    await expect(bridge.companionGrant({ channel: 'general' })).rejects.toThrow(/^refused$/);
    await expect(bridge.companionEnd()).rejects.toThrow(/^refused$/);
    await expect(bridge.shareArm()).rejects.toThrow(/^refused$/);
  });

  it('hands each end to each listener, and the event alone', () => {
    const { bridge, sendCompanion } = wired();
    const a: CompanionEvent[] = [];
    const b: CompanionEvent[] = [];
    bridge.onCompanion((e) => a.push(e));
    const stopB = bridge.onCompanion((e) => b.push(e));
    const leave: CompanionEvent = { type: 'end', reason: 'leave' };
    const renewal: CompanionEvent = { type: 'end', reason: 'renewal' };
    sendCompanion(leave);
    stopB();
    sendCompanion(renewal);
    expect(a).toEqual([leave, renewal]);
    expect(b).toEqual([leave]);
  });

  it('drops a message that is not exactly a CompanionEvent', () => {
    const { bridge, sendCompanion } = wired();
    const seen: unknown[] = [];
    bridge.onCompanion((e) => seen.push(e));
    for (const odd of [
      null, 'end', 5, [], {}, { type: 'end' }, { type: 'start', reason: 'leave' }, { type: 'end', reason: 'bored' }, { type: 'end', reason: 5 },
      { type: 'end', reason: 'toString' }, { type: 'end', reason: 'leave', token: 'secret' }, { type: 'end', reason: 'leave', livekitUrl: 'wss://x' },
      [{ type: 'end', reason: 'leave' }],
    ]) sendCompanion(odd);
    expect(seen).toEqual([]);
  });

  it('keeps delivering after a listener throws, and the error still reaches the console', async () => {
    const { bridge, sendCompanion } = wired();
    const seen: CompanionEvent[] = [];
    bridge.onCompanion(() => {
      throw new Error('companion listener');
    });
    bridge.onCompanion((e) => seen.push(e));
    const caught = new Promise<unknown>((resolve) => process.once('uncaughtException', resolve));
    sendCompanion({ type: 'end', reason: 'crash' });
    expect(seen).toEqual([{ type: 'end', reason: 'crash' }]);
    expect(await caught).toEqual(new Error('companion listener'));
  });
});

describe('the preload’s share sound (issue #1854)', () => {
  const helper = { version: 3, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], talkMode: 'push_to_talk', ptt: 'ready' };
  const audio = { state: 'on', muted: false, sources: 2 };
  const running = { status: 'running', generation: 2, channel: 'general', retryable: false };

  it('sends each function on its own channel with exactly the argument given', async () => {
    const { bridge, calls } = wired();
    await bridge.shareSoundStart();
    await bridge.shareSoundChoose({ choice: 'none' });
    await bridge.shareSoundMute(true);
    await bridge.shareSoundEnd({ share: 3 });
    await bridge.shareSoundShareEnded();
    expect(calls).toEqual([
      ['conch:shareSoundStart', []],
      ['conch:shareSoundChoose', [{ choice: 'none' }]],
      ['conch:shareSoundMute', [true]],
      ['conch:shareSoundEnd', [{ share: 3 }]],
      ['conch:shareSoundShareEnded', []],
    ]);
  });

  it('rejects with a bare "refused" when main refuses (the switch off, a subframe, a stale document, no act)', async () => {
    const bridge = createBridge(() => Promise.resolve({ ok: false, kind: 'refused' }), noListen, noListen, noListen);
    await expect(bridge.shareSoundStart()).rejects.toThrow(/^refused$/);
    await expect(bridge.shareSoundChoose({ choice: 'none' })).rejects.toThrow(/^refused$/);
  });

  it('hands the page a v3 helper with its confirmed share sound, and main’s choice and reason, and nothing else', () => {
    const { bridge, sendVoice } = wired();
    const seen: unknown[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const withSound = { ...running, helper: { ...helper, shareAudio: audio }, shareSound: { choice: 'system_excluding_call' } };
    const failed = { ...running, helper: { ...helper, shareAudio: { state: 'unavailable', muted: true, problem: 'no_pipewire', sources: 0 } }, shareSound: { choice: 'none', unavailable: 'no-pipewire' } };
    sendVoice(withSound);
    sendVoice(failed);
    expect(seen).toEqual([withSound, failed]);
  });

  it('delivers live share-audio status with bounded stream decisions and drops only a bad list', () => {
    const { bridge, sendVoice } = wired();
    const seen: unknown[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const stream = { application: 'Firefox', media: 'Music 🎵', reason: 'captured' };
    const good = { ...running, helper: { ...helper, shareAudio: audio }, shareSound: { choice: 'system_excluding_call' } };
    const withStreams = (streams: unknown, shareAudio = audio) => ({ ...good, helper: { ...helper, shareAudio: { ...shareAudio, streams } } });

    sendVoice(withStreams([stream]));
    const badLists = [
      [], null, {}, Array(51).fill(stream),
      [{ ...stream, reason: 'invented' }],
      [{ ...stream, media: '/private/file' }],
      [{ ...stream, media: 'é'.repeat(13) }],
      [{ ...stream, pid: 42 }],
    ];
    for (const streams of badLists) sendVoice(withStreams(streams));
    const off = { state: 'off', muted: false, sources: 0 };
    sendVoice(withStreams([stream], off));

    expect(seen).toEqual([
      withStreams([stream]), ...badLists.map(() => good),
      { ...good, helper: { ...helper, shareAudio: off } },
    ]);
  });

  it('drops a view whose share sound is not exactly that', () => {
    const { bridge, sendVoice } = wired();
    const seen: unknown[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const good = { ...running, helper: { ...helper, shareAudio: audio } };
    for (const odd of [
      // v3 without its state, v2 with one, an unknown word, a count out of range, an extra key.
      { ...running, helper },
      { ...running, helper: { ...helper, version: 2, shareAudio: audio } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, state: 'starting' } } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, problem: 'no_consent' } } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, sources: -1 } } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, sources: 1025 } } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, application: 'Firefox' } } },
      { ...good, helper: { ...helper, shareAudio: { ...audio, muted: 'no' } } },
      { ...good, shareSound: { choice: 'application' } },
      { ...good, shareSound: { choice: 'none', unavailable: '/dev/snd' } },
      { ...good, shareSound: { choice: 'none', scope: 'application' } },
      { ...good, shareSound: 'on' },
    ]) sendVoice(odd);
    expect(seen).toEqual([]);
  });

  it('hands the page a v5 helper’s word on what the sound is, and drops one that breaks v5’s rule (issue #2557)', () => {
    const { bridge, sendVoice } = wired();
    const seen: unknown[] = [];
    bridge.onVoiceState((v) => seen.push(v));
    const on = { state: 'on', muted: false, sources: 1 };
    const v5 = (shareAudio: Record<string, unknown>, version = 5) => ({ ...running, helper: { ...helper, version, shareAudio } });
    const matched = v5({ ...on, selection: 'app', app: 'Firefox', apps: ['Firefox', 'Jellyfin Media Player'] });
    const noMatch = v5({ ...on, sources: 0, selection: 'no_match', apps: ['Firefox'] });
    sendVoice(matched);
    sendVoice(noMatch);
    for (const odd of [
      // A selection from an older helper, with the sound off, or breaking the rule.
      v5({ ...on, selection: 'system', apps: [] }, 3),
      v5({ state: 'off', muted: false, sources: 0, selection: 'system', apps: [] }),
      v5({ ...on, selection: 'app', apps: ['Firefox'] }),
      v5({ ...on, selection: 'system', app: 'Firefox', apps: ['Firefox'] }),
      v5({ ...on, selection: 'no_match', apps: ['Firefox'] }),
      v5({ ...on, selection: 'everything', apps: [] }),
      v5({ ...on, selection: 'system' }),
      v5({ ...on, selection: 'system', apps: ['Firefox', 'Firefox'] }),
      v5({ ...on, selection: 'system', apps: Array.from({ length: 17 }, (_, i) => `app ${String(i)}`) }),
      v5({ ...on, selection: 'system', apps: ['Fire\u202efox'] }),
      v5({ ...on, selection: 'system', apps: [' Firefox'] }),
      v5({ ...on, selection: 'system', apps: [42] }),
      v5({ ...on, selection: 'system', apps: [], pid: 4 }),
    ]) sendVoice(odd);
    expect(seen).toEqual([matched, noMatch]);
  });
});
