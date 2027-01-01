// The native-voice store of the desktop renderer (issue #1375, D3-4 of #771):
// a useSyncExternalStore source over the voice half of window.conchDesktop
// (DesktopVoiceBridge, ./bridge). It shows the last confirmed view main sent
// and delegates every action to the bridge. It never constructs a VoiceClient,
// opens a room or asks for the microphone: the helper owns all of that.
import type { VoiceControlTalkMode } from '../../schema/generated';
import type { NativeCompanion, NativeShareSound, NativeVoice, NativeVoiceOutcome } from '../types';
import { bridge, settingsBridge } from './access';
import type {
  CompanionGrantResult,
  DesktopCompanionBridge,
  DesktopShareSoundBridge,
  DesktopVoiceBridge,
  NativeVoiceDevicesResult,
  NativeVoiceView,
  Unsubscribe,
  VoiceCallQualityResult,
  VoiceCommandResult,
  VoiceSaveResult,
} from './bridge';

const IDLE: NativeVoiceView = { status: 'idle', generation: 0, channel: null, retryable: false };
const UNAVAILABLE: NativeVoiceView = { status: 'unavailable', generation: 0, channel: null, retryable: false, problem: 'unsupported' };

const METHODS = ['voiceState', 'voiceJoin', 'voiceLeave', 'voiceRetry', 'voiceSetMute', 'voiceSetDeafen', 'voiceSetDevices', 'voiceSetTalkMode', 'onVoiceState'] as const;

// The voice half of the bridge, or undefined when the preload does not offer
// all of it.
function voiceBridge(): DesktopVoiceBridge | undefined {
  const whole = bridge();
  if (whole === undefined) return undefined;
  const b: Partial<DesktopVoiceBridge> = whole as object;
  for (const m of METHODS) if (typeof b[m] !== 'function') return undefined;
  return b as DesktopVoiceBridge;
}

const lost = { ok: false, error: 'lost' } as const;
const unsupported = { ok: false, error: 'unsupported' } as const;
const failed = { ok: false, error: 'failed' } as const;

// The companion half of the bridge, when the preload offers all of it.
const COMPANION_METHODS = ['companionGrant', 'shareArm', 'companionEnd', 'onCompanion', 'onCompanionStopCapture'] as const;

function companionBridge(whole: object | undefined): DesktopCompanionBridge | undefined {
  if (whole === undefined) return undefined;
  const b: Partial<DesktopCompanionBridge> = whole;
  for (const m of COMPANION_METHODS) if (typeof b[m] !== 'function') return undefined;
  return b as DesktopCompanionBridge;
}

const grantFailed: CompanionGrantResult = { ok: false, error: 'failed' };

// The share sound's half of the bridge (issue #1854), when the preload offers
// all of it. An older preload, or main with its switch off, has none that
// answers: main refuses every call then, and the view carries no share sound.
const SHARE_SOUND_METHODS = ['shareSoundStart', 'shareSoundChoose', 'shareSoundMute', 'shareSoundEnd', 'shareSoundShareEnded'] as const;

function shareSoundBridge(whole: object | undefined): DesktopShareSoundBridge | undefined {
  if (whole === undefined) return undefined;
  const b: Partial<DesktopShareSoundBridge> = whole;
  for (const m of SHARE_SOUND_METHODS) if (typeof b[m] !== 'function') return undefined;
  return b as DesktopShareSoundBridge;
}

