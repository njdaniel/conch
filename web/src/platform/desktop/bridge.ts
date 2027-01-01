// The type of window.conchDesktop: the narrow surface the desktop preload
// (desktop/preload) exposes to the renderer, and that the desktop adapter in
// this directory calls (issue #770; design docs/design/linux-desktop.md §4).
// Types only. The preload implements it (desktop/preload, D2-3 and D2-4);
// nothing here is code that runs.
//
// The rules the type holds to:
//  - named functions only: no channel argument, no event object, no Electron
//    type, no `any`, no function that takes a URL, a header map or a method;
//  - a request is an operation id of the table (../operations) with its path
//    values, query and body, which main maps to a fixed public route and
//    validates with the table's validators;
//  - the bearer credential, a socket ticket, a proof and the person's own
//    voice grant never cross it: main keeps them, and answers sanitised state
//    (a WhoAmIResponseV1, or a refusal kind) instead. The one credential that
//    does is the screen companion's grant (DesktopCompanionBridge below);
//  - every body is a type of web/src/schema, so none of this is a new wire
//    shape (decision Q1: these in-process messages carry only existing
//    pkg/schema types).
import type {
  RedeemRecoveryCodeRequestV1,
  VoiceControlBlock,
  VoiceControlCapture,
  VoiceControlErrorCode,
  VoiceControlPhase,
  VoiceControlPlayback,
  VoiceControlPTT,
  VoiceControlPTTProblem,
  VoiceControlReason,
  VoiceControlShareAudio,
  VoiceControlShareAudioProblem,
  VoiceControlShareAudioStreamV3,
  VoiceControlShareAudioSelectionV5,
  VoiceControlTalkMode,
  VoiceDevice,
  VoiceDevicesPipeWire,
  VoiceShareAudioScope,
} from '../../schema/generated';
import type {
  ChangePasswordRequestV1,
  LoginRequestV1,
  ReauthRequestV1,
  RedeemSetupTokenRequestV1,
  ResetPasswordRequestV1,
  SetPasswordRequestV1,
  TOTPLoginRequestV1,
} from '../../schema/auth';
import type { ConvertGuestRequestV1, JoinAccountRequestV1, JoinGuestRequestV1 } from '../../schema/guest';
import type { CreateHookRequest } from '../../schema/admin';
import type { CreateCredentialRequestV1 } from '../../schema/credential';
import type { CreateInviteRequestV2, RedeemInviteGuestRequestV1, RedeemInviteRequestV2 } from '../../schema/invite';
import type { WhoAmIResponseV1 } from '../../schema/principal';
import type { CreateDeviceLinkRequestV1, CreateSignInLinkRequestV1, RedeemSignInLinkRequestV1 } from '../../schema/signin';
import type { OperationId, Params } from '../operations';

// The server this window talks to: the canonical origin of the selected
// profile, or none until the person has entered one.
export interface ServerAddress {
  readonly origin: string | null;
}

// Why an address was not accepted. Only a root-mounted https origin (or plain
// http to loopback, for development) is; the rest are refused by name.
export type ServerAddressRefusal = 'malformed' | 'scheme' | 'userinfo' | 'path' | 'unreachable' | 'unsupported';

// What main knows of a saved server's sign-in, for the server rail (issue
// #2725). Main works it out from what it holds and whether the vault has an
// entry a read could open (vault.has), without decrypting anything; it is a
// word for the person, never a credential or a promise that one will work.
//  kept: a sign-in is saved in the keyring for this server;
//  saving: one is saved, but the key that opens it is not on the disk yet, so
//    a crash now would lose it (Windows, the app's first seconds, #3820);
//  this-run: main holds one in memory until the app closes;
//  window-only: the active window holds one kept nowhere else (an
//    operator's, ADR-012, or a guest's);
//  signed-out: none is known;
//  unreachable: the active server did not answer, so a kept sign-in waits;
//    or, for a server not in force, its badge poll (issue #2727) could not
//    reach it, and the sign-in is kept;
//  paused: the active server's release is not one this app was tested with
//    (issue #946), so sign-in is paused;
//  ended: a server not in force refused the sign-in at its badge poll (it
//    was signed out elsewhere, revoked or expired), so it was deleted
//    (issue #2727).
// paused is said of the active server only, and ended of the others: main
// knows the verdict only for the window in force, and polls only the rest.
export type ProfileSignIn = 'kept' | 'saving' | 'this-run' | 'window-only' | 'signed-out' | 'unreachable' | 'paused' | 'ended';

// What the server rail may know of a server not in force (issue #2727): only
// whether anything is unread there and how many approvals wait for the
// person's decision. Main reduces the server's documents to these two in its
// own process; no channel name, message or approval text crosses.
export interface ProfileBadges {
  readonly unread: boolean;
  readonly decisions: number;
}

// A saved server, as the page may see it: display metadata only. account is
// the name of the principal the profile is bound to (null before the first
// sign-in).
export interface ProfileView {
  readonly id: string;
  readonly label: string;
  readonly host: string;
  readonly origin: string;
  readonly account: string | null;
  readonly active: boolean;
  readonly signIn: ProfileSignIn;
  // A server not in force whose badge poll has answered (issue #2727).
  // Absent for the one in force, for one not polled (the setting is off, or
  // its sign-in is not a member's), and while its server cannot be reached.
  readonly badges?: ProfileBadges;
}

// Whether credentials are kept across restarts. session-only: they are not,
// and reason says why; unavailable: the store did not answer (Retry).
// no-keyring: the desktop names a keyring, but none gave a key (there is none,
// it is locked, or it refused), issue #2077.
export type StorageStatus =
  | { readonly kind: 'protected' }
  | { readonly kind: 'session-only'; readonly reason: 'unavailable' | 'insecure-backend' | 'no-keyring' | 'unknown-backend' | 'unsafe-root' }
  | { readonly kind: 'unavailable' };

// Something the last sign-in, switch or sign-out has to tell the person.
// not-kept: the keyring did not take this sign-in, so it lasts until the app
// closes. sign-in-ended: the server no longer accepts the saved sign-in
// (signed out elsewhere, revoked or expired), issue #2077. legacy-not-ended:
// Conch could not confirm that a saved sign-in for the active profile was
// ended at the server (issues #2217 and #2227); the line names that server.
// server-unreachable: the server did not answer when this profile opened, so
// its kept sign-in was not used yet; main keeps it and tries again in the
// background (issue #2724). The line names that server.
export type ProfileNotice =
  | 'operator-window-only'
  | 'operator-keep-needs-totp'
  | 'operator-keep-disabled'
  | 'operator-keep-unavailable'
  | 'sign-in-again'
  | 'sign-in-ended'
  | 'not-kept'
  | 'could-not-verify'
  | 'restart-for-keyring'
  | 'account-mismatch'
  | 'revocation-unconfirmed'
  | 'revocation-unsent'
  | 'teardown-slow'
  | 'legacy-not-ended'
  | 'server-unreachable';

// Whether the active server's release is one this app was tested with
// (issue #946). none: no server is active. supported: it is on the list.
// unlisted: it is not, and the development flag let it through. unsupported:
// it answered with a version that is not on the list (or none); unreachable:
// it did not answer /healthz. Only supported and unlisted may sign in.
export type CompatState = 'none' | 'supported' | 'unlisted' | 'unsupported' | 'unreachable';

