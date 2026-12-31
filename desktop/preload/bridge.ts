// The bridge object the preload exposes, built from one function that makes an
// invoke and one that listens for main's feed events. Input: those functions
// (Electron's ipcRenderer.invoke and ipcRenderer.on in the real preload, fakes
// in tests). Output: a frozen object with exactly the functions of
// web/src/platform/desktop/bridge.ts.
//
// Each function sends its one argument on a channel derived from its own name
// and unwraps main's envelope. A refusal rejects with a plain Error that says
// "refused" and nothing more. No function takes a channel, a URL, a header map
// or a method, and nothing here holds an ipcRenderer, an event or a credential.
//
// One call is synchronous: notificationSupported sends on the channel
// `conch:notificationSupported` (ipcRenderer.sendSync) outside the invoke
// registry, and unwraps the same Envelope from the returned value.
//
// onVoiceState hands the page each NativeVoiceView main sends on the voice
// channel, and drops any message that is not exactly one. onCompanion does
// the same for a CompanionEvent on the companion channel (issue #1579).
//
// onUpdateState hands the page each InstalledView main sends on the update
// channel (issue #1600), and drops any message that is not exactly one.
//
// onUpgradeState does the same for an UpgradeView on the upgrade channel
// (issue #2905): a known status, and tags that pass the release-tag check.
//
// onInviteArrived tells the page that a conch:// link reached the app (issue
// #1592). The message carries nothing: exactly {type: 'arrived'}, and the page
// then asks inviteArrived, so a link or code never rides an event.
//
// onProfilesChanged tells the page that the saved profiles changed (issue
// #3444). The message carries nothing: exactly {type: 'changed'}, and the
// page then asks profiles, so no profile, label or state rides an event.
//
// subscribe numbers each feed itself (so main's first event for it can never
// arrive before the number is known here), asks main to open it, hands the
// page each frame of a batch in order and then acknowledges the batch, which
// is what lets main send the next. An unsubscribed feed is forgotten here at
// once: whatever main had already sent for it is dropped.
import type { CompanionEndReason, CompanionEvent, ExposedDesktopBridge, FeedHandlers, FeedRequest, InstalledView, NativeVoiceView, NotificationClick, UpgradeView, Unsubscribe } from '../../web/src/platform/desktop/bridge.ts';
import {
  voiceControlBlock,
  voiceControlCapture,
  voiceControlPhase,
  voiceControlPlayback,
  voiceControlPTT,
  voiceControlPTTProblem,
  voiceControlReason,
  voiceControlShareAudio,
  voiceControlShareAudioProblem,
  voiceControlTalkMode,
} from '../../web/src/schema/generated.ts';
import { isKeyLabel } from '../../web/src/platform/desktop/evdev.ts';
import { validCallId } from '../shared/private-call.ts';
import { isShareAudioStreams } from '../shared/share-audio-streams.ts';
import { isShareAudioSelection } from '../shared/share-audio-selection.ts';
import { channelOf, NOTIFICATION_SUPPORT, TAG_MAX, type Envelope, type FeedEvent, type InvokedFunction } from '../shared/bridge-names.ts';

export type Invoke = (channel: string, ...args: unknown[]) => Promise<unknown>;

// Listen calls back with each message main sends on the feed channel; only
// the message, never the event it came in.
export type Listen = (callback: (message: unknown) => void) => void;

// Sync makes one named synchronous call and returns its unvalidated answer.
export type Sync = (channel: string) => unknown;

// What a refused subscription is told: a close the page's feed retries later.
const REFUSED = 1013;

function isFeedEvent(value: unknown): value is FeedEvent {
  if (typeof value !== 'object' || value === null) return false;
  const record = value as Record<string, unknown>;
  if (typeof record['id'] !== 'number') return false;
  switch (record['type']) {
    case 'open':
      return true;
    case 'frames':
      return Array.isArray(record['frames']) && record['frames'].every((frame) => typeof frame === 'string');
    case 'close':
      return typeof record['code'] === 'number' && typeof record['reason'] === 'string';
    default:
      return false;
  }
}

function isNotificationClick(value: unknown): value is NotificationClick {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const record = value as Record<string, unknown>;
  return Object.keys(record).length === 2 && record['type'] === 'click' && typeof record['tag'] === 'string' && record['tag'].length > 0 && record['tag'].length <= TAG_MAX;
}