// createNativeVoice builds a store over the voice bridge that get returns.
export function createNativeVoice(get: () => DesktopVoiceBridge | undefined = voiceBridge): NativeVoice {
  // The screen companion shares the voice bridge's object: a bridge without
  // its methods (an older preload) has no companion, and every call refuses.
  const companion: NativeCompanion = {
    async grant(request) {
      const b = companionBridge(get());
      if (b === undefined) return grantFailed;
      try {
        return await b.companionGrant({ channel: request.channel });
      } catch {
        return grantFailed;
      }
    },
    async shareArm() {
      const b = companionBridge(get());
      if (b === undefined) return false;
      try {
        return await b.shareArm();
      } catch {
        return false;
      }
    },
    async end(why) {
      const b = companionBridge(get());
      if (b === undefined) return false;
      try {
        return await (why === undefined ? b.companionEnd() : b.companionEnd(why));
      } catch {
        return false;
      }
    },
    onEnd(listener) {
      const b = companionBridge(get());
      if (b === undefined) return () => undefined;
      try {
        return b.onCompanion(listener);
      } catch {
        return () => undefined;
      }
    },
    onStopCapture(listener) {
      const b = companionBridge(get());
      if (b === undefined) return () => undefined;
      try {
        return b.onCompanionStopCapture(listener);
      } catch {
        return () => undefined;
      }
    },
  };

  // A refusal or a failure is the call's own "no": nothing was added, kept or
  // muted, and the view (main's) says what is true.
  const shareSound: NativeShareSound = {
    async start() {
      const b = shareSoundBridge(get());
      if (b === undefined) return { ok: false, error: 'not-offered' };
      try {
        return await b.shareSoundStart();
      } catch {
        return { ok: false, error: 'not-offered' };
      }
    },
    async choose(choice) {
      const b = shareSoundBridge(get());
      if (b === undefined) return { ok: false, error: 'not-offered' };
      try {
        return await b.shareSoundChoose({ choice });
      } catch {
        return { ok: false, error: 'not-saved' };
      }
    },
    async mute(muted) {
      const b = shareSoundBridge(get());
      if (b === undefined) return unsupported;
      try {
        return await b.shareSoundMute(muted);
      } catch {
        return lost;
      }
    },
    // The bridge's shareSoundSource is newer than the rest (issue #2557): a
    // desktop without it never says what the sound is, so no chooser asks.
    async source(source) {
      const b = shareSoundBridge(get());
      if (b?.shareSoundSource === undefined) return { ok: false, error: 'not-running' };
      try {
        return await b.shareSoundSource({ source });
      } catch {
        return { ok: false, error: 'failed' };
      }
    },
    async end(share) {
      const b = shareSoundBridge(get());
      if (b === undefined) return false;
      try {
        return await b.shareSoundEnd({ share });
      } catch {
        return false;
      }
    },
    async shareEnded() {
      const b = shareSoundBridge(get());
      if (b === undefined) return false;
      try {
        return await b.shareSoundShareEnded();
      } catch {
        return false;
      }
    },
  };

  let view: NativeVoiceView = get() === undefined ? UNAVAILABLE : IDLE;
  const listeners = new Set<() => void>();
  let off: Unsubscribe | undefined;

  // Takes a view unless it is older than the one held.
  const accept = (next: NativeVoiceView): void => {
    if (next.generation < view.generation) return;
    view = next;
    for (const l of [...listeners]) l();
  };

  const start = (): void => {
    const b = get();
    if (b === undefined) return;
    try {
      off = b.onVoiceState(accept);
      b.voiceState().then(accept, () => undefined);
    } catch {
      // The bridge is gone; the view stays as it was.
    }
  };

  const stop = (): void => {
    try {
      off?.();
    } catch {
      // Nothing to release.
    }
    off = undefined;
  };

  const viewCall = async (call: (b: DesktopVoiceBridge) => Promise<NativeVoiceView>): Promise<NativeVoiceOutcome> => {
    const b = get();
    if (b === undefined) return unsupported;
    try {
      const next = await call(b);
      accept(next);
      return { ok: true, view: next };
    } catch {
      return lost;
    }
  };

  const command = async <R extends VoiceCommandResult | VoiceCallQualityResult>(call: (b: DesktopVoiceBridge) => Promise<R>): Promise<R | typeof unsupported | typeof lost> => {
    const b = get();
    if (b === undefined) return unsupported;
    try {
      return await call(b);
    } catch {
      return lost;
    }
  };

  // The one-shot runs answer with their own refusal words.
  const oneShot = async <R extends NativeVoiceDevicesResult | VoiceSaveResult>(call: (b: DesktopVoiceBridge) => Promise<R>, fail: R): Promise<R> => {
    const b = get();
    if (b === undefined) return fail;
    try {
      return await call(b);
    } catch {
      return fail;
    }
  };

  return {
    snapshot: () => view,
    subscribe(listener) {
      listeners.add(listener);
      if (listeners.size === 1) start();
      return () => {
        listeners.delete(listener);
        if (listeners.size === 0) stop();
      };
    },
    join: (r) => viewCall((b) => b.voiceJoin({ channel: r.channel, muted: r.muted ?? false, deafened: r.deafened ?? false })),
    leave: () => viewCall((b) => b.voiceLeave()),
    retry: () => viewCall((b) => b.voiceRetry()),
    rejoin: (generation) => viewCall((b) => b.voiceRejoin?.(generation) ?? Promise.reject(new Error('Rejoin is unavailable'))),
    setMute: (muted: boolean) => command((b) => b.voiceSetMute(muted)),
    setDeafen: (deafened: boolean) => command((b) => b.voiceSetDeafen(deafened)),
    setDevices: (devices) => command((b) => b.voiceSetDevices(devices)),
    setTalkMode: (mode: VoiceControlTalkMode, save?: true) => command((b) => save === true ? b.voiceSetTalkMode(mode, save) : b.voiceSetTalkMode(mode)),
    setVolumes: async (volumes) => {
      const b = get();
      if (typeof b?.voiceSetVolumes !== 'function') return false;
      try {
        await b.voiceSetVolumes(volumes);
        return true;
      } catch {
        return false;
      }
    },
    callQuality: () => command((b) => b.voiceCallQuality?.() ?? Promise.resolve(unsupported)),
    devices: () => oneShot((b) => b.voiceDevices(), { ok: false, error: 'unsupported' }),
    saveDevice: (request) => oneShot((b) => b.voiceSaveDevice(request), { ok: false, error: 'failed' }),
    keyDevices: async () => {
      const b = get();
      if (b === undefined || typeof b.voiceKeyDevices !== 'function') return unsupported;
      try {
        return await b.voiceKeyDevices();
      } catch {
        return failed;
      }
    },
    companion,
    captureUnsupported: async () => {
      try {
        const states = await settingsBridge()?.integrations?.();
        return states?.rows.some((row) => row.id === 'capture' && row.state === 'unavailable' && row.why === 'capture-unsupported') ?? false;
      } catch {
        return false;
      }
    },
    shareSound,
    saveTalkBinding: async (request) => {
      const b = get();
      if (b === undefined || typeof b.voiceSaveTalkBinding !== 'function') return unsupported;
      try {
        return await b.voiceSaveTalkBinding(request);
      } catch {
        return failed;
      }
    },
  };
}

export const nativeVoice: NativeVoice = createNativeVoice();