export interface CompatView {
  readonly state: CompatState;
  // The server's version as /healthz named it; null when it named none or
  // something that is not a version.
  readonly server: string | null;
  // This app's own version.
  readonly desktop: string;
  // The development flag is in force: a persistent warning, in any state.
  readonly override: boolean;
  // The first required response family (for example "channels") whose answer
  // was not what this app was built for: an incompatibility, not a network
  // error. null when none has been seen.
  readonly invalid: string | null;
}

export interface ProfilesView {
  readonly profiles: readonly ProfileView[];
  readonly active: string | null;
  readonly storage: StorageStatus;
  // The person's "Keep me signed in on this computer" choice for the window in
  // force (issue #2077): true unless they turned it off. It is kept only where
  // storage is protected, and never for an operator unless operatorsAsMembers.
  readonly keep: boolean;
  // Whether the person turned that choice off, for this window or earlier
  // for its profile this run (issue #3002): the form reads it from here, so
  // it outlasts the form. Absent from a main older than that: not declined.
  readonly declined?: boolean;
  // Where the help for staying signed in is, for this platform; null where
  // there is none yet. Main names it; the page only links it.
  readonly keepHelp: string | null;
  // The active server's /healthz said operators sign in and stay signed in
  // as members do (issue #3128): the keep choice is then everyone's, and an
  // operator's code step offers none of its own. Absent from a main older
  // than that, and false where the server did not say: today's rules.
  readonly operatorsAsMembers?: boolean;
  // profiles.json could not be read: only profilesRecover works.
  readonly recovery: boolean;
  readonly notice: ProfileNotice | null;
  readonly compat: CompatView;
  // The main process's OS, for platform-specific copy such as the limits of DPAPI.
  readonly platform: string;
  // The profile whose last removal kept it (its saved sign-in or the list
  // could not be deleted), while it is still saved, for the server list's
  // line (issue #3444): removing the active server opens the list before the
  // removal ends. Absent when none, and from a main older than that.
  readonly unremoved?: string;
}

// Why main did not switch (issue #2724). operator-window-only: the sign-in in
// force is an operator's for this window only, and a switch ends it; main
// switches only with the person's confirmation (ProfileSwitchOptions).
// in-call (issue #2726): a channel call, a private call or an own screen share
// is live, and a switch leaves it; `where` is a display string ("#lounge on
// Camp Conch"), never a credential. endsOperatorSignIn is set when the same
// switch would also end an operator's window-only sign-in, so one dialog
// asks for both. Main switches only with the person's confirmation.
export interface InCallRefusal {
  readonly refusal: 'in-call';
  readonly where: string;
  // Only a screen share is live (no voice): the dialog says the share stops.
  readonly sharing?: true;
  readonly endsOperatorSignIn?: true;
}
export type ProfileSwitchRefusal = 'operator-window-only' | InCallRefusal;

// The person's confirmation that a switch may end an operator's window-only
// sign-in (endOperatorSignIn) and/or leave the live call (leaveCall). Main
// accepts it only right after the person's own click or key.
export interface ProfileSwitchOptions {
  readonly endOperatorSignIn?: true;
  readonly leaveCall?: true;
}

export type ProfileAddResult =
  | { readonly ok: true; readonly id: string }
  | { readonly ok: false; readonly refusal: ServerAddressRefusal | 'certificate' | 'not-conch' | 'full' };

// One call of the operation table, as the renderer asks for it.
export interface BridgeRequest {
  readonly operation: OperationId;
  readonly params?: Params;
  // Already encoded, without a leading "?", as Call.query.
  readonly query?: string;
  readonly body?: unknown;
  // The principal whose view this read asks for (issue #1540). Main sends it as
  // Conch-Preview-As on the five previewable reads and refuses it on every
  // other operation, by its own table, not by anything the renderer says.
  readonly previewAs?: number;
  // The document a conditional write was made from (issue #3581), as the read's
  // etag named it. Main sends it as If-Match and refuses it on every other
  // operation, by its own table.
  readonly ifMatch?: string;
  // Lets the request outlive the page, as fetch's keepalive.
  readonly keepalive?: boolean;
}

// Why main had no answer to give (BridgeReply none). certificate is a server
// whose TLS certificate this machine does not trust (never overridden);
// redirect is an answer that tried to send the request elsewhere (refused, and
// the credential was not sent there); oversize and invalid are an answer that
// was too large or not the document the operation promises; stale is an answer
// for an identity that has since ended; unsupported is an operation the
// desktop shell cannot do yet; no-server is a request made before an address
// was set.
// incompatible is a sign-in main refused because the server's release is not
// one this app was tested with (issue #946).
export type NoAnswerReason = 'certificate' | 'redirect' | 'oversize' | 'invalid' | 'stale' | 'unsupported' | 'no-server' | 'incompatible';

// What main answers. A reply is the server's answer with its body already
// validated against the operation's response validator (body is undefined for
// an answer with no document; a refusal's body is its error document). none is
// no answer at all; unauthorized is a 401 that signed this window out.
// retryAfter and requestId are the two response headers the client reads, and
// etag a third, of a tagged read alone.
export type BridgeReply =
  | { readonly kind: 'reply'; readonly status: number; readonly body?: unknown; readonly retryAfter?: number; readonly requestId?: string; readonly etag?: string }
  | { readonly kind: 'none'; readonly reason?: NoAnswerReason }
  | { readonly kind: 'unauthorized' };

// The server's refusal of a sign-in step, as the client reads it: the status,
// the error document's code and message, and the Retry-After header.
export interface SignInRefusal {
  readonly status: number;
  readonly code?: string;
  readonly message?: string;
  readonly retryAfter?: number;
  readonly requestId?: string;
}

// The sign-in family returns the signed-in account, never a credential.
// answer is the server's own answer with every credential field removed (the
// client puts a stand-in where the token was; nothing in the renderer may hold
// one); who is the account, null when the step signs nobody in (a reset
// password). A refusal carries the server's refusal; challenge is a right
// password for an account that also needs a code: the challenge is a handle
// that only main can redeem, and expiresAt is when it ends.
export type SignInOutcome =
  | { readonly ok: true; readonly who: WhoAmIResponseV1 | null; readonly answer: Readonly<Record<string, unknown>>; readonly handle?: string }
  | ({ readonly ok: false; readonly kind: 'unauthorized' | 'invalid' } & SignInRefusal)
  | { readonly ok: false; readonly kind: 'network'; readonly reason?: NoAnswerReason }
  | { readonly ok: false; readonly kind: 'unkept' }
  | { readonly ok: false; readonly kind: 'challenge'; readonly challenge: string; readonly expiresAt: string };

// Exactly an operation of the replacing family and the request body of its
// type; main refuses any other key, type or size.
export type ReplaceCredentialRequest =
  | { readonly operation: 'changePassword'; readonly body: ChangePasswordRequestV1 }
  | { readonly operation: 'setPassword'; readonly body: SetPasswordRequestV1 }
  | { readonly operation: 'convertGuest'; readonly body: ConvertGuestRequestV1 }
  | { readonly operation: 'reauth'; readonly body: ReauthRequestV1 };

export type SignOutOutcome = 'ended' | 'unconfirmed' | 'unsent';