const STATUSES: ReadonlySet<unknown> = new Set(['idle', 'unavailable', 'starting', 'running', 'stopping', 'ended', 'failed', 'lost']);

const only = (record: Record<string, unknown>, keys: readonly string[]): boolean => Object.keys(record).every((key) => keys.includes(key));
const absent = (value: unknown): boolean => value === undefined;
const isCount = (value: unknown): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
const isVocab = (check: (value: unknown) => string[], value: unknown): boolean => check(value).length === 0;

// The helper's confirmed share-sound state (v3): the generated vocabularies
// and a bounded count. The optional stream list is sanitized separately. A v5
// helper's selection (issue #2557) comes only with state on, and holds to the
// v5 rule: an app name exactly with 'app', a bounded list of valid names.
function isShareAudio(value: unknown, version: unknown): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const a = value as Record<string, unknown>;
  const selected = !absent(a['selection']) || !absent(a['app']) || !absent(a['apps']);
  return (
    only(a, ['state', 'muted', 'problem', 'sources', 'streams', 'selection', 'app', 'apps']) &&
    isVocab(voiceControlShareAudio, a['state']) &&
    typeof a['muted'] === 'boolean' &&
    (absent(a['problem']) || isVocab(voiceControlShareAudioProblem, a['problem'])) &&
    isCount(a['sources']) &&
    a['sources'] <= 1024 &&
    (!selected || ((version === 5 || version === 6) && a['state'] === 'on' && isShareAudioSelection({ selection: a['selection'], ...(absent(a['app']) ? {} : { app: a['app'] }), apps: a['apps'] }, a['sources'])))
  );
}

const SHARE_SOUND_REASONS: ReadonlySet<unknown> = new Set(['old-helper', 'old-server', 'consent-failed', 'no-pipewire', 'no-process-tree', 'publish-refused', 'unavailable']);

// Main's share-sound state: the profile's choice and, at most, one fixed reason.
function isShareSound(value: unknown): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const s = value as Record<string, unknown>;
  return only(s, ['choice', 'unavailable']) && (s['choice'] === 'system_excluding_call' || s['choice'] === 'none') && (absent(s['unavailable']) || SHARE_SOUND_REASONS.has(s['unavailable']));
}

function isHelper(value: unknown): boolean {
  if (typeof value !== 'object' || value === null) return false;
  const h = value as Record<string, unknown>;
  const keys = ['version', 'phase', 'participantSid', 'reason', 'retryInMs', 'capture', 'playback', 'transmitting', 'muted', 'deafened', 'blocked', 'talkMode', 'ptt', 'pttProblem', 'shareAudio'];
  const sid = h['participantSid'];
  return (
    only(h, keys) &&
    (h['version'] === 1 || h['version'] === 2 || h['version'] === 3 || h['version'] === 4 || h['version'] === 5 || h['version'] === 6) &&
    (h['version'] >= 3 ? isShareAudio(h['shareAudio'], h['version']) : absent(h['shareAudio'])) &&
    isVocab(voiceControlPhase, h['phase']) &&
    (sid === undefined || ((h['version'] === 5 || h['version'] === 6) && h['phase'] === 'connected' && typeof sid === 'string' && sid.length > 0)) &&
    (absent(h['reason']) || isVocab(voiceControlReason, h['reason'])) &&
    (absent(h['retryInMs']) || isCount(h['retryInMs'])) &&
    isVocab(voiceControlCapture, h['capture']) &&
    (absent(h['playback']) || isVocab(voiceControlPlayback, h['playback'])) &&
    typeof h['transmitting'] === 'boolean' &&
    typeof h['muted'] === 'boolean' &&
    typeof h['deafened'] === 'boolean' &&
    Array.isArray(h['blocked']) &&
    h['blocked'].every((block) => isVocab(voiceControlBlock, block)) &&
    (absent(h['talkMode']) || isVocab(voiceControlTalkMode, h['talkMode'])) &&
    isVocab(voiceControlPTT, h['ptt']) &&
    (absent(h['pttProblem']) || isVocab(voiceControlPTTProblem, h['pttProblem']))
  );
}

function isKeyBindings(value: unknown): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const keys = value as Record<string, unknown>;
  const pending: unknown = keys['pending'];
  return only(keys, ['pending']) &&
    Array.isArray(pending) && pending.length <= 2 &&
    Array.from<unknown>(pending).every((key) => key === 'talk' || key === 'mute') &&
    new Set<unknown>(pending).size === pending.length;
}

