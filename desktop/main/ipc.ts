// The one registry of IPC handlers, and the check every invocation passes
// before anything else (linux-desktop.md §4: "On every invocation and
// subscription, main checks event.sender against the owned webContents,
// senderFrame against its live main frame, the exact local origin and the
// expected document generation, plus schema, size and rate limits").
//
// Input: an invoke event from Electron, a function name and its arguments.
// Output: an Envelope: the function's value, or one opaque `refused`, which is
// counted and normally logged by reason (never by content) and executes nothing.
// The order is fixed: caller, name, rate, size and shape of the arguments, then
// the function. Arguments are plain data checked here; the renderer cannot
// name a channel, a URL, a header or a method.
//
// One channel sits outside that registry: the synchronous `conch:notificationSupported`
// (registerNotificationSupport), which Electron's ipcMain.on answers through
// event.returnValue. notificationSupported() runs the same caller, rate and
// shape checks and returns an Envelope too.
import { hostname } from 'node:os';
import { GeometricSampler, type MainLog, type Refusal } from './diagnostics.ts';
import { windowsKey } from '../../web/src/platform/desktop/windows-keys.ts';
import type { IpcMain } from 'electron';

import type { BridgeReply, BridgeRequest, CompanionPageEnd, CompanionPageEndKind, FeedRequest, IntegrationsView, InviteTarget, NotifyRequest, ProfileSwitchOptions, SettingsChange, SignInOutcome, VoiceDeviceKey, VoiceDiagnostic, VoicePersonVolume } from '../../web/src/platform/desktop/bridge.ts';
import { MAX_AVATAR_UPLOAD_BYTES, VOICE_DEVICES_MAX_NAME_BYTES, voiceControlTalkMode, type LoginRequestV1, type TOTPLoginRequestV1, type VoiceControlTalkMode } from '../../web/src/schema/generated.ts';
import { isPageSaveKey, keyCodeText, saveValueFits } from './voice/oneshot.ts';
import type { PrivateCalls } from './voice/private-calls.ts';
import type { PrivateCallIntent } from '../../web/src/platform/desktop/bridge.ts';
import type { ShareSoundSource } from '../../web/src/platform/desktop/bridge.ts';
import { validShareAudioApp } from '../shared/share-audio-selection.ts';
import { validCallId } from '../shared/private-call.ts';
import { validChannel, validDeviceName, validVolume } from './voice/protocol.ts';
import { documentTag, operations } from '../../web/src/platform/operations.ts';
import { channelOf, INVOKED_FUNCTIONS, NOTIFICATION_SUPPORT, TAG_MAX, type Envelope, type InvokedFunction } from '../shared/bridge-names.ts';
import { isProfileId } from './profiles/ids.ts';
import type { Invites } from './invites.ts';
import { MISMATCH, type OperatorKeep, type ProfilesService } from './profiles/service.ts';
import { accountFromWhoami, notOwn } from './profiles/switch.ts';
import { parseFeedRequest, type Feeds } from './api/feeds.ts';
import { targetOf, isOperationId, paramOk } from './api/target.ts';
import { conditional, previewable } from './api/target.ts';
import { invocable, type DisplayStep, type ReplaceStep, type Service, type SignInStep } from './api/service.ts';
import { decodeBase64, isFileId, parseFileTarget, parseUpload, MAX_UPLOAD_BYTES, type Files } from './files.ts';
import { LINK_GESTURE_MS, type Gestures } from './gestures.ts';
import type { DocumentGate } from './document.ts';
import type { Notifications } from './notifications.ts';
import { HOST, SCHEME } from './scheme.ts';
import type { Diagnostics } from './diagnostics.ts';
import type { Installed } from './installed.ts';
import type { UpdateNotice } from './update-notice.ts';
import type { VoiceService } from './voice/service.ts';
import type { SettingsService } from './settings.ts';
import type { Companion } from './voice/companion.ts';
import { isVoiceDiagnostic, voiceDiagnosticLog } from './voice/renderer-diagnostics.ts';
import type { ShareSound } from './voice/share-audio.ts';
import type { ShareAllowance } from './share-allowance.ts';

export interface FrameLike {
  readonly frameToken: string;
  readonly parent: unknown;
  readonly detached: boolean;
  readonly url: string;
}

export interface ContentsLike {
  isDestroyed(): boolean;
  readonly mainFrame: FrameLike;
}

export interface InvokeEvent {
  readonly sender: ContentsLike;
  readonly senderFrame: FrameLike | null;
}

export type { Refusal } from './diagnostics.ts';

export interface IpcDeps {
  // The one web contents that may call main.
  readonly owned: () => ContentsLike | null;
  readonly gate: DocumentGate;
  readonly service: Service;
  readonly feeds: Pick<Feeds, 'subscribe' | 'ack' | 'unsubscribe'>;
  readonly files: Pick<Files, 'upload' | 'download' | 'save' | 'avatarBytes' | 'putAvatar' | 'deleteAvatar'>;
  // The person's own input to the owned web contents (main/gestures.ts).
  readonly gestures: Pick<Gestures, 'take'>;
  // The saved server profiles (issue #945).
  readonly profiles: ProfilesApi;
  // A quit offered after rechecking a skipped saved sign-in (issue #2258).
  readonly keyringQuit?: () => void;
  // Native voice (issue #1374): main's one owner of the helper.
  readonly voice: VoiceApi;
  readonly privateCalls?: Pick<PrivateCalls, 'act' | 'leaveVoice'> & Partial<Pick<PrivateCalls, 'trackInvite'>>;
  // The installed files replaced under the running app (issue #1600).
  readonly installed: InstalledApi;
  // A newer desktop release on GitHub (issue #2905). Absent: the state is
  // off and the opens and dismissal do nothing.
  readonly upgrade?: UpgradeApi;
  // Opening an invite link (issue #1591).
  readonly invites: InvitesApi;
  // Desktop notifications (issue #1590): owned by the active activation.
  readonly notifications: NotificationsApi;
  // The app's own settings (issue #1587).
  readonly settings: SettingsApi;
  // What works on this desktop (issue #1593): read-only. Absent: main answers
  // no rows at all (NO_INTEGRATIONS), and the page shows no list.
  readonly integrations?: IntegrationsApi;
  // The diagnostics bundle (issue #2084). Absent: the preview is null and a
  // save fails (NO_DIAGNOSTICS).
  readonly diagnostics?: DiagnosticsApi;
  // The screen companion (issue #1579). Absent: every grant is refused as
  // failed, and nothing is held to end.
  readonly companion?: CompanionApi;
  // The share allowance (share-allowance.ts). Absent: shareArm arms nothing
  // and a grant needs its own fresh act.
  readonly share?: Pick<ShareAllowance, 'arm' | 'takeGrant'> & Partial<Pick<ShareAllowance, 'takeSound'>>;
  // The Linux screen share's sound (issue #1854). Absent unless main's own
  // switch is on: then none of the four share-sound functions answers, and
  // every call is refused (the page cannot turn the switch on).
  readonly shareSound?: ShareSoundApi;
  readonly now: () => number;
  readonly log: MainLog;
}

export type ProfilesApi = Pick<
  ProfilesService,
  'view' | 'checkedView' | 'add' | 'rename' | 'remove' | 'switchTo' | 'retry' | 'setKeep' | 'recover' | 'signOut' | 'signedIn' | 'keptCredential' | 'signInPermitted' | 'operatorKeepAvailable' | 'operatorsAsMembers' | 'operatorsAsMembersNow' | 'windowOnlyOperator' | 'active'
>;

export type InstalledApi = Pick<Installed, 'view' | 'restart'>;
export type UpgradeApi = Pick<UpdateNotice, 'view' | 'open' | 'openServer' | 'dismiss'>;
const NO_UPGRADE: UpgradeApi = { view: () => ({ status: 'off' }), open: () => Promise.resolve(), openServer: () => Promise.resolve(), dismiss: () => undefined };
export type InvitesApi = Pick<Invites, 'check' | 'accept' | 'cancel' | 'take' | 'arrived'>;

export type VoiceApi = Pick<VoiceService, 'state' | 'join' | 'leave' | 'retry' | 'rejoin' | 'setMute' | 'setDeafen' | 'setDevices' | 'setTalkMode' | 'setAndSaveTalkMode' | 'setVolumes' | 'callQuality' | 'devices' | 'saveDevice' | 'keyDevices' | 'saveTalkBinding'>;
export type NotificationsApi = Pick<Notifications, 'show' | 'close' | 'supported'>;