// A live feed the renderer may subscribe to. Main owns the socket, the bearer
// it is opened with, its queue and its teardown; it sends frames it has
// validated. The reconnect is the renderer's own, as in the browser: a close
// is reported once, with its code, and the renderer subscribes again.
//
// The parameters each kind takes, and no others (main refuses anything else):
// messages a channel and the cursor after; events a channel and the
// renderer's session; voice a channel; occupancy none. Messages and events may
// also give the id of the channel they mean, which conchd checks against the
// name (issue #3736).
export type FeedKind = 'messages' | 'events' | 'voice' | 'occupancy' | 'person';

export interface FeedRequest {
  readonly kind: FeedKind;
  readonly channel?: string;
  readonly channelId?: number;
  readonly session?: number;
  readonly after?: number;
  readonly schema?: 'conch.voice_presence.v3';
}

// onClose's code is the server's close code, or 1008 when the sign-in the
// feed was opened for has ended, 1013 when main refused the subscription or
// closed it because the page fell behind, 1006 for a socket that failed.
export interface FeedHandlers {
  readonly onOpen: () => void;
  readonly onFrame: (frame: string) => void;
  readonly onClose: (code: number, reason: string) => void;
}

export type Unsubscribe = () => void;

export type ChannelName = string;

// A file to upload: the bytes (base64, the bridge carries data, not binary
// objects) with the name and media type the page declares. All of it is
// untrusted data: main caps the size, shapes the type and the name, and sends
// the operation itself for the named channel or DM conversation. channelId, the
// id of the channel meant, is checked by conchd against the name (issue #3736).
export type UploadTarget = { readonly channel: ChannelName; readonly channelId?: number } | { readonly conversation: number };
export type UploadRequest = UploadTarget & {
  readonly filename: string;
  readonly mediaType: string;
  readonly data: string;
};

// Channel files use a file ID; DM files also require their conversation ID.
export type FileTarget = number | { readonly conversation: number; readonly file: number };

// Bytes (base64) for a preview, with the server's ETag for an avatar if valid,
// or the server's refusal or no answer.
export type DownloadReply = BridgeReply | { readonly kind: 'bytes'; readonly data: string; readonly etag?: string };

export interface DesktopAvatarBridge {
  avatarBytes(id: number, v: string): Promise<DownloadReply>;
  putAvatar(id: number, data: string): Promise<BridgeReply>;
  deleteAvatar(id: number): Promise<BridgeReply>;
}

// What saving a file came to. cancelled is the person closing the dialog;
// forbidden is a DM credential refusal. failed covers other download or write errors.
export type SaveOutcome = 'saved' | 'cancelled' | 'failed' | 'unauthorized' | 'forbidden';

// A desktop notification (issue #1590): exactly the fields main may show or
// retain. The channel is owned by main's activation record; clicks carry only
// the tag back to the document that showed it.
export interface NotifyRequest {
  readonly tag: string;
  readonly title: string;
  readonly body: string;
  readonly channel: ChannelName;
}

// The only notification event: no title, body, channel or native event object.
export interface NotificationClick {
  readonly type: 'click';
  readonly tag: string;
}

// Older preloads can lack the dedicated avatar operations (issue #2598).
export interface ConchDesktopBridge extends Partial<DesktopAvatarBridge> {
  // The server address of the active profile (null: none is active).
  serverAddress(): Promise<ServerAddress>;

  // Any operation of the table that the renderer may invoke. Main refuses one
  // whose entry is marked renderer: false (a credential-bearing answer, a
  // socket ticket, the person's own voice grant).
  request(request: BridgeRequest): Promise<BridgeReply>;

  // Feeds: subscribe, and call the returned function to unsubscribe.
  subscribe(feed: FeedRequest, handlers: FeedHandlers): Unsubscribe;

  // Sign in, and the other operations that give a credential. The secret is
  // accepted for its operation alone; main consumes the token the answer holds.
  restore(): Promise<SignInOutcome>;
  // A credential the person pasted (an operator's or a script's): main checks
  // it with whoami and sets it aside, not yet in force, and answers with a
  // one-time handle (outcome.handle) for keepCredential.
  signInWithCredential(credential: string): Promise<SignInOutcome>;
  // Puts in force the credential signInWithCredential set aside, named by the
  // handle it returned, when the page keeps it (for an operator's, once the
  // person passed the warning). The credential is never passed again. false
  // when the handle is not the one issued, was used, or lapsed.
  keepCredential(handle: string): Promise<boolean>;
  signInWithPassword(request: LoginRequestV1): Promise<SignInOutcome>;
  signInWithCode(request: TOTPLoginRequestV1): Promise<SignInOutcome>;
  redeemInvite(request: RedeemInviteRequestV2): Promise<SignInOutcome>;
  redeemInviteAsGuest(request: RedeemInviteGuestRequestV1): Promise<SignInOutcome>;
  redeemSignInLink(request: RedeemSignInLinkRequestV1): Promise<SignInOutcome>;
  redeemSetupToken(request: RedeemSetupTokenRequestV1): Promise<SignInOutcome>;
  resetPassword(request: ResetPasswordRequestV1): Promise<SignInOutcome>;
  redeemRecoveryCode(request: RedeemRecoveryCodeRequestV1): Promise<SignInOutcome>;
  generateRecoveryCodes(): Promise<BridgeReply>;
  joinAsGuest(request: JoinGuestRequestV1): Promise<SignInOutcome>;
  createAccount(request: JoinAccountRequestV1): Promise<SignInOutcome>;
  signOut(): Promise<SignOutOutcome>;
  // The writes that replace the credential they are sent with (issue #1422):
  // change password, first password, a guest's conversion, and a
  // re-authentication. Main sends the operation, rotates its bearer to the
  // token the answer holds, and answers the account with the token left out
  // (the client puts a stand-in in its place). The password and code are sent
  // once and kept nowhere.
  replaceCredential(request: ReplaceCredentialRequest): Promise<SignInOutcome>;

  // The six operations whose answer holds a secret made for someone or
  // something else (issue #1768): an invite's link, a sign-in link for another
  // device, the authenticator's seed, a sign-in link for a person, a script's
  // credential, a hook's secret. Each is its own function: main makes the one
  // request with its bearer, exactly as the page would, and answers once with
  // the server's validated reply (the secret in it) for the page to show and
  // copy. Main logs, stores and keeps none of it; the page keeps none in a URL,
  // a title or a log, and drops it when the view closes. The generic request
  // still refuses all six (renderer: false), so these are the only way.
  createMemberLink(request: CreateInviteRequestV2): Promise<BridgeReply>;
  createSignInLink(request: CreateDeviceLinkRequestV1): Promise<BridgeReply>;
  totpEnroll(): Promise<BridgeReply>;
  createPrincipalSignInLink(request: { readonly id: number; readonly body: CreateSignInLinkRequestV1 }): Promise<BridgeReply>;
  issueRecoveryResetLink(requestId: number): Promise<BridgeReply>;
  createPrincipalCredential(request: { readonly id: number; readonly body: CreateCredentialRequestV1 }): Promise<BridgeReply>;
  createHook(request: CreateHookRequest): Promise<BridgeReply>;