function isTalkKey(value: unknown): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const { saved, session, state } = value as Record<string, unknown>;
  return only(value as Record<string, unknown>, ['saved', 'session', 'state']) &&
    (absent(saved) || isKeyLabel(saved)) &&
    (absent(session) || isKeyLabel(session)) &&
    (absent(state) || (absent(saved) && (state === 'refused' || state === 'unnamed' || state === 'unknown')));
}

// Check the voice view before sanitizing its optional stream list.
function isNativeVoiceView(value: unknown): value is NativeVoiceView {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const v = value as Record<string, unknown>;
  return (
    only(v, ['status', 'generation', 'channel', 'call', 'problem', 'cause', 'detail', 'retryable', 'helper', 'mutedByLock', 'shareSound', 'keyBindings', 'talkKey']) &&
    STATUSES.has(v['status']) &&
    isCount(v['generation']) &&
    (v['channel'] === null || (typeof v['channel'] === 'string' && v['channel'].length <= 1024)) &&
    (absent(v['call']) || (v['channel'] === null && typeof v['call'] === 'string' && validCallId(v['call']))) &&
    (absent(v['problem']) || (typeof v['problem'] === 'string' && v['problem'].length <= 256)) &&
    (absent(v['cause']) || v['cause'] === 'folder-writable') &&
    (absent(v['detail']) || (typeof v['detail'] === 'string' && v['detail'].length <= 201 && /^[\x20-\x7e…]*$/.test(v['detail']))) &&
    typeof v['retryable'] === 'boolean' &&
    (absent(v['helper']) || isHelper(v['helper'])) &&
    (absent(v['keyBindings']) || (v['status'] === 'running' && typeof v['channel'] === 'string' && absent(v['call']) && isKeyBindings(v['keyBindings']))) &&
    (absent(v['talkKey']) || isTalkKey(v['talkKey'])) &&
    (absent(v['mutedByLock']) || v['mutedByLock'] === true) &&
    (absent(v['shareSound']) || isShareSound(v['shareSound']))
  );
}

function withoutInvalidStreams(view: NativeVoiceView): NativeVoiceView {
  const { helper } = view;
  const audio = helper?.shareAudio;
  if (helper === undefined || audio === undefined || !Object.hasOwn(audio, 'streams')) return view;
  const { streams, ...status } = audio;
  if (audio.state === 'on' && isShareAudioStreams(streams)) return view;
  return { ...view, helper: { ...helper, shareAudio: status } };
}

// An update message is exactly an InstalledView: a boolean and a short string
// or null, and no other key.
function isInstalledView(value: unknown): value is InstalledView {
  if (typeof value !== 'object' || value === null) return false;
  const v = value as Record<string, unknown>;
  const keys = Object.keys(v);
  if (keys.length !== 2 || !keys.includes('updated') || !keys.includes('version')) return false;
  return typeof v['updated'] === 'boolean' && (v['version'] === null || (typeof v['version'] === 'string' && v['version'].length <= 64));
}

// An upgrade message is exactly an UpgradeView. Its tags are main's, already
// checked; this repeats the shape of one (the release-tag pattern of
// main/update-notice.ts) so that nothing else reaches the page as one.
const RELEASE_TAG = /^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$/u;
const isTag = (value: unknown): value is string => typeof value === 'string' && value.length <= 64 && RELEASE_TAG.test(value);
function isUpgradeView(value: unknown): value is UpgradeView {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const v = value as Record<string, unknown>;
  if (v['status'] === 'off' || v['status'] === 'unknown' || v['status'] === 'current') return only(v, ['status']);
  return (
    v['status'] === 'available' &&
    only(v, ['status', 'newest', 'server', 'show']) &&
    (v['newest'] === null || isTag(v['newest'])) &&
    (v['server'] === null || isTag(v['server'])) &&
    (v['newest'] !== null || v['server'] !== null) &&
    typeof v['show'] === 'boolean'
  );
}

// Checked by the compiler against CompanionEndReason: a reason added there
// and not here fails tsc.
const COMPANION_END_REASONS: Readonly<Record<CompanionEndReason, true>> = {
  leave: true,
  helper: true,
  renewal: true,
  'sign-out': true,
  switch: true,
  quit: true,
  crash: true,
  reload: true,
  lock: true,
  suspend: true,
};