export type SettingsApi = Pick<SettingsService, 'view' | 'set'>;
export interface IntegrationsApi {
  view(): Promise<IntegrationsView>;
}
export type CompanionApi = Pick<Companion, 'grant' | 'stop' | 'end'>;
export type ShareSoundApi = Pick<ShareSound, 'start' | 'choose' | 'mute' | 'source' | 'end' | 'shareEnded'>;

export type DiagnosticsApi = Pick<Diagnostics, 'save'> & { preview(...args: Parameters<Diagnostics['preview']>): ReturnType<Diagnostics['preview']> | null };
const NO_DIAGNOSTICS: DiagnosticsApi = { preview: () => null, save: () => Promise.resolve('failed') };
const NO_INTEGRATIONS: IntegrationsApi = { view: () => Promise.resolve({ rows: [] }) };

const NO_COMPANION: CompanionApi = {
  grant: () => Promise.resolve({ ok: false, error: 'failed' }),
  stop: () => Promise.resolve(false),
  end: () => Promise.resolve(false),
};

// What a sign-in step answers when the server's release is not one the app may
// sign in to (issue #946): nothing was sent.
const INCOMPATIBLE: SignInOutcome = { ok: false, kind: 'network', reason: 'incompatible' };
const INCOMPATIBLE_REPLY: BridgeReply = { kind: 'none', reason: 'incompatible' };

const ORIGIN_PREFIX = `${SCHEME}://${HOST}/`;

// caller says why an invocation is not from the one document of the one
// window, or null when it is.
export function checkCaller(event: InvokeEvent, owned: ContentsLike | null, gate: DocumentGate): Refusal | null {
  if (owned === null || event.sender !== owned) return 'sender';
  if (event.sender.isDestroyed()) return 'destroyed';
  const frame = event.senderFrame;
  if (frame === null || frame.detached) return 'frame';
  if (frame.parent !== null) return 'subframe';
  if (frame !== event.sender.mainFrame && frame.frameToken !== event.sender.mainFrame.frameToken) return 'frame';
  if (!frame.url.startsWith(ORIGIN_PREFIX)) return 'origin';
  if (!gate.current(frame)) return 'generation';
  return null;
}

// A fixed window of one minute per function.
class RateLimit {
  #start = 0;
  #count = 0;
  readonly #limit: number;

  constructor(limit: number) {
    this.#limit = limit;
  }

  allow(now: number): boolean {
    if (now - this.#start >= 60_000) {
      this.#start = now;
      this.#count = 0;
    }
    this.#count++;
    return this.#count <= this.#limit;
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// plain says whether a value is JSON-shaped data: objects and arrays built from
// Object and Array, strings, finite numbers, booleans and null, nested at most
// sixteen deep, with at most ten thousand nodes. Anything else (a function, a
// Map, a typed array, a symbol, undefined inside a structure) is not data.
export function plain(value: unknown): boolean {
  let nodes = 0;
  const walk = (v: unknown, depth: number): boolean => {
    if (++nodes > 10_000 || depth > 16) return false;
    if (v === null || typeof v === 'string' || typeof v === 'boolean') return true;
    if (typeof v === 'number') return Number.isFinite(v);
    if (Array.isArray(v)) return v.every((item) => walk(item, depth + 1));
    if (typeof v !== 'object') return false;
    const proto: unknown = Object.getPrototypeOf(v);
    if (proto !== Object.prototype && proto !== null) return false;
    return Object.values(v).every((item) => walk(item, depth + 1));
  };
  return walk(value, 0);
}

interface Spec {
  readonly limit: number;
  readonly maxBytes: number;
  // The argument list as the function takes it, or null when it is not a
  // valid call.
  readonly parse: (args: readonly unknown[]) => readonly unknown[] | null;
  readonly run: (to: Handlers, args: readonly unknown[]) => unknown;
  // True for a function that is only for the person's own act: it runs only
  // right after a click or key in the window, never from a script alone.
  // A function of the arguments, for one that is the person's act only in some
  // of its forms (open-mic mode transmits without a press).
  readonly gesture?: true | ((args: readonly unknown[]) => boolean);
  // True for a function whose act may instead be the share allowance's grant
  // use (companionGrant: Share armed it, Watch has a fresh act of its own).
  readonly shareGrant?: true;
  // True for a function whose only act is the share allowance's sound use
  // (shareSoundStart: the Share click's arm, once main granted the capture of
  // its pick). A fresh click is not taken for it: a click is not the person
  // choosing a screen to share.
  readonly shareSound?: true;
  // True for the share-sound family: refused outright, before any act is
  // taken, unless main's own switch gave it a handler.
  readonly soundFamily?: true;
}

// What a function runs against: the services, the activation, and the document
// generation of the caller (already checked to be the current one).
interface Handlers {
  readonly service: Service;
  readonly feeds: IpcDeps['feeds'];
  readonly files: IpcDeps['files'];
  readonly profiles: ProfilesApi;
  readonly keyringQuit: IpcDeps['keyringQuit'];
  readonly voice: VoiceApi;
  readonly privateCalls?: Pick<PrivateCalls, 'act' | 'leaveVoice'> & Partial<Pick<PrivateCalls, 'trackInvite'>>;
  readonly installed: InstalledApi;
  readonly upgrade: UpgradeApi;
  readonly invites: InvitesApi;
  readonly notifications: NotificationsApi;
  readonly settings: SettingsApi;
  readonly integrations: IntegrationsApi;
  readonly diagnostics: DiagnosticsApi;
  readonly refusals: number;
  readonly refusalSamples: GeometricSampler<Refusal>;
  readonly rendererSamples: GeometricSampler<VoiceDiagnostic>;
  readonly companion: CompanionApi;
  readonly reportVoiceDiagnostic: (diagnostic: VoiceDiagnostic) => void;
  // Absent (the switch off): a share-sound function never reaches its run.
  readonly shareSound: ShareSoundApi | null;
  readonly document: number;
  readonly currentDocument: () => boolean;
  readonly arm: () => boolean;
}

// A feed's number, which the preload chose: a positive whole number.
const isFeedId = (value: unknown): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value > 0 && value <= 2 ** 31;

const feedId = (args: readonly unknown[]): readonly unknown[] | null => (args.length === 1 && isFeedId(args[0]) ? args : null);

const none = (args: readonly unknown[]): readonly unknown[] | null => (args.length === 0 ? args : null);

const fileTarget = (args: readonly unknown[]): readonly unknown[] | null => {
  const parsed = args.length === 1 ? parseFileTarget(args[0]) : null;
  return parsed === null ? null : [parsed];
};

// signIn is the spec of a function that takes one request of the operation's
// request type and sends that operation.
function signIn(step: SignInStep): Spec {
  return {
    limit: 30,
    maxBytes: 16 * 1024,
    parse: (args) => {
      const [body] = args;
      return args.length === 1 && isRecord(body) && operations[step].request?.(body).length === 0 ? [body] : null;
    },
    run: async ({ service, profiles, currentDocument }, [body]) => {
      if (!profiles.signInPermitted()) return INCOMPATIBLE;
      // The window this sign-in is made in: its account is bound to it alone.
      const signingIn = profiles.active;
      if (step === 'login') {
        const { name, password } = body as LoginRequestV1;
        return bound(profiles, signingIn, await service.signIn(step, { name, password }), 'password', true);
      }
      if (step === 'loginTotp') {
        const { challenge, code } = body as TOTPLoginRequestV1;
        // Where the server said operators sign in as members (issue #3128),
        // there is no operator keep choice: the code is sent alone, and the
        // sign-in is kept as a member's is, by the form's own choice.
        const keep = profiles.operatorsAsMembers() ? undefined : (body as TOTPLoginRequestV1).keep;
        const available = keep === true && await profiles.operatorKeepAvailable();
        if (!currentDocument()) return INCOMPATIBLE;
        // Main supplies the desktop declaration and device label only after
        // checking protection. Use the host name with the server's label bound.
        const request: TOTPLoginRequestV1 = available
          ? { challenge, code, keep: true, client: 'desktop', device_name: hostname().replace(/[^a-zA-Z0-9.-]/g, '-').slice(0, 100) || 'Desktop' }
          : { challenge, code };
        return bound(profiles, signingIn, await service.signIn(step, { ...request }), keep === true ? (available ? 'requested' : 'unavailable') : undefined, true);
      }
      return bound(profiles, signingIn, await service.signIn(step, body as Record<string, unknown>));
    },
  };
}

// display is the spec of a function that makes one of the operations whose
// answer holds a secret for someone else (issue #1768) and hands the page the
// server's reply once. The body is checked against the operation's own request
// validator; the operation is fixed by the function, never named by the page.
// Rated as the sign-in steps are, since each makes something that grants
// access, and the person's act alone (gesture: true): three of them mint a
// bearer-equivalent for the signed-in account (a sign-in link for another
// device, a script credential, a sign-in link for any person, one's own
// included), so a script in the page cannot call them without a click or key in
// the window just before. Every UI caller follows a click. On a server the app may not sign in to, nothing is sent.
function display(step: DisplayStep): Spec {
  return {
    limit: 30,
    maxBytes: 16 * 1024,
    parse: (args) => {
      const [body] = args;
      return args.length === 1 && isRecord(body) && operations[step].request?.(body).length === 0 ? [body] : null;
    },
    run: ({ service, profiles }, [body]) => (profiles.signInPermitted() ? service.display(step, undefined, body) : INCOMPATIBLE_REPLY),
    gesture: true,
  };
}

// displayFor is display for the two admin operations on another person: the
// request is exactly { id, body }, the id a principal's number.
function displayFor(step: DisplayStep): Spec {
  return {
    limit: 30,
    maxBytes: 16 * 1024,
    parse: (args) => {
      const [request] = args;
      if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['id', 'body'])) return null;
      const { id, body } = request;
      if (typeof id !== 'number' || !paramOk(id) || !isRecord(body) || operations[step].request?.(body).length !== 0) return null;
      return [{ id, body }];
    },
    run: ({ service, profiles }, [request]) => {
      if (!profiles.signInPermitted()) return INCOMPATIBLE_REPLY;
      const { id, body } = request as { id: number; body: unknown };
      return service.display(step, { id }, body);
    },
    gesture: true,
  };
}