  // Attachments (issue #947). Upload uses the channel or DM file operation
  // and validates the answer. Download gives a file's bytes for a
  // blob preview; nothing is written or opened. Save asks main to show the
  // native save dialog (only right after the person's own click or key) and
  // write the file to the path the person chooses there: the page names a
  // file by its IDs and gets no bytes back.
  uploadFile(request: UploadRequest): Promise<BridgeReply>;
  downloadFile(request: FileTarget): Promise<DownloadReply>;
  saveFile(request: FileTarget): Promise<SaveOutcome>;
  // Desktop notifications (issue #1590). Support is a narrow synchronous IPC
  // because the platform's permission API is synchronous; clicks carry no text.
  notify(request: NotifyRequest): Promise<boolean>;
  notifyClose(request: { readonly tag: string }): Promise<boolean>;
  notificationSupported(): boolean;
  onNotification(listener: (event: NotificationClick) => void): Unsubscribe;
  // The saved server profiles (issue #945). Ids are opaque to the page.
  profiles(): Promise<ProfilesView>;
  profileAdd(address: string): Promise<ProfileAddResult>;
  profileRename(id: string, label: string): Promise<boolean>;
  profileRemove(id: string): Promise<boolean>;
  // Makes a profile (or null: the server list) the active one. The window's
  // page is replaced; the returned promise may never settle for the page that
  // asked. A refusal switched nothing: ask the person, then call again with
  // the options.
  profileSwitch(id: string | null, options?: ProfileSwitchOptions): Promise<boolean | ProfileSwitchRefusal>;
  // Rechecks storage and retries a skipped saved sign-in.
  storageRetry(): Promise<ProfilesView>;
  // Quits Conch cleanly (even in close-to-tray mode) so the person can unlock
  // the keyring and open Conch again; storage is chosen once per process.
  keyringQuit(): Promise<void>;
  // The "Keep me signed in on this computer" choice for the window in force
  // (issue #2077). Off keeps a member's sign-in in main's memory only.
  profileKeep(keep: boolean): Promise<ProfilesView>;
  // Starts an empty list when profiles.json could not be read.
  profilesRecover(): Promise<ProfilesView>;
}

declare global {
  interface Window {
    // Present only in the desktop shell's renderer.
    readonly conchDesktop?: ConchDesktopBridge &
      Partial<DesktopVoiceBridge> &
      Partial<DesktopSettingsBridge> &
      Partial<DesktopCompanionBridge> &
      Partial<DesktopInviteBridge> &
      Partial<DesktopShareSoundBridge> &
      Partial<DesktopDiagnosticsBridge> &
      Partial<DesktopUpgradeBridge> &
      Partial<DesktopProfilesEventsBridge>;
  }
}

// Main's word that the saved profiles changed (issue #3444): a removal ended,
// whether it removed the profile or kept it. The listener is told nothing
// else; the page asks profiles. Absent from a main older than that.
export interface DesktopProfilesEventsBridge {
  onProfilesChanged(listener: () => void): Unsubscribe;
}

// Native voice (issue #1373, D3-2 of #771; linux-desktop.md §5, §9). Its own
// interface, which the preload exposes beside ConchDesktopBridge (issue #1374,
// D3-3; ExposedDesktopBridge below). In-process TypeScript (decision Q1 on #770), not a wire shape.
// No press, release, gate or transmit method exists: push-to-talk is the
// helper's own. No token, path, nonce, pid or stderr is in any type here.
export type NativeVoiceStatus = 'idle' | 'unavailable' | 'starting' | 'running' | 'stopping' | 'ended' | 'failed' | 'lost';

// The helper's confirmed state, from its negotiated voice control version: never what
// the page asked for, only what the helper reported.
export interface NativeVoiceHelper {
  readonly version: 1 | 2 | 3 | 4 | 5 | 6;
  readonly phase: VoiceControlPhase;
  readonly participantSid?: string;
  readonly reason?: VoiceControlReason;
  readonly retryInMs?: number;
  readonly capture: VoiceControlCapture;
  readonly playback?: VoiceControlPlayback;
  readonly transmitting: boolean;
  readonly muted: boolean;
  readonly deafened: boolean;
  readonly blocked: readonly VoiceControlBlock[];
  readonly talkMode?: VoiceControlTalkMode;
  readonly ptt: VoiceControlPTT;
  readonly pttProblem?: VoiceControlPTTProblem;
  // The helper's confirmed state of the screen share's sound (a v3 helper
  // only; issue #1854): never what the page asked for. "With sound" is shown
  // only for state 'on'.
  readonly shareAudio?: NativeShareAudio;
}

export interface NativeShareAudio {
  readonly state: VoiceControlShareAudio;
  // The share-sound mute as the helper confirmed it, independent of muted.
  readonly muted: boolean;
  // Why 'unavailable', or 'no_sources' beside 'on' (nothing is playing).
  readonly problem?: VoiceControlShareAudioProblem;
  readonly sources: number;
  // Display labels and decisions for the current Linux share with sound.
  readonly streams?: readonly VoiceControlShareAudioStreamV3[];
  // A v5 or later helper's word on what the sound is while it is on (issue #2557):
  // one application ('app', named by app), everything but the call
  // ('system'), or nothing because the picked window matched no application
  // ('no_match') or more than one ('ambiguous'). apps lists the applications
  // playing (display names, at most 16) for the person to choose from.
  readonly selection?: VoiceControlShareAudioSelectionV5;
  readonly app?: string;
  readonly apps?: readonly string[];
}

// The person's choice of what the share's sound is, from the share strip
// (issue #2557, #3184): an application the helper listed, which narrows the
// share to it, or all apps but the call, the default, which widens it again.
// Main checks the name against the helper's list again.
export type ShareSoundSource = { readonly kind: 'app'; readonly name: string } | { readonly kind: 'system' };

export type ShareSoundSourceResult = { readonly ok: true } | { readonly ok: false; readonly error: 'not-running' | 'not-listed' | 'failed' };

// The per-profile choice (issue #1854, #1552): the scope everything but the
// call, or none. Kept by main with the profile; never in the page.
export type ShareSoundChoice = Extract<VoiceShareAudioScope, 'system_excluding_call'> | 'none';

// Why the screen's sound is not offered or not carried now, a fixed word for
// each (words.ts): the helper has no route (it does not speak v3), the server
// cannot record the consent, the consent was refused otherwise, the sound
// system is not reachable, the call could not be told from the rest, the
// publish was refused after one repeat, or the helper cannot carry it.
export type ShareSoundReason = 'old-helper' | 'old-server' | 'consent-failed' | 'no-pipewire' | 'no-process-tree' | 'publish-refused' | 'unavailable';

// Main's part of the share's sound, in its view. Absent when the Linux
// share-sound switch is off, which main reads once and the page cannot set:
// the page then offers no toggle and says what it said before.
export interface ShareSoundView {
  readonly choice: ShareSoundChoice;
  // Set when no route is available now (the toggle is disabled with the
  // reason) or the share's sound failed (the words, the share going on silent).
  readonly unavailable?: ShareSoundReason;
}

export type VoiceKeyAction = 'talk' | 'mute';

// The talk key by name, from the closed key tables (evdev.ts), as main knows
// it for the whole computer (issue #2767): saved is the key the next session
// has, session the one this running session has. A key without a name here is
// "your talk key". state says why saved has none: the file with the keys is
// refused, its key has no name in the tables, or the helper has not said yet.
export interface NativeTalkKey {
  readonly saved?: string;
  readonly session?: string;
  readonly state?: 'refused' | 'unnamed' | 'unknown';
}