// A companion message is exactly a CompanionEvent.
function isCompanionEvent(value: unknown): value is CompanionEvent {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const v = value as Record<string, unknown>;
  return only(v, ['type', 'reason']) && v['type'] === 'end' && typeof v['reason'] === 'string' && Object.hasOwn(COMPANION_END_REASONS, v['reason']);
}

function isEnvelope(value: unknown): value is Envelope {
  if (typeof value !== 'object' || value === null) return false;
  const record = value as Record<string, unknown>;
  return (record['ok'] === true && 'value' in record) || (record['ok'] === false && record['kind'] === 'refused');
}

export function createBridge(
  invoke: Invoke,
  listen: Listen,
  listenVoice: Listen,
  listenCompanion: Listen = () => undefined,
  listenNotification: Listen = () => undefined,
  sync: Sync = () => ({ ok: false, kind: 'refused' }),
  listenUpdate: Listen = () => undefined,
  listenInvite: Listen = () => undefined,
  listenCompanionStopCapture: Listen = () => undefined,
  listenUpgrade: Listen = () => undefined,
  listenProfiles: Listen = () => undefined,
): Readonly<ExposedDesktopBridge> {
  const call =
    <T>(name: InvokedFunction) =>
    async (...args: unknown[]): Promise<T> => {
      const answer = await invoke(channelOf(name), ...args);
      if (!isEnvelope(answer) || !answer.ok) throw new Error('refused');
      return answer.value as T;
    };

  const feeds = new Map<number, FeedHandlers>();
  let next = 0;

  listen((message) => {
    if (!isFeedEvent(message)) return;
    const handlers = feeds.get(message.id);
    if (handlers === undefined) return;
    switch (message.type) {
      case 'open':
        handlers.onOpen();
        return;
      case 'frames':
        for (const frame of message.frames) {
          // A handler may unsubscribe; the rest of the batch is then not its.
          if (feeds.get(message.id) !== handlers) return;
          try {
            handlers.onFrame(frame);
          } catch (error) {
            // As a WebSocket's onmessage: the next frame is still delivered,
            // and the error still reaches the console.
            queueMicrotask(() => {
              throw error;
            });
          }
        }
        if (feeds.get(message.id) === handlers) void invoke(channelOf('feedAck'), message.id).catch(() => undefined);
        return;
      case 'close':
        feeds.delete(message.id);
        handlers.onClose(message.code, message.reason);
        return;
    }
  });

  // Voice state: the helper's confirmed view, from main, to each listener.
  const voiceListeners = new Set<(view: NativeVoiceView) => void>();
  listenVoice((message) => {
    if (!isNativeVoiceView(message)) return;
    const view = withoutInvalidStreams(message);
    for (const listener of [...voiceListeners]) {
      try {
        listener(view);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onVoiceState = (listener: (view: NativeVoiceView) => void): Unsubscribe => {
    voiceListeners.add(listener);
    return () => {
      voiceListeners.delete(listener);
    };
  };

  // The companion's end, from main, to each listener (issue #1579).
  const companionListeners = new Set<(event: CompanionEvent) => void>();
  listenCompanion((message) => {
    if (!isCompanionEvent(message)) return;
    for (const listener of [...companionListeners]) {
      try {
        listener(message);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  // Notification clicks carry only a bounded tag to listeners of this bridge.
  const notificationListeners = new Set<(event: NotificationClick) => void>();
  listenNotification((message) => {
    if (!isNotificationClick(message)) return;
    for (const listener of [...notificationListeners]) {
      try {
        listener(message);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onCompanion = (listener: (event: CompanionEvent) => void): Unsubscribe => {
    companionListeners.add(listener);
    return () => {
      companionListeners.delete(listener);
    };
  };
  // The fixed capture-stop command has no payload to validate or forward.
  const captureStopListeners = new Set<() => void>();
  listenCompanionStopCapture(() => {
    for (const listener of [...captureStopListeners]) {
      try {
        listener();
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onCompanionStopCapture = (listener: () => void): Unsubscribe => {
    captureStopListeners.add(listener);
    return () => {
      captureStopListeners.delete(listener);
    };
  };
  const onNotification = (listener: (event: NotificationClick) => void): Unsubscribe => {
    notificationListeners.add(listener);
    return () => {
      notificationListeners.delete(listener);
    };
  };
  const notificationSupported = (): boolean => {
    const answer = sync(channelOf(NOTIFICATION_SUPPORT));
    if (!isEnvelope(answer) || !answer.ok || typeof answer.value !== 'boolean') throw new Error('refused');
    return answer.value;
  };
  // The installed state: main's view of whether the files were replaced.
  const updateListeners = new Set<(view: InstalledView) => void>();
  listenUpdate((message) => {
    if (!isInstalledView(message)) return;
    for (const listener of [...updateListeners]) {
      try {
        listener(message);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  // The upgrade state: main's view of a newer desktop release.
  const upgradeListeners = new Set<(view: UpgradeView) => void>();
  listenUpgrade((message) => {
    if (!isUpgradeView(message)) return;
    for (const listener of [...upgradeListeners]) {
      try {
        listener(message);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onUpgradeState = (listener: (view: UpgradeView) => void): Unsubscribe => {
    upgradeListeners.add(listener);
    return () => {
      upgradeListeners.delete(listener);
    };
  };
  // An invite link arrived: a bare word, nothing more.
  const inviteListeners = new Set<() => void>();
  listenInvite((message) => {
    if (typeof message !== 'object' || message === null || Array.isArray(message)) return;
    const record = message as Record<string, unknown>;
    if (Object.keys(record).length !== 1 || record['type'] !== 'arrived') return;
    for (const listener of [...inviteListeners]) {
      try {
        listener();
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onInviteArrived = (listener: () => void): Unsubscribe => {
    inviteListeners.add(listener);
    return () => {
      inviteListeners.delete(listener);
    };
  };
  // The profiles changed: a bare word, nothing more (issue #3444).
  const profilesListeners = new Set<() => void>();
  listenProfiles((message) => {
    if (typeof message !== 'object' || message === null || Array.isArray(message)) return;
    const record = message as Record<string, unknown>;
    if (Object.keys(record).length !== 1 || record['type'] !== 'changed') return;
    for (const listener of [...profilesListeners]) {
      try {
        listener();
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  });
  const onProfilesChanged = (listener: () => void): Unsubscribe => {
    profilesListeners.add(listener);
    return () => {
      profilesListeners.delete(listener);
    };
  };
  const onUpdateState = (listener: (view: InstalledView) => void): Unsubscribe => {
    updateListeners.add(listener);
    return () => {
      updateListeners.delete(listener);
    };
  };

  const subscribe = (feed: FeedRequest, handlers: FeedHandlers): Unsubscribe => {
    const id = ++next;
    feeds.set(id, handlers);
    const refused = () => {
      if (feeds.get(id) !== handlers) return;
      feeds.delete(id);
      handlers.onClose(REFUSED, 'refused');
    };
    invoke(channelOf('feedSubscribe'), id, feed).then((answer) => {
      if (!isEnvelope(answer) || !answer.ok || answer.value !== true) refused();
    }, refused);
    return () => {
      if (feeds.get(id) !== handlers) return;
      feeds.delete(id);
      void invoke(channelOf('feedUnsubscribe'), id).catch(() => undefined);
    };
  };

  return Object.freeze<ExposedDesktopBridge>({
    serverAddress: call('serverAddress'),
    request: call('request'),
    subscribe,
    restore: call('restore'),
    signInWithCredential: call('signInWithCredential'),
    keepCredential: call('keepCredential'),
    signInWithPassword: call('signInWithPassword'),
    signInWithCode: call('signInWithCode'),
    redeemInvite: call('redeemInvite'),
    redeemInviteAsGuest: call('redeemInviteAsGuest'),
    redeemSignInLink: call('redeemSignInLink'),
    redeemSetupToken: call('redeemSetupToken'),
    resetPassword: call('resetPassword'),
    redeemRecoveryCode: call('redeemRecoveryCode'),
    generateRecoveryCodes: call('generateRecoveryCodes'),
    joinAsGuest: call('joinAsGuest'),
    createAccount: call('createAccount'),
    signOut: call('signOut'),
    replaceCredential: call('replaceCredential'),
    // The secrets made for someone else (issue #1768): one function each.
    createMemberLink: call('createMemberLink'),
    createSignInLink: call('createSignInLink'),
    totpEnroll: call('totpEnroll'),
    createPrincipalSignInLink: call('createPrincipalSignInLink'),
    issueRecoveryResetLink: call('issueRecoveryResetLink'),
    createPrincipalCredential: call('createPrincipalCredential'),
    createHook: call('createHook'),
    uploadFile: call('uploadFile'),
    downloadFile: call('downloadFile'),
    saveFile: call('saveFile'),
    avatarBytes: call('avatarBytes'),
    putAvatar: call('putAvatar'),
    deleteAvatar: call('deleteAvatar'),
    // Desktop notifications (issue #1590): no native event object crosses.
    notify: call('notify'),
    notifyClose: call('notifyClose'),
    notificationSupported,
    onNotification,
    // The saved server profiles (issue #945).
    profiles: call('profiles'),
    profileAdd: call('profileAdd'),
    profileRename: call('profileRename'),
    profileRemove: call('profileRemove'),
    profileSwitch: call('profileSwitch'),
    storageRetry: call('storageRetry'),
    keyringQuit: call('keyringQuit'),
    profileKeep: call('profileKeep'),
    profilesRecover: call('profilesRecover'),
    // Main's word that they changed (issue #3444); the page then asks profiles.
    onProfilesChanged,
    // Native voice (issue #1374). No press or release: the helper reads the
    // talk key itself.
    voiceState: call('voiceState'),
    voiceJoin: call('voiceJoin'),
    privateCall: call('privateCall'),
    voiceLeave: call('voiceLeave'),
    voiceRetry: call('voiceRetry'),
    voiceRejoin: call('voiceRejoin'),
    voiceSetMute: call('voiceSetMute'),
    voiceSetDeafen: call('voiceSetDeafen'),
    voiceSetDevices: call('voiceSetDevices'),
    voiceSetTalkMode: call('voiceSetTalkMode'),
    voiceSetVolumes: call('voiceSetVolumes'),
    voiceCallQuality: call('voiceCallQuality'),
    voiceDevices: call('voiceDevices'),
    voiceSaveDevice: call('voiceSaveDevice'),
    voiceKeyDevices: call('voiceKeyDevices'),
    voiceSaveTalkBinding: call('voiceSaveTalkBinding'),
    reportVoiceDiagnostic: call('reportVoiceDiagnostic'),
    // Opening an invite link (issue #1591). The code comes back from
    // inviteTake only, once.
    inviteCheck: call('inviteCheck'),
    inviteAccept: call('inviteAccept'),
    inviteCancel: call('inviteCancel'),
    inviteTake: call('inviteTake'),
    // A conch:// link that reached the app (issue #1592): main's word, then
    // the page's ask. The code is still only ever returned by inviteTake.
    inviteArrived: call('inviteArrived'),
    onInviteArrived,
    // The app's own settings (issue #1587).
    settings: call('settings'),
    settingsSet: call('settingsSet'),
    integrations: call('integrations'),
    onVoiceState,
    // The screen companion (issue #1579): its grant, its end, and main's word
    // that it has ended.
    companionGrant: call('companionGrant'),
    companionEnd: call('companionEnd'),
    shareArm: call('shareArm'),
    onCompanion,
    onCompanionStopCapture,
    // The installed files replaced under the running app (issue #1600).
    updateState: call('updateState'),
    updateRestart: call('updateRestart'),
    onUpdateState,
    // A newer desktop release (issue #2905): verbs only; main builds each
    // address.
    upgradeState: call('upgradeState'),
    upgradeOpen: call('upgradeOpen'),
    upgradeOpenServer: call('upgradeOpenServer'),
    upgradeDismiss: call('upgradeDismiss'),
    onUpgradeState,
    // The diagnostics bundle (issue #2084): look, then save.
    diagnosticsPreview: call('diagnosticsPreview'),
    diagnosticsSave: call('diagnosticsSave'),
    // The Linux screen share's sound (issue #1854): requests only. Main builds
    // the scope and the application name, and answers only with its switch on.
    shareSoundStart: call('shareSoundStart'),
    shareSoundChoose: call('shareSoundChoose'),
    shareSoundSource: call('shareSoundSource'),
    shareSoundMute: call('shareSoundMute'),
    shareSoundEnd: call('shareSoundEnd'),
    shareSoundShareEnded: call('shareSoundShareEnded'),
  });
}