// The account a sign-in gave is bound to the active profile and its credential
// kept (or held in memory only); one that belongs to another account is
// refused, and its credential has been forgotten. A failed operator seal
// also ends the local sign-in and says whether revocation was confirmed.
// signingIn is the activation in force when the page asked: an account that
// arrives once another is in force changes nothing there (issue #3109).
//
// own: the operator's own password sign-in (its password step, or the code
// step that completes it), the one kind an operator's credential may be kept
// as a member's (issue #3128, the web's asMemberSession, issue #3161). Every
// other step's account loses its member shape here, and an own one keeps it
// only when /healthz, asked again now, says operators_as_members: no answer,
// or one without the field, is no, and the sign-in follows today's operator
// rules (window-only, never the keyring).
async function bound(profiles: ProfilesApi, signingIn: ProfilesApi['active'], outcome: SignInOutcome, operatorKeep?: OperatorKeep, own = false): Promise<SignInOutcome> {
  if (!outcome.ok || outcome.who === null) return outcome;
  const { who } = outcome;
  const signedInAs = accountFromWhoami(who);
  // The credential this sign-in put in force, read before the /healthz
  // question: what the answer decides is for it alone, and nothing if
  // another (a pasted one, say) is in force by the time it comes.
  const minted = signingIn?.token() ?? null;
  const asMember = own && signedInAs.memberShaped === true && profiles.operatorsAsMembers() && await profiles.operatorsAsMembersNow();
  const kept = await profiles.signedIn(asMember ? signedInAs : notOwn(signedInAs), undefined, operatorKeep, signingIn, minted);
  if (typeof kept === 'object') {
    return { ok: false, kind: 'invalid', status: 409,
      code: kept.keepFailure === 'ended' ? 'operator_keep_save_failed' : 'operator_keep_save_unconfirmed',
    };
  }
  return kept
    ? outcome
    : {
        ok: false,
        kind: 'invalid',
        status: 409,
        code: MISMATCH,
        message: 'This saved server belongs to a different account. Add the server again as a new entry to sign in as someone else.',
      };
}

// request parses a BridgeRequest: its keys, the operation, whether the
// renderer may invoke it, its path values and query (as a target), and its
// body against the operation's request validator.
export function parseRequest(value: unknown): BridgeRequest | null {
  if (!isRecord(value)) return null;
  const allowed = new Set(['operation', 'params', 'query', 'body', 'keepalive', 'previewAs', 'ifMatch']);
  if (!Object.keys(value).every((key) => allowed.has(key))) return null;
  const { operation, params, query, body, keepalive, previewAs, ifMatch } = value;
  if (typeof operation !== 'string' || !isOperationId(operation) || !invocable(operation)) return null;
  if (params !== undefined && (!isRecord(params) || Object.keys(params).length > 8)) return null;
  if (query !== undefined && typeof query !== 'string') return null;
  if (keepalive !== undefined && typeof keepalive !== 'boolean') return null;
  // The preview header rides on the five previewable reads and nowhere else.
  // Whether an operation is one is main's own table, never the renderer's word.
  if (previewAs !== undefined && (!previewable(operation) || typeof previewAs !== 'number' || !Number.isSafeInteger(previewAs) || previewAs < 1)) return null;
  // So does If-Match, on a write whose document has a tag, and only as a tag.
  if (ifMatch !== undefined && (!conditional(operation) || typeof ifMatch !== 'string' || documentTag(ifMatch) === undefined)) return null;
  if (targetOf(operation, params, query) === null) return null;
  const check = operations[operation].request;
  if (check === undefined ? body !== undefined : check(body).length > 0) return null;
  return {
    operation,
    ...(params === undefined ? {} : { params: params as Record<string, string | number> }),
    ...(query === undefined ? {} : { query }),
    ...(body === undefined ? {} : { body }),
    ...(keepalive === undefined ? {} : { keepalive }),
    ...(previewAs === undefined ? {} : { previewAs }),
    ...(ifMatch === undefined ? {} : { ifMatch }),
  };
}

// The voice family's argument shapes. A channel and a device name are
// checked by the protocol's own validators (validChannel, validDeviceName),
// so the IPC layer and the encoder agree and a request the encoder would
// refuse never enters the service's state. The extra pattern refuses the
// line and paragraph separators as well.
const NO_SEPARATOR = /[\u2028\u2029]/u;
const isChannel = (value: unknown): value is string => typeof value === 'string' && validChannel(value) && !NO_SEPARATOR.test(value);
const isDeviceName = (value: unknown): value is string => typeof value === 'string' && validDeviceName(value) && !NO_SEPARATOR.test(value);

const hasExactKeys = (value: Record<string, unknown>, keys: readonly string[]): boolean => {
  const own = Object.keys(value);
  return own.length === keys.length && keys.every((key) => own.includes(key));
};

// A settings change is a non-empty object of known keys with boolean values.
function parseSettingsChange(args: readonly unknown[]): readonly unknown[] | null {
  const [change] = args;
  if (args.length !== 1 || !isRecord(change)) return null;
  const keys = Object.keys(change);
  if (keys.length === 0 || !keys.every((key) => key === 'closeToTray' || key === 'launchAtLogin' || key === 'trayConfirmed' || key === 'serverRailExpanded' || key === 'checkForUpdates' || key === 'checkOtherServers' || key === 'notifyOtherServers')) return null;
  const { closeToTray, launchAtLogin, trayConfirmed, serverRailExpanded, checkForUpdates, checkOtherServers, notifyOtherServers } = change;
  if ([closeToTray, launchAtLogin, trayConfirmed, serverRailExpanded, checkForUpdates, checkOtherServers, notifyOtherServers].some((value) => value !== undefined && typeof value !== 'boolean')) return null;
  return [{
    ...(closeToTray === undefined ? {} : { closeToTray }),
    ...(launchAtLogin === undefined ? {} : { launchAtLogin }),
    ...(trayConfirmed === undefined ? {} : { trayConfirmed }),
    ...(serverRailExpanded === undefined ? {} : { serverRailExpanded }),
    ...(checkForUpdates === undefined ? {} : { checkForUpdates }),
    ...(checkOtherServers === undefined ? {} : { checkOtherServers }),
    ...(notifyOtherServers === undefined ? {} : { notifyOtherServers }),
  }];
}

const REPLACE_STEPS: readonly ReplaceStep[] = ['changePassword', 'setPassword', 'convertGuest', 'reauth'];

// parseReplace is exactly { operation, body }: an operation of the replacing
// family and a body that passes that operation's request validator. A password
// is data here, never echoed: a refusal names the reason, not the value.
function parseReplace(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['operation', 'body'])) return null;
  const { operation, body } = request;
  if (typeof operation !== 'string' || !(REPLACE_STEPS as readonly string[]).includes(operation)) return null;
  if (!isRecord(body) || operations[operation as ReplaceStep].request?.(body).length !== 0) return null;
  return [{ operation, body }];
}

const oneBoolean = (args: readonly unknown[]): readonly unknown[] | null => (args.length === 1 && typeof args[0] === 'boolean' ? args : null);