export interface NativeVoiceView {
  readonly status: NativeVoiceStatus;
  readonly generation: number;
  // The voice destination, set by a channel join or a private call.
  readonly channel: ChannelName | null;
  readonly call?: string;
  // A supervisor refusal, failure or loss kind, or a helper's reason: a
  // fixed vocabulary, never free text.
  readonly problem?: string;
  // A closed set refining problem 'untrusted': the helper's folder can be
  // changed by other users. The path itself never reaches the page.
  readonly cause?: 'folder-writable';
  // For an end with a connection reason (connect_failed, server_unreachable,
  // internal_error): the helper's own words, redacted by main of the token,
  // the session nonce and any JWT-shaped text, printable ASCII, at most 201
  // characters. Shown as text behind "Details", never parsed.
  readonly detail?: string;
  readonly retryable: boolean;
  readonly helper?: NativeVoiceHelper;
  // Linux channel voice. Bindings saved in the app since the session's snapshot.
  readonly keyBindings?: {
    readonly pending: readonly VoiceKeyAction[];
  };
  // The computer's talk key (issue #2767). Absent when none is saved.
  readonly talkKey?: NativeTalkKey;
  // Set while main's mute at a screen lock (issue #1588) is still in force:
  // the strip says "You were muted when your screen locked".
  readonly mutedByLock?: true;
  // Main's share-sound state (issue #1854); see ShareSoundView.
  readonly shareSound?: ShareSoundView;
}

export type VoiceCommandResult =
  | { readonly ok: true }
  | { readonly ok: false; readonly error: VoiceControlErrorCode | 'not-running' | 'busy' | 'unsupported' | 'lost' | 'locked' };

// The helper's one-shot runs (issue #1378, D3-7): the device list and a save.
// Why a run did not give what was asked; never text of the helper's.
export type VoiceOneShotError =
  | 'not-signed-in'
  | 'not-installed'
  | 'untrusted'
  | 'busy'
  | 'invalid'
  | 'spawn-failed'
  | 'timed-out'
  | 'too-much-output'
  | 'unsupported'
  | 'failed'
  | 'bad-output'
  | 'cancelled'
  // The installed files were replaced under this running app (issue #1600).
  | 'update-pending';

// The device list as the page gets it: the validated document's microphones
// and speakers (each with its default flag), and whether PipeWire was
// reached, and the names saved in voice.toml (issue #1421; absent when none is
// saved, 'default' being said by absence). No path, nothing else of the
// configuration.
export type NativeVoiceDevicesResult =
  | {
      readonly ok: true;
      readonly pipewire: VoiceDevicesPipeWire;
      readonly synced: boolean;
      readonly microphones: readonly VoiceDevice[];
      readonly speakers: readonly VoiceDevice[];
      readonly configuredInput?: string;
      readonly configuredOutput?: string;
    }
  | { readonly ok: false; readonly error: VoiceOneShotError };

// What `config set` saves from the page. A device is a name from the list or
// 'default'; the talk mode a word of its vocabulary.
export type VoiceDeviceKey = 'audio.input' | 'audio.output' | 'audio.talk_mode';

export type VoiceSaveResult = { readonly ok: true } | { readonly ok: false; readonly error: VoiceOneShotError };

// A successful live switch carries the separate save result when requested.
export type VoiceTalkModeResult =
  | { readonly ok: true; readonly saved?: VoiceSaveResult }
  | Extract<VoiceCommandResult, { readonly ok: false }>;

// The keys main also saves, but only from the talk-key setup below: the page
// never names them (issue #1381, D3-10). keys.mute and keys.deafen are not
// set from here.
export type VoiceBindingKey = 'keys.device' | 'keys.talk' | 'keys.mute';

// A device the person could bind a talk key on, listed by name from
// /dev/input/by-id without opening anything. id is opaque and valid only for
// the listing it came in. rule is present only for a device this user cannot
// read: the exact udev rule the person would install themselves.
export interface VoiceKeyDeviceRule {
  // The file the line goes in, as root, by the person.
  readonly file: string;
  // The one rule line.
  readonly line: string;
  // What to do after: reload, then unplug and replug the device.
  readonly reload: readonly string[];
  // The same, as exact terminal commands for the person to copy and run
  // (issue #2632): append the line, reload the rules, re-apply them to the
  // input devices. Absent when the line cannot be quoted for a shell.
  readonly commands?: readonly string[];
}

export interface VoiceKeyDevice {
  readonly id: string;
  readonly name: string;
  readonly kind: 'keyboard' | 'mouse';
  readonly readable: boolean;
  readonly rule?: VoiceKeyDeviceRule;
}

export type VoiceKeyDevicesResult =
  | {
      readonly ok: true;
      readonly devices: readonly VoiceKeyDevice[];
      readonly platform?: 'win32';
      // What a read grant means, to be shown before the rule is.
      readonly disclosure: readonly string[];
      // Linux: the helper can read the keys through XWayland when the saved
      // device cannot be opened (issue #2657), so an unreadable device may be
      // saved and needs no grant. Absent means no.
      readonly xwayland?: boolean;
    }
  | { readonly ok: false; readonly error: VoiceOneShotError };

// Windows capture carries only an allowlisted physical code and the voice
// generation shown during configuration. Main translates it; no event or text.
export type VoiceTalkBindingRequest =
  | { readonly deviceId: string; readonly code: number; readonly binding?: 'mute' }
  | { readonly windowsCode: string; readonly generation: number; readonly binding?: 'mute' };

// Linux mute setup saves the shared device and binding in one operation.
// Linux talk setup saves the device and the key in one operation too (issue
// #2632). Windows saves only the binding. An omitted binding selects
// keys.talk. failed names the binding that was not saved.
export type VoiceTalkBindingResult =
  | { readonly ok: true }
  | { readonly ok: false; readonly error: VoiceOneShotError; readonly failed?: 'device' | 'talk' | 'mute' };

// The desktop log accepts only these fixed renderer diagnostics.
export type VoiceDiagnostic = 'capture-stalled' | 'encoder-cpu' | 'sdp-retry' | 'sdp-rejected' | 'sdp-bundle-collision' | 'sdk-warning' | 'sdk-error';

export type PrivateCallIntent = { readonly permit: string } & (
  | { readonly action: 'arm-invite'; readonly conversation: number }
  | { readonly action: 'arm-answer' | 'arm-join'; readonly call: string; readonly leaveChannel: boolean }
  | { readonly action: 'start'; readonly call: string }
  | { readonly action: 'stop' }
);

export type PrivateCallResult = { readonly ok: boolean };

// How loud this person hears another in voice: percent is 0 (silence) to 100
// (as sent), a whole number (issue #3576).
export interface VoicePersonVolume {
  readonly principal: number;
  readonly percent: number;
}

// How another person's voice arrives here, as the helper measured it (issue
// #2826), in the units the diagnostics show. A number it does not have is absent.
export interface VoicePersonQuality {
  readonly principal: number;
  readonly lossPercent?: number;
  readonly jitterMs?: number;
  readonly rttMs?: number;
}

// 'unsupported': the helper is an older one, which has no such numbers.
export type VoiceCallQualityResult =
  | { readonly ok: true; readonly people: readonly VoicePersonQuality[] }
  | Extract<VoiceCommandResult, { readonly ok: false }>;

export interface DesktopVoiceBridge {
  privateCall?(request: PrivateCallIntent): Promise<PrivateCallResult>;
  voiceState(): Promise<NativeVoiceView>;
  voiceJoin(request: { readonly channel: ChannelName; readonly muted: boolean; readonly deafened: boolean }): Promise<NativeVoiceView>;
  voiceLeave(): Promise<NativeVoiceView>;
  voiceRetry(): Promise<NativeVoiceView>;
  voiceRejoin?(generation: number): Promise<NativeVoiceView>;
  voiceSetMute(muted: boolean): Promise<VoiceCommandResult>;
  voiceSetDeafen(deafened: boolean): Promise<VoiceCommandResult>;
  voiceSetDevices(devices: { readonly input?: string; readonly output?: string }): Promise<VoiceCommandResult>;
  voiceSetTalkMode(mode: VoiceControlTalkMode, save?: true): Promise<VoiceTalkModeResult>;
  // How loud every person is played, all of them at once: whoever is not named
  // is played as sent. Main holds it for the running helper and for the next
  // start, retry or rejoin, and answers once it has it. Not in an older app.
  voiceSetVolumes?(volumes: readonly VoicePersonVolume[]): Promise<void>;
  // Every other person's call quality now. Main asks the helper only when this
  // is called, so the page calls it only while it shows them. Not in an older
  // app.
  voiceCallQuality?(): Promise<VoiceCallQualityResult>;
  voiceDevices(): Promise<NativeVoiceDevicesResult>;
  // A fixed diagnostic from the renderer's voice or share code.
  reportVoiceDiagnostic(diagnostic: VoiceDiagnostic): Promise<void>;
  voiceSaveDevice(request: { readonly key: VoiceDeviceKey; readonly value: string }): Promise<VoiceSaveResult>;
  voiceKeyDevices(): Promise<VoiceKeyDevicesResult>;
  voiceSaveTalkBinding(request: VoiceTalkBindingRequest): Promise<VoiceTalkBindingResult>;
  onVoiceState(listener: (view: NativeVoiceView) => void): Unsubscribe;
}

// Opening an invite link in the app (issue #1591, D5-05 of #773). Its own
// interface, beside ConchDesktopBridge, so a fake of the main bridge needs
// no change. The link is untrusted text: main parses it (the page's own parse
// is never trusted), keeps the code behind a one-time handle and answers
// only the server it names. Nothing is contacted, switched or added until
// inviteAccept, which is the person's click.
//
// Why a link was not accepted. Fixed words, never the link or its code.
export type InviteRefusal = 'type' | 'length' | 'characters' | 'scheme' | 'userinfo' | 'host' | 'path' | 'query' | 'fragment' | 'code' | 'malformed';

// A saved profile for the invite's server, offered by name and account.
export interface InviteProfile {
  readonly id: string;
  readonly label: string;
  readonly account: string | null;
  readonly active: boolean;
}

export type InviteCheck =
  | {
      readonly ok: true;
      // One-time handle for inviteAccept or inviteCancel. Not the code.
      readonly handle: string;
      // The canonical origin the link names, and its host: what the person
      // is shown before anything is contacted.
      readonly origin: string;
      readonly host: string;
      readonly profiles: readonly InviteProfile[];
      // Voice is running now, in whatever profile: switching leaves it.
      readonly voice: boolean;
    }
  | { readonly ok: false; readonly refusal: InviteRefusal };

// Open it with a saved profile, or add the server as a new entry.
export type InviteTarget = { readonly profile: string } | { readonly add: true };

export type InviteAccept =
  | {
      readonly ok: true;
      // True: the window's page is being replaced by that profile's, which
      // takes the code itself (inviteTake). False: the profile is the one in
      // force, and this page takes it now.
      readonly switched: boolean;
    }
  | { readonly ok: false; readonly refusal: 'expired' | 'just-arrived' | 'voice-started' | 'unknown-profile' | 'unsupported' | 'full' | 'unreachable' | 'certificate' | 'not-conch' | 'operator-window-only' }
  | ({ readonly ok: false } & InCallRefusal);

export interface DesktopInviteBridge {
  inviteCheck(link: string): Promise<InviteCheck>;
  // The person's click. The code never comes back from this. Refused with
  // operator-window-only, the handle is kept: ask the person, then call again
  // with the options.
  inviteAccept(handle: string, target: InviteTarget, options?: ProfileSwitchOptions): Promise<InviteAccept>;
  inviteCancel(handle: string): Promise<boolean>;
  // The invite code staged for the profile now in force, once: a second call,
  // or one from any other profile, gets null.
  inviteTake(): Promise<string | null>;
  // A conch:// link that reached the app (issue #1592, D5-06), checked by main
  // exactly as a pasted one is: the same answer as inviteCheck, with a handle
  // and no code, and null when nothing arrived or it was taken already. It
  // contacts nothing; the person's click is still inviteAccept.
  inviteArrived(): Promise<InviteCheck | null>;
  // Main's word that a link arrived, so the page asks inviteArrived. The
  // listener is told nothing else: no link, no origin, no code.
  onInviteArrived(listener: () => void): Unsubscribe;
}

// The app's own settings (issue #1587; linux-desktop.md §9). App-wide, kept by
// main in <userData>/settings.json, not per account. In-process TypeScript, not
// a wire shape.
export interface DesktopSettingsView {
  // Closing the window keeps the app running, in the tray. Takes effect only
  // while trayWorking.
  readonly closeToTray: boolean;
  // Open the app when the person logs in.
  readonly launchAtLogin: boolean;
  // Whether a working tray exists right now.
  readonly trayWorking: boolean;
  // Whether a tray host is on the session bus right now: the choice can be
  // made only then.
  readonly trayDetected: boolean;
  // Whether the person has confirmed, this run, that they can see the icon.
  readonly trayConfirmed: boolean;
  // Whether this build may set launch at login (an installed build may).
  readonly launchAvailable: boolean;
  // Why this install or platform cannot set launch at login.
  readonly launchUnavailable?: LaunchUnavailable;
  // The server rail shows each server's name and account as text (issue
  // #2725). A preference of this computer, kept by main because a profile's
  // window is in a fresh in-memory partition; never synced to a server.
  readonly serverRailExpanded: boolean;
  // Check GitHub for a newer desktop release (issue #2905): on by default.
  readonly checkForUpdates: boolean;
  // Check the other saved servers for new messages and decisions, for the
  // server rail's badges (issue #2727): on by default. Off, main asks them
  // nothing in the background and the badges go.
  readonly checkOtherServers: boolean;
  // Show an OS notification when that check finds new messages or a new
  // decision waiting on another server (issue #3037): on by default. It has
  // effect only while checkOtherServers is on. The notice says the server's
  // name and "New messages" or "N decisions waiting", nothing else.
  readonly notifyOtherServers: boolean;
}

export type LaunchUnavailable = 'unpackaged' | 'unsafe-location' | 'launch-unsupported';