function parsePrivateCall(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || typeof request.permit !== 'string' || !/^[a-f0-9]{32}$/u.test(request.permit)) return null;
  const { action, call, conversation, leaveChannel } = request;
  if (action === 'arm-invite') {
    return hasExactKeys(request, ['action', 'permit', 'conversation']) &&
      typeof conversation === 'number' && Number.isSafeInteger(conversation) && conversation > 0 ? args : null;
  }
  if (action === 'stop') return hasExactKeys(request, ['action', 'permit']) ? args : null;
  if (typeof call !== 'string' || !validCallId(call)) return null;
  if (action === 'start') return hasExactKeys(request, ['action', 'permit', 'call']) ? args : null;
  return (action === 'arm-answer' || action === 'arm-join') && typeof leaveChannel === 'boolean' &&
    hasExactKeys(request, ['action', 'permit', 'call', 'leaveChannel']) ? args : null;
}

function parseJoin(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['channel', 'muted', 'deafened'])) return null;
  const { channel, muted, deafened } = request;
  if (!isChannel(channel) || typeof muted !== 'boolean' || typeof deafened !== 'boolean') return null;
  return [{ channel, muted, deafened }];
}

// The most people one voiceSetVolumes names: more than the volumes an account
// keeps, the people it blocks and those changed on the page together.
const VOLUMES_MAX = 2048;

// parseVolumes is every volume of the page as main holds them: each person
// once, under the protocol's own rule (validVolume).
function parseVolumes(args: readonly unknown[]): readonly unknown[] | null {
  const [volumes] = args;
  if (args.length !== 1 || !Array.isArray(volumes) || volumes.length > VOLUMES_MAX) return null;
  const held = new Map<number, number>();
  for (const entry of volumes as readonly unknown[]) {
    if (!isRecord(entry) || !hasExactKeys(entry, ['principal', 'percent']) || !validVolume(entry.principal, entry.percent)) return null;
    const { principal, percent } = entry as unknown as VoicePersonVolume;
    if (held.has(principal)) return null;
    held.set(principal, percent);
  }
  return [held];
}

// Notifications carry exactly four bounded fields, or exactly a tag to close.
function parseNotify(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['tag', 'title', 'body', 'channel'])) return null;
  const { tag, title, body, channel } = request;
  if (typeof tag !== 'string' || tag.length === 0 || tag.length > TAG_MAX) return null;
  if (typeof title !== 'string' || title.length > 128 || typeof body !== 'string' || body.length > 200 || !isChannel(channel)) return null;
  return [{ tag, title, body, channel }];
}

function parseNotifyClose(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['tag'])) return null;
  return typeof request['tag'] === 'string' && request['tag'].length > 0 && request['tag'].length <= TAG_MAX ? [request] : null;
}

// A save is exactly a key `config set` takes from the page and a value that
// fits it (a device name or `default`, a talk mode): checked again, in the
// same way, by the one-shot run before anything is passed.
function parseSaveDevice(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['key', 'value'])) return null;
  const { key, value } = request;
  // Key bindings and their device are set by the binding request: see parseTalkBinding.
  if (!isPageSaveKey(key) || !saveValueFits(key, value)) return null;
  return [{ key, value }];
}

// A voice key binding carries an id from the last listing (an opaque string, no
// longer than a UUID plus a margin; the service looks it up) and a key code.
// Windows accepts only an allowlisted physical code and a voice generation.
function parseTalkBinding(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request)) return null;
  const mute = request['binding'] === 'mute';
  const fields = mute ? ['binding'] : [];
  const binding = mute ? { binding: 'mute' } : {};
  if (hasExactKeys(request, ['windowsCode', 'generation', ...fields])) {
    const { windowsCode, generation } = request;
    return typeof windowsCode === 'string' && windowsKey(windowsCode) !== null && typeof generation === 'number' && Number.isSafeInteger(generation) && generation >= 0 ? [{ windowsCode, generation, ...binding }] : null;
  }
  if (!hasExactKeys(request, ['deviceId', 'code', ...fields])) return null;
  const { deviceId, code } = request;
  if (typeof deviceId !== 'string' || !/^[A-Za-z0-9-]{1,64}$/u.test(deviceId) || keyCodeText(code) === null) return null;
  return [{ deviceId, code, ...binding }];
}

// A companion grant is asked for exactly one channel, checked as a voice
// destination is; the service then compares it to the destination itself.
function parseCompanionGrant(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['channel'])) return null;
  const { channel } = request;
  return isChannel(channel) ? [{ channel }] : null;
}

// The page's reason for ending its companion (issue #1992) is logged.
const PAGE_END_KINDS: readonly CompanionPageEndKind[] = ['left', 'connect-failed', 'disconnected', 'dropped', 'insecure-address', 'cannot-share'];
const isPageEndKind = (value: unknown): value is CompanionPageEndKind => typeof value === 'string' && (PAGE_END_KINDS as readonly string[]).includes(value);

// connection.ts supplies these causes, CSP schemes and SDK error names.
// A short word can still contain private text, so only recognized details
// reach the log. Unknown details still let the companion end.
const CONNECTION_ERRORS = ['LiveKitError', 'ConnectionError'];
const CONNECTION_REASONS = ['NotAllowed', 'ServerUnreachable', 'InternalError', 'Cancelled', 'LeaveRequest', 'Timeout', 'WebSocket', 'ServiceNotFound'];
const PAGE_END_DETAILS: Record<CompanionPageEndKind, readonly string[]> = {
  left: [],
  'connect-failed': [
    'Error', 'TypeError', 'AbortError',
    ...CONNECTION_ERRORS,
    ...CONNECTION_ERRORS.flatMap((name) => CONNECTION_REASONS.map((reason) => `${name}:${reason}`)),
  ],
  disconnected: ['room_deleted', 'participant_removed', 'duplicate_identity', 'server_shutdown', 'lost'],
  dropped: ['reconnect-timeout'],
  'insecure-address': ['csp:connect-src:ws', 'csp:connect-src:http'],
  'cannot-share': ['no-portal', 'not-wayland', 'capture-unsupported'],
};

export function parseCompanionEnd(args: readonly unknown[]): readonly unknown[] | null {
  if (args.length === 0) return args;
  const [why] = args;
  if (args.length !== 1 || !isRecord(why)) return null;
  const { kind, detail } = why;
  if (!isPageEndKind(kind)) return null;
  if (hasExactKeys(why, ['kind'])) return [{ kind } satisfies CompanionPageEnd];
  if (!hasExactKeys(why, ['kind', 'detail']) || typeof detail !== 'string' || !/^[A-Za-z][A-Za-z0-9_:-]{0,63}$/u.test(detail)) return null;
  return [{ kind, detail: PAGE_END_DETAILS[kind].includes(detail) ? detail : 'other' } satisfies CompanionPageEnd];
}

// The share sound's choice is exactly one of the two words of its vocabulary:
// no scope, application or name rides with it (main builds those).
function parseShareSoundChoose(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['choice'])) return null;
  const { choice } = request;
  return choice === 'system_excluding_call' || choice === 'none' ? [{ choice }] : null;
}

// The share sound's source (issue #2557, #3184) is all apps but the call (the
// default, which forgets a remembered app), or an application by a name of
// the v5 rule, which narrows the share to it; main checks the name against the
// helper's own list. No scope, title, process or identifier rides with it.
function parseShareSoundSource(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['source'])) return null;
  const { source } = request;
  if (!isRecord(source)) return null;
  if (hasExactKeys(source, ['kind']) && source['kind'] === 'system') return [{ source: { kind: 'system' } satisfies ShareSoundSource }];
  if (hasExactKeys(source, ['kind', 'name']) && source['kind'] === 'app' && validShareAudioApp(source['name'])) {
    return [{ source: { kind: 'app', name: source['name'] } satisfies ShareSoundSource }];
  }
  return null;
}

// An end names a share by the number main gave the page for it.
function parseShareSoundEnd(args: readonly unknown[]): readonly unknown[] | null {
  const [request] = args;
  if (args.length !== 1 || !isRecord(request) || !hasExactKeys(request, ['share'])) return null;
  const { share } = request;
  return typeof share === 'number' && Number.isSafeInteger(share) && share > 0 ? [{ share }] : null;
}

// At least one of input and output; each a printable device name.
function parseDevices(args: readonly unknown[]): readonly unknown[] | null {
  const [devices] = args;
  if (args.length !== 1 || !isRecord(devices)) return null;
  const keys = Object.keys(devices);
  if (keys.length === 0 || !keys.every((key) => key === 'input' || key === 'output')) return null;
  const { input, output } = devices;
  if ((input !== undefined && !isDeviceName(input)) || (output !== undefined && !isDeviceName(output))) return null;
  return [{ ...(input === undefined ? {} : { input }), ...(output === undefined ? {} : { output }) }];
}

const isInviteHandle = (value: unknown): value is string => typeof value === 'string' && /^invite-[0-9a-f]{32}$/u.test(value);

// The person's confirmation that a switch may end an operator's window-only
// sign-in (issue #2724) and/or leave the live call (issue #2726): one or both
// of endOperatorSignIn and leaveCall, each exactly true, a fresh copy.
function parseSwitchOptions(options: unknown): ProfileSwitchOptions | null {
  if (!isRecord(options)) return null;
  const keys = Object.keys(options);
  if (keys.length === 0 || !keys.every((key) => key === 'endOperatorSignIn' || key === 'leaveCall')) return null;
  if (keys.some((key) => options[key] !== true)) return null;
  return { ...(options['endOperatorSignIn'] === true ? { endOperatorSignIn: true as const } : {}), ...(options['leaveCall'] === true ? { leaveCall: true as const } : {}) };
}

// A handle and exactly one target: { profile: <profile id> } or { add: true },
// and, only after the person confirmed it, the switch options.
function parseInviteAccept(args: readonly unknown[]): readonly unknown[] | null {
  const [handle, target, options] = args;
  if ((args.length !== 2 && args.length !== 3) || !isInviteHandle(handle) || !isRecord(target)) return null;
  const confirmed = args.length === 3 ? parseSwitchOptions(options) : null;
  if (args.length === 3 && confirmed === null) return null;
  const tail = confirmed === null ? [] : [confirmed];
  if (hasExactKeys(target, ['profile']) && isProfileId(target['profile'])) return [handle, { profile: target['profile'] }, ...tail];
  if (hasExactKeys(target, ['add']) && target['add'] === true) return [handle, { add: true }, ...tail];
  return null;
}

function parseProfileSwitch(args: readonly unknown[]): readonly unknown[] | null {
  const [id, options] = args;
  if (args.length < 1 || args.length > 2 || (id !== null && !isProfileId(id))) return null;
  if (args.length === 1) return [id];
  const confirmed = parseSwitchOptions(options);
  return confirmed === null ? null : [id, confirmed];
}