export interface SettingsChange {
  readonly closeToTray?: boolean;
  readonly launchAtLogin?: boolean;
  // The answer to "Can you see the Conch icon in your panel?" (Q-D5-2).
  readonly trayConfirmed?: boolean;
  readonly serverRailExpanded?: boolean;
  readonly checkForUpdates?: boolean;
  readonly checkOtherServers?: boolean;
  readonly notifyOtherServers?: boolean;
}

export type SettingsResult =
  | { readonly ok: true; readonly view: DesktopSettingsView }
  | { readonly ok: false; readonly reason: LaunchUnavailable | 'foreign-file' | 'no-tray' | 'failed' };

// What works on this desktop (issue #1593, D5-07 of #773; UX-23). One row per
// integration, read from the state main already holds: nothing is probed to
// answer it (no device is opened, no capture started, no portal dialog
// shown). A row says only which integration, its state and a fixed code for
// why; the sentence is the page's. No path, device name, address, token or
// user name is in any row.
export type IntegrationId = 'tray' | 'notifications' | 'lock' | 'capture' | 'storage' | 'launch' | 'shareSound' | 'voiceHelper' | 'talkKey';

// working; unavailable (here, with a reason); unknown (main cannot tell yet).
export type IntegrationState = 'working' | 'unavailable' | 'unknown';

export type IntegrationWhy =
  | 'no-tray-host'
  | 'tray-off'
  | 'tray-unconfirmed'
  | 'notifications-unsupported'
  | 'lock-unobserved'
  | 'lock-checking'
  | CompanionShareUnavailable
  | 'portal-unasked'
  | 'secret-store-missing'
  | 'insecure-backend'
  | 'no-keyring'
  | 'unknown-backend'
  | 'unsafe-root'
  | 'secret-store-silent'
  | LaunchUnavailable
  | 'share-silent'
  | 'not-installed'
  | 'untrusted'
  | 'helper-not-started'
  | 'helper-starting'
  | 'helper-failed'
  | 'voice-unavailable'
  | 'key-not-configured'
  | 'key-unsure'
  | 'key-unavailable';

export interface IntegrationRow {
  readonly id: IntegrationId;
  readonly state: IntegrationState;
  // Absent for working.
  readonly why?: IntegrationWhy;
}

export interface IntegrationsView {
  readonly rows: readonly IntegrationRow[];
}

export interface DesktopSettingsBridge {
  settings(): Promise<DesktopSettingsView>;
  // The person's act: main refuses it without a recent gesture in the window.
  settingsSet(change: SettingsChange): Promise<SettingsResult>;
  // What works on this desktop (issue #1593). Read-only; needs no gesture.
  integrations(): Promise<IntegrationsView>;
}


// The screen companion (issue #1579, D4-02 of #772; linux-desktop.md §4,
// §6.4): the renderer's own LiveKit participant, p<id>.screen, which publishes
// the screen and watches others' shares (B2). Main asks conchd for its grant
// only on the person's act, only for the voice destination while the helper
// is connected there, and hands over the grant alone: never the bearer, the
// room's name or the person's own voice grant. The token lives 15 s, and
// every grant needs a new act (Q-D4-2 on #1578: a share is not resumed after a
// room renewal). In-process TypeScript, as the voice family (decision Q1 on
// #770), not a wire shape.
export interface CompanionGrant {
  // The LiveKit server to connect to, as conchd names it.
  readonly livekitUrl: string;
  // The companion's join token: the one credential the renderer holds.
  readonly token: string;
  // The companion's identity, p<id>.screen.
  readonly identity: string;
  // When the token stops being accepted for a join (RFC 3339).
  readonly expiresAt: string;
}

// Why no grant was given. not-in-voice: voice is not connected in that
// channel (browsing another channel never gets one). not-yet: conchd has not
// yet seen the person's voice in the room; try again shortly. elsewhere: a
// companion of this person is already live, here or on another device.
// ended: a Leave, a lock or a switch overtook the request. failed: anything
// else, said no more precisely.
export type CompanionGrantError = 'not-in-voice' | 'not-yet' | 'elsewhere' | 'ended' | 'failed';

// Why this desktop cannot share a screen, said beside a grant (#1580, D4-03;
// Q-D4-4 on #1578): the grant still serves watching others' shares. Share
// goes only through the screen-cast portal's own picker. no-portal: the
// portal does not answer for ScreenCast; not-wayland: the session is not
// Wayland, where Chromium would not use the portal; capture-unsupported:
// this platform has no implemented capture path.
export type CompanionShareUnavailable = 'no-portal' | 'not-wayland' | 'capture-unsupported';

export type CompanionGrantResult =
  | { readonly ok: true; readonly grant: CompanionGrant; readonly shareUnavailable?: CompanionShareUnavailable }
  | { readonly ok: false; readonly error: CompanionGrantError };

// Why main ended the live companion on its own. leave: the person left
// voice; helper: the helper stopped, failed or lost its connection; renewal:
// conchd renewed the voice room (the page says "The voice room was renewed.
// Share again to carry on"); sign-out, switch, quit: the identity is ending;
// crash and reload: the document that held the grant has gone; lock and
// suspend: the session was locked or is going to sleep (#1588, D5-02).
export type CompanionEndReason = 'leave' | 'helper' | 'renewal' | 'sign-out' | 'switch' | 'quit' | 'crash' | 'reload' | 'lock' | 'suspend';

// What main tells the page on the companion channel: always before it asks
// conchd to remove the companion, so the page disconnects its room first.
export interface CompanionEvent {
  readonly type: 'end';
  readonly reason: CompanionEndReason;
}

// Why the page ended its own companion, for main's log only (issue #1992):
// the page's connection fails where main cannot see it (the CSP refuses a
// request before main's filter does, and the SDK's errors stay in the page).
// left: the page left (the person's Stop or Leave, or nothing left to do);
// connect-failed: the first connection failed; disconnected: LiveKit ended a
// connection that was up; dropped: the page gave up on it (a reconnect that
// did not recover, conchd's word); insecure-address: the LiveKit address
// conchd gave is not wss or https, which the window may never reach;
// cannot-share: a Share whose grant said this desktop cannot share.
export type CompanionPageEndKind = 'left' | 'connect-failed' | 'disconnected' | 'dropped' | 'insecure-address' | 'cannot-share';

// detail can carry an error name and a reason (ConnectionError:WebSocket),
// a disconnect cause, or the scheme refused by CSP. Main logs recognized
// details from a fixed vocabulary and records other short words as 'other'.
export interface CompanionPageEnd {
  readonly kind: CompanionPageEndKind;
  readonly detail?: string;
}

export interface DesktopCompanionBridge {
  // The companion's grant for the voice destination. Only right after the
  // person's own click or key.
  // The result's shareUnavailable is how the page learns, before it picks,
  // that this desktop cannot start a screen share.
  companionGrant(request: { readonly channel: ChannelName }): Promise<CompanionGrantResult>;
  // Arms the share allowance (issue #1580, D4-03): the page calls this
  // synchronously at the very start of the Share click, before anything else
  // (before the join, the grant, any await). It takes the person's click or
  // key and, for 10 s, lets exactly one companionGrant and one screen
  // capture follow without a click of their own; a second of either
  // needs a new shareArm. Nothing but this arms a capture: a raw click or the
  // Enter that sends a message does not. Watching needs no arming: its
  // companionGrant uses its own fresh click as before. Answers true when
  // armed, false when main had nothing to arm for. Rejects (refused) when
  // there was no click, in a subframe or after a reload. A new call replaces
  // the allowance; it is cleared by any companion end, a reload, a crash,
  // sign-out, a switch and quit.
  shareArm(): Promise<boolean>;
  // Removes the live companion, if there is one, and says whether there was.
  // why, when given, is logged by main (issue #1992) and changes nothing else.
  companionEnd(why?: CompanionPageEnd): Promise<boolean>;
  onCompanion(listener: (event: CompanionEvent) => void): Unsubscribe;
  // Main's fixed command to stop the display capture now. It carries no
  // arguments, event object or replaceable page handler.
  onCompanionStopCapture(listener: () => void): Unsubscribe;
}