export const SPECS: Readonly<Record<InvokedFunction, Spec>> = {
  serverAddress: { limit: 120, maxBytes: 0, parse: none, run: ({ service }) => service.serverAddress() },
  request: {
    limit: 1200,
    maxBytes: 1024 * 1024,
    parse: (args) => {
      const parsed = args.length === 1 ? parseRequest(args[0]) : null;
      return parsed === null ? null : [parsed];
    },
    // On a server the app may not sign in to (issue #946), nothing but the
    // health check goes out: a preview of an invite or a sign-in link carries
    // a secret code, and the page has no use for anything else there.
    // An invite's reply is also handed to the private-call coordinator, which
    // keeps it for a reset that outruns the page (issue #2254).
    run: ({ service, profiles, privateCalls }, [request]) => {
      if (!profiles.signInPermitted() && (request as BridgeRequest).operation !== 'health') return Promise.resolve(INCOMPATIBLE_REPLY);
      const reply = service.request(request as BridgeRequest);
      return (request as BridgeRequest).operation === 'invitePrivateCall' && privateCalls?.trackInvite !== undefined
        ? privateCalls.trackInvite(reply) : reply;
    },
  },
  restore: { limit: 120, maxBytes: 0, parse: none, run: ({ service }) => service.restore() },
  signInWithCredential: {
    limit: 30,
    maxBytes: 8 * 1024,
    parse: (args) => (args.length === 1 && typeof args[0] === 'string' && /^\S{1,4096}$/u.test(args[0]) ? args : null),
    run: ({ service, profiles }, [credential]) => (profiles.signInPermitted() ? service.signInWithCredential(credential as string) : INCOMPATIBLE),
  },
  keepCredential: {
    limit: 30,
    maxBytes: 8 * 1024,
    parse: (args) => (args.length === 1 && typeof args[0] === 'string' && /^paste-[0-9a-f]{32}$/u.test(args[0]) ? args : null),
    run: async ({ service, profiles }, [handle]) => {
      if (!profiles.signInPermitted()) return false;
      if (!service.keepCredential(handle as string)) return false;
      // The credential is in force: bind it to the profile and keep it.
      return profiles.keptCredential();
    },
  },
  signInWithPassword: signIn('login'),
  signInWithCode: signIn('loginTotp'),
  redeemInvite: signIn('redeemInvite'),
  redeemInviteAsGuest: signIn('redeemInviteGuest'),
  redeemSignInLink: signIn('redeemSignInLink'),
  redeemSetupToken: signIn('setupRedeem'),
  resetPassword: signIn('resetPassword'),
  redeemRecoveryCode: signIn('redeemRecoveryCode'),
  joinAsGuest: signIn('joinGuest'),
  createAccount: signIn('joinAccount'),
  signOut: { limit: 120, maxBytes: 0, parse: none, run: ({ profiles }) => profiles.signOut() },
  // The writes that replace the credential they are sent with (issue #1422):
  // main sends the write, takes the new token from the answer and keeps it;
  // the renderer is answered the account, never the token. Rated as the
  // sign-in steps are, since each carries a password.
  replaceCredential: {
    limit: 30,
    maxBytes: 16 * 1024,
    parse: parseReplace,
    run: async ({ service, profiles }, [request]) => {
      if (!profiles.signInPermitted()) return INCOMPATIBLE;
      const { operation, body } = request as { operation: ReplaceStep; body: Record<string, unknown> };
      const signingIn = profiles.active;
      // Read before the write: the server keeps the replaced credential's
      // class when it rotates it, so a window-only one (a pasted script
      // credential with an expiry, say) stays window-only, whatever its
      // shape (security review of #3128).
      const wasWindowOnly = profiles.windowOnlyOperator();
      // bound keeps the rotated credential where the old one was kept (the
      // vault, for a member's), or binds the member a guest has become. A
      // write that carries the person's own password, over a credential
      // that was not window-only, is their own password sign-in again
      // (issue #3128); a guest's conversion is not an operator's.
      return bound(profiles, signingIn, await service.replaceCredential(operation, body), undefined, operation !== 'convertGuest' && !wasWindowOnly);
    },
  },
  // The secrets made for someone else (issue #1768): one function each, the
  // server's reply back once for display and copy, nothing kept in main.
  createMemberLink: display('createMemberLink'),
  createSignInLink: display('createSignInLink'),
  generateRecoveryCodes: {
    limit: 30,
    maxBytes: 0,
    parse: none,
    run: ({ service, profiles }) => profiles.signInPermitted()
      ? service.display('generateRecoveryCodes', undefined, undefined)
      : INCOMPATIBLE_REPLY,
    gesture: true,
  },
  totpEnroll: {
    limit: 30,
    maxBytes: 0,
    parse: none,
    run: ({ service, profiles }) => (profiles.signInPermitted() ? service.display('totpEnroll', undefined, undefined) : INCOMPATIBLE_REPLY),
    gesture: true,
  },
  createPrincipalSignInLink: displayFor('createPrincipalSignInLink'),
  issueRecoveryResetLink: {
    limit: 30,
    maxBytes: 32,
    parse: (args) => {
      const [id] = args;
      return args.length === 1 && typeof id === 'number' && id > 0 && paramOk(id) ? [id] : null;
    },
    run: ({ service, profiles }, [id]) =>
      profiles.signInPermitted() ? service.display('issueRecoveryResetLink', { id: id as number }, undefined) : INCOMPATIBLE_REPLY,
    gesture: true,
  },
  createPrincipalCredential: displayFor('createPrincipalCredential'),
  createHook: display('createHook'),
  // The saved server profiles (issue #945). Ids are 32 hex characters; a
  // label is plain text of at most 64 characters (main trims and checks it).
  // The view says each profile's sign-in state (issue #2725), found without
  // decrypting anything (vault.has).
  profiles: { limit: 120, maxBytes: 0, parse: none, run: ({ profiles }) => profiles.checkedView() },
  profileAdd: {
    limit: 30,
    maxBytes: 4 * 1024,
    parse: (args) => (args.length === 1 && typeof args[0] === 'string' ? args : null),
    run: ({ profiles }, [address]) => profiles.add(address as string),
  },
  profileRename: {
    limit: 30,
    maxBytes: 1024,
    parse: (args) => (args.length === 2 && isProfileId(args[0]) && typeof args[1] === 'string' && args[1].length <= 256 ? args : null),
    run: ({ profiles }, [id, label]) => profiles.rename(id as string, label as string),
  },
  profileRemove: {
    limit: 30,
    maxBytes: 128,
    parse: (args) => (args.length === 1 && isProfileId(args[0]) ? args : null),
    run: ({ profiles }, [id]) => profiles.remove(id as string),
  },
  // A switch that ends an operator's window-only sign-in (issue #2724) is
  // refused unless confirmed, and the confirmation needs the person's own
  // act: a script in the page cannot end that sign-in by itself.
  profileSwitch: {
    limit: 30,
    maxBytes: 128,
    parse: parseProfileSwitch,
    run: ({ profiles }, [id, options]) => (options === undefined ? profiles.switchTo(id as string | null) : profiles.switchTo(id as string | null, options as ProfileSwitchOptions)),
    gesture: (args) => args.length === 2,
  },
  storageRetry: { limit: 30, maxBytes: 0, parse: none, run: ({ profiles }) => profiles.retry() },
  keyringQuit: {
    limit: 6,
    maxBytes: 0,
    parse: none,
    gesture: true,
    run: ({ keyringQuit }) => keyringQuit?.(),
  },
  // The "Keep me signed in on this computer" choice (issue #2077): one
  // boolean, for the window in force. Off keeps less, so it needs no act of
  // the person; on asks for one (the click on the box), so that a script in the
  // page cannot turn keeping back on by itself. An operator's sign-in is never
  // kept either way.
  profileKeep: {
    limit: 30,
    maxBytes: 16,
    parse: oneBoolean,
    run: ({ profiles }, [keep]) => profiles.setKeep(keep as boolean),
    gesture: ([keep]) => keep === true,
  },
  profilesRecover: { limit: 10, maxBytes: 0, parse: none, run: ({ profiles }) => profiles.recover() },
  // The feeds (issue #943). A reconnecting feed subscribes at most once a
  // second, and an acknowledgement follows each batch of frames; past these
  // a batch waits, and a feed that waits too long is closed and resubscribes.
  feedSubscribe: {
    limit: 600,
    maxBytes: 1024,
    parse: (args) => {
      const [id, request] = args;
      const feed = args.length === 2 && isFeedId(id) ? parseFeedRequest(request) : null;
      return feed === null ? null : [id, feed];
    },
    run: ({ feeds, document }, [id, request]) => feeds.subscribe(document, id as number, request as FeedRequest),
  },
  feedAck: { limit: 60_000, maxBytes: 32, parse: feedId, run: ({ feeds, document }, [id]) => feeds.ack(document, id as number) },
  // Attachments (issue #947). The bytes cross as base64 text, capped; a
  // download is bytes for a preview, a save is the person's act alone.
  uploadFile: {
    limit: 30,
    maxBytes: Math.ceil((MAX_UPLOAD_BYTES * 4) / 3) + 8 * 1024,
    parse: (args) => {
      const parsed = args.length === 1 ? parseUpload(args[0]) : null;
      return parsed === null ? null : [parsed];
    },
    run: ({ files }, [upload]) => files.upload(upload as Parameters<IpcDeps['files']['upload']>[0]),
  },
  downloadFile: {
    limit: 300,
    maxBytes: 80,
    parse: fileTarget,
    run: ({ files }, [download]) => files.download(download as Parameters<IpcDeps['files']['download']>[0]),
  },
  saveFile: {
    limit: 30,
    maxBytes: 80,
    parse: fileTarget,
    run: ({ files }, [file]) => files.save(file as Parameters<IpcDeps['files']['save']>[0]),
    gesture: true,
  },
  // Avatar bytes and writes have dedicated calls with a fixed target and type.
  avatarBytes: {
    limit: 300,
    maxBytes: 96,
    parse: (args) => {
      const [id, v] = args;
      return args.length === 2 && isFileId(id) && typeof v === 'string' && /^[0-9a-f]{64}$/u.test(v) ? args : null;
    },
    run: ({ files }, [id, v]) => files.avatarBytes(id as number, v as string),
  },
  putAvatar: {
    limit: 30,
    maxBytes: Math.ceil(MAX_AVATAR_UPLOAD_BYTES / 3) * 4 + 32,
    parse: (args) => {
      const [id, data] = args;
      if (args.length !== 2 || !isFileId(id)) return null;
      const bytes = decodeBase64(data, MAX_AVATAR_UPLOAD_BYTES);
      return bytes === null || bytes.byteLength === 0 ? null : [id, bytes];
    },
    run: ({ files }, [id, bytes]) => files.putAvatar(id as number, bytes as Uint8Array),
  },
  deleteAvatar: {
    limit: 30,
    maxBytes: 32,
    parse: (args) => args.length === 1 && isFileId(args[0]) ? args : null,
    run: ({ files }, [id]) => files.deleteAvatar(id as number),
  },
  // Notifications are activation-owned and carry no action or activation data.
  // The byte bounds fit the largest request parseNotify accepts, every
  // character quoted as JSON escapes it (a tag of TAG_MAX, title 128, body 200,
  // a channel at its byte bound), so a size check never refuses a valid one.
  notify: {
    limit: 30,
    maxBytes: 4096,
    parse: parseNotify,
    run: ({ notifications, profiles, document }, [request]) => notifications.show(profiles.active, document, request as NotifyRequest),
  },
  notifyClose: {
    limit: 600,
    maxBytes: 2048,
    parse: parseNotifyClose,
    run: ({ notifications, profiles, document }, [request]) => notifications.close(profiles.active, document, (request as { tag: string }).tag),
  },
  // Native voice (issue #1374). Every argument is main's to check; none is a
  // token, a path or a press: the talk key is read by the helper itself, and
  // nothing here starts a transmission. Join, retry and open-mic mode (which
  // transmits without a press) are the person's act alone.
  privateCall: {
    limit: 30,
    maxBytes: 256,
    parse: parsePrivateCall,
    run: ({ privateCalls, currentDocument }, [request]) =>
      privateCalls?.act(request as PrivateCallIntent, currentDocument) ?? { ok: false },
    // Only arming spends a fresh gesture. Start and stop must carry that
    // document's permit and can run when the server state arrives later.
    // The rate limit covers arm and start. Stop only takes away access.
    gesture: ([request]) => (request as PrivateCallIntent).action.startsWith('arm-'),
  },
  voiceState: { limit: 600, maxBytes: 0, parse: none, run: ({ voice }) => voice.state() },
  voiceJoin: {
    limit: 20,
    maxBytes: 1024,
    parse: parseJoin,
    run: ({ voice }, [request]) => voice.join(request as { channel: string; muted: boolean; deafened: boolean }),
    gesture: true,
  },
  // The person's Leave ends the screen companion too (issue #1579): the page
  // is told and the DELETE sent before the helper is asked to leave. A
  // private call ends on the server as its helper leaves.
  voiceLeave: {
    limit: 60,
    maxBytes: 0,
    parse: none,
    run: async ({ voice, companion, privateCalls }) => {
      const ended = companion.end('leave');
      const view = await (privateCalls?.leaveVoice() ?? voice.leave());
      await ended;
      return view;
    },
  },
  voiceRetry: { limit: 20, maxBytes: 0, parse: none, run: ({ voice }) => voice.retry(), gesture: true },
  voiceRejoin: {
    limit: 20,
    maxBytes: 32,
    parse: (args) => args.length === 1 && typeof args[0] === 'number' && Number.isSafeInteger(args[0]) && args[0] > 0 ? args : null,
    run: ({ voice, companion, currentDocument }, [generation]) =>
      voice.rejoin(generation as number, currentDocument, () => companion.end('leave')),
    gesture: true,
  },
  voiceSetMute: { limit: 120, maxBytes: 16, parse: oneBoolean, run: ({ voice }, [muted]) => voice.setMute(muted as boolean) },
  voiceSetDeafen: { limit: 120, maxBytes: 16, parse: oneBoolean, run: ({ voice }, [deafened]) => voice.setDeafen(deafened as boolean) },
  voiceSetDevices: {
    limit: 30,
    maxBytes: 2 * VOICE_DEVICES_MAX_NAME_BYTES + 128,
    parse: parseDevices,
    run: ({ voice }, [devices]) => voice.setDevices(devices as { input?: string; output?: string }),
  },
  // A confirmed open-mic choice can switch and save on the same gesture
  // (issue #1993). Push-to-talk reduces microphone exposure and can be chosen
  // with a radio arrow key, which arms no gesture. A save uses the validated mode.
  voiceSetTalkMode: {
    limit: 30,
    maxBytes: 32,
    parse: (args) => (
      (args.length === 1 || (args.length === 2 && args[1] === true))
      && typeof args[0] === 'string' && voiceControlTalkMode(args[0]).length === 0 ? args : null
    ),
    run: ({ voice }, [mode, save]) => save === true
      ? voice.setAndSaveTalkMode(mode as VoiceControlTalkMode)
      : voice.setTalkMode(mode as VoiceControlTalkMode),
    gesture: ([mode]) => mode === 'open',
  },
  // How loud the person hears each other person (issue #3576): what they set on
  // the page and what their account keeps. It changes only what this computer
  // plays, so it needs no act. The page sends at most ten a second.
  voiceSetVolumes: {
    limit: 1200,
    maxBytes: 64 * VOLUMES_MAX,
    parse: parseVolumes,
    run: ({ voice }, [volumes]) => { voice.setVolumes(volumes as ReadonlyMap<number, number>); },
  },
  // Each other person's call quality, for the open Voice diagnostics (issue
  // #2826): one question to the helper and its answer. The page asks every two
  // seconds while they are open; the rest is for opening them again.
  voiceCallQuality: { limit: 120, maxBytes: 0, parse: none, run: ({ voice }) => voice.callQuality() },
  // The helper's one-shot runs (issue #1378). The list is read-only; a save
  // writes the person's voice.toml and requires a gesture except for choosing
  // push-to-talk. Each is one process at a time, so the rates are low.
  voiceDevices: { limit: 30, maxBytes: 0, parse: none, run: ({ voice }) => voice.devices() },
  voiceSaveDevice: {
    limit: 30,
    maxBytes: 2 * VOICE_DEVICES_MAX_NAME_BYTES + 128,
    parse: parseSaveDevice,
    run: ({ voice }, [request]) => voice.saveDevice(request as { key: VoiceDeviceKey; value: string }),
    gesture: ([request]) => {
      const { key, value } = request as { key: VoiceDeviceKey; value: string };
      return key !== 'audio.talk_mode' || value !== 'push_to_talk';
    },
  },
  // Talk and mute key setup (#1381, #2056). The listing opens no device; a save writes
  // the person's voice.toml and is the person's act alone. Two processes in a
  // row, so the rate is low.
  voiceKeyDevices: { limit: 20, maxBytes: 0, parse: none, run: ({ voice }) => voice.keyDevices() },
  voiceSaveTalkBinding: {
    limit: 10,
    maxBytes: 256,
    parse: parseTalkBinding,
    run: ({ voice }, [request]) => voice.saveTalkBinding(request as import('../../web/src/platform/desktop/bridge.ts').VoiceTalkBindingRequest),
    gesture: true,
  },
  // The diagnostics bundle (issue #2084). The preview is read-only text main
  // built from its own redacted ring; the ID selects that text for the save.
  // The save writes it to the path the person chooses after their own input.
  // Also gesture-gated: the preview is main's log, so a page script can't
  // read it unasked; the click that opens it is the person's input.
  diagnosticsPreview: {
    limit: 30, maxBytes: 0, parse: none, gesture: true,
    run: ({ diagnostics, refusals, refusalSamples, rendererSamples }) => diagnostics.preview(refusals, refusalSamples.counts(), rendererSamples.counts()),
  },
  diagnosticsSave: {
    limit: 10,
    maxBytes: 64,
    parse: (args) => (args.length === 1 && typeof args[0] === 'string' && /^[0-9a-f]{32}$/u.test(args[0]) ? args : null),
    run: ({ diagnostics }, [id]) => diagnostics.save(id as string),
    gesture: true,
  },
  // The update family (issue #1600). Restart is the person's act alone: it
  // runs only right after a click or key in the window, and nothing else
  // restarts the app.
  updateState: { limit: 120, maxBytes: 0, parse: none, run: ({ installed }) => installed.view() },
  updateRestart: {
    limit: 6,
    maxBytes: 0,
    parse: none,
    run: ({ installed }) => {
      installed.restart();
    },
    gesture: true,
  },
  // The upgrade family (issue #2905): verbs only, no argument. Main builds
  // each address from its fixed prefix and a tag of its own list. Opening a
  // page and dismissing are the person's acts alone.
  upgradeState: { limit: 120, maxBytes: 0, parse: none, run: ({ upgrade }) => upgrade.view() },
  upgradeOpen: { limit: 10, maxBytes: 0, parse: none, run: ({ upgrade }) => upgrade.open(), gesture: true },
  upgradeOpenServer: { limit: 10, maxBytes: 0, parse: none, run: ({ upgrade }) => upgrade.openServer(), gesture: true },
  upgradeDismiss: {
    limit: 10,
    maxBytes: 0,
    parse: none,
    run: ({ upgrade }) => {
      upgrade.dismiss();
    },
    gesture: true,
  },
  // Opening an invite link (issue #1591). A link is untrusted text, capped;
  // main parses it. Checking contacts nothing. Accepting adds, switches or
  // stages, so it is the person's act alone. The handle is what main issued,
  // never the code, and the code leaves only through inviteTake, once.
  inviteCheck: {
    limit: 30,
    maxBytes: 4 * 1024,
    parse: (args) => (args.length === 1 && typeof args[0] === 'string' && args[0].length <= 4096 ? args : null),
    run: ({ invites }, [link]) => invites.check(link),
  },
  inviteAccept: {
    limit: 20,
    maxBytes: 256,
    parse: parseInviteAccept,
    run: ({ invites }, [handle, target, options]) =>
      options === undefined ? invites.accept(handle as string, target as InviteTarget) : invites.accept(handle as string, target as InviteTarget, options as ProfileSwitchOptions),
    gesture: true,
  },
  inviteCancel: {
    limit: 30,
    maxBytes: 128,
    parse: (args) => (args.length === 1 && isInviteHandle(args[0]) ? args : null),
    run: ({ invites }, [handle]) => invites.cancel(handle as string),
  },
  inviteTake: { limit: 60, maxBytes: 0, parse: none, run: ({ invites }) => invites.take() },
  // A conch:// link main was handed (issue #1592) is answered as a pasted one
  // is: a handle and the server, never the code. Taking it is not an act that
  // switches or contacts anything.
  inviteArrived: { limit: 60, maxBytes: 0, parse: none, run: ({ invites }) => invites.arrived() },
  // The app's own settings (issue #1587). A change is the person's act alone.
  settings: { limit: 120, maxBytes: 0, parse: none, run: ({ settings }) => settings.view() },
  settingsSet: {
    limit: 30,
    maxBytes: 128,
    parse: parseSettingsChange,
    run: ({ settings }, [change]) => settings.set(change as SettingsChange),
    gesture: true,
  },
  // What works on this desktop (issue #1593): a read of held state.
  integrations: { limit: 60, maxBytes: 0, parse: none, run: ({ integrations }) => integrations.view() },
  feedUnsubscribe: { limit: 600, maxBytes: 32, parse: feedId, run: ({ feeds, document }, [id]) => feeds.unsubscribe(document, id as number) },
  // The screen companion (issue #1579, D4-02 of #772). A grant is the
  // person's act alone, and only ever the companion's: never the bearer or
  // the person's own voice grant. Stopping needs no act.
  companionGrant: {
    limit: 20,
    maxBytes: 1024,
    parse: parseCompanionGrant,
    run: ({ companion }, [request]) => companion.grant(request as { channel: string }),
    gesture: true,
    shareGrant: true,
  },
  // Arms the share allowance (share-allowance.ts): the person's Share click,
  // taken here, stands for the grant and the capture that follow it. The page
  // calls it synchronously at the start of the click, before anything else.
  // It carries no argument: nothing the page says is trusted.
  shareArm: { limit: 20, maxBytes: 0, parse: none, run: ({ arm }) => arm(), gesture: true },
  // Its one optional argument is the page's reason, for main's log alone
  // (issue #1992); stopping needs no act either way.
  companionEnd: { limit: 60, maxBytes: 256, parse: parseCompanionEnd, run: ({ companion }, args) => (args.length === 0 ? companion.stop() : companion.stop(args[0] as CompanionPageEnd)) },
  reportVoiceDiagnostic: {
    limit: 60,
    maxBytes: 32,
    parse: (args) => (args.length === 1 && isVoiceDiagnostic(args[0]) ? args : null),
    run: ({ reportVoiceDiagnostic }, [diagnostic]) => {
      reportVoiceDiagnostic(diagnostic as VoiceDiagnostic);
    },
  },
  // The Linux screen share's sound (issue #1854). Each is refused outright
  // unless main's own switch is on. None carries a scope, an application, a
  // process, a device or a gesture flag: main builds the first four, and the
  // person's act is taken from main's own record of the window's input, never
  // from a word in a payload.
  //
  // Start follows the Share click: its one act is the click's arm (the sound
  // use of the allowance, available only once main granted the capture of
  // that click's pick). Choose is the person's click on the toggle: a fresh
  // act only. A mute and an end only reduce what is shared and need none (as
  // voiceSetMute and companionEnd need none); an unmute resumes what is
  // shared, so it is the person's act (as voiceSetTalkMode's open mic is).
  shareSoundStart: {
    limit: 20,
    maxBytes: 0,
    parse: none,
    run: ({ shareSound, document }) => requireSound(shareSound).start(document),
    shareSound: true,
    soundFamily: true,
  },
  shareSoundChoose: {
    limit: 30,
    maxBytes: 128,
    parse: parseShareSoundChoose,
    run: ({ shareSound, document }, [request]) => requireSound(shareSound).choose((request as { choice: 'system_excluding_call' | 'none' }).choice, document),
    gesture: true,
    soundFamily: true,
  },
  // The person's choice of what the share's sound is, from the strip.
  shareSoundSource: {
    limit: 30,
    maxBytes: 256,
    parse: parseShareSoundSource,
    run: ({ shareSound, document }, [request]) => requireSound(shareSound).source((request as { source: ShareSoundSource }).source, document),
    gesture: true,
    soundFamily: true,
  },
  shareSoundMute: {
    limit: 120,
    maxBytes: 16,
    parse: oneBoolean,
    run: ({ shareSound, document }, [muted]) => requireSound(shareSound).mute(muted as boolean, document),
    gesture: (args) => args[0] === false,
    soundFamily: true,
  },
  shareSoundEnd: {
    limit: 60,
    maxBytes: 64,
    parse: parseShareSoundEnd,
    run: ({ shareSound }, [request]) => requireSound(shareSound).end((request as { share: number }).share),
    soundFamily: true,
  },
  // The page's share ended, whether or not its sound was ever asked: no token,
  // no act, no argument. It only takes away (the capture's record of a share,
  // and any sound of a share in the caller's document), for the caller's own
  // document.
  shareSoundShareEnded: {
    limit: 60,
    maxBytes: 0,
    parse: none,
    run: ({ shareSound, document }) => requireSound(shareSound).shareEnded(document),
    soundFamily: true,
  },
};