// The Linux screen share's sound (issue #1854; docs/design/linux-share-audio.md
// §5.3, §9, §10, §12). The renderer never captures or publishes sound and holds
// no bearer: it asks main, which records the sharer's consent with conchd and
// only then tells the voice helper. Nothing here names a scope, an application,
// a process, a device or a share: main builds all of them. Every call is
// refused (rejects) from a subframe, a stale document or with the switch off;
// start and choose also need the person's own act (a fresh click or the Share
// click's arm).
//
// share is an opaque number main made for one share's sound, which the page
// gives back to end it, so that a late end of an older share can never stop a
// newer share's sound.
export type ShareSoundStartError =
  // The switch is off, or the person's choice is none.
  | 'not-offered'
  // No live share of this document, or this one is overtaken.
  | 'no-share'
  // No route now (the view says why); the share goes on silent.
  | 'unavailable'
  // The consent or the helper did not take it (the view says why); silent.
  | 'failed';

// A start that was unavailable or failed may still name the record main kept
// for the live share (its words are in the view): the page ends it with the
// share, as it would a start that took, so the words do not outlive the share.
export type ShareSoundStartResult =
  | { readonly ok: true; readonly share: number }
  | { readonly ok: false; readonly error: ShareSoundStartError; readonly share?: number };

// share is the number main made for the live share's sound when the choice put
// it on (to give back to shareSoundEnd), else null: the choice was kept and
// there is no live share, or it is off.
export type ShareSoundChooseResult = { readonly ok: true; readonly share: number | null } | { readonly ok: false; readonly error: 'not-offered' | 'not-saved' };

export interface DesktopShareSoundBridge {
  // Asks main to add the share's sound to the live share: consent, then the
  // helper's command, in that order, when the person's choice is "with sound".
  // The result says what was asked, not that the sound is on: only the view's
  // helper.shareAudio says that.
  shareSoundStart(): Promise<ShareSoundStartResult>;
  // The person's act: keep the choice for the profile in force and, during a
  // share, apply it (off: the helper's stop, then the withdrawal; on: consent,
  // then the command).
  shareSoundChoose(request: { readonly choice: ShareSoundChoice }): Promise<ShareSoundChooseResult>;
  // The share-sound mute (the helper's, confirmed in the view), apart from the
  // microphone mute and deafen, which it does not touch and which do not touch it.
  shareSoundMute(muted: boolean): Promise<VoiceCommandResult>;
  // The person's choice of what the live share's sound is (issue #2557,
  // #3184): an application the helper listed, or all apps but the call. Main
  // records the consent for the new scope first, then tells the helper. An
  // older desktop has no such function: the page then offers no chooser.
  shareSoundSource?(request: { readonly source: ShareSoundSource }): Promise<ShareSoundSourceResult>;
  // The share ended in the page: stop its sound (the helper's stop, then the
  // withdrawal). Names the share main gave; one that is not the live one is
  // ignored. Answers whether it ended anything.
  shareSoundEnd(request: { readonly share: number }): Promise<boolean>;
  // The page's share ended, whether or not its sound was ever asked for: main
  // forgets that the window's capture was a share and ends any sound of it.
  // No token and no act: it only takes away. Answers whether it ended or
  // cleared anything.
  shareSoundShareEnded(): Promise<boolean>;
}

// Whether the installed files were replaced under this running app (issue
// #1600, D6-06). version is the installed release, shown to the person, and is
// null until updated. Main decides; the page only shows and asks to restart.
export interface InstalledView {
  readonly updated: boolean;
  readonly version: string | null;
}

// The update family: the state, the person's click on Restart (main quits
// through its normal teardown and relaunches; nothing restarts without it),
// and the event main sends when the state changes.
export interface DesktopUpdateBridge {
  updateState(): Promise<InstalledView>;
  updateRestart(): Promise<void>;
  onUpdateState(listener: (view: InstalledView) => void): Unsubscribe;
}

// Whether a newer desktop release is on GitHub (issue #2905, phase 0 of the
// desktop updates, docs/design/desktop-updates.md §8.1). Main checks and
// decides; every tag here passed main's release-tag check, and the page shows
// it as text only.
//   - off: the check is turned off in settings, or this is a test build;
//   - unknown: not checked yet, or the check failed (never "up to date");
//   - current: the last check found nothing newer than this app;
//   - available: newest is the newest release newer than this app (a
//     pre-release only for a pre-release app), or null; server is the release
//     matching the active server's version, when that tag is in GitHub's list
//     and newer than this app, else null; at least one of the two is a tag.
//     The server's match never stands in for newest. show is false while a
//     call or a screen share is on, or after the person dismissed it.
export type UpgradeView =
  | { readonly status: 'off' | 'unknown' | 'current' }
  | { readonly status: 'available'; readonly newest: string | null; readonly server: string | null; readonly show: boolean };

// The upgrade family: verbs only. Main builds every address, from a fixed
// GitHub prefix and a tag of its own list; no function takes a tag or a URL.
// upgradeOpen opens the newest release's page; upgradeOpenServer the page of
// the release matching the active server, or the releases list when there is
// none; upgradeDismiss hides the notice until a newer release appears. All
// three need the person's click. (No name says "release": IPC names are
// checked never to, since the talk key's press and release never cross.)
export interface DesktopUpgradeBridge {
  upgradeState(): Promise<UpgradeView>;
  upgradeOpen(): Promise<void>;
  upgradeOpenServer(): Promise<void>;
  upgradeDismiss(): Promise<void>;
  onUpgradeState(listener: (view: UpgradeView) => void): Unsubscribe;
}

// The diagnostics bundle (issue #2084): the build versions and recent
// diagnostic events. Main holds the preview text by ID. Save takes that ID
// after the person's own input and the native dialog supplies the path.
export interface DiagnosticsPreview {
  readonly id: string;
  readonly text: string;
}

export interface DesktopDiagnosticsBridge {
  diagnosticsPreview(): Promise<DiagnosticsPreview | null>;
  diagnosticsSave(id: string): Promise<SaveOutcome>;
}

// The object the preload exposes: the bridge, the voice family, the settings,
// the companion, the invite family, the update family and main's word that
// the profiles changed. Still no press, release, gate or transmit function in any.
export type ExposedDesktopBridge = ConchDesktopBridge &
  DesktopAvatarBridge &
  DesktopVoiceBridge &
  DesktopSettingsBridge &
  DesktopCompanionBridge &
  DesktopInviteBridge &
  DesktopUpdateBridge &
  DesktopUpgradeBridge &
  DesktopShareSoundBridge &
  DesktopDiagnosticsBridge &
  DesktopProfilesEventsBridge;