function requireSound(sound: ShareSoundApi | null): ShareSoundApi {
  if (sound === null) throw new Error('no share sound');
  return sound;
}

export class Ipc {
  readonly #deps: IpcDeps;
  readonly #reportVoiceDiagnostic: (diagnostic: VoiceDiagnostic) => void;
  readonly #limits = new Map<InvokedFunction, RateLimit>(INVOKED_FUNCTIONS.map((name) => [name, new RateLimit(SPECS[name].limit)]));
  readonly #supportLimit = new RateLimit(120);
  readonly #refusalSamples = new GeometricSampler<Refusal>();
  readonly #rendererSamples = new GeometricSampler<VoiceDiagnostic>();
  #refusals = 0;

  constructor(deps: IpcDeps) {
    this.#deps = deps;
    this.#reportVoiceDiagnostic = voiceDiagnosticLog(deps.log, deps.now, this.#rendererSamples);
  }

  // How many invocations have been refused since start.
  get refusals(): number {
    return this.#refusals;
  }

  #refuse(reason: Refusal, log = true): Envelope {
    this.#refusals++;
    // Silent refusals count toward their reason in the preview without
    // advancing the sample sequence for refusals that can be logged.
    const sampled = this.#refusalSamples.sample(reason, log);
    if (log) {
      if (sampled) {
        this.#deps.log(`conch-desktop: refused an IPC call (${reason}); ${String(this.#refusals)} so far`, { ring: true });
      } else {
        this.#deps.log(`conch-desktop: refused an IPC call (${reason}); ${String(this.#refusals)} so far`);
      }
    }
    return { ok: false, kind: 'refused' };
  }

  async invoke(event: InvokeEvent, name: unknown, args: readonly unknown[]): Promise<Envelope> {
    const why = checkCaller(event, this.#deps.owned(), this.#deps.gate);
    if (why !== null) return this.#refuse(why);
    if (typeof name !== 'string' || !(INVOKED_FUNCTIONS as readonly string[]).includes(name)) return this.#refuse('name');
    const fn = name as InvokedFunction;
    const spec = SPECS[fn];
    // A valid stop must reach the permit check even when the bucket is full.
    const [request] = args;
    const unlimitedStop = fn === 'privateCall' && isRecord(request) && request.action === 'stop'
      ? spec.parse(args) : null;
    if (unlimitedStop === null && this.#limits.get(fn)?.allow(this.#deps.now()) !== true) {
      // A burst of diagnostics should not flood the log with rate refusals.
      return this.#refuse('rate', fn !== 'reportVoiceDiagnostic');
    }
    if (!plain(args)) return this.#refuse('shape');
    if (JSON.stringify(args).length > spec.maxBytes + 2) return this.#refuse('size');
    const owned = this.#deps.owned();
    const parsed = unlimitedStop ?? spec.parse(args);
    if (parsed === null) return this.#refuse('shape');
    // The share sound's family answers only where main's switch gave it a
    // handler; nothing is taken, and nothing runs, otherwise.
    if (spec.soundFamily === true && this.#deps.shareSound === undefined) return this.#refuse('disabled');
    const needsGesture = spec.gesture === true || (typeof spec.gesture === 'function' && spec.gesture(parsed));
    // A share sound's start takes the allowance's sound use and nothing else:
    // a fresh click is not a granted capture.
    if (spec.shareSound === true) {
      if (this.#deps.share?.takeSound?.(owned) !== true) return this.#refuse('gesture');
    } else if (needsGesture && this.#deps.gestures.take(owned, LINK_GESTURE_MS) === null) {
      // A fresh act first, so a Watch click is never answered from a Share
      // allowance and keeps it; a grant with none falls back to the
      // allowance's grant use (consumed), the cold Share path.
      if (!(spec.shareGrant === true && this.#deps.share?.takeGrant(owned) === true)) return this.#refuse('gesture');
    }
    try {
      const gate = this.#deps.gate;
      const document = gate.generation;
      const to: Handlers = {
        service: this.#deps.service,
        feeds: this.#deps.feeds,
        files: this.#deps.files,
        profiles: this.#deps.profiles,
        keyringQuit: this.#deps.keyringQuit,
        voice: this.#deps.voice,
        ...(this.#deps.privateCalls === undefined ? {} : { privateCalls: this.#deps.privateCalls }),
        installed: this.#deps.installed,
        upgrade: this.#deps.upgrade ?? NO_UPGRADE,
        invites: this.#deps.invites,
        notifications: this.#deps.notifications,
        settings: this.#deps.settings,
        integrations: this.#deps.integrations ?? NO_INTEGRATIONS,
        diagnostics: this.#deps.diagnostics ?? NO_DIAGNOSTICS,
        refusals: this.#refusals,
        refusalSamples: this.#refusalSamples,
        rendererSamples: this.#rendererSamples,
        companion: this.#deps.companion ?? NO_COMPANION,
        reportVoiceDiagnostic: this.#reportVoiceDiagnostic,
        shareSound: this.#deps.shareSound ?? null,
        document,
        currentDocument: () => gate === this.#deps.gate && gate.shows(document),
        arm: () => this.#deps.share?.arm(owned) ?? false,
      };
      return { ok: true, value: await spec.run(to, parsed) };
    } catch {
      // A bug in a function is not the renderer's to learn about.
      return this.#refuse('error');
    }
  }

  // The synchronous support check passes the same caller, rate and shape gates.
  notificationSupported(event: InvokeEvent, args: readonly unknown[]): Envelope {
    const why = checkCaller(event, this.#deps.owned(), this.#deps.gate);
    if (why !== null) return this.#refuse(why);
    if (!this.#supportLimit.allow(this.#deps.now())) return this.#refuse('rate');
    if (!plain(args)) return this.#refuse('shape');
    if (JSON.stringify(args).length > 2) return this.#refuse('size');
    if (args.length !== 0) return this.#refuse('shape');
    try {
      return { ok: true, value: this.#deps.notifications.supported() };
    } catch {
      return this.#refuse('error');
    }
  }

  // register installs one handler per invoked function and nothing else.
  register(ipcMain: Pick<IpcMain, 'handle'>): void {
    for (const name of INVOKED_FUNCTIONS) {
      ipcMain.handle(channelOf(name), (event, ...args: unknown[]) => this.invoke(event, name, args));
    }
  }

  // Registers the one synchronous call, whose answer is still an Envelope.
  registerNotificationSupport(ipcMain: Pick<IpcMain, 'on'>): void {
    ipcMain.on(channelOf(NOTIFICATION_SUPPORT), (event, ...args: unknown[]) => {
      event.returnValue = this.notificationSupported(event, args);
    });
  }
}
