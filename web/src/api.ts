import { voicePreferencesV1, type VoicePreferencesV1, disablePrincipalResponseV1, listChannelBansResponseV1, listChannelVoiceMutesResponseV1, listBlocksResponseV1, type ListBlocksResponseV1, blockV1, channelNotificationsV1, listChannelNotificationsResponseV1, type PatchChannelNotificationsRequestV1, messageV2, revokeIssuedResponseV1, type DisablePrincipalResponseV1, type RevokeIssuedResponseV1, messageRemovedV1, type MessageRemovedV1 } from './schema/generated';
import { claimMemberLinkRequestResponseV1, memberLinkRequestListV1, memberLinkRequestV1, type ClaimMemberLinkRequestResponseV1, type CreateMemberLinkRequestRequestV1, type MemberLinkRequestListV1, type MemberLinkRequestV1 } from './schema/generated';
import { listPendingNotificationsResponseV2, type ListChannelNotificationsResponseV1, type ListPendingNotificationsResponseV2 } from './schema/generated';
import { agentScopeRequestListV1, agentScopeRequestV1, type AgentScopeRequestListV1, type AgentScopeRequestV1, type PermissionAuditCategory, type PermissionAuditPageV1 } from './schema/generated';
import { listChannelNoticesResponseV1, type ChannelNoticeV1 } from './schema/generated';
import type { TypingRequestV1 } from './schema/generated';
import type { TypingAnswer, TypingDraft } from './typing';
import { permissionWhyResponseV1, type PermissionWhyAction, type PermissionWhyResponseV1 } from './schema/generated';
import { permissionAuditPageV1, permissionsDryRunResponseV1, principalBrakeDryRunResponseV1, temporaryRoomSettingsV1, type PermissionAuditActivityV1, type PermissionsDryRunResponseV1, type PrincipalBrakeDryRunResponseV1, type PutTemporaryRoomSettingsRequestV1, type TemporaryRoomSettingsV1 } from './schema/permission';
import { listOwnPushRegistrationsResponseV1, notificationPreferencesV1, pushConfigV1, pushRegistrationV1, type CreatePushRegistrationRequestV1, type NotificationPreferencesV1, type PushConfigV1, type PushRegistrationV1, type PutNotificationPreferencesRequestV1 } from './schema/generated';
import {
  listRecoveryRequestsResponseV1,
  recoveryCodeSetV1,
  recoveryCodeStatusV1,
  type RecoveryCodeSetV1,
  type RecoveryCodeStatusV1,
  type RedeemRecoveryCodeRequestV1,
  recoveryInstructionsV1,
  requestPasswordRecoveryResponseV1,
  type PutRecoveryInstructionsRequestV1,
  type RecoveryInstructionsV1,
  type RecoveryRequestV1,
  type RequestPasswordRecoveryV1,
} from './schema/generated';
import { defaultShareQuality, type SettledQuality, type ShareQuality } from './voice/share';
// The only module that holds the credential in use, and the only one that
// asks conchd anything. Where the token lives depends on whose it is (issue
// #439, decision O1). A member's lasts: it is kept so that it survives closing
// the browser and every tab of the origin shares it, until it is signed out or
// stops working. An operator's stays with the one tab that agreed to use it
// (decision D2, kept for operators). A temporary guest's is kept for its one
// tab too (issue #713, ADR-009 D2): a refresh keeps the visit, another tab or
// another browser does not have it, and it is never kept to last. Closing a
// tab is no reliable end of a visit (a browser may restore its tabs, storage
// and all): End visit is, and the server's expiry bounds the rest.
//
// Where it is kept, and how a request reaches conchd, belong to the platform
// (src/platform, issue #770): the browser's is src/platform/browser, which
// alone touches web storage, fetch and WebSocket; every request is a call of
// the operation table (src/platform/operations.ts). The token is sent only as
// the Authorization header, and never put in a URL, a log call, the DOM or an
// error: a failure is reported as a kind, never with the request in it.
import { listActivityResponseV1, type AgentActivityV1 } from './schema/activity';
import {
  createHookResponse,
  hidePrincipalResponseV1,
  listPrincipalsResponseV1,
  roleChangeResponseV1,
  voicePermissionResponseV1,
  type CreateHookRequest,
  type HidePrincipalResponseV1,
  type InvitePermissionRequestV1,
  type RoleChangeRequestV1,
  type RoleChangeResponseV1,
  type UploadStorageV1,
  type VoicePermissionRequestV1,
  type VoicePermissionResponseV1,
} from './schema/admin';
import { createCredentialResponseV1, createPrincipalResponse, listOwnCredentialsResponseV1, revokeAllCredentialsResponseV1, type CreateCredentialRequestV1, type CreatePrincipalRequest, type OwnCredentialV1 } from './schema/credential';
import {
  getAgentManifestResponseV1,
  putAgentManifestResponseV1,
  type AgentManifestV1,
  type PutAgentManifestRequestV1,
  type PutAgentManifestResponseV1,
} from './schema/admin';
import { getApprovalResponseV1, listApprovalsResponseV1, type ApprovalV1, type CastDecisionRequestV1, type GetApprovalResponseV1 } from './schema/approval';
import { errorV0, type ErrorV0 } from './schema/error';
import {
  loginResponseV1,
  passwordUpdatedResponseV1,
  reauthResponseV1,
  redeemSetupTokenResponseV1,
  removeTOTPResponseV1,
  totpEnrollmentV1,
  type AuthStateV1,
  type ChangePasswordRequestV1,
  type ConfirmTOTPRequestV1,
  type RemoveTOTPRequestV1,
  type RemoveTOTPResponseV1,
  type LoginRequestV1,
  type PasswordUpdatedResponseV1,
  type ReauthRequestV1,
  type ReauthResponseV1,
  type RedeemSetupTokenRequestV1,
  type ResetPasswordRequestV1,
  type SetPasswordRequestV1,
  type TOTPEnrollmentV1,
  type TOTPLoginRequestV1,
} from './schema/auth';
import {
  convertGuestResponseV1,
  endGuestsResponseV1,
  joinAccountResponseV1,
  joinInfoV1,
  joinSettingsResponseV1,
  listGuestsResponseV1,
  type ConvertGuestRequestV1,
  type ConvertGuestResponseV1,
  type EndGuestsRequestV1,
  type EndGuestsResponseV1,
  type GuestAdminV1,
  type JoinAccountRequestV1,
  type JoinInfoV1,
  type JoinSettingsResponseV1,
  type PutJoinSettingsRequestV1,
} from './schema/guest';
import { health, type Health } from './schema/health';
import {
  inviteJoinersResponseV1,
  listInvitesResponseV2,
  permissionsResponseV1,
  type InviteJoinerV1,
  type InviteV2,
  type PermissionsResponseV1,
  type PermissionsSetupRequestV1,
  type PutPermissionsRequestV1,
} from './schema/permission';
import {
  createInviteResponseV2,
  disableJoinersResponseV1,
  invitePreviewV2,
  type CreateInviteRequestV2,
  type CreateInviteResponseV2,
  type DisableJoinersRequestV1,
  type DisableJoinersResponseV1,
  type InvitePreviewV2,
} from './schema/invite';
import {
  inviteSettingsV1,
  invitePreviewV1,
  listInvitesResponseV1,
  redeemInviteResponseV1,
  type InvitePreviewRequestV1,
  type InvitePreviewV1,
  type InviteSettingsV1,
  type InviteV1,
  type RedeemInviteRequestV2,
} from './schema/invite';
import { interventionV1, listInterventionsResponseV1, type CreateInterventionRequestV1, type InterventionV1 } from './schema/intervention';
import { listRunsResponseV1, runV1, type RunV1 } from './schema/run';
import { sessionRosterV1, type SessionRosterV1, sessionV1, type CreateSessionRequestV1, type SessionV1 } from './schema/session';
import {
  channelMemberV1,
  channelDocV1,
  type ChannelDocV1,
  channelMembersV1,
  channelDirectoryResponseV1,
  createChannelResponseV1,
  joinChannelResponseV1,
  channelAuthorsResponseV1,
  listChannelMembersResponseV1,
  listChannelsResponse,
  renameChannelResponseV1,
  channelSettingsResponseV1,
  setChannelTopicResponseV1,
  type AddChannelMemberRequestV1,
  type ChannelAuthorV1,
  type ChannelMemberV1,
  type ChannelMembersV1,
  type ChannelV0,
  type ChannelListingV1,
  type CreateChannelRequestV1,
  type JoinChannelRequestV1,
  type JoinChannelResponseV1,
  type ChannelVisibility,
  type PutChannelMemberRequestV1,
  type RenameChannelRequestV1,
  type ChannelSettingsRequestV1,
  type ChannelSettingsResponseV1,
  type SetChannelTopicRequestV1,
} from './schema/channel';
import { fileAttachmentPayloadSchema, fileV1, type FileAttachmentV1, type FileV1 } from './schema/file';
import {
  editMessageResponseV1,
  listMessageRevisionsResponseV1,
  listMessagesResponseV2,
  postMessageResponseV2,
  searchMessagesResponseV2,
  type Audience,
  type EditMessageRequestV1,
  type EditMessageResponseV1,
  type ListMessagesResponseV2,
  type MessageRevisionV1,
  type MessageV2,
  type Payload,
  type PostMessageRequestV2,
  type SearchMessagesResponseV2,
} from './schema/message';
import { listNetsResponseV1, type NetV1 } from './schema/net';
import {
  createSignInLinkResponseV1,
  listAccountNoticesResponseV1,
  listOwnSignInLinksResponseV1,
  redeemSignInLinkResponseV1,
  signInLinkPreviewV1,
  type AccountNoticeV1,
  type CreateDeviceLinkRequestV1,
  type CreateSignInLinkRequestV1,
  type CreateSignInLinkResponseV1,
  type RedeemSignInLinkRequestV1,
  type SignInLinkPreviewRequestV1,
  type SignInLinkPreviewV1,
  type SignInLinkPurpose,
  type SignInLinkV1,
} from './schema/signin';
import { reactionSummaryV1, reactionSummariesResponseV1, listReactorsResponseV1, DEFAULT_REACTOR_LIMIT, MAX_REACTION_BATCH_MESSAGES, type ReactionSummaryV1, type ReactionSummariesResponseV1, type ListReactorsResponseV1 } from './schema/reaction';
import { listReadStateResponseV1, readStateV1, type MarkReadRequestV1, type ReadStateV1 } from './schema/readstate';
import {
  AVATAR_MEDIA_TYPE,
  MAX_AVATAR_UPLOAD_BYTES,
  principalAvatarV1,
  renamePrincipalResponseV1,
  serverMembersResponseV1,
  whoAmIResponseV1,
  type PrincipalAvatarV1,
  type PrincipalV0,
  type ServerMemberV1,
  type ServerMembersResponseV1,
  type RenamePrincipalRequestV1,
  type RenamePrincipalResponseV1,
  type WhoAmIResponseV1,
} from './schema/principal';
import { wsTicketV1, type WSTicketV1 } from './schema/ticket';
import {
  voiceCameraV1,
  voiceCompanionResponseV1,
  voiceOccupancyV1,
  voicePresenceV2,
  voicePresenceV2Schema,
  voicePresenceV3,
  voicePresenceV3Schema,
  voiceSessionResponseV1,
  voiceShareV1,
  voiceShareV2,
  voiceShareV3,
  type VoiceCameraV1,
  type VoiceCompanionRequestV1,
  type VoiceCompanionResponseV1,
  type VoiceOccupancyV1,
  type VoicePresenceV2,
  type VoiceSessionRequestV1,
  type VoiceSessionResponseV1,
  type VoiceShareRequestV2,
  type VoiceShareV1,
  type VoiceShareV2,
  type VoiceShareV3,
  type VoiceTransmitReportV1,
  type VoicePresenceStateV1,
  type VoiceTransmitState,
} from './schema/voice';
import {
  createProblemReportResponseV1,
  listProblemReportsResponseV1,
  problemReportV1,
  type CreateProblemReportRequestV1,
  type CreateProblemReportResponseV1,
  type DiagnosticSocket,
  type ProblemReportSummaryV1,
  type ProblemReportV1,
  type UpdateProblemReportRequestV1,
} from './schema/report';
import { fromServer, type Validator } from './schema/validate';
import { call, documentTag, fileQuery, ifMatchCall, isOperationServed, operations, previewCall, queryOf, type Call, type OperationId, type Params } from './platform/operations';
import { previewResponseV1, type PreviewResponseV1 } from './schema/preview';
import { platform } from './platform';
import { withRequestDeadline } from './requestDeadline';
import type { FeedConnection, Held, Place, PushSubscriptionTarget } from './platform/types';
import type { FeedSocket, OpenSocket, SocketEvents } from './state/feed';
import { channelNotFound, type ChannelTarget } from './channelTarget';
import { forget as forgetDiagnostics, record } from './diagnostics';
import { visitOf } from './guestName';
import { memberSession, operatorSession } from './state/auth';
import { appearanceAccents, appearanceDensities, appearanceThemes, defaultAppearance, type AppearancePreferences } from './appearance';

// Why a call failed. unauthorized is a 401: the server does not accept the
// credential. network means no answer at all: a write may have been done all
// the same. The ways in count one cut off before its end as that too (see
// readBody). invalid is any other reply
// (another status, or a body that is not the schema's shape); when the server
// refused with an error document, code is its code (run_not_found, say).
export type ApiFailure = 'unauthorized' | 'network' | 'invalid';

export type ApiResult<T> =
  // tag is the document's ETag, of a tagged read (platform/operations.ts).
  | { readonly ok: true; readonly value: T; readonly tag?: string }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string; readonly permission?: string; readonly retryAfter?: number };

// Where a credential is kept is the platform's (platform.credentials): 'tab'
// is this tab alone, for an operator's and a guest's; 'lasting' is every tab
// of the origin until it is signed out, for a member's. A Held is the
// credential this tab uses, and where it was found, so that what drops it
// drops it from there.

// An operator credential that checked out but that the person has not yet
// agreed to use in this browser (ADR-007). It is kept in memory only, so a
// reload during the warning starts again at sign-in.
let pending: string | null = null;

// The credential this page signed in with: set by signIn (a member's),
// continueAsOperator and restore, and cleared by the sign-outs and by any 401.
// Every call sends this one and no other. Storage is only where it is kept: if
// another tab replaces or removes it there, the page is no longer signed in,
// and a call never falls through to whatever else is stored, which could be
// another person's credential under this page's name.
let pinned: Held | null = null;
let signInVersion = 0;

// A write that replaces the credential it is sent with (a password write
// rotates it; a guest's conversion makes it a member's) races every other
// call sent with that credential: the server revokes it as it answers, so a
// call already out with it, or sent before the answer is read, comes back 401
// although the person is still signed in, with the new one (issue #1000).
//
// replacing holds, by the credential being replaced, when its write has been
// answered and the new credential kept (or not). replaced holds the
// credentials this page has replaced so, since it last signed in: a 401 for
// one of them is sent again with the credential pinned now, which is the
// same person's. Every other way the pin changes (a sign-in, a sign-out, a
// 401) empties it, so a call is never sent again as someone else.
const replacing = new Map<string, Promise<void>>();
// When each change in replacing began (performance.now(), monotonic: a clock
// step or a resume cannot skip or stretch the wait). readyToSend measures its bound from
// here, not from the request, so a change that never answers is waited for
// once in all and not once by every DM request (issue #2317).
const replacingSince = new Map<string, number>();
const replaced = new Set<string>();

// The writes that replace the credential in force (a password change among
// them) that are out now. The server revokes the old credential as it
// answers, which closes every socket opened with it (1008) and ends its
// session, and a ticket, a whoami or a presence read that follows from those
// closes, asked for with it, is a request known to fail: the browser logs it
// as an error whatever the page does with the answer (issue #1084). So while
// one is out, no socket is opened (connect waits, and then asks for its ticket
// with the credential the write left, the new one), and a socket closed 1008
// by the replacement is told to its owner as lost, not refused, since an
// owner's answer to a refusal is to ask the server who it is, and why, with
// the credential that was just revoked.
// A hold is dropped when its write is answered or after replacingWait,
// whichever is first, so a write that never answers does not hold the page up.
const requestHolds = new Set<Promise<void>>();

// The reason conchd gives when it closes a socket (1008) because the
// credential it was opened with has been revoked.
const credentialInvalid = 'credential no longer valid';

// A write that may replace this page's credential is about to be sent
// ('begin'), and it has been answered ('end'; rotated says the page now holds
// the new credential, so what was made with the old one is gone). A write not
// answered by replacingWait ends with rotated false ('end' for the same id),
// and, should it answer later with a new credential, ends again with late
// true. Each write has its own id. The browser's own session listens: it is
// the one thing the old credential's revocation ends on the server, and its
// events socket would otherwise be opened again for it, refused 404 (issue
// #1084).
export type ReplacingEvent =
  | { readonly phase: 'begin'; readonly id: number }
  | { readonly phase: 'end'; readonly id: number; readonly rotated: boolean; readonly late: boolean };

let replacingIds = 0;

const replacingListeners = new Set<(event: ReplacingEvent) => void>();

// onCredentialReplacing calls listener for each ReplacingEvent, and returns
// the function that stops it.
export function onCredentialReplacing(listener: (event: ReplacingEvent) => void): () => void {
  replacingListeners.add(listener);
  return () => {
    replacingListeners.delete(listener);
  };
}

function tellReplacing(event: ReplacingEvent): void {
  for (const listener of [...replacingListeners]) listener(event);
}

// holdSockets resolves once no replacing write is out (a hold that has waited
// replacingWait is dropped, see whileReplacing).
async function holdSockets(): Promise<void> {
  while (requestHolds.size > 0) await Promise.all([...requestHolds]);
}

// pin sets the credential this page signs in with, as a new sign-in (or none).
function pin(held: Held | null): void {
  pinned = held;
  signInVersion++;
  replaced.clear();
  // A sign-in that is over lets go of what waited on a change of its credential.
  for (const release of [...pinWatchers]) release();
}

// What waits for a credential replacement (readyToSend) and is to be let go
// when the pinned credential changes by anything but a rotation.
const pinWatchers = new Set<() => void>();

// rotate pins next in the place of from, which the server has revoked: the
// same sign-in, under a new credential.
function rotate(from: Held, next: Held): void {
  pinned = next;
  replaced.add(from.token);
}

// whileReplacing runs work, a write that may replace from, so that a 401 for
// from meanwhile waits for its answer (see settleRefusal). It is in force
// before work sends anything.
function whileReplacing<T>(from: Held | null, work: () => Promise<T>): Promise<T> {
  if (from === null) return work();
  // No socket is opened until the write is answered (see requestHolds), and
  // what holds a session of the old credential is told to let go of it
  // first (see onCredentialReplacing).
  let release = (): void => undefined;
  const hold = new Promise<void>((resolve) => {
    release = resolve;
  });
  const id = ++replacingIds;
  let expired = false;
  let answered = false;
  // Not answered in time: the hold is dropped and the listeners told, so the
  // page's sockets and session go on with what they have.
  const timer = setTimeout(() => {
    if (answered) return;
    expired = true;
    requestHolds.delete(hold);
    release();
    tellReplacing({ phase: 'end', id, rotated: false, late: false });
  }, replacingWait);
  requestHolds.add(hold);
  tellReplacing({ phase: 'begin', id });
  const done = Promise.resolve().then(work);
  void done
    .then(
      () => undefined,
      () => undefined,
    )
    .then(() => {
      answered = true;
      clearTimeout(timer);
      const rotated = replaced.has(from.token);
      // Let go first: a listener that reads at once is not held by this write.
      requestHolds.delete(hold);
      release();
      if (!expired) tellReplacing({ phase: 'end', id, rotated, late: false });
      else if (rotated) tellReplacing({ phase: 'end', id, rotated, late: true });
    });
  const settled = done.then(
    () => undefined,
    () => undefined,
  );
  replacing.set(from.token, settled);
  replacingSince.set(from.token, performance.now());
  void settled.then(() => {
    if (replacing.get(from.token) === settled) {
      replacing.delete(from.token);
      replacingSince.delete(from.token);
    }
  });
  return done;
}

// settleRefusal decides what a 401 for a call sent with held means. A write
// replacing held is waited for first, unless wait is false: the write's own
// requests, and the proof it may ask for, never wait for themselves. Then:
// held still the pinned credential (or none pinned) is a credential refused,
// so it is forgotten and the page signs out (null); held replaced by the
// credential pinned now is the same person, who is to be asked again with it;
// held from a sign-in that is over is 'stale': no answer for this page, and
// never a sign-out of the one now signed in.
async function settleRefusal(held: Held, wait: boolean): Promise<Held | 'stale' | null> {
  const change = wait ? replacing.get(held.token) : undefined;
  if (change !== undefined) await within(change, replacingWait);
  const now = current();
  if (now === null || now.token === held.token) {
    forget(held);
    return null;
  }
  return replaced.has(held.token) ? now : 'stale';
}

// How many times a call is sent again after a 401 for a credential since
// replaced: once per replacement, and never without end.
const resends = 3;

// How long a 401 waits for a replacement before it is settled as it stands:
// a change held up (an answer that never comes, a proof the person never
// gives) does not hold every refused call up with it.
const replacingWait = 30_000;

// within resolves when change does, or after ms, whichever is first.
function within(change: Promise<void>, ms: number): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<void>((resolve) => {
    timer = setTimeout(resolve, ms);
  });
  return Promise.race([change, late]).finally(() => {
    clearTimeout(timer);
  });
}

// unchecked is the credential restore found stored but could not check (the
// server did not answer): neither pinned nor dropped. Only it may be forgotten
// by forgetStored, and only while it is still the one stored (issue #469).
let unchecked: Held | null = null;

// stillStored says whether held is still the credential stored at its place.
function stillStored(held: Held): boolean {
  return platform.credentials.isStored(held);
}

// current is the pinned credential while it is still the one stored at its
// place, else nothing (and the pin is cleared).
function current(): Held | null {
  const held = pinned;
  if (held === null) return null;
  // A storage that refuses the read is as good as gone.
  if (stillStored(held)) return held;
  pin(null);
  return null;
}

// guardSignIn lets delayed work check that the same sign-in is still in
// force, including after another tab changes storage. A rotation keeps it.
export function guardSignIn(): () => boolean {
  const version = signInVersion;
  return () => version === signInVersion && pinned !== null && stillStored(pinned);
}

// forget drops the credential held, from memory and from its storage. The
// diagnostic ring goes with it: the session it describes is over, and the next
// person to sign in on this browser must not report the last one's events.
function forget(held: Held): void {
  // A warning that waited on this credential has nothing left to continue.
  if (pending === held.token) pending = null;
  if (pinned?.token === held.token && pinned.place === held.place) pin(null);
  platform.credentials.drop(held);
  forgetDiagnostics();
}

// refusalCode is the code of the error document a refusal carries, or none.
async function refusalCode(res: Response): Promise<string | undefined> {
  return (await refusal(res))?.code;
}

async function refusal(res: Response): Promise<ErrorV0 | undefined> {
  try {
    const body: unknown = await res.json();
    if (fromServer(errorV0)(body).length === 0) return body as ErrorV0;
  } catch {
    // No document, or not one.
  }
  return undefined;
}

// Diagnostics (issue #446). Every call that fails is noted in the page's
// diagnostic ring (diagnostics.ts) by its status, the server's error code and
// the X-Request-Id of the answer, which the operator can find in conchd's log.
// Never the path, which can name a channel, nor anything the call sent.

// noteNoAnswer notes a call that got no answer at all.
function noteNoAnswer(): void {
  record({ kind: 'http_failure', status: 0, error: 'network' });
}

// noteRefusal notes an answer that was not a success. The body is read from a
// copy, so the caller can still read it.
async function noteRefusal(res: Response): Promise<void> {
  let code: string | undefined;
  try {
    const body: unknown = await res.clone().json();
    if (fromServer(errorV0)(body).length === 0) code = (body as { code: string }).code;
  } catch {
    // No document, or not one.
  }
  record({ kind: 'http_failure', status: res.status, requestId: res.headers.get('X-Request-Id'), ...(code === undefined ? {} : { error: code }) });
}

// discard reads an answer's body to its end and drops it, for a call whose
// answer is its status alone. Chromium hands even a 204 a body, and logs a
// request whose body is left unread, or is cancelled, as failed
// (net::ERR_ABORTED) once the response is let go; read to the end, it is a
// request finished (issues #595, #622). sendAs does this for every 204, so a
// call added later cannot forget. A body that cannot be read changes nothing:
// the status was the answer.
async function discard(res: Response): Promise<void> {
  try {
    await res.arrayBuffer();
  } catch {
    // Read or not, the status stands.
  }
}

async function refused(res: Response): Promise<{ readonly ok: false; readonly failure: 'invalid'; readonly code?: string; readonly permission?: string }> {
  let doc: ErrorV0 | undefined;
  try {
    const body: unknown = await res.json();
    if (errorV0(body).length === 0) doc = body as ErrorV0;
  } catch {
    // No document, or not one.
  }
  return { ok: false, failure: 'invalid', ...(doc === undefined ? {} : { code: doc.code }), ...(doc?.permission === undefined ? {} : { permission: doc.permission }) };
}

// withStatus preserves a refusal's HTTP status for a reader that treats one
// status as final, without changing the shape of other calls' answers (#1562).
async function get<T>(request: Call, token: string, check: Validator<T>, withStatus = false, signal?: AbortSignal): Promise<ApiResult<T>> {
  let res: Response;
  try {
    res = await platform.http.get(request, token, signal);
  } catch {
    if (!signal?.aborted) noteNoAnswer();
    return { ok: false, failure: 'network' };
  }
  if (signal?.aborted) return { ok: false, failure: 'network' };
  if (!res.ok) await noteRefusal(res);
  if (res.status === 401) return { ok: false, failure: 'unauthorized' };
  if (!res.ok) {
    if (request.op === 'readReactions' && res.status === 404) {
      const code = await refusalCode(res.clone());
      if (code === undefined) return { ok: false, failure: 'invalid', code: 'reactions_unsupported' };
    }
    const failure = await refused(res);
    return withStatus ? { ...failure, status: res.status } : failure;
  }
  let body: unknown;
  try {
    body = await res.json();
  } catch {
    return { ok: false, failure: 'invalid' };
  }
  if (fromServer(check)(body).length > 0) return { ok: false, failure: 'invalid' };
  const tag = operations[request.op].tagged === true ? documentTag(res.headers.get('ETag')) : undefined;
  return { ok: true, value: body as T, ...(tag === undefined ? {} : { tag }) };
}

// authed is every call made with the signed-in credential: it takes the pinned
// token, makes the request and, on a 401, drops the token, so "a 401 anywhere
// signs out" holds for every call added here without each one remembering it.
// A 401 for a credential this page has since replaced is not a sign-out: the
// call is asked again with the new one (settleRefusal, issue #1000).
// signIn and restore are the calls that do not use it: they check a candidate.
async function authed<T>(request: Call, check: Validator<T>, withStatus = false, signal?: AbortSignal): Promise<ApiResult<T>> {
  let held = current();
  if (held === null) return { ok: false, failure: 'unauthorized' };
  for (let sent = 0; sent < resends; sent++) {
    if (signal?.aborted) break;
    const result = await get(request, held.token, check, withStatus, signal);
    if (signal?.aborted) break;
    if (result.ok || result.failure !== 'unauthorized') return result;
    const next = await settleRefusal(held, true);
    if (next === null) return result;
    if (next === 'stale') break;
    held = next;
  }
  return { ok: false, failure: 'network' };
}

// authedSend is the writing sibling of authed: the stored credential, a JSON
// body (or none), and on a 401 the token dropped. It hands back the response
// itself, because a write must tell "no answer" from "answered no". keepalive
// lets the request outlive the page, for the one sent as the page goes away.
type PostReply =
  | { readonly kind: 'reply'; readonly res: Response }
  | { readonly kind: 'none' }
  | { readonly kind: 'unauthorized' };

// What a write sent with a credential gave, before it is a PostReply:
// replaced is a 401 for a credential this page has since replaced by `by`,
// the same person's (settleRefusal); the server did nothing, since a 401
// comes before a route acts.
type Sent = PostReply | { readonly kind: 'replaced'; readonly by: Held };

//
// A write the server answers 403 reauth_required (design §5.3: it needs a
// recent proof of the password, and an operator's code) is sent once more
// after the page has asked for that proof (onReauthRequired), with the same
// body: the refusal comes before the route does anything, so the second
// send is the first that acts. Once, never more: a second reauth_required
// is the caller's answer, so a server that keeps asking gets one question,
// not one after another (the CLI's rule, #715). Cancelled, the first answer
// stands.
//
// A 401 for a credential since replaced (a password changed meanwhile) is
// sent again with the new one, as authed's is.
async function authedSend(request: Call, body?: unknown, keepalive = false, signal?: AbortSignal): Promise<PostReply> {
  let held = current();
  if (held === null) return { kind: 'unauthorized' };
  for (let sent = 0; sent < resends; sent++) {
    if (signal?.aborted) break;
    const reply = await sendProving(held, request, body, keepalive, signal);
    if (reply.kind !== 'replaced') return reply;
    // A write that replaces the credential carries a proof made for the
    // one it was sent with (the current password, a one-use code): sent
    // again with another, it would be a wrong password counted against the
    // person. No answer for this one; they can try again.
    if (replacingOps.has(request.op)) return { kind: 'none' };
    held = reply.by;
  }
  return { kind: 'none' };
}

// sendProving is one send of authedSend's with held, and the one more after
// a proof the server asked for.
async function sendProving(held: Held, request: Call, body?: unknown, keepalive = false, signal?: AbortSignal): Promise<Sent> {
  const reply = await sendWith(held, request, body, keepalive, signal);
  if (reply.kind !== 'reply' || reply.res.status !== 403 || askReauth === null) return reply;
  if ((await refusalCode(reply.res.clone())) !== reauthRequired) return reply;
  if (signal?.aborted) return { kind: 'none' };
  if (!(await proveAgain())) return reply;
  if (signal?.aborted) return { kind: 'none' };
  const again = current();
  if (again === null) return { kind: 'unauthorized' };
  return sendWith(again, request, body, keepalive, signal);
}

// The server's codes the module acts on itself.
const authFailed = 'auth_failed';

// The routes that take a password or a code with a working credential, and
// answer a wrong one 401 auth_failed (see sendAs), are the table's secret ones.
const reauthRequired = 'reauth_required';

// How the page asks the person to prove who they are again (issue #714): it
// shows the question, sends the proof with reauth, and resolves to whether a
// proof now stands. Set by the signed-in page, cleared when it goes.
export type ReauthAsk = () => Promise<boolean>;
let askReauth: ReauthAsk | null = null;
// The question being asked: calls refused together share one.
let asking: Promise<boolean> | null = null;

// onReauthRequired sets how the page asks, or with null stops it asking: a
// call then answered reauth_required is handed back as it came.
export function onReauthRequired(ask: ReauthAsk | null): void {
  askReauth = ask;
}

function proveAgain(): Promise<boolean> {
  const ask = askReauth;
  if (ask === null) return Promise.resolve(false);
  asking ??= ask().finally(() => {
    asking = null;
  });
  return asking;
}

// sendAs is authedSend with the credential already taken, for the sign-outs,
// which must drop the very credential they revoked. It is never sent again
// with another credential: a 401 for one since replaced, or from a sign-in
// that is over, is no answer for this page (settleRefusal), not a sign-out.
async function sendAs(held: Held, request: Call, body?: unknown, keepalive = false, signal?: AbortSignal): Promise<PostReply> {
  const reply = await sendWith(held, request, body, keepalive, signal);
  return reply.kind === 'replaced' ? { kind: 'none' } : reply;
}

// The writes that replace the credential they are sent with, and the proof
// one may ask for on the way (reauth): a 401 for theirs never waits for the
// replacement, which is waiting for them (see whileReplacing), and is never
// sent again with another credential (see authedSend).
const replacingOps: ReadonlySet<OperationId> = new Set<OperationId>(['changePassword', 'setPassword', 'convertGuest', 'reauth']);

// sendWith sends a write with held and reads a 401 as settleRefusal does.
async function sendWith(held: Held, request: Call, body?: unknown, keepalive = false, signal?: AbortSignal): Promise<Sent> {
  let res: Response;
  try {
    res = await platform.http.send(request, held.token, { body, keepalive, ...(signal === undefined ? {} : { signal }) });
  } catch {
    // A request its caller gave up on (a transmit report past its use) is
    // not a failure of the server's.
    if (signal?.aborted !== true) noteNoAnswer();
    return { kind: 'none' };
  }
  if (!res.ok) await noteRefusal(res);
  if (signal?.aborted) return { kind: 'none' };
  // A 401 auth_failed is a password or a code that is not right, presented
  // to a route that takes one (a re-authentication, a password change, an
  // authenticator's confirmation; issue #714): the credential still works,
  // and the caller says what was wrong. Only those routes are believed when
  // they say so (secretRoutes); every other 401, auth_failed or not, is the
  // credential refused, which signs out.
  if (res.status === 401 && !(operations[request.op].secret === true && (await refusalCode(res.clone())) === authFailed)) {
    const next = await settleRefusal(held, !replacingOps.has(request.op));
    if (next === null) return { kind: 'unauthorized' };
    return next === 'stale' ? { kind: 'none' } : { kind: 'replaced', by: next };
  }
  // A 204 is a status alone by definition (sign-outs, closes, a transmit
  // report): read it out here so no caller has to remember to (issue #622).
  if (res.status === 204) await discard(res);
  return { kind: 'reply', res };
}

const authedPost = (request: Call, body?: unknown) => authedSend(request, body);

// The version of the server this page was first served by; see clientVersion.
let pageVersion: string | null = null;

// serverVersion reads the server's build version from GET /healthz, which
// needs no credential. It is null when the server cannot be reached or does not
// answer with a health document. A degraded server (503) still names its
// version, so the status is not looked at.
export async function serverVersion(): Promise<string | null> {
  return (await serverHealth())?.version ?? null;
}

// What the page uses from /healthz: the version, whether this is a temporary
// server (ADR-011), whether it advertises a download page, and whether its
// operators sign in like members (operators_as_members, issue #3093).
export interface ServerHealth {
  readonly version: string;
  readonly temporary: boolean;
  readonly downloadPage: boolean;
  readonly operatorsAsMembers?: boolean;
}

// serverHealth reads GET /healthz; null when the server cannot be reached or
// does not answer with a health document.
export async function serverHealth(): Promise<ServerHealth | null> {
  try {
    const res = await platform.http.health(call('health'));
    const body: unknown = await res.json();
    if (fromServer(health)(body).length > 0) return null;
    const { version, server_mode: mode, download_page: downloadPage, operators_as_members: asMembers } = body as Health;
    pageVersion ??= version;
    return { version, temporary: mode === 'temporary', downloadPage: downloadPage === true, operatorsAsMembers: asMembers === true };
  } catch {
    return null;
  }
}

// clientVersion is the page's own build: the version the first serverVersion
// read. A report sends it as the client's version, and the server adds its
// own, which differs when the server was upgraded under an open page.
export function clientVersion(): string | null {
  return pageVersion;
}

// hasToken says whether this tab has a credential from an earlier load: its
// own, or a member's lasting one.
export function hasToken(): boolean {
  return platform.credentials.read() !== null;
}

// signIn checks a credential with GET /v1/whoami. A member's is stored at
// once, to last. An operator's is held back until continueAsOperator, because
// a browser is not the place for it. A rejected credential is stored nowhere.
//
// It is refused ('held') while this browser holds the sign-in restore could
// not check (the server was not reachable when the page loaded): signing in
// over it would overwrite a member's credential without revoking it, or sit
// under an operator's tab credential that the next load would prefer (issue
// #469); forgetStored ends that one first. A credential stored since this page
// looked (another tab signed in) is not this page's to replace or forget: the
// answer is 'stored', nothing is sent, and the page checks whose it is before
// it goes on (issue #3931).
export async function signIn(candidate: string): Promise<ApiResult<WhoAmIResponseV1> | { readonly ok: false; readonly failure: 'held' | 'stored' }> {
  if (unchecked !== null && !stillStored(unchecked)) unchecked = null;
  if (pending !== null || unchecked !== null) return { ok: false, failure: 'held' };
  if (hasToken()) return { ok: false, failure: 'stored' };
  pending = null;
  pin(null);
  const result = await get(call('whoami'), candidate, whoAmIResponseV1);
  if (!result.ok) return result;
  // A guest's credential pasted here stays with this tab, as a visit's does.
  const place: Place = visitOf(result.value) === null ? 'lasting' : 'tab';
  if (result.value.role === 'operator') {
    pending = candidate;
    return result;
  }
  const kept = platform.credentials.write(candidate, place);
  // localStorage is refused (blocked site data): signing in would not last
  // a reload, and the lobby could not call the API either.
  if (kept === null) return { ok: false, failure: 'invalid' };
  pin(kept);
  return result;
}

// continueAsOperator keeps the operator credential held by signIn, in this tab
// only.
export function continueAsOperator(): boolean {
  const token = pending;
  pending = null;
  const kept = token === null ? null : platform.credentials.write(token, 'tab');
  if (kept === null) return false;
  pin(kept);
  return true;
}

// asMemberSession says whether a stored or just-made operator sign-in is the
// operator's own, kept as a member's is (ADR-012 amendment, issue #3093): it
// has a member's credential's shape (memberSession) and /healthz says
// operators_as_members. The shape alone is not enough, because a script's
// credential with an expiry has it too (issue #3161); an unreachable /healthz
// is no. One answer decides both the place a sign-in is kept in and whether
// the page warns about it.
async function asMemberSession(who: WhoAmIResponseV1): Promise<boolean> {
  return who.role === 'operator' && memberSession(who) && (await serverHealth())?.operatorsAsMembers === true;
}

// keepPlaceOf is where a password sign-in is kept: to last, as a member's is,
// unless it is an operator's, which is this tab's alone (ADR-012). The one
// operator sign-in kept to last is one that asMemberSession says is a
// member's. A pasted operator credential never comes here; a code's session
// is kept to its tab unless it too is a member's (signInWithCode).
export function keepPlaceOf(who: WhoAmIResponseV1, asMember: boolean): Place {
  return who.role === 'operator' && !asMember ? 'tab' : 'lasting';
}

// What restore found: who the stored credential is, and whether it is an
// operator's that was kept to last, which must pass the warning first.
export interface Restored {
  readonly principal: WhoAmIResponseV1;
  readonly warn: boolean;
}

// restore checks the credential left by an earlier load: this tab's own, else
// the lasting one, and signs in with it. A 401 drops it. An operator's found
// in the lasting place is never kept there: it is taken out and held back for
// the operator warning, as signIn holds one. The one exception is a
// member-shaped sign-in (memberSession) on a server whose /healthz says
// operators_as_members: the shape alone is not enough, because a script's
// credential with an expiry has it too (issue #3161). A /healthz that cannot
// be reached, or that lacks the field, leaves the warning.
//
// signal ends a check the page no longer waits for (issue #3810: it asked
// again, or shows the sign-in form): a late answer then changes nothing, and
// the credential stays one that could not be checked, which signing in does
// not overwrite.
//
// meant, when given, says whether the person is who this page is for (issue
// #3931: another tab signed in while this one showed the sign-in page). If
// not, the answer is 'other' and nothing is taken up: the credential stays
// where it is, for the tab that stored it.
export async function restore(signal?: AbortSignal, meant?: (who: WhoAmIResponseV1) => boolean): Promise<ApiResult<Restored> | { readonly ok: false; readonly failure: 'other'; readonly principal: WhoAmIResponseV1 }> {
  pending = null;
  pin(null);
  let held = platform.credentials.read();
  unchecked = held;
  if (held === null) return { ok: false, failure: 'unauthorized' };
  // The status tells a server that failed from an answer that makes no sense.
  const result = await get(call('whoami'), held.token, whoAmIResponseV1, true, signal);
  if (signal?.aborted) return { ok: false, failure: 'network' };
  if (!result.ok) {
    if (result.failure === 'unauthorized') {
      platform.credentials.drop(held);
      unchecked = null;
      // Another tab may have signed that person out and someone else in while
      // this was asked. Nothing of this page's has ended then: the one kept
      // now is checked instead. On load (no meant) the answer stands.
      if (meant !== undefined && !stillStored(held) && hasToken()) return restore(signal, meant);
    }
    return result;
  }
  if (meant !== undefined && !meant(result.value)) {
    unchecked = null;
    return { ok: false, failure: 'other', principal: result.value };
  }
  const warn = held.place === 'lasting' && result.value.role === 'operator' && !(await asMemberSession(result.value));
  const visit = held.place === 'lasting' && visitOf(result.value) !== null;
  // A member made an operator keeps the sign-in, and its registration: but it
  // is no longer a lasting one, which is the only kind push is offered. Nor is
  // a visit's. It may take a while, so it comes before the last look at
  // signal: from there on nothing waits until the credential has its place.
  if (warn || visit) await forgetPush();
  if (signal?.aborted) return { ok: false, failure: 'network' };
  unchecked = null;
  if (warn) {
    platform.credentials.drop(held);
    pending = held.token;
    return { ok: true, value: { principal: result.value, warn: true } };
  }
  if (visit) {
    // A visit is never kept to last: found there, it is moved to this tab,
    // and the other tabs of the origin no longer have it.
    platform.credentials.drop(held);
    const moved: Held = { token: held.token, place: 'tab' };
    const kept = platform.credentials.write(moved.token, moved.place);
    if (kept === null) {
      // This tab cannot keep it either: it is revoked (if the server
      // answers) rather than left alive and kept nowhere.
      await sendAs(moved, call('logout'));
      return { ok: false, failure: 'unauthorized' };
    }
    held = kept;
  }
  pin(held);
  return { ok: true, value: { principal: result.value, warn: false } };
}

// whoAmI asks who the signed-in credential is, mid-session (after a socket was
// refused, say). Unlike restore it never picks a credential: it asks with the
// one this page signed in with, and a 401 drops it. A socket closed because
// a password change revoked the credential it was opened with asks this
// before the change's answer is read: the 401 for the old credential waits
// for it, and is asked again with the new one (issue #1000).
export function whoAmI(): Promise<ApiResult<WhoAmIResponseV1>> {
  return authed(call('whoami'), whoAmIResponseV1);
}

// A CredentialMark stands for the credential this page holds at one moment,
// without its secret: a question that names that credential keeps the mark,
// and the answer acts only while the page still holds the same one (issue
// #2706). A rotation pins a new credential, which has a mark of its own.
export type CredentialMark = { readonly credential: 'mark' };
const marks = new WeakMap<Held, CredentialMark>();

// credentialMark is the mark of the credential held now, or null for none.
export function credentialMark(): CredentialMark | null {
  const held = current();
  if (held === null) return null;
  let mark = marks.get(held);
  if (mark === undefined) {
    mark = Object.freeze({ credential: 'mark' as const });
    marks.set(held, mark);
  }
  return mark;
}

// credentialReplacing says whether a write that may replace this page's
// credential (a password change) is out and not yet answered. It changes
// only as onCredentialReplacing tells.
export function credentialReplacing(): boolean {
  return requestHolds.size > 0;
}

// credentialIsStill says whether the credential held now is the one marked,
// with no write out that may replace it. It answers at once: nothing waits
// on a replacement (issue #2706).
export function credentialIsStill(expected: CredentialMark): boolean {
  const held = current();
  return held !== null && marks.get(held) === expected && !credentialReplacing();
}

// signOut revokes the credential this tab uses (DELETE /v1/credentials/current)
// and then forgets it here, whatever the answer. It resolves to whether the
// server was told: true when it revoked the credential, when the credential
// was no longer valid anyway (401), or when none was stored; false when there
// was no answer or a refusal, and the credential may still work elsewhere.
export async function signOut(account?: number): Promise<boolean> {
  pending = null;
  const held = current();
  // This browser's background push ends first: its registration is the
  // credential's, and the request needs the credential that is revoked below.
  if (held !== null && held.place === 'lasting') {
    if (account !== undefined) await endPush(account, true);
    // What is left is another account's, or one nobody can name: under a
    // lasting credential, which is this origin's one, it is stale. Dropped here.
    await forgetPush();
  }
  pin(null);
  forgetDiagnostics();
  if (held === null) return true;
  const reply = await sendAs(held, call('logout'));
  platform.credentials.drop(held);
  // Again: the revoke itself may have been noted, and is the last session's.
  forgetDiagnostics();
  return reply.kind === 'unauthorized' || (reply.kind === 'reply' && reply.res.ok);
}

// signOutEverywhere revokes every credential of the signed-in principal
// (POST /v1/principals/{id}/credentials/revoke-all), so every browser and
// client signed in as them is refused on its next request, and then forgets
// the credential here. The value is how many were revoked, or null when the
// answer was a success without a readable count. On any failure nothing is
// forgotten: the person is still signed in here, and can try again.
export async function signOutEverywhere(principal: number): Promise<ApiResult<number | null>> {
  pending = null;
  const held = current();
  if (held === null) return { ok: false, failure: 'unauthorized' };
  const reply = await sendAs(held, call('revokeAll', { principal }));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  // A success: the credentials are revoked, this one with them, whatever the
  // body turns out to be. Their registrations ended with them; what this
  // browser holds of its own goes too.
  await forgetPush(principal);
  forget(held);
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(revokeAllCredentialsResponseV1)(parsed).length === 0) return { ok: true, value: (parsed as { revoked: number }).revoked };
  } catch {
    // Fall through.
  }
  return { ok: true, value: null };
}

// listSignIns reads the caller's own sign-ins (issue #496): the credentials of
// theirs that still work, newest first, with the one this page uses marked
// current. The server never sends a token in it.
export async function listSignIns(): Promise<ApiResult<OwnCredentialV1[]>> {
  const result = await authed(call('listOwnCredentials'), listOwnCredentialsResponseV1);
  return result.ok ? { ok: true, value: result.value.credentials } : result;
}

// endSignIn ends another of the caller's sign-ins by its id, so whatever
// browser or client holds it is refused on its next request. This page's own
// is ended by signOut instead, which also forgets it here. A refusal carries
// the server's code: credential_not_found for an id that is not the caller's.
export async function endSignIn(id: number): Promise<ApiResult<null>> {
  const reply = await authedSend(call('endOwnCredential', { id }));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  return { ok: true, value: null };
}

// Passwords, the recent proof and Add a device (issue #714, design §5, §6).
// A password or a code goes in a request body alone and is kept nowhere
// here, as the sign-in's is.

// readSent is the answer to a write with the signed-in credential, read as
// an invite call's is: the server's code, its line and its Retry-After on a
// refusal, the schema's shape on a success.
async function readSent<T>(reply: PostReply, check: Validator<T>, cut?: ApiFailure): Promise<InviteResult<T>> {
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return readBody(reply.res, check, cut);
}

// readDone is readSent for a write whose answer is its status alone.
async function readDone(reply: PostReply): Promise<InviteResult<null>> {
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return { ok: true, value: null };
}

// reauth proves the signed-in person's password again (POST /v1/reauth), and
// an operator's code with it, so the session holds a proof for ten minutes.
// It never asks for a proof itself: it is sent once, as it is, and answered.
// A refusal carries the server's code: auth_failed (the password or code is
// not right, which keeps the person signed in), forbidden (a script's
// credential, which can hold no proof), password_not_set, rate_limited.
export async function reauth(password: string, code?: string): Promise<InviteResult<ReauthResponseV1>> {
  const held = current();
  if (held === null) return { ok: false, failure: 'unauthorized' };
  const request: ReauthRequestV1 = code === undefined ? { password } : { password, code };
  return readSent(await sendAs(held, call('reauth'), request), reauthResponseV1);
}

// What a password write gave: the answer, and whether this page's credential
// was replaced by the one it carried (a change rotates the session it came
// from). unkept is a new credential this browser would not keep: the old one
// is revoked already, so the person signs in again.
export type PasswordResult = InviteResult<PasswordUpdatedResponseV1> | { readonly ok: false; readonly failure: 'unkept' };

// changePassword replaces the signed-in person's password (PUT
// /v1/password/mine), proving the current one, and an operator's code with
// it. Every other sign-in of theirs ends; this one is rotated, and the new
// credential is kept where the old one was.
export async function changePassword(currentPassword: string, password: string, code?: string): Promise<PasswordResult> {
  const request: ChangePasswordRequestV1 = code === undefined ? { current: currentPassword, password } : { current: currentPassword, password, code };
  const before = current();
  return whileReplacing(before, async () => keepRotated(before, await authedSend(call('changePassword'), request)));
}

// setPassword sets a first password for a member from before passwords
// (POST /v1/password/mine), with the one-use enrollment code an operator
// gave them as the proof: a long-lived credential alone may not set one.
export async function setPassword(password: string, proof: string): Promise<PasswordResult> {
  const request: SetPasswordRequestV1 = { password, proof };
  const before = current();
  return whileReplacing(before, async () => keepRotated(before, await authedSend(call('setPassword'), request)));
}

// keepRotated reads a password write's answer and, when it carries a new
// credential for this page, keeps it in the place of the old one, which the
// server has revoked. A call of this page's that the server refused with the
// old one, meanwhile or after, is sent again with the new one (issue #1000).
//
// before is the credential the write was sent with. When it is no longer
// the one stored (another tab signed out or in meanwhile), the new
// credential has nobody here to hold it: it is revoked (best effort) rather
// than left alive, and this page is signed out, as the other tab chose.
async function keepRotated(before: Held | null, reply: PostReply): Promise<PasswordResult> {
  const result = await readSent(reply, passwordUpdatedResponseV1);
  if (!result.ok || result.value.token === undefined || before === null) return result;
  const next: Held = { token: result.value.token, place: before.place };
  const held = current();
  if (held === null || held.token !== before.token) {
    await sendAs(next, call('logout'));
    return { ok: false, failure: 'unkept' };
  }
  const kept = platform.credentials.write(next.token, next.place);
  if (kept === null) {
    await sendAs(next, call('logout'));
    forget(held);
    return { ok: false, failure: 'unkept' };
  }
  rotate(held, kept);
  return result;
}

// resetPassword replaces a forgotten password with the code of a reset link
// an operator made (POST /v1/password/reset). It needs no credential, and
// signs nobody in: every sign-in of the account ends, and the person signs
// in with the new password.
export async function resetPassword(signInCode: string, password: string): Promise<InviteResult<PasswordUpdatedResponseV1>> {
  const request: ResetPasswordRequestV1 = { code: signInCode, password };
  const res = await sendOpen(call('resetPassword'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  return readBody(res, passwordUpdatedResponseV1, 'network');
}

// An operator's setup (design §5.3): the host makes a one-use setup token
// (conchd operator bootstrap, setup or recover), and the page spends it for
// a fifteen-minute credential that reaches whoami, the password and the
// authenticator's enrolment, and nothing else. That credential is held here
// in memory only, never stored and never pinned: it signs nobody in, and a
// reload drops it (a new token is made on the host).
let setupHeld: Held | null = null;
// The setup run in force: a number, not a secret. Starting a setup (a token
// redeemed) and ending one (endSetup) each begin a new run, and a redemption
// that answers after its run has ended is discarded, and its credential
// revoked, so a late answer never replaces the credential of the run in force.
let setupRun = 0;

// What the setup credential says of its holder.
export interface SetupState {
  readonly name: string;
  readonly auth: AuthStateV1;
}

// redeemSetupToken spends a setup token (POST /v1/setup/redeem). The token
// goes in the body alone and is kept nowhere.
export async function redeemSetupToken(token: string): Promise<InviteResult<SetupState>> {
  setupHeld = null;
  const run = ++setupRun;
  const request: RedeemSetupTokenRequestV1 = { token };
  const res = await sendOpen(call('setupRedeem'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  const redeemed = await readBody(res, redeemSetupTokenResponseV1, 'network');
  if (!redeemed.ok) return redeemed;
  const held: Held = { token: redeemed.value.token, place: 'tab' };
  if (run !== setupRun) {
    // Answered after its setup ended or another began: nothing here uses
    // this credential, so it is ended on the server (best effort) and
    // forgotten.
    await sendAs(held, call('logout'));
    return { ok: false, failure: 'unauthorized' };
  }
  const { principal, auth } = redeemed.value;
  setupHeld = held;
  return { ok: true, value: { name: principal.name, auth } };
}

// setupState reads the setup credential's whoami again: what is done.
export async function setupState(): Promise<InviteResult<SetupState>> {
  const held = setupHeld;
  if (held === null) return { ok: false, failure: 'unauthorized' };
  const who = await get(call('whoami'), held.token, whoAmIResponseV1);
  if (!who.ok) {
    if (who.failure === 'unauthorized' && setupHeld === held) setupHeld = null;
    return who;
  }
  if (who.value.auth === undefined) return { ok: false, failure: 'invalid' };
  return { ok: true, value: { name: who.value.name, auth: who.value.auth } };
}

// sendSetup is a write with the setup credential. A 401 that is not a wrong
// code means it has ended (its fifteen minutes, or the setup completed).
async function sendSetup(request: Call, body?: unknown): Promise<PostReply> {
  const held = setupHeld;
  if (held === null) return { kind: 'unauthorized' };
  const reply = await sendAs(held, request, body);
  if (reply.kind === 'unauthorized' && setupHeld === held) setupHeld = null;
  return reply;
}

// setupPassword sets the operator's password on the setup credential (POST
// /v1/password/mine), replacing any it had: the host-made token is the proof.
export async function setupPassword(password: string): Promise<InviteResult<PasswordUpdatedResponseV1>> {
  const request: SetPasswordRequestV1 = { password };
  return readSent(await sendSetup(call('setPassword'), request), passwordUpdatedResponseV1, 'network');
}

// enrollAuthenticator starts the authenticator's enrolment (POST
// /v1/totp/enroll): a new secret, shown in this answer and never again. The
// caller shows it only when asked to, and never while the tab shares.
export async function enrollAuthenticator(): Promise<InviteResult<TOTPEnrollmentV1>> {
  return readSent(await sendSetup(call('totpEnroll')), totpEnrollmentV1, 'network');
}

// confirmAuthenticator proves the enrolment with a code from the app (POST
// /v1/totp/confirm). With the password set, setup is complete and the setup
// credential ends.
export async function confirmAuthenticator(code: string): Promise<InviteResult<null>> {
  const request: ConfirmTOTPRequestV1 = { code };
  return readDone(await sendSetup(call('totpConfirm'), request));
}

// startOwnAuthenticator starts an operator's enrolment from a full sign-in
// (POST /v1/totp/enroll, ADR-012 amendment, issue #3139): a new secret, shown
// in this answer and never again, kept pending until confirmed. The caller
// shows it only when asked to, and never while the tab shares.
export async function startOwnAuthenticator(): Promise<InviteResult<TOTPEnrollmentV1>> {
  return readSent(await authedSend(call('totpEnroll')), totpEnrollmentV1);
}

// confirmOwnAuthenticator proves that enrolment with the operator's current
// password and a code from the app (POST /v1/totp/confirm). The server ends
// the operator's other sign-ins and keeps this one.
export async function confirmOwnAuthenticator(password: string, code: string): Promise<InviteResult<null>> {
  const request: ConfirmTOTPRequestV1 = { code, password };
  return readDone(await authedSend(call('totpConfirm'), request));
}

// removeOwnAuthenticator turns the operator's authenticator off (POST
// /v1/totp/remove) with their current password and a current code, where the
// server does not require one. It ends their other sign-ins and keeps this one.
export async function removeOwnAuthenticator(password: string, code: string): Promise<InviteResult<RemoveTOTPResponseV1>> {
  const request: RemoveTOTPRequestV1 = { password, code };
  return readSent(await authedSend(call('totpRemove'), request), removeTOTPResponseV1);
}

// skipAuthenticator ends the setup credential with the authenticator left
// unset (DELETE /v1/credentials/current, which a setup credential may call):
// ADR-012's Skip, offered only where whoami says setup is complete without
// one. The credential is forgotten here once the server has confirmed it
// ended (a 2xx) or says it has ended already (a 401); after a network error
// or any other refusal it is kept, so the person can try again.
export async function skipAuthenticator(): Promise<InviteResult<null>> {
  const held = setupHeld;
  if (held === null) return { ok: false, failure: 'unauthorized' };
  const reply = await sendAs(held, call('logout'));
  if ((reply.kind === 'unauthorized' || (reply.kind === 'reply' && reply.res.ok)) && setupHeld === held) setupHeld = null;
  return readDone(reply);
}

// endSetup forgets the setup credential here. The server ends it at its
// fifteen minutes, or once setup is complete; it can revoke nothing itself.
export function endSetup(): void {
  setupRun++;
  setupHeld = null;
}

// A device link just made: the link as the server keeps it, and its code,
// shown once, to the person who made it, inside the link the page builds.
export interface DeviceLink {
  readonly link: SignInLinkV1;
  readonly linkCode: string;
}

// createDeviceLink makes a one-use link that signs this person's own account
// in on another device (POST /v1/sign-in-links/mine). The server asks for a
// recent proof of the password first (reauth_required), which authedSend
// asks for and then sends again.
export async function createDeviceLink(label: string): Promise<InviteResult<DeviceLink>> {
  const request: CreateDeviceLinkRequestV1 = label === '' ? {} : { label };
  const made = await readSent(await authedSend(call('createSignInLink'), request), createSignInLinkResponseV1);
  if (!made.ok) return made;
  const { sign_in_link: link, code } = made.value;
  return { ok: true, value: { link, linkCode: code } };
}

// listDeviceLinks reads the caller's open device links, newest first,
// without their codes.
export async function listDeviceLinks(): Promise<ApiResult<SignInLinkV1[]>> {
  const result = await authed(call('listSignInLinks'), listOwnSignInLinksResponseV1);
  return result.ok ? { ok: true, value: result.value.sign_in_links } : result;
}

// closeDeviceLink closes one of the caller's device links, so it signs
// nobody in. One used, closed or expired already is a success that changes
// nothing; another's id is sign_in_link_not_found.
export async function closeDeviceLink(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('closeSignInLink', { id })));
}

// listAccountNotices reads what the server tells this person about their own
// account and they have not dismissed (GET /v1/notices/mine, issue #2042):
// today, a password set through a link another principal made. The server
// answers an empty list to a sign-in someone else made for them, so an empty
// list is not a promise that there is nothing to say.
export async function listAccountNotices(): Promise<ApiResult<AccountNoticeV1[]>> {
  const result = await authed(call('listNotices'), listAccountNoticesResponseV1);
  return result.ok ? { ok: true, value: result.value.notices } : result;
}

// dismissAccountNotice dismisses one of this person's own notices; the
// dismissal is theirs alone. Another's id is notice_not_found.
export async function dismissAccountNotice(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('dismissNotice', { id })));
}

// Guest entry, for an operator (issue #714, design §2): the joining
// settings, the live guests and End all guest visits. Changing the settings
// and ending visits need a recent proof (reauth_required), as authedSend
// asks for.

export function joinSettings(): Promise<ApiResult<JoinSettingsResponseV1>> {
  return authed(call('joinSettings'), joinSettingsResponseV1);
}

// putJoinSettings changes the settings it names and no others. A refusal
// carries the server's code: join_policy_conflict for settings that cannot
// stand together.
export async function putJoinSettings(request: PutJoinSettingsRequestV1): Promise<InviteResult<JoinSettingsResponseV1>> {
  return readSent(await authedSend(call('putJoinSettings'), request), joinSettingsResponseV1);
}

// inviteSettings reads whether every invite is paused (GET /v1/invites/settings).
export function inviteSettings(): Promise<ApiResult<InviteSettingsV1>> {
  return authed(call('inviteSettings'), inviteSettingsV1);
}

// putInviteSettings pauses or resumes every invite (PUT /v1/invites/settings),
// as `conch admin invite pause|resume` does, and answers with what the server
// now holds. It needs a recent proof (reauth_required), as authedSend asks
// for; a refusal carries the server's code.
export async function putInviteSettings(request: InviteSettingsV1): Promise<InviteResult<InviteSettingsV1>> {
  return readSent(await authedSend(call('putInviteSettings'), request), inviteSettingsV1);
}

// permissions reads the permissions document (GET /v1/permissions, an
// operator's): the revision, the grid, the presets and the warnings.
export function permissions(): Promise<ApiResult<PermissionsResponseV1>> {
  return authed(call('getPermissions'), permissionsResponseV1);
}

// putPermissions changes the document (PUT /v1/permissions): a preset or
// cells, against the revision that was read. It needs change_server_settings
// and a recent proof (reauth_required), as authedSend asks for. A refusal
// carries the server's code, and for permission_denied the permission.
export async function putPermissions(request: PutPermissionsRequestV1): Promise<InviteResult<PermissionsResponseV1>> {
  return readSent(await authedSend(call('putPermissions'), request), permissionsResponseV1);
}

// putPermissionsSetup records the owner's setup choice (PUT
// /v1/permissions/setup, Permissions V2 B1): open or restricted, once, against
// the revision that was read. Only an owner may, and only while the server's
// choice is pending (409 setup_already_chosen after); it needs a recent proof
// (reauth_required), as authedSend asks for. The answer is the document.
export async function putPermissionsSetup(request: PermissionsSetupRequestV1): Promise<InviteResult<PermissionsResponseV1>> {
  return readSent(await authedSend(call('putPermissionsSetup'), request), permissionsResponseV1);
}

// The dry runs of the permission writes (Permissions V2 B7a, #3250): the
// same route and body with ?dry_run=1. The server runs the write's guard and
// checks and rolls the write back, so a refusal is the real write's, and the
// answer is what would change. A dry run that needs a recent proof asks for
// it as the write does (authedSend), and the proof then stands for the write.
const dryRun = queryOf({ dry_run: '1' });

// dryRunPermissions is putPermissions as a dry run: the document the write
// would leave and its consequences.
export async function dryRunPermissions(request: PutPermissionsRequestV1): Promise<InviteResult<PermissionsDryRunResponseV1>> {
  return readSent(await authedSend(call('putPermissions', undefined, dryRun), request), permissionsDryRunResponseV1);
}

// dryRunVoicePermission is setVoicePermission as a dry run.
export async function dryRunVoicePermission(id: number, voiceAllowed: boolean): Promise<InviteResult<PrincipalBrakeDryRunResponseV1>> {
  const request: VoicePermissionRequestV1 = { voice_allowed: voiceAllowed };
  return readSent(await authedSend(call('setVoicePermission', { id }, dryRun), request), principalBrakeDryRunResponseV1);
}

// dryRunInvitePermission is setInvitePermission as a dry run.
export async function dryRunInvitePermission(id: number, mayInvite: boolean): Promise<InviteResult<PrincipalBrakeDryRunResponseV1>> {
  const request: InvitePermissionRequestV1 = { may_invite: mayInvite };
  return readSent(await authedSend(call('setInvitePermission', { id }, dryRun), request), principalBrakeDryRunResponseV1);
}

// permissionActivity reads the activity counts of the permission audit view
// (GET /v1/audit/permissions, #3253), with the smallest page: the
// permissions page shows them as warnings. Each read the server records in
// the audit trail, so the page reads it when it opens, not on each render.
// It needs read_audit_log and, from anyone but an owner, a recent proof; a
// GET never asks for one, so without it the answer is a refusal and the
// page shows no count. Null when the server sends none.
export async function permissionActivity(): Promise<ApiResult<PermissionAuditActivityV1 | null>> {
  const result = await authed(call('permissionAudit', undefined, queryOf({ category: 'permissions', limit: '1' })), permissionAuditPageV1);
  return result.ok ? { ok: true, value: result.value.activity ?? null } : result;
}

// temporaryRoomSettings reads the temporary-room settings (GET
// /v1/temporary-rooms/settings, an operator's): the switch, the grace period,
// whether this server has temporary rooms at all, and, for a holder of
// change_server_settings, how many are open. A failure carries its status: a
// server from before the route answers 404.
export function temporaryRoomSettings(): Promise<ApiResult<TemporaryRoomSettingsV1>> {
  return authed(call('temporaryRoomSettings'), temporaryRoomSettingsV1, true);
}

// putTemporaryRoomSettings changes the settings it names and no others.
// Switching the feature off closes every open room. It needs
// change_server_settings and a recent proof, as authedSend asks for.
export async function putTemporaryRoomSettings(request: PutTemporaryRoomSettingsRequestV1): Promise<InviteResult<TemporaryRoomSettingsV1>> {
  return readSent(await authedSend(call('putTemporaryRoomSettings'), request), temporaryRoomSettingsV1);
}

// signOutPrincipalEverywhere revokes every credential of another person
// (POST /v1/principals/{id}/credentials/revoke-all), as the permissions
// console's issued_to_others list offers it. Unlike signOutEverywhere it does
// not forget the credential held here: if the person is the caller, the next
// request is refused and the page signs out as for any revoked credential. It
// needs manage_members and a recent proof; a refusal carries the server's code.
export async function signOutPrincipalEverywhere(principal: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('revokeAll', { principal })));
}

// The Members section's actions on a person (ADR-014 design §10.2, issue
// #1020). Each is a write that needs a recent proof of the password
// (reauth_required), which authedSend asks for; a refusal carries the
// server's code and the permission it names. The page treats no answer as
// true until the server has given it.

// setRole changes a person's role and owner mark (PUT /v1/principals/{id}/role;
// the owner's alone). The answer says what the change did to their sign-ins,
// hooks and links.
export async function setRole(id: number, request: RoleChangeRequestV1): Promise<InviteResult<RoleChangeResponseV1>> {
  return readSent(await authedSend(call('setRole', { id }), request), roleChangeResponseV1);
}

// setVoicePermission switches one person's voice and screen share on or off
// (PUT /v1/principals/{id}/voice-permission; manage_members).
export async function setVoicePermission(id: number, voiceAllowed: boolean): Promise<InviteResult<VoicePermissionResponseV1>> {
  const request: VoicePermissionRequestV1 = { voice_allowed: voiceAllowed };
  return readSent(await authedSend(call('setVoicePermission', { id }), request), voicePermissionResponseV1);
}

// setInvitePermission switches one member's member links on or off (PUT
// /v1/principals/{id}/invite-permission; manage_members).
export async function setInvitePermission(id: number, mayInvite: boolean): Promise<InviteResult<null>> {
  const request: InvitePermissionRequestV1 = { may_invite: mayInvite };
  return readDone(await authedSend(call('setInvitePermission', { id }), request));
}

// hidePrincipal removes a person from the server's lists and ends their
// access (POST /v1/principals/{id}/hide; manage_members).
export async function hidePrincipal(id: number): Promise<InviteResult<HidePrincipalResponseV1>> {
  return readSent(await authedSend(call('hidePrincipal', { id })), hidePrincipalResponseV1);
}

// disablePrincipal and enablePrincipal stop and allow a person's sign-in
// (POST /v1/principals/{id}/disable and /enable; manage_members). Both are
// repeatable. A disable answers 200 with what the person issued to others that
// is still live (issued_to_others), or 204 from an older server, which is the
// same answer with no list (issue #1464).
export async function disablePrincipal(id: number): Promise<InviteResult<DisablePrincipalResponseV1>> {
  const reply = await authedSend(call('disablePrincipal', { id }));
  if (reply.kind === 'reply' && reply.res.status === 204) return { ok: true, value: {} };
  return readSent(reply, disablePrincipalResponseV1);
}

// revokeIssued revokes every credential and hook a person issued to others
// (POST /v1/principals/{id}/issued/revoke-all; owner only, and a recent proof,
// which authedSend asks for). The answer counts what it ended.
export async function revokeIssued(id: number): Promise<InviteResult<RevokeIssuedResponseV1>> {
  return readSent(await authedSend(call('revokeIssued', { id })), revokeIssuedResponseV1);
}

export async function enablePrincipal(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('enablePrincipal', { id })));
}

// makeLinkFor makes a one-use link that signs in as another person, or resets
// their password or enrols them (POST /v1/principals/{id}/sign-in-links;
// act_as_members). The code is in the answer alone, to be shown once.
export async function makeLinkFor(id: number, purpose: SignInLinkPurpose): Promise<InviteResult<IssuedSignInLink>> {
  const request: CreateSignInLinkRequestV1 = { purpose };
  return issuedSignInLink(await readSent(await authedSend(call('createPrincipalSignInLink', { id }), request), createSignInLinkResponseV1));
}

export interface IssuedSignInLink {
  readonly secret: string;
  readonly expiresAt: string;
}

function issuedSignInLink(made: InviteResult<CreateSignInLinkResponseV1>): InviteResult<IssuedSignInLink> {
  if (!made.ok) return made;
  const { sign_in_link: link, code } = made.value;
  return { ok: true, value: { secret: code, expiresAt: link.expires_at } };
}

export async function recoveryCodeStatus(signal?: AbortSignal): Promise<ApiResult<RecoveryCodeStatusV1>> {
  return authed(call('recoveryCodeStatus'), recoveryCodeStatusV1, false, signal);
}

export async function generateRecoveryCodes(signal?: AbortSignal): Promise<InviteResult<RecoveryCodeSetV1>> {
  return readSent(await authedSend(call('generateRecoveryCodes'), undefined, false, signal), recoveryCodeSetV1, 'network');
}

export async function redeemRecoveryCode(request: RedeemRecoveryCodeRequestV1): Promise<InviteResult<PasswordUpdatedResponseV1>> {
  const res = await sendOpen(call('redeemRecoveryCode'), request);
  if (res === null) return { ok: false, failure: 'network' };
  return res.ok ? readBody(res, passwordUpdatedResponseV1, 'network') : inviteRefused(res);
}

export async function recoveryInstructions(): Promise<InviteResult<RecoveryInstructionsV1>> {
  const res = await sendOpen(call('recoveryInstructions'));
  if (res === null) return { ok: false, failure: 'network' };
  return res.ok ? readBody(res, recoveryInstructionsV1) : inviteRefused(res);
}

export async function requestPasswordRecovery(name: string): Promise<'sent' | 'rate_limited' | 'failed'> {
  const request: RequestPasswordRecoveryV1 = { name };
  const res = await sendOpen(call('requestPasswordRecovery'), request);
  if (res?.status === 429) return 'rate_limited';
  if (res?.status !== 202) return 'failed';
  const result = await readBody(res, requestPasswordRecoveryResponseV1);
  return result.ok ? 'sent' : 'failed';
}

export async function listRecoveryRequests(signal?: AbortSignal): Promise<ApiResult<RecoveryRequestV1[]>> {
  const result = await authed(call('listRecoveryRequests'), listRecoveryRequestsResponseV1, false, signal);
  return result.ok ? { ok: true, value: result.value.requests } : result;
}

export async function issueRecoveryResetLink(id: number, signal: AbortSignal): Promise<InviteResult<IssuedSignInLink>> {
  return issuedSignInLink(await readSent(await authedSend(call('issueRecoveryResetLink', { id }), undefined, false, signal), createSignInLinkResponseV1));
}

export async function dismissRecoveryRequest(id: number, signal: AbortSignal): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('dismissRecoveryRequest', { id }), undefined, false, signal));
}

export async function putRecoveryInstructions(instructions: string, signal: AbortSignal): Promise<InviteResult<null>> {
  const request: PutRecoveryInstructionsRequestV1 = { instructions };
  return readDone(await authedSend(call('putRecoveryInstructions'), request, false, signal));
}

// issueCredentialFor issues a credential that acts as another person (POST
// /v1/principals/{id}/credentials; act_as_members). The token is in the answer
// alone, to be shown once.
export async function issueCredentialFor(id: number, label: string, renewLifetimeSeconds?: number): Promise<InviteResult<{ readonly secret: string }>> {
  const request: CreateCredentialRequestV1 = { label, ...(renewLifetimeSeconds === undefined ? {} : { renew_lifetime_seconds: renewLifetimeSeconds }) };
  const made = await readSent(await authedSend(call('createPrincipalCredential', { id }), request), createCredentialResponseV1);
  return made.ok ? { ok: true, value: { secret: made.value.token } } : made;
}

// createAgent makes an agent principal (POST /v0/principals; manage_members,
// a recent proof): the first step of Add an AI administrator (issue #1334).
export async function createAgent(name: string): Promise<InviteResult<PrincipalV0>> {
  const request: CreatePrincipalRequest = { kind: 'agent', name };
  const made = await readSent(await authedSend(call('createPrincipal'), request), createPrincipalResponse);
  return made.ok ? { ok: true, value: made.value.principal } : made;
}

// putAgentManifest replaces an agent's manifest (PUT
// /v1/principals/{id}/manifest). A grant in it is the owner's alone: anyone
// else is refused with forbidden. A widening by anyone but an owner is held
// for approval (issue #3151): the answer is then a 202 whose scope_request is
// set, and nothing was written, so a caller reads scope_request before taking
// the write as done.
export async function putAgentManifest(id: number, request: PutAgentManifestRequestV1): Promise<InviteResult<PutAgentManifestResponseV1>> {
  return readSent(await authedSend(call('putManifest', { id }), request), putAgentManifestResponseV1);
}

// agentManifest reads an agent's manifest (GET /v1/principals/{id}/manifest;
// operators): the agent card shows its grant from it. A refusal keeps its HTTP
// status so the card can end reads after a 404 (#1562).
export async function agentManifest(id: number): Promise<ApiResult<AgentManifestV1>> {
  const reply = await authed(call('getManifest', { id }), getAgentManifestResponseV1, true);
  return reply.ok ? { ok: true, value: reply.value.manifest } : reply;
}

// openApprovals reads the approvals still open in the caller's channels (GET
// /v1/approvals), with the ids the caller may see but not decide.
export async function openApprovals(): Promise<ApiResult<{ readonly approvals: ApprovalV1[]; readonly readOnly: readonly number[] }>> {
  const result = await authed(call('listApprovals'), listApprovalsResponseV1);
  return result.ok ? { ok: true, value: { approvals: result.value.approvals, readOnly: result.value.read_only ?? [] } } : result;
}

// approvalById reads one approval in any state (GET /v1/approvals/{id}), with
// the server's resolution once it is terminal: who decided, when, and why. An
// approval outside the caller's channels answers not found.
export async function approvalById(id: number): Promise<ApiResult<GetApprovalResponseV1>> {
  return authed(call('getApproval', { id }), getApprovalResponseV1, true);
}

// castDecision records the viewer's decision on an approval (POST
// /v1/approvals/{id}/decisions): the admin-action card's two buttons.
export async function castDecision(approval: number, principal: number, option: string, reason: string): Promise<InviteResult<null>> {
  const request: CastDecisionRequestV1 = { principal_id: principal, option_id: option, reason };
  return readDone(await authedSend(call('castDecision', { id: approval }), request));
}

// bindHookFor binds a webhook that posts in a channel as another person (POST
// /v1/hooks; act_as_members). The token is in the answer alone, to be shown once.
export async function bindHookFor(channel: string, principal: number, label: string): Promise<InviteResult<{ readonly secret: string }>> {
  const request: CreateHookRequest = { channel, principal, ...(label === '' ? {} : { label }) };
  const made = await readSent(await authedSend(call('createHook'), request), createHookResponse);
  return made.ok ? { ok: true, value: { secret: made.value.token } } : made;
}

// revokeIssuedCredential revokes one credential an operator issued to someone
// else (DELETE /v1/credentials/{id}); manage_members and a recent proof.
export async function revokeIssuedCredential(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('revokeCredential', { id })));
}

// revokeIssuedHook revokes one hook an operator bound to someone else
// (DELETE /v1/hooks/{id}); manage_members and a recent proof.
export async function revokeIssuedHook(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('revokeHook', { id })));
}

// memberLinks reads the member links the caller may see (GET /v2/invites),
// newest first: every link with manage_members, else the caller's own. Without
// manage_channels a link names only the caller's channels and counts the
// rest in other_channels.
export async function memberLinks(): Promise<ApiResult<InviteV2[]>> {
  const result = await authed(call('listMemberLinks'), listInvitesResponseV2);
  return result.ok ? { ok: true, value: result.value.invites } : result;
}

// memberLinkJoiners reads who came through one link (GET
// /v2/invites/{id}/joiners), to its maker or a holder of manage_members.
export async function memberLinkJoiners(id: number): Promise<ApiResult<InviteJoinerV1[]>> {
  const result = await authed(call('memberLinkJoiners', { id }), inviteJoinersResponseV1);
  return result.ok ? { ok: true, value: result.value.joiners } : result;
}

// listGuests reads the live guest visits, newest first: one page.
export async function listGuests(): Promise<ApiResult<GuestAdminV1[]>> {
  const result = await authed(call('listGuests'), listGuestsResponseV1);
  return result.ok ? { ok: true, value: result.value.guests } : result;
}

// endAllGuests ends every live guest visit (POST /v1/guests/end); with dryRun
// it ends none and says which it would. A visit that became an account is
// never one of them.
export async function endAllGuests(dryRun: boolean): Promise<InviteResult<EndGuestsResponseV1>> {
  const request: EndGuestsRequestV1 = { dry_run: dryRun };
  return readSent(await authedSend(call('endGuests'), request), endGuestsResponseV1);
}

// Invites (issue #440). Preview and redeem need no credential: the code is
// the proof. It travels in a POST body only, never in a URL, so no address,
// access log or performance entry holds it; nothing here stores it, logs it or
// keeps it once the call returns.

// A refused invite call says why: the server's code; its own line, for a
// request it could not take (invalid_request names the rule broken, never the
// value sent); and, for rate_limited, the seconds its Retry-After asks for.
export type InviteResult<T> =
  | { readonly ok: true; readonly value: T }
  | {
      readonly ok: false;
      readonly failure: ApiFailure;
      readonly code?: string;
      readonly message?: string;
      readonly retryAfter?: number;
      // The permission a permission_denied refusal names (ADR-014 design
      // §7.4), as the server wrote it.
      readonly permission?: string;
    };

export type InviteRefusal = Extract<InviteResult<never>, { ok: false }>;

async function inviteRefused(res: Response): Promise<InviteRefusal> {
  let doc: ErrorV0 | undefined;
  try {
    const body: unknown = await res.json();
    if (fromServer(errorV0)(body).length === 0) doc = body as ErrorV0;
  } catch {
    // No document, or not one.
  }
  const message = doc?.message.replace(/\s+/g, ' ').trim().slice(0, 300) ?? '';
  const retryAfter = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
  return {
    ok: false,
    failure: 'invalid',
    ...(doc === undefined ? {} : { code: doc.code }),
    ...(message === '' ? {} : { message }),
    ...(doc?.permission === undefined ? {} : { permission: doc.permission }),
    ...(Number.isFinite(retryAfter) && retryAfter >= 0 ? { retryAfter } : {}),
  };
}

// readBody reads a success's document. cut is what one is called whose
// connection broke on the way: the ways in (an account, a link, a set of
// recovery codes) say network, so the page speaks of it as of no answer
// (issue #3932). One that came whole and is not JSON, or not the schema's
// shape, is invalid always.
async function readBody<T>(res: Response, check: Validator<T>, cut: ApiFailure = 'invalid'): Promise<InviteResult<T>> {
  try {
    const parsed: unknown = await res.json();
    if (fromServer(check)(parsed).length === 0) return { ok: true, value: parsed as T };
  } catch (error) {
    if (!(error instanceof Error && error.name === 'SyntaxError')) return { ok: false, failure: cut };
  }
  return { ok: false, failure: 'invalid' };
}

// sendOpen posts a JSON body with no credential at all, for the invite,
// sign-in link, joining and password routes that take none; with no body it
// is a GET (the front door). It is null when there was no answer.
async function sendOpen(request: Call, body?: unknown): Promise<Response | null> {
  let res: Response;
  try {
    res = await platform.http.open(request, body);
  } catch {
    noteNoAnswer();
    return null;
  }
  if (!res.ok) await noteRefusal(res);
  return res;
}

// previewInvite asks what an invite would grant, without using it.
export async function previewInvite(inviteCode: string): Promise<InviteResult<InvitePreviewV1>> {
  const request: InvitePreviewRequestV1 = { code: inviteCode };
  const res = await sendOpen(call('previewInvite'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  return readBody(res, invitePreviewV1);
}

// What redeeming gave besides an answer of the server's: held is a refusal
// before anything was sent, because this browser still holds another
// sign-in (see redeemInvite); unkept is an account made whose credential this
// browser would not keep (site data blocked), so it cannot sign in with it;
// unchecked is one made and kept whose whoami did not answer, which a reload
// finishes.
export type RedeemResult =
  | InviteResult<WhoAmIResponseV1>
  | { readonly ok: false; readonly failure: 'held' }
  | { readonly ok: false; readonly failure: 'unkept' }
  | { readonly ok: false; readonly failure: 'unchecked' };

// heldElsewhere says whether this browser holds a sign-in other than one
// redeeming could make: a credential pinned, one waiting behind the operator
// warning, or one stored that could not be checked (restore had no answer, so
// it was neither pinned nor dropped).
export function heldElsewhere(): boolean {
  return pending !== null || hasToken();
}

// forgetStored ends the sign-in restore could not check, and only that one:
// it is revoked on the server if the server answers (best effort), then
// dropped here, while it is still the credential stored. A credential another
// tab stored since is never touched. It resolves to whether the server was
// told (true when there was nothing to forget).
export async function forgetStored(): Promise<boolean> {
  const held = unchecked;
  unchecked = null;
  if (held === null || !stillStored(held)) return true;
  const reply = await sendAs(held, call('logout'));
  platform.credentials.drop(held);
  // A lasting credential is the one a push registration belongs to; the
  // server may never be told, so the subscription goes here, with no request.
  if (held.place === 'lasting') await forgetPush();
  return reply.kind === 'unauthorized' || (reply.kind === 'reply' && reply.res.ok);
}

// redeemInvite uses an invite to make a new member called name, with the
// password it chose (POST /v2/invites/redeem, issue #713: the v1 route makes
// no account, design §7.6 B1). The token in the answer is kept as signIn
// keeps a member's, to last, and pinned; then whoami says who the page now is.
//
// Redeeming makes a new person, so it is refused while this browser holds any
// other sign-in, checked or not: the page signs it out first (signOut), which
// revokes it rather than leaving it behind. Writing over one that could not
// be checked would leave a member's credential alive and unrevoked, and an
// operator's tab credential would win over the joiner's at the next load.
// The password goes in the body alone and is kept nowhere.
export async function redeemInvite(inviteCode: string, name: string, password: string): Promise<RedeemResult> {
  if (heldElsewhere()) return { ok: false, failure: 'held' };
  pin(null);
  const request: RedeemInviteRequestV2 = { code: inviteCode, name, password };
  const res = await sendOpen(call('redeemInvite'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  const redeemed = await readBody(res, redeemInviteResponseV1, 'network');
  if (!redeemed.ok) return redeemed;
  return keepRedeemed(redeemed.value.token, redeemed.value.principal.id, 'lasting');
}

// Joining from the bare address (issue #713). The front door says what the
// address offers now; the server decides again when someone joins.

// joinInfo reads the front door (GET /v1/join), with no credential.
export async function joinInfo(): Promise<InviteResult<JoinInfoV1>> {
  const res = await sendOpen(call('joinInfo'));
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  return readBody(res, joinInfoV1);
}

// createAccount makes a member from the bare address, name and password
// together (POST /v1/join/account). Its credential is kept to last, as an
// invite's member's is.
export async function createAccount(name: string, password: string): Promise<RedeemResult> {
  if (heldElsewhere()) return { ok: false, failure: 'held' };
  pin(null);
  const request: JoinAccountRequestV1 = { name, password };
  const res = await sendOpen(call('joinAccount'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  const made = await readBody(res, joinAccountResponseV1, 'network');
  if (!made.ok) return made;
  return keepRedeemed(made.value.token, made.value.principal.id, 'lasting');
}

// keepRedeemed keeps the credential an invite, a sign-in link, a join or a
// sign-in gave at place: a member's to last, as signIn keeps one, and a
// guest's for this tab; and pins it. Then whoami says who the page now is,
// which must be the principal the answer named. operator is the one sign-in
// that is an operator's (issue #714): a password and a code, whose session
// is kept for this tab alone, as an operator's credential always is, and
// needs no warning, since it is the operator's sign-in rather than a script's
// credential.
async function keepRedeemed(token: string, principal: number, place: Place, operator = false): Promise<RedeemResult> {
  const made: Held = { token, place };
  const held = platform.credentials.write(made.token, made.place);
  if (held === null) {
    // The credential works, but cannot be kept here: it is revoked (if the
    // server answers) rather than left alive.
    await sendAs(made, call('logout'));
    return { ok: false, failure: 'unkept' };
  }
  pin(held);
  const who = await whoAmI();
  if (!who.ok) return { ok: false, failure: 'unchecked' };
  if ((who.value.role === 'operator') !== operator || who.value.id !== principal || (held.place === 'lasting' && visitOf(who.value) !== null)) {
    // None but the code's step is for an operator, and that one is for an
    // operator alone; a guest's is never kept to last. Should the server
    // ever say otherwise, or name someone else, the
    // credential is revoked on the server (best effort, as when it cannot
    // be kept) and not left in this browser.
    await sendAs(held, call('logout'));
    forget(held);
    return { ok: false, failure: 'invalid' };
  }
  return who;
}

// What a password sign-in gave besides an answer: held and stored as signIn's
// (another sign-in is held here); totp is a right password for an account
// that also needs a code (an operator's, issue #714): nobody is signed in
// yet, and signInWithCode is the second step, until expiresAt.
export type PasswordSignInResult =
  | RedeemResult
  // asMember: an operator's sign-in the server issued as a member's (see
  // asMemberSession), kept to last and not warned about.
  | { readonly ok: true; readonly value: WhoAmIResponseV1; readonly asMember: boolean }
  | { readonly ok: false; readonly failure: 'unchecked'; readonly asMember: boolean }
  | { readonly ok: false; readonly failure: 'stored' }
  | { readonly ok: false; readonly failure: 'totp'; readonly expiresAt: string };

// The operator's sign-in between its two steps (design §5.3): the challenge
// a right password earned, which signs nobody in, is good for five minutes
// and a few codes, and is bound to this address. It is held here, in memory
// only, like a credential: never stored, rendered or logged, and dropped
// once it is spent, out of time or given up.
interface PendingLogin {
  readonly challenge: string;
  readonly expiresAt: number;
  tries: number;
}
let pendingLogin: PendingLogin | null = null;

// The most codes one challenge takes (pkg/schema
// MaxTOTPAttemptsPerChallenge); the server spends it at the last.
export const codeTries = 5;
// How many digits an authenticator's code has (pkg/schema TOTPDigits).
export const codeDigits = 6;

// signInWithPassword signs a returning member in with a name and a password
// (POST /v1/login, design §3.2). The credential is kept to last, as one an
// invite gave. It is refused, before anything is sent, while this browser
// holds another sign-in, for the reasons signIn is. Every wrong name or
// password is the server's one answer, auth_failed; the page says no more.
export async function signInWithPassword(name: string, password: string): Promise<PasswordSignInResult> {
  if (unchecked !== null && !stillStored(unchecked)) unchecked = null;
  if (pending !== null || unchecked !== null) return { ok: false, failure: 'held' };
  if (hasToken()) return { ok: false, failure: 'stored' };
  pin(null);
  pendingLogin = null;
  const request: LoginRequestV1 = { name, password };
  const res = await sendOpen(call('login'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  const answer = await readBody(res, loginResponseV1);
  if (!answer.ok) return answer;
  if (answer.value.next === 'totp') {
    const until = Date.parse(answer.value.challenge_expires_at);
    pendingLogin = { challenge: answer.value.challenge, expiresAt: until, tries: 0 };
    return { ok: false, failure: 'totp', expiresAt: answer.value.challenge_expires_at };
  }
  // The passkey step is answered only to a client that lists "passkey" in
  // second_factors, which this one does not yet (ADR-025; PK6): from a
  // server, it is an answer this page cannot act on.
  if (answer.value.next === 'second_factor') return { ok: false, failure: 'invalid' };
  // A session straight from the password is a member's, or an operator's on
  // a server that lets an operator sign in with a password alone (ADR-012).
  // Which one decides where it is kept: an operator's is for this tab alone.
  // So whoami is asked with it before it is stored anywhere; nothing is kept
  // on a refusal, and the credential is then revoked, best effort.
  const token = answer.value.token;
  const who = await get(call('whoami'), token, whoAmIResponseV1);
  if (!who.ok) {
    await sendAs({ token, place: 'tab' }, call('logout'));
    return { ok: false, failure: who.failure === 'network' ? 'network' : 'invalid' };
  }
  const asMember = await asMemberSession(who.value);
  const kept = await keepRedeemed(token, answer.value.principal.id, keepPlaceOf(who.value, asMember), who.value.role === 'operator');
  if (!kept.ok && kept.failure !== 'unchecked') return kept;
  // An operator's sign-in that will be warned about (not a member's, and not
  // a code-like session with an idle bound, which never is) leaves its token
  // pending, so the warning's Continue keeps it (it is already pinned and
  // stored in this tab). Without this it would have nothing to continue.
  const who2 = kept.ok ? kept.value : who.value;
  if (who2.role === 'operator' && !asMember && !operatorSession(who2)) pending = token;
  // unchecked: whoami could not be asked again, but the answer above stands.
  return kept.ok ? { ok: true, value: kept.value, asMember } : { ok: false, failure: 'unchecked', asMember };
}

// What the code's step gave besides an answer: over is a sign-in that has
// to start again with the password, because its challenge ran out of time
// or of tries, or was never there (a reload drops it); nothing was sent for
// one out of time.
export type CodeSignInResult = RedeemResult | { readonly ok: false; readonly failure: 'over' };

// signInWithCode is an operator's second step (POST /v1/login/totp): the
// code from their authenticator app, with the challenge the password
// earned. The session it answers is the operator's and is kept for this tab
// alone (keepRedeemed), unless it is a member's (asMemberSession), which is
// kept to last. A code that is not right, a replayed one included,
// is the server's one answer, auth_failed, and the challenge stays for the
// next try until its tries are spent; any other refusal ends it.
export async function signInWithCode(code: string, keep?: boolean): Promise<CodeSignInResult> {
  const login = pendingLogin;
  if (login === null || Date.now() >= login.expiresAt) {
    pendingLogin = null;
    return { ok: false, failure: 'over' };
  }
  if (unchecked !== null || pending !== null) {
    pendingLogin = null;
    return { ok: false, failure: 'held' };
  }
  login.tries++;
  const request: TOTPLoginRequestV1 = { challenge: login.challenge, code, ...(platform.name === 'desktop' && keep === true && { keep }) };
  const res = await sendOpen(call('loginTotp'), request);
  if (res === null) {
    // No answer: the code may or may not have been looked at. The next try
    // is the person's.
    return { ok: false, failure: 'network' };
  }
  if (!res.ok) {
    const refusal = await inviteRefused(res);
    const again = (refusal.code === authFailed || refusal.code === 'rate_limited' || refusal.code === 'invalid_request') && login.tries < codeTries;
    if (!again) pendingLogin = null;
    return refusal.code === authFailed && !again ? { ok: false, failure: 'over' } : refusal;
  }
  pendingLogin = null;
  const answer = await readBody(res, loginResponseV1);
  if (!answer.ok) return answer;
  if (answer.value.next !== 'signed_in') return { ok: false, failure: 'invalid' };
  const kept = await keepRedeemed(answer.value.token, answer.value.principal.id, 'tab', true);
  // On a server that is not required and says operators_as_members, the
  // code's step gives the operator a member's credential, as the password
  // alone does (completeOperatorSessionTx), and it is kept to last as that
  // one is (issue #3170). The answer is asMemberSession's: a member's shape
  // and /healthz's word. A required server's session, with its idle bound,
  // never has the shape; a /healthz that cannot be read, or lacks the field,
  // leaves it in this tab.
  if (kept.ok && (await asMemberSession(kept.value))) toLasting();
  return kept;
}

// toLasting moves the credential this tab holds to the lasting place, where
// every tab of the origin finds it, and pins it there. It is moved only
// while it is still this tab's; one the lasting place refuses stays here.
function toLasting(): void {
  const held = current();
  if (held === null || held.place !== 'tab') return;
  const moved = platform.credentials.write(held.token, 'lasting');
  if (moved === null) return;
  platform.credentials.drop(held);
  pin(moved);
}

// cancelCodeSignIn gives up an operator's sign-in between its steps: the
// challenge is forgotten here, and the server lets it expire.
export function cancelCodeSignIn(): void {
  pendingLogin = null;
}

// Ending a visit and making it an account (issue #713, design §3.3, §3.4).

// endVisit ends this tab's guest visit (POST /v1/guest/end). It is ended
// when the server says so: the visit as it now is, or guest_ended (it had
// ended already), or a 401 (its credential no longer works, so neither does
// the visit); then the credential is forgotten here. Anything else is
// unconfirmed, and the credential is kept, so the person can try again:
// forgetting it here would prove nothing about the server, where the visit
// would go on until its expiry. unsent is a tab that no longer holds the
// credential (another tab or the browser removed it): nothing was sent, so
// nothing is claimed.
export async function endVisit(): Promise<'ended' | 'unconfirmed' | 'unsent'> {
  const held = current();
  if (held === null) return 'unsent';
  const reply = await sendAs(held, call('endVisit'));
  // sendAs has forgotten it on a 401.
  if (reply.kind === 'unauthorized') return 'ended';
  if (reply.kind === 'none') return 'unconfirmed';
  // A success is the server's word that the visit ended, whatever its body
  // turns out to be (EndVisitResponseV1); it is read to its end all the same.
  const ended = reply.res.ok || (await refusalCode(reply.res)) === 'guest_ended';
  if (reply.res.ok) await discard(reply.res);
  if (!ended) return 'unconfirmed';
  forget(held);
  return 'ended';
}

// What Create an account during a visit gave. ok is an account made, its
// credential kept and this tab's guest credential dropped: the page starts
// over as the member. A refusal of the server's leaves the guest as it was.
// gone is a visit that is over: the account was made and its answer lost, or
// the visit ended, so the guest credential no longer works and is dropped;
// either way the person signs in again with the new name and password, if
// the account was made. unconfirmed is no answer whose outcome the page could
// learn: the guest is kept, and the person can try again. unkept is an
// account made whose credential this browser would not keep.
export type ConvertResult =
  | { readonly ok: true }
  | InviteRefusal
  | { readonly ok: false; readonly failure: 'gone' }
  | { readonly ok: false; readonly failure: 'unconfirmed' }
  | { readonly ok: false; readonly failure: 'unkept' };

// convertGuest makes this tab's visit an account, with a permanent name and
// a password (POST /v1/guest/convert). The guest stays what it was until the
// server's answer says the account is made: nothing here changes on a
// refusal or a cancel. When the answer is lost, the guest credential is asked
// about: the conversion revokes it in the transaction that makes the account,
// so a credential that no longer works means the account may be there, and
// password sign-in is the way back in (never the old guest credential).
export async function convertGuest(name: string, password: string): Promise<ConvertResult> {
  const held = current();
  if (held === null) return { ok: false, failure: 'gone' };
  return whileReplacing(held, () => convertAs(held, name, password));
}

// convertAs is convertGuest with the guest credential taken.
async function convertAs(held: Held, name: string, password: string): Promise<ConvertResult> {
  const request: ConvertGuestRequestV1 = { name, password };
  const reply = await sendAs(held, call('convertGuest'), request);
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'gone' };
  // A 5xx may come from something in front of conchd after it committed.
  if (reply.kind === 'none' || reply.res.status >= 500) return lostConversion(held);
  if (!reply.res.ok) {
    const refusal = await inviteRefused(reply.res);
    // A refusal with no error document of conchd's is from something in
    // front of it (a proxy's 404 or 408), which says nothing of whether the
    // conversion happened: it is asked about as a lost answer is.
    if (refusal.code === undefined) return lostConversion(held);
    if (refusal.code === 'guest_ended') {
      forget(held);
      return { ok: false, failure: 'gone' };
    }
    return refusal;
  }
  let body: unknown;
  try {
    body = await reply.res.json();
  } catch {
    body = undefined;
  }
  if (fromServer(convertGuestResponseV1)(body).length > 0) {
    // A success whose body is not the schema's shape may still carry the
    // member's new credential: it is revoked (best effort) rather than left
    // alive, and the person signs in with the password.
    const stray = tokenIn(body);
    if (stray !== null) await sendAs({ token: stray, place: 'tab' }, call('logout'));
    return lostConversion(held);
  }
  const made = { value: body as ConvertGuestResponseV1 };
  // The guest credential is revoked already, with the visit.
  platform.credentials.drop(held);
  pin(null);
  forgetDiagnostics();
  // The member's credential is kept to last, as any member's is, unless
  // another tab keeps a sign-in there (with this tab's gone, hasToken finds
  // only that one): writing over it would leave it alive and unrevoked, so
  // this tab keeps the member's instead.
  const member: Held = { token: made.value.token, place: hasToken() ? 'tab' : 'lasting' };
  const kept = platform.credentials.write(member.token, member.place);
  if (kept === null) {
    await sendAs(member, call('logout'));
    return { ok: false, failure: 'unkept' };
  }
  // The same person, as a member now: a call of the guest's that the
  // conversion refused is sent again with the member's credential.
  rotate(held, kept);
  return { ok: true };
}

// tokenIn is the token field of an answer that is not the shape it should
// be, when it has a string there, else null.
function tokenIn(body: unknown): string | null {
  if (typeof body !== 'object' || body === null || !('token' in body)) return null;
  const token: unknown = body.token;
  return typeof token === 'string' && token !== '' ? token : null;
}

// lostConversion asks whether the guest credential still works, after a
// conversion whose answer was lost.
async function lostConversion(held: Held): Promise<ConvertResult> {
  const who = await get(call('whoami'), held.token, whoAmIResponseV1);
  if (!who.ok && who.failure === 'unauthorized') {
    forget(held);
    return { ok: false, failure: 'gone' };
  }
  return { ok: false, failure: 'unconfirmed' };
}

// Sign-in links (issue #493). An operator makes one for a person who signed
// out, so they can come back into the same account. Like an invite's, its
// code is the proof: preview and redeem need no credential, and the code
// travels in a POST body only and is kept nowhere.

// previewSignInLink asks whose account a sign-in link opens, without using
// it.
export async function previewSignInLink(signInCode: string): Promise<InviteResult<SignInLinkPreviewV1>> {
  const request: SignInLinkPreviewRequestV1 = { code: signInCode };
  const res = await sendOpen(call('previewSignInLink'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  return readBody(res, signInLinkPreviewV1);
}

// redeemSignInLink uses a sign-in link: the new credential is kept to last
// and pinned, as an invite's is. It is refused, before anything is sent,
// while this browser holds any other sign-in (heldElsewhere), for the reasons
// redeemInvite is: the page signs that one out first, revoking it.
export async function redeemSignInLink(signInCode: string): Promise<RedeemResult> {
  if (heldElsewhere()) return { ok: false, failure: 'held' };
  pin(null);
  const request: RedeemSignInLinkRequestV1 = { code: signInCode };
  const res = await sendOpen(call('redeemSignInLink'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  const redeemed = await readBody(res, redeemSignInLinkResponseV1, 'network');
  if (!redeemed.ok) return redeemed;
  return keepRedeemed(redeemed.value.token, redeemed.value.principal.id, 'lasting');
}

// listInvites reads the invites the caller may see, newest first. For an
// operator that may be everyone's (issue #438): the panel shows only the
// caller's own.
export async function listInvites(): Promise<ApiResult<InviteV1[]>> {
  const result = await authed(call('listInvites'), listInvitesResponseV1);
  return result.ok ? { ok: true, value: result.value.invites } : result;
}

// closeInvite closes an invite, so its link stops working. Uses already made
// stand.
export async function closeInvite(id: number): Promise<InviteResult<null>> {
  const reply = await authedSend(call('closeInvite', { id }));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return { ok: true, value: null };
}

// Member links (issue #990, ADR-013): the invite family's second version.
// Anyone who may make one does, with an optional expiry and use limit; the
// server decides again who may, and what a link lands its joiner in.

// createMemberLink makes a member link (POST /v2/invites). The answer carries
// its code, shown once to whoever made it and nowhere else.
export async function createMemberLink(request: CreateInviteRequestV2): Promise<InviteResult<CreateInviteResponseV2>> {
  const reply = await authedPost(call('createMemberLink'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return readBody(reply.res, createInviteResponseV2);
}

// Asking for a member link (Permissions V2 B2b). A member who may not make
// one (the right is off, or an operator turned their invites off) asks; a
// holder of manage_members decides in the server's link-request channel; the
// requester then claims the link once. The server decides who may ask, how
// often and what is allowed, and the page shows its refusals by code.

// askForMemberLink asks for a member link (POST /v2/invites/requests). The
// answer is the request, which holds no code: that comes only from the claim.
export async function askForMemberLink(request: CreateMemberLinkRequestRequestV1): Promise<InviteResult<MemberLinkRequestV1>> {
  const reply = await authedPost(call('createLinkRequest'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return readBody(reply.res, memberLinkRequestV1);
}

// memberLinkRequests reads the caller's own link requests, newest first (every
// one for a holder of manage_members), and whether this server takes requests
// at all (GET /v2/invites/requests).
export async function memberLinkRequests(): Promise<ApiResult<MemberLinkRequestListV1>> {
  return authed(call('listLinkRequests'), memberLinkRequestListV1);
}

// claimMemberLink claims the link of an approved request, once (POST
// /v2/invites/requests/{id}/claim). The answer carries the invite's code, shown
// once to the requester and nowhere else; the server sends it no-store. On the
// desktop the operation is not yet one the main process holds the code of (it
// is not a displayed operation as createMemberLink is), so the renderer sees it.
export async function claimMemberLink(id: number): Promise<InviteResult<ClaimMemberLinkRequestResponseV1>> {
  const reply = await authedSend(call('claimLinkRequest', { id }));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return readBody(reply.res, claimMemberLinkRequestResponseV1);
}

// The console's Requests and Permission history sections (Permissions V2
// B7a-7, issue #3256). The inbox reads what each queue's route answers and
// decides nothing: a request is decided on its own approval card.

// agentScopeRequests reads the held agent widenings (GET
// /v1/agents/scope-requests): the caller's own, or every one for a holder of
// manage_members, newest first, and whether the server takes them at all.
export async function agentScopeRequests(signal?: AbortSignal): Promise<ApiResult<AgentScopeRequestListV1>> {
  return authed(call('listAgentScopeRequests'), agentScopeRequestListV1, false, signal);
}

// applyAgentScopeRequest applies an approved widening, once (POST
// /v1/agents/scope-requests/{id}/apply). The server writes the stored
// request, never a body; an operator's apply needs a recent proof
// (reauth_required), which authedSend asks for. The answer is the request as
// it now is.
export async function applyAgentScopeRequest(id: number, signal?: AbortSignal): Promise<InviteResult<AgentScopeRequestV1>> {
  return readSent(await authedSend(call('applyAgentScopeRequest', { id }), undefined, false, signal), agentScopeRequestV1);
}

// permissionAudit reads one page of the permission audit view (GET
// /v1/audit/permissions), newest first: before is the last page's
// next_before. Anyone but an owner needs a recent proof (reauth_required),
// which authedSend asks for: sent as a read, it slides nothing.
export async function permissionAudit(category: PermissionAuditCategory, before?: number, signal?: AbortSignal): Promise<InviteResult<PermissionAuditPageV1>> {
  const query = queryOf({ category, ...(before === undefined ? {} : { before: String(before) }) });
  return readSent(await authedSend(call('permissionAudit', {}, query), undefined, false, signal), permissionAuditPageV1);
}

// principalNames reads every principal's name from the operator list (GET
// /v1/principals), every page of it, for the words of the permission
// history's rows. A row whose principal the list does not name says its
// number instead.
export async function principalNames(signal?: AbortSignal): Promise<ApiResult<ReadonlyMap<number, string>>> {
  const names = new Map<number, string>();
  let before: number | undefined;
  for (let page = 0; page < maxDirectoryPages; page++) {
    const query = `limit=200${before === undefined ? '' : `&before=${String(before)}`}`;
    const result = await authed(call('listAdminPrincipals', {}, query), listPrincipalsResponseV1, false, signal);
    if (!result.ok) return result;
    for (const p of result.value.principals) names.set(p.id, p.name);
    const next = result.value.next_before;
    if (next === undefined) break;
    if (next <= 0 || (before !== undefined && next >= before)) return { ok: false, failure: 'invalid' };
    before = next;
  }
  return { ok: true, value: names };
}

// previewMemberLink asks what a member link would offer, without using it
// (POST /v2/invites/preview, no credential): the inviter, the server and the
// channels the joiner lands in.
export async function previewMemberLink(inviteCode: string): Promise<InviteResult<InvitePreviewV2>> {
  const request: InvitePreviewRequestV1 = { code: inviteCode };
  const res = await sendOpen(call('previewMemberLink'), request);
  if (res === null) return { ok: false, failure: 'network' };
  if (!res.ok) return inviteRefused(res);
  return readBody(res, invitePreviewV2);
}

// disableJoiners disables the members who joined through a link
// (POST /v1/invites/{id}/disable-joiners), for a holder of manage_members; with
// dryRun it disables none and says how many it would. Disabling asks for a
// recent proof of the operator's password, which authedSend gets first.
export async function disableJoiners(id: number, dryRun: boolean): Promise<InviteResult<DisableJoinersResponseV1>> {
  const request: DisableJoinersRequestV1 = { dry_run: dryRun };
  return readSent(await authedSend(call('disableJoiners', { id }), request), disableJoinersResponseV1);
}

// onSignedOutElsewhere calls back when another tab of this origin removes the
// lasting credential this page signed in with (it signed out, or was refused)
// or replaces it with another person's. A tab on its own operator credential
// is not affected. The browser fires the storage event only in the other tabs,
// never in the one that made the change. It returns the function that stops
// listening.
export function onSignedOutElsewhere(callback: () => void): () => void {
  return platform.credentials.onLastingChange(() => {
    if (pinned?.place !== 'lasting') return;
    // Still the credential this page signed in with: nothing changed for it.
    if (current() !== null) return;
    forgetDiagnostics();
    callback();
  });
}

// renamePrincipal changes a principal's name (issue #441): the caller's own,
// or anyone's for an operator. A refusal carries the server's code:
// principal_exists (the name, or one that looks the same, is taken),
// rate_limited (too many renames today) or invalid_request (not a valid name).
export async function renamePrincipal(id: number, name: string): Promise<ApiResult<PrincipalV0>> {
  const request: RenamePrincipalRequestV1 = { name };
  const reply = await authedSend(call('renamePrincipal', { id }), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(renamePrincipalResponseV1)(parsed).length === 0) return { ok: true, value: (parsed as RenamePrincipalResponseV1).principal };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// listChannels reads the channels the caller can use. A 401 drops the
// credential, so the caller only has to go back to sign-in.
export async function listChannels(): Promise<ApiResult<ChannelV0[]>> {
  const result = await authed(call('listChannels'), listChannelsResponse);
  if (!result.ok) return result;
  return { ok: true, value: result.value.channels };
}

// createChannel makes a public or private channel (POST /v1/channels, issues
// #981 and #991): any member the server lets create one, who becomes its only
// member and its manager. A refusal carries the server's code, never repeated
// here: channel_exists for every collision (it never says whose channel is in
// the way), rate_limited with its Retry-After, permission_denied, forbidden,
// invalid_request for a name that breaks the rule.
export async function createChannel(name: string, visibility: ChannelVisibility): Promise<InviteResult<ChannelV0>> {
  const request: CreateChannelRequestV1 = { name, visibility };
  const reply = await authedPost(call('createChannel'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  const created = await readBody(reply.res, createChannelResponseV1);
  return created.ok ? { ok: true, value: created.value.channel } : created;
}

// channelDirectory reads the channel directory (GET /v1/directory/channels,
// issue #982): every public channel and the caller's own private ones, as the
// server answers. A member count is sent only to a holder of manage_channels
// who asks for scope=all (channelDirectoryAll), and the member's pages read none.
export async function channelDirectory(): Promise<ApiResult<ChannelListingV1[]>> {
  const result = await authed(call('channelDirectory'), channelDirectoryResponseV1);
  return result.ok ? { ok: true, value: result.value.channels } : result;
}

// channelDirectoryAll reads every channel with its member count (GET
// /v1/directory/channels?scope=all, issues #982 and #1021): for a holder of
// manage_channels, who is refused with permission_denied otherwise. It reads
// no channel's content, and a private channel's name comes only to such a
// holder.
export async function channelDirectoryAll(): Promise<ApiResult<ChannelListingV1[]>> {
  const result = await authed(call('channelDirectory', {}, 'scope=all'), channelDirectoryResponseV1);
  return result.ok ? { ok: true, value: result.value.channels } : result;
}

// joinChannel joins a public channel (POST /v1/channels/{channel}/join, issue
// #982). A private channel the caller is not in is the same channel_not_found
// as one that never was. On a Private-profile server an operator's join of a
// channel made public on operator standing is 409
// operator_join_needs_confirmation; confirmOperatorStanding repeats it once
// the person has agreed (issue #3220). Unconfirmed, it sends no body, as before.
export async function joinChannel(name: string, confirmOperatorStanding = false): Promise<InviteResult<JoinChannelResponseV1>> {
  const request: JoinChannelRequestV1 | undefined = confirmOperatorStanding ? { confirm_operator_standing: true } : undefined;
  return readSent(await authedPost(call('joinChannel', { channel: name }), request), joinChannelResponseV1);
}

// leaveChannel leaves a channel (POST /v1/channels/{channel}/leave). The last
// member of a private channel is refused with channel_last_member.
export async function leaveChannel(channel: ChannelTarget): Promise<InviteResult<null>> {
  return readDone(await authedPost(channelCall('leaveChannel', channel)));
}

const directoryLimit = 100;
const maxDirectoryPages = 50;

// directoryMembers reads the community's member list (GET
// /v1/directory/members, issue #983), every page of it, in the server's order.
// What it holds is what the server answered: operator fields only if the
// server sent them, and the scope it says it applied.
export function directoryMembers(): Promise<ApiResult<ServerMembersResponseV1>> {
  return readDirectoryMembers(undefined);
}

// memberUploadStorage reads the operator list for the Members screen, keyed
// by the principal IDs it shares with the community directory.
export async function memberUploadStorage(signal: AbortSignal): Promise<ApiResult<ReadonlyMap<number, UploadStorageV1>>> {
  const storage = new Map<number, UploadStorageV1>();
  let before: number | undefined;
  for (;;) {
    const query = `state=active&limit=200${before === undefined ? '' : `&before=${String(before)}`}`;
    const result = await authed(call('listAdminPrincipals', {}, query), listPrincipalsResponseV1, false, signal);
    if (!result.ok) return result;
    for (const person of result.value.principals) {
      if (person.upload_storage !== undefined) storage.set(person.id, person.upload_storage);
    }
    const next = result.value.next_before;
    if (next === undefined) return { ok: true, value: storage };
    if (next <= 0 || (before !== undefined && next >= before)) return { ok: false, failure: 'invalid' };
    before = next;
  }
}

// agentSponsorName reads the name of agent id's sponsor, the person
// accountable for it (issue #3148), from the operator list (GET
// /v1/principals), every page of it: the agent's sponsor_id and the name of
// the principal it names. null when the agent has none or the list does not
// name it. Read only: an owner moves a sponsor with conch admin agents sponsor.
export async function agentSponsorName(id: number, signal?: AbortSignal): Promise<ApiResult<string | null>> {
  const names = new Map<number, string>();
  let sponsor: number | undefined;
  let before: number | undefined;
  for (let page = 0; page < maxDirectoryPages; page++) {
    const query = `limit=200${before === undefined ? '' : `&before=${String(before)}`}`;
    const result = await authed(call('listAdminPrincipals', {}, query), listPrincipalsResponseV1, false, signal);
    if (!result.ok) return result;
    for (const p of result.value.principals) {
      names.set(p.id, p.name);
      if (p.id === id) sponsor = p.sponsor_id;
    }
    const next = result.value.next_before;
    if (next === undefined) break;
    if (next <= 0 || (before !== undefined && next >= before)) return { ok: false, failure: 'invalid' };
    before = next;
  }
  return { ok: true, value: sponsor === undefined ? null : (names.get(sponsor) ?? null) };
}

// as, when given, is the member whose view of the list is asked for (a
// preview, issue #1517): every page carries the header on its own request.
async function readDirectoryMembers(as: number | undefined): Promise<ApiResult<ServerMembersResponseV1>> {
  const members: ServerMemberV1[] = [];
  let scope: ServerMembersResponseV1['scope'];
  let after = 0;
  for (let page = 0; page < maxDirectoryPages; page++) {
    const query = `limit=${String(directoryLimit)}${after === 0 ? '' : `&after=${String(after)}`}`;
    const request = as === undefined ? call('directoryMembers', {}, query) : previewCall('directoryMembers', as, {}, query);
    const result = await authed(request, serverMembersResponseV1);
    if (!result.ok) return result;
    members.push(...result.value.members);
    scope = result.value.scope;
    const next = result.value.after;
    if (next === undefined || next <= after) break;
    after = next;
  }
  return { ok: true, value: { members, ...(scope === undefined ? {} : { scope }) } };
}

// The five reads of a member's view, each asking the server to answer as that
// member (Preview as member, docs/design/permission-preview.md §4, issue
// #1517). The administrator's own credential is sent; the member's view comes
// back. Nothing here is a write, and the header rides only on the call that
// is built for it (previewCall), never on authed or a module setting, so no
// other request can pick it up.
export interface PreviewReads {
  readonly summary: () => Promise<ApiResult<PreviewResponseV1>>;
  readonly channels: () => Promise<ApiResult<ChannelV0[]>>;
  readonly channelDirectory: () => Promise<ApiResult<ChannelListingV1[]>>;
  readonly directoryMembers: () => Promise<ApiResult<ServerMembersResponseV1>>;
  readonly listMembers: (channel: string) => Promise<ApiResult<ChannelMemberV1[]>>;
}

export function previewAs(target: number): PreviewReads {
  return {
    summary: () => authed(previewCall('preview', target), previewResponseV1),
    channels: async () => {
      const result = await authed(previewCall('listChannels', target), listChannelsResponse);
      return result.ok ? { ok: true, value: result.value.channels } : result;
    },
    channelDirectory: async () => {
      const result = await authed(previewCall('channelDirectory', target), channelDirectoryResponseV1);
      return result.ok ? { ok: true, value: result.value.channels } : result;
    },
    directoryMembers: () => readDirectoryMembers(target),
    listMembers: async (channel) => {
      const result = await authed(previewCall('listMembers', target, { channel }), listChannelMembersResponseV1);
      return result.ok ? { ok: true, value: result.value.members } : result;
    },
  };
}

// renameChannel renames a channel by its id (issue #728): operators and this
// channel's managers. from is the name the caller's list shows
// now; the server refuses the rename when that is no longer the channel's name
// (channel_name_stale), so two operators cannot rename past each other. Other
// refusals carry their code and line as createChannel's do: channel_exists for
// a name taken (or one that reads the same), invalid_request with the rule a
// name broke. The answer is the channel as it now is. It is never repeated
// here.
export async function renameChannel(id: number, from: string, name: string): Promise<InviteResult<ChannelV0>> {
  const request: RenameChannelRequestV1 = { name, from };
  const reply = await authedSend(call('renameChannel', { id }), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  const renamed = await readBody(reply.res, renameChannelResponseV1);
  return renamed.ok ? { ok: true, value: renamed.value.channel } : renamed;
}

// setChannelTopic sets a channel's topic, or clears it with "" (PUT
// /v1/channels/{id}/topic, issue #1504): for operators and the channel's
// managers. Refusals carry their code and line as renameChannel's do:
// invalid_request with the rule the topic broke, forbidden, channel_not_found.
// The answer is the channel as it now is. It is never repeated here.
export async function setChannelTopic(id: number, topic: string): Promise<InviteResult<ChannelV0>> {
  const request: SetChannelTopicRequestV1 = { topic };
  const reply = await authedSend(call('setChannelTopic', { id }), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  const set = await readBody(reply.res, setChannelTopicResponseV1);
  return set.ok ? { ok: true, value: set.value.channel } : set;
}

// channelSettings makes a channel public or private, a default or not
// (PUT /v1/channels/{id}/settings, issue #1183): for holders of manage_channels,
// after a recent proof (reauth_required, which authedSend asks for). A refusal
// carries the server's code: channel_settings_conflict (a default channel must
// be public), permission_denied, channel_not_found. The answer is the channel
// as it now is, and whether unmarking the last default turned open sign-up off.
// `archived` (issue #844) archives or restores the channel, for the same
// holders: channel_archive_default refuses archiving a default channel, and
// the answer's channel carries archived_at while it is archived.
export async function channelSettings(id: number, request: ChannelSettingsRequestV1): Promise<InviteResult<ChannelSettingsResponseV1>> {
  return readSent(await authedSend(call('channelSettings', { id }), request), channelSettingsResponseV1);
}

// Its place and the page's words are in channelTarget.ts.
export { channelNotFound };

const nameIn = (channel: ChannelTarget) => (typeof channel === 'string' ? channel : channel.name);

// withId adds the id of the channel meant to a query, when the caller gave it.
function withId(channel: ChannelTarget, query?: string): string | undefined {
  if (typeof channel === 'string') return query;
  const id = queryOf({ channel_id: String(channel.id) });
  return query === undefined ? id : `${query}&${id}`;
}

// channelCall is call for an operation on a channel.
function channelCall(id: OperationId, channel: ChannelTarget, params: Params = {}, query?: string): Call {
  return call(id, { channel: nameIn(channel), ...params }, withId(channel, query));
}

// A channel name goes in the path as one segment.

// A page of history is the most the server returns for one call, and the
// size the client asks for. A page that comes back shorter is the last one.
export const historyLimit = 100;
const maxHistoryPages = 100;

// Batches are bounded here as well as on the server; callers never issue one
// request per message. An omitted id is handled by the reaction reducer.
export function readReactions(channel: ChannelTarget, ids: readonly number[]): Promise<ApiResult<ReactionSummariesResponseV1>> {
  if (ids.length === 0 || ids.length > MAX_REACTION_BATCH_MESSAGES || new Set(ids).size !== ids.length || ids.some((id) => !Number.isSafeInteger(id) || id <= 0)) {
    return Promise.resolve({ ok: false, failure: 'invalid', code: 'invalid_request' });
  }
  return authed(channelCall('readReactions', channel, {}, queryOf({ messages: ids.join(',') })), reactionSummariesResponseV1);
}

export function listReactors(channel: ChannelTarget, id: number, emoji: string, after = 0, limit = DEFAULT_REACTOR_LIMIT): Promise<ApiResult<ListReactorsResponseV1>> {
  return authed(channelCall('listReactors', channel, { id, emoji }, queryOf({ after: String(after), limit: String(limit) })), listReactorsResponseV1);
}

// Retrying this request repeats an explicit intention, never a toggle.
export async function writeReaction(channel: ChannelTarget, id: number, emoji: string, set: boolean): Promise<ApiResult<ReactionSummaryV1>> {
  return reactionWrite(channelCall(set ? 'setReaction' : 'removeReaction', channel, { id, emoji }));
}

export function moderateReaction(channel: ChannelTarget, id: number, principal: number, emoji?: string): Promise<ApiResult<ReactionSummaryV1>> {
  return reactionWrite(emoji === undefined ? channelCall('removeReactor', channel, { id, principal }) : channelCall('moderateReaction', channel, { id, principal, emoji }));
}

async function reactionWrite(request: Call): Promise<ApiResult<ReactionSummaryV1>> {
  const reply = await authedSend(request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) {
    try {
      const body: unknown = await reply.res.clone().json();
      if (fromServer(errorV0)(body).length === 0) {
        const error = body as ErrorV0;
        return { ok: false, failure: 'invalid', code: error.code, ...(error.retry_after_seconds === undefined ? {} : { retryAfter: error.retry_after_seconds }) };
      }
    } catch { /* A non-schema refusal remains an ordinary failure. */ }
    return refused(reply.res);
  }
  try {
    const body: unknown = await reply.res.json();
    if (fromServer(reactionSummaryV1)(body).length === 0 && (body as ReactionSummaryV1).message_id === request.params?.id) return { ok: true, value: body as ReactionSummaryV1 };
  } catch { /* A lost answer can safely be retried with the same intent. */ }
  return { ok: false, failure: 'network' };
}

// loadMessages reads one page of a channel's history: the newest page, or with
// `before` the page just below that id. The server answers newest first
// (`order=desc`; #334) and this hands it back in id order, so opening a channel
// is one request however long its history is.
export async function loadMessages(channel: ChannelTarget, before?: number): Promise<ApiResult<MessageV2[]>> {
  const cursor = before === undefined ? '' : `&before=${String(before)}`;
  const request = channelCall('listMessages', channel, {}, `order=desc&limit=${String(historyLimit)}${cursor}`);
  const result = await authed(request, listMessagesResponseV2);
  if (!result.ok) return result;
  return { ok: true, value: [...result.value.messages].reverse() };
}

export async function loadMessagesAfter(channel: ChannelTarget, after: number): Promise<ApiResult<MessageV2[]>> {
  const result = await authed(channelCall('listMessages', channel, {}, queryOf({ order: 'asc', limit: String(historyLimit), after: String(after) })), listMessagesResponseV2);
  return result.ok ? { ok: true, value: result.value.messages } : result;
}

export async function loadThread(channel: ChannelTarget, root: number, after = 0): Promise<ApiResult<ListMessagesResponseV2>> {
  return authed(channelCall('listMessages', channel, {}, queryOf({ thread: String(root), after: String(after), limit: String(historyLimit) })), listMessagesResponseV2);
}

export async function searchMessages(channel: ChannelTarget, words: string, before?: number): Promise<ApiResult<SearchMessagesResponseV2>> {
  const query = new URLSearchParams({ q: words, limit: String(historyLimit) });
  if (before !== undefined) query.set('before', String(before));
  return authed(channelCall('searchMessages', channel, {}, query.toString()), searchMessagesResponseV2);
}

// What an edit of one's own message came to (issue #845,
// docs/design/message-editing.md §4). refused is the server's no, with its
// code (message_edit_window_closed, rate_limited, …) and, for a rate limit,
// how long to wait; network is no answer, or one that cannot be trusted, and
// is safe to send again: a repeated PUT of the same text changes nothing (§3.5).
export type EditResult =
  | { readonly ok: true; readonly message: MessageV2 }
  | { readonly ok: false; readonly failure: 'unauthorized' | 'network' }
  | { readonly ok: false; readonly failure: 'refused'; readonly code?: string; readonly retryAfter?: number };

// editMessage replaces the text of one's own message. It is never repeated
// here: Save again is the person's.
export async function editMessage(channel: ChannelTarget, id: number, body: string): Promise<EditResult> {
  return withRequestDeadline(async (signal): Promise<EditResult> => {
    const request: EditMessageRequestV1 = { body };
    const reply = await authedSend(channelCall('editMessage', channel, { id }), request, false, signal);
    if (reply.kind === 'none') return { ok: false, failure: 'network' };
    if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
    const res = reply.res;
    if (res.status >= 500) return { ok: false, failure: 'network' };
    if (!res.ok) {
      try {
        const doc: unknown = await res.json();
        if (fromServer(errorV0)(doc).length === 0) {
          const { code, retry_after_seconds: retryAfter } = doc as ErrorV0;
          return { ok: false, failure: 'refused', code, ...(retryAfter === undefined ? {} : { retryAfter }) };
        }
      } catch {
        // No document, or not one.
      }
      return { ok: false, failure: 'refused' };
    }
    try {
      const parsed: unknown = await res.json();
      if (fromServer(editMessageResponseV1)(parsed).length === 0) return { ok: true, message: (parsed as EditMessageResponseV1).message };
    } catch {
      // Fall through: the body was cut off.
    }
    return { ok: false, failure: 'network' };
  }, { ok: false, failure: 'network' });
}

// messageRevisions reads one's own message's earlier versions, oldest first.
// Only the author is answered; anyone else is message_not_found.
export async function messageRevisions(channel: ChannelTarget, id: number): Promise<ApiResult<MessageRevisionV1[]>> {
  const result = await authed(channelCall('messageRevisions', channel, { id }), listMessageRevisionsResponseV1);
  return result.ok ? { ok: true, value: result.value.revisions } : result;
}

export type AscendingMessagesResult =
  | { readonly ok: true; readonly complete: boolean; readonly value: MessageV2[] }
  | { readonly ok: false; readonly failure: ApiFailure; readonly code?: string };

// loadMessagesAscending follows the server's after cursor from after. It is
// the reconciliation read after an uncertain post: match the frozen body,
// audience and attachment ids before deciding whether a retry is safe. An
// incomplete result is partial evidence only: absence from value is not proof
// that a retry is safe. The walk is complete only at a cursor-less final page.
export async function loadMessagesAscending(channel: ChannelTarget, after = 0): Promise<AscendingMessagesResult> {
  const all: MessageV2[] = [];
  let from = after;
  for (let page = 0; page < maxHistoryPages; page++) {
    const request = channelCall('listMessages', channel, {}, queryOf({ order: 'asc', limit: String(historyLimit), after: String(from) }));
    const result = await authed(request, listMessagesResponseV2);
    if (!result.ok) return result;
    all.push(...result.value.messages);
    const next = result.value.next_after;
    if (next === undefined) return { ok: true, complete: true, value: all };
    if (!Number.isSafeInteger(next) || next <= from || result.value.messages.length === 0) {
      return { ok: true, complete: false, value: all };
    }
    from = next;
  }
  return { ok: true, complete: false, value: all };
}

// The most notices one read asks for (the server's own most), and the most
// pages the client reads: a channel has few notices, and a server that keeps
// answering with more is not followed for ever.
export const noticesLimit = 200;
export const maxNoticePages = 20;

// loadChannelNotices reads a channel's notices (issue #3189), oldest first,
// following next_after until the server has no more. A next_after that does
// not move forward ends the read with what came.
export async function loadChannelNotices(channel: ChannelTarget): Promise<ApiResult<ChannelNoticeV1[]>> {
  const all: ChannelNoticeV1[] = [];
  let after = 0;
  for (let page = 0; page < maxNoticePages; page++) {
    const request = channelCall('listChannelNotices', channel, {}, queryOf({ after: String(after), limit: String(noticesLimit) }));
    const result = await authed(request, listChannelNoticesResponseV1);
    if (!result.ok) return result;
    all.push(...result.value.notices);
    const next = result.value.next_after;
    if (next === undefined || !Number.isSafeInteger(next) || next <= after || result.value.notices.length === 0) break;
    after = next;
  }
  return { ok: true, value: all };
}

export async function listMembers(channel: ChannelTarget): Promise<ApiResult<ChannelMemberV1[]>> {
  const result = await authed(channelCall('listMembers', channel), listChannelMembersResponseV1);
  return result.ok ? { ok: true, value: result.value.members } : result;
}

// How many ids one authors call may ask about (pkg/schema
// MaxChannelAuthorIDs): the server refuses more.
export const authorBatch = 100;

// channelAuthors names the people who wrote in a channel but are not in the
// list the page holds (GET /v1/channels/{channel}/authors, design §13.5): a
// message's author stays named for everyone who can read the message. The ids
// go in batches of at most authorBatch. What comes back is only what the
// server named for an id that was asked: another id in an answer is dropped,
// and a batch that did not answer names nobody (those ids read #<id>). A 401
// is the whole call's failure, so the page signs out.
export async function channelAuthors(channel: ChannelTarget, ids: readonly number[]): Promise<ApiResult<ChannelAuthorV1[]>> {
  const wanted = [...new Set(ids)].filter((id) => Number.isSafeInteger(id) && id > 0);
  const named = new Map<number, ChannelAuthorV1>();
  for (let from = 0; from < wanted.length; from += authorBatch) {
    const batch = wanted.slice(from, from + authorBatch);
    const result = await authed(channelCall('channelAuthors', channel, {}, queryOf({ ids: batch.join(',') })), channelAuthorsResponseV1);
    if (!result.ok) {
      if (result.failure === 'unauthorized') return result;
      continue;
    }
    for (const author of result.value.authors) {
      if (batch.includes(author.principal_id)) named.set(author.principal_id, author);
    }
  }
  return { ok: true, value: [...named.values()] };
}

// The server answers 409 operator_join_needs_confirmation when the caller adds
// themself to a private channel on operator standing; confirmOperatorStanding
// repeats the call once the person has agreed (issue #3160).
export const operatorJoinNeedsConfirmation = 'operator_join_needs_confirmation';

export async function addChannelMember(channel: ChannelTarget, name: string, confirmOperatorStanding = false): Promise<InviteResult<ChannelMemberV1>> {
  const request: AddChannelMemberRequestV1 = confirmOperatorStanding ? { name, confirm_operator_standing: true } : { name };
  return readSent(await authedPost(channelCall('addMember', channel), request), channelMemberV1);
}

// What adding a person by id gave: added is a 201 (a new member), not added a
// 200 (already in the channel, left exactly as they were).
export interface MemberAddition {
  readonly added: boolean;
  readonly member: ChannelMemberV1;
}

// addChannelMemberById is the server's add-if-absent form (POST
// /v1/channels/{channel}/members {id, can_decide}): it can never change an
// existing member's right to decide approvals, so it needs no read first.
export async function addChannelMemberById(channel: string, id: number, canDecide: boolean, confirmOperatorStanding = false): Promise<InviteResult<MemberAddition>> {
  const request: AddChannelMemberRequestV1 = confirmOperatorStanding ? { id, can_decide: canDecide, confirm_operator_standing: true } : { id, can_decide: canDecide };
  const reply = await authedPost(call('addMember', { channel }), request);
  const result = await readSent(reply, channelMemberV1);
  if (!result.ok) return result;
  return { ok: true, value: { added: reply.kind === 'reply' && reply.res.status === 201, member: result.value } };
}

export async function putChannelMember(channel: ChannelTarget, principal: number, request: PutChannelMemberRequestV1): Promise<InviteResult<null>> {
  return readDone(await authedSend(channelCall('putMember', channel, { principal }), request));
}

export async function removeChannelMember(channel: ChannelTarget, principal: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(channelCall('removeMember', channel, { principal })));
}

export async function listNets(channel: ChannelTarget): Promise<ApiResult<NetV1[]>> {
  const result = await authed(channelCall('listNets', channel), listNetsResponseV1);
  return result.ok ? { ok: true, value: result.value.nets } : result;
}

// What happened to a post. refused is an answer saying no (nothing was
// stored); unconfirmed is no answer, or one that cannot be trusted, so the
// message may or may not be there.
export type PostResult =
  | { readonly ok: true; readonly message: MessageV2 }
  | { readonly ok: false; readonly outcome: 'unauthorized' | 'unconfirmed' }
  // reason is the server's own line for the refusal, one line, or a plain
  // one of ours when the answer carried none; code is its code, when it had
  // one.
  | { readonly ok: false; readonly outcome: 'refused'; readonly reason: string; readonly code?: string };

async function requestError(res: Response): Promise<ErrorV0 | undefined> {
  try {
    const body: unknown = await res.json();
    if (fromServer(errorV0)(body).length === 0) return body as ErrorV0;
  } catch {
    // No document, or not one.
  }
  return undefined;
}

function requestRefusalLine(message: string, fallback: string): string {
  const line = message.replace(/\s+/g, ' ').trim();
  return line === '' ? fallback : line.length > 300 ? `${line.slice(0, 299)}…` : line;
}

// requestRefusal is the line and code of an error document, or a fallback
// specific to the request when there is no usable document.
async function requestRefusal(res: Response, fallback: string): Promise<{ readonly reason: string; readonly code?: string }> {
  const doc = await requestError(res);
  if (doc === undefined) return { reason: fallback };
  return { reason: requestRefusalLine(doc.message, fallback), code: doc.code };
}

const postRefusal = (res: Response) => requestRefusal(res, 'The server refused the message');

// postMessage sends one message, to the whole channel or, with an audience, to
// a net or a list of principals, with a payload (an attachment's file ids, say)
// when it carries one. It is never repeated here: sending again is the
// caller's, on a click.
export async function postMessage(channel: ChannelTarget, body: string, audience?: Audience, payload?: Payload, threadRootId?: number): Promise<PostResult> {
  const request: PostMessageRequestV2 = {
    body,
    ...(audience === undefined ? {} : { audience }),
    ...(payload === undefined ? {} : { payload }),
    ...(threadRootId === undefined ? {} : { thread_root_id: threadRootId }),
  };
  const reply = await authedPost(channelCall('postMessage', channel), request);
  if (reply.kind === 'none') return { ok: false, outcome: 'unconfirmed' };
  if (reply.kind === 'unauthorized') return { ok: false, outcome: 'unauthorized' };
  const res = reply.res;
  // A 5xx may come from something in front of conchd after it stored the message.
  if (res.status >= 500) return { ok: false, outcome: 'unconfirmed' };
  if (!res.ok) return { ok: false, outcome: 'refused', ...(await postRefusal(res)) };
  try {
    const parsed: unknown = await res.json();
    if (fromServer(postMessageResponseV2)(parsed).length === 0) return { ok: true, message: (parsed as { message: MessageV2 }).message };
  } catch {
    // Fall through: the body was cut off.
  }
  return { ok: false, outcome: 'unconfirmed' };
}

// How long a typing signal may take: past it, it is no longer worth anything.
const typingTimeout = 5_000;

// sendTyping says the person is writing (or has stopped) to the audience the
// message would go to (issue #1829). Nothing is shown for a failure: a 404
// with no document, or a 405, is a server without the route.
export async function sendTyping(channel: ChannelTarget, draft: TypingDraft, stopped: boolean): Promise<TypingAnswer> {
  const request: TypingRequestV1 = {
    ...(draft.audience === undefined ? {} : { audience: draft.audience }),
    ...(draft.threadRootId === undefined ? {} : { thread_root_id: draft.threadRootId }),
    ...(stopped ? { stopped: true } : {}),
  };
  const reply = await authedSend(channelCall('sendTyping', channel), request, false, AbortSignal.timeout(typingTimeout));
  if (reply.kind !== 'reply') return 'failed';
  if (reply.res.ok) return 'ok';
  if (reply.res.status === 405) return 'unsupported';
  return reply.res.status === 404 && (await refusalCode(reply.res)) === undefined ? 'unsupported' : 'failed';
}

// File attachments (issue #762): the browser face of the routes of issue #23.

// fileAttachmentPayload builds the registered payload from generated types.
// The server enforces ownership, channel, count and single-use attachment.
export function fileAttachmentPayload(fileIds: readonly number[]): Payload {
  const data: FileAttachmentV1 = { file_ids: [...fileIds] };
  return { schema: fileAttachmentPayloadSchema, data };
}

// What an upload came to. cancelled is the person's own Cancel; refused is the
// server's no, with its code (uploads_disabled, file_too_large, …) and its own
// line; network is no answer at all, which for an upload is safe to try again:
// the bytes are content-addressed and no message attached them. A retry makes
// another row. Completed rows and bytes have no automatic retention cleanup,
// whether or not the client learns their ids.
export type UploadResult =
  | { readonly ok: true; readonly file: FileV1 }
  | { readonly ok: false; readonly outcome: 'cancelled' }
  | { readonly ok: false; readonly outcome: 'unauthorized' }
  | { readonly ok: false; readonly outcome: 'network' }
  | ({ readonly ok: false; readonly outcome: 'refused' } & UploadRefusal);

interface UploadRefusal {
  readonly reason: string;
  readonly code?: string;
  readonly retryAfter?: number;
}

export async function readUploadRefusal(res: Response): Promise<UploadRefusal> {
  const doc = await requestError(res);
  const code = doc?.code ?? (res.status === 413 ? 'file_too_large' : res.status === 429 ? 'rate_limited' : undefined);
  const reason = requestRefusalLine(doc?.message ?? '', 'The server refused the upload');
  if (code === undefined) return { reason };
  if (code !== 'rate_limited') return { reason, code };
  const wait = doc?.retry_after_seconds ?? Number(res.headers.get('Retry-After'));
  return { reason, code, ...(Number.isSafeInteger(wait) && wait > 0 ? { retryAfter: wait } : {}) };
}

// uploadFile stores one file in a channel (POST /v2/channels/{channel}/files):
// the bytes are the request body itself (not JSON, not multipart), and the
// declared media type goes as the Content-Type, which the server reduces to
// type/subtype, records, and never serves back. Progress is an honest
// indeterminate state, with Cancel through signal: fetch cannot stream a
// request body portably (Chrome-only, and a streamed body would defeat the
// server's early 413, which answers before reading), so a byte counter would
// be a lie. A 401 signs out, as everywhere.
export async function uploadFile(channel: ChannelTarget, name: string, mediaType: string, bytes: Blob, signal: AbortSignal): Promise<UploadResult> {
  const reply = await authedFile((token) => platform.http.upload(channelCall('uploadFile', channel, {}, fileQuery(name)), token, mediaType, bytes, signal), signal);
  if (reply.kind === 'unauthorized') return { ok: false, outcome: 'unauthorized' };
  if (reply.kind === 'none') return { ok: false, outcome: signal.aborted ? 'cancelled' : 'network' };
  const { res } = reply;
  if (!res.ok) return { ok: false, outcome: 'refused', ...(await readUploadRefusal(res)) };
  try {
    const parsed: unknown = await res.json();
    if (fromServer(fileV1)(parsed).length === 0) return { ok: true, file: parsed as FileV1 };
  } catch {
    // Fall through: the body was cut off.
  }
  // The created row and bytes persist even when their id is lost here.
  return { ok: false, outcome: 'refused', reason: 'The server’s answer was not readable' };
}

// What reading a file gave. unavailable is the server's one 404 (file_not_found),
// which covers "no such file", "not your channel" and "not a message you may
// see" alike: it is quiet, and never a sign-out.
export type FileResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly failure: 'unavailable' | ApiFailure };

// getFileMeta reads a file's metadata (GET /v2/files/{id}/meta).
export async function getFileMeta(id: number): Promise<FileResult<FileV1>> {
  const result = await authed(call('fileMeta', { id }), fileV1);
  if (!result.ok && result.failure === 'invalid' && result.code === 'file_not_found') return { ok: false, failure: 'unavailable' };
  return result;
}

// fetchFileBytes reads a file's bytes (GET /v2/files/{id}). The download is
// always application/octet-stream with nosniff: the caller that renders them
// must validate the content itself, and never trust the stored media type.
export async function fetchFileBytes(id: number): Promise<FileResult<Blob>> {
  const reply = await authedFile((token) => platform.http.download(call('fileBytes', { id }), token));
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  const { res } = reply;
  if (res.status === 404) {
    await discard(res);
    return { ok: false, failure: 'unavailable' };
  }
  if (!res.ok) {
    await discard(res);
    return { ok: false, failure: 'invalid' };
  }
  try {
    return { ok: true, value: await res.blob() };
  } catch {
    return { ok: false, failure: 'network' };
  }
}

// Avatar bytes have a versioned, private HTTP cache. The server may return
// a newer picture for an old ?v=, so only keep bytes under the matching ETag.
export async function fetchAvatar(id: number, sha256: string, signal: AbortSignal): Promise<FileResult<Blob>> {
  const request = call('avatarBytes', { id }, queryOf({ v: sha256 }));
  const reply = await authedFile((token) => platform.http.download(request, token, signal), signal);
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  const { res } = reply;
  if (!res.ok) {
    await discard(res);
    const unavailable = res.status === 404 || (platform.name === 'desktop' && res.status === 501);
    return { ok: false, failure: unavailable ? 'unavailable' : 'network' };
  }
  // A weak ETag from a proxy does not identify the exact bytes for this hash.
  if (res.headers.get('ETag') !== `"${sha256}"`) {
    await discard(res);
    return { ok: false, failure: 'invalid' };
  }
  try {
    return { ok: true, value: await res.blob() };
  } catch {
    return { ok: false, failure: 'network' };
  }
}

export type AvatarWriteResult<T> =
  | { readonly ok: true; readonly value: T }
  | Extract<UploadResult, { readonly ok: false }>;

async function avatarWrite<T>(reply: PostReply, signal: AbortSignal, read: (res: Response) => Promise<T>): Promise<AvatarWriteResult<T>> {
  if (signal.aborted) return { ok: false, outcome: 'cancelled' };
  if (reply.kind === 'unauthorized') return { ok: false, outcome: 'unauthorized' };
  if (reply.kind === 'none') return { ok: false, outcome: 'network' };
  if (!reply.res.ok) return { ok: false, outcome: 'refused', ...(await requestRefusal(reply.res, 'The server refused the picture change')) };
  try {
    return { ok: true, value: await read(reply.res) };
  } catch {
    return { ok: false, outcome: 'refused', reason: 'The server’s answer was not readable' };
  }
}

export async function putAvatar(id: number, bytes: Blob, signal: AbortSignal): Promise<AvatarWriteResult<PrincipalAvatarV1>> {
  if (bytes.size > MAX_AVATAR_UPLOAD_BYTES) return { ok: false, outcome: 'refused', reason: 'The picture is too large', code: 'file_too_large' };
  const request = call('putAvatar', { id });
  const reply = await authedFile((token) => platform.http.upload(request, token, AVATAR_MEDIA_TYPE, bytes, signal), signal);
  return avatarWrite(reply, signal, async (res) => {
    const avatar = await readBody(res, principalAvatarV1);
    if (!avatar.ok || avatar.value.principal_id !== id) throw new Error('Invalid avatar response');
    return avatar.value;
  });
}

export async function deleteAvatar(id: number, signal: AbortSignal): Promise<AvatarWriteResult<null>> {
  const reply = await authedSend(call('deleteAvatar', { id }), undefined, false, signal);
  return avatarWrite(reply, signal, async (res) => {
    await discard(res);
    return null;
  });
}

// Read state (UX-02). Both calls are for people: an agent credential, or
// conchd with authentication off, is refused with one of the codes below and
// the caller then asks for nothing more.
export const readStateRefusals: readonly string[] = ['read_state_require_auth', 'human_required'];

// listReadState reads the caller's mark and unread count in every channel they
// are in, by channel id.
export async function listReadState(): Promise<ApiResult<ReadStateV1[]>> {
  const result = await authed(call('listReadState'), listReadStateResponseV1);
  return result.ok ? { ok: true, value: result.value.read_state } : result;
}

// markRead asks for the caller's mark in a channel to move to message `id`. The
// answer is the state as stored: the mark only moves forward, so it may be
// ahead of `id`. A refusal carries its status, also when a proxy made it and
// it holds no Conch document, and the seconds a Retry-After asks for.
export async function markRead(channel: ChannelTarget, id: number): Promise<ApiResult<ReadStateV1>> {
  const request: MarkReadRequestV1 = { last_read_id: id };
  const reply = await authedSend(channelCall('markRead', channel), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) {
    const { status } = reply.res;
    const retryAfter = Number.parseInt(reply.res.headers.get('Retry-After') ?? '', 10);
    return { ...(await refused(reply.res)), status, ...(Number.isFinite(retryAfter) && retryAfter >= 0 ? { retryAfter } : {}) };
  }
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(readStateV1)(parsed).length === 0) return { ok: true, value: parsed as ReadStateV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

export type NotificationPolicy = 'off' | 'mentions' | 'all';
export interface NotificationPreferences {
  readonly policy: NotificationPolicy;
  readonly muted: readonly number[];
  readonly mutedDms?: readonly number[];
  readonly native: boolean;
}

const emptyNotificationPreferences: NotificationPreferences = { policy: 'off', muted: [], mutedDms: [], native: false };
export const notificationPreferencesKey = (origin: string, account: number) => `conch.web.notifications.v1.${origin}.${String(account)}`;

export function readNotificationPreferences(origin: string, account: number): NotificationPreferences {
  try {
    const raw: unknown = JSON.parse(platform.credentials.readPreference(notificationPreferencesKey(origin, account)) ?? 'null');
    if (typeof raw !== 'object' || raw === null) return emptyNotificationPreferences;
    const value = raw as { policy?: unknown; muted?: unknown; mutedDms?: unknown; native?: unknown };
    const ids = (list: unknown): number[] => Array.isArray(list)
      ? list.filter((id): id is number => typeof id === 'number' && Number.isSafeInteger(id) && id > 0)
      : [];
    return {
      policy: value.policy === 'mentions' || value.policy === 'all' ? value.policy : 'off',
      muted: ids(value.muted),
      mutedDms: ids(value.mutedDms),
      native: value.native === true,
    };
  } catch {
    return emptyNotificationPreferences;
  }
}

export function writeNotificationPreferences(origin: string, account: number, preferences: NotificationPreferences): boolean {
  try {
    return platform.credentials.writePreference(notificationPreferencesKey(origin, account), JSON.stringify(preferences));
  } catch {
    // Storage can be unavailable; the in-memory preference still applies.
    return false;
  }
}

// Background push (issue #1826, docs/design/mobile-notifications.md O6). The
// browser subscribes through its service worker, hands the subscription to
// conchd as a registration (platform web, transport webpush), and mirrors its
// own notification policy to the server's copy, which is what the sender
// reads to decide whether to wake it. The local preferences stay the source
// of truth (design D-5). The worker holds no credential.

export function pushConfig(): Promise<ApiResult<PushConfigV1>> {
  return authed(call('pushConfig'), pushConfigV1);
}

export async function ownPushRegistrations(): Promise<ApiResult<PushRegistrationV1[]>> {
  const result = await authed(call('listPushRegistrations'), listOwnPushRegistrationsResponseV1);
  return result.ok ? { ok: true, value: result.value.registrations } : result;
}

// createPushRegistration registers a subscription as this credential's address
// for wakes. The refusal carries the server's code (push_not_configured,
// push_endpoint_refused, and the like).
export async function createPushRegistration(target: PushSubscriptionTarget): Promise<ApiResult<PushRegistrationV1>> {
  const request: CreatePushRegistrationRequestV1 = {
    transport: 'webpush',
    platform: 'web',
    app: platform.services.origin(),
    endpoint: target.endpoint,
    p256dh: target.p256dh,
    auth: target.auth,
  };
  const reply = await authedSend(call('createPushRegistration'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  const body = await readBody(reply.res, pushRegistrationV1);
  return body.ok ? body : { ok: false, failure: 'invalid' };
}

// endPushRegistration ends one of this credential's registrations. One the
// server has already ended, or never issued, is the same 404 and counts as
// ended: that is what the caller wanted. signal bounds the request.
export async function endPushRegistration(id: string, signal?: AbortSignal): Promise<ApiResult<null>> {
  const reply = await authedSend(call('endPushRegistration', { id }), undefined, false, signal);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (reply.res.status === 404) {
    await discard(reply.res);
    return { ok: true, value: null };
  }
  if (!reply.res.ok) return refused(reply.res);
  return { ok: true, value: null };
}

// pkg/schema MaxMutedChannels.
export const maxMutedChannels = 256;

// serverMutes is the mutes the server's copy can hold: past the bound, the
// newest (the last muted) are kept, since the one just muted is the one the
// person is waiting to go quiet.
export function serverMutes(muted: readonly number[]): number[] {
  return muted.slice(-maxMutedChannels);
}

// serverNotificationPreferences reads the server's copy of this credential's
// notification policy. A read has a budget of its own, apart from the writes'.
export function serverNotificationPreferences(): Promise<ApiResult<NotificationPreferencesV1>> {
  return authed(call('getNotificationPreferences'), notificationPreferencesV1);
}

// pendingNotificationsV2 reads one page of this credential's pending feed
// from after, an opaque cursor the server gave ('' for the start). The page
// carries the status of a refusal: a 400 is a cursor the server no longer
// accepts (it restarted), and the walk starts again.
export function pendingNotificationsV2(after: string): Promise<ApiResult<ListPendingNotificationsResponseV2>> {
  return authed(call('listPendingNotificationsV2', undefined, after === '' ? undefined : queryOf({ after })), listPendingNotificationsResponseV2, true);
}

// mirrorNotificationPreferences writes the browser's policy and channel mutes
// to the server's copy for this credential. Preserve the existing preview
// and quiet switches. The worker shows no text regardless of their values.
// A refusal for the write budget carries the server's Retry-After.
export async function mirrorNotificationPreferences(policy: NotificationPolicy, muted: readonly number[], current?: NotificationPreferencesV1): Promise<ApiResult<null>> {
  if (current === undefined) {
    const result = await serverNotificationPreferences();
    if (!result.ok) return result;
    current = result.value;
  }
  const request: PutNotificationPreferencesRequestV1 = {
    policy,
    muted: serverMutes(muted),
    preview: current.preview,
    quiet_when_unreachable: current.quiet_when_unreachable,
  };
  const reply = await authedSend(call('putNotificationPreferences'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) {
    const wait = Number(reply.res.headers.get('Retry-After'));
    const refusal = await refused(reply.res);
    return Number.isFinite(wait) && wait > 0 ? { ...refusal, retryAfter: wait } : refusal;
  }
  await discard(reply.res);
  return { ok: true, value: null };
}

// What this browser keeps of its background push: the id of the registration
// and the account it was made for, beside the other preferences of this origin.
// One browser holds one subscription for the client's scope, so one record: an
// account that is not the record's never ends, or drops, what is another's.
export interface PushRecord {
  readonly id: string;
  readonly account: number;
}

const pushRegistrationKey = (origin: string) => `conch.web.push.v1.${origin}`;

export function readPushRegistration(): PushRecord | null {
  try {
    const raw = platform.credentials.readPreference(pushRegistrationKey(platform.services.origin()));
    if (raw === null || raw === '') return null;
    const record = JSON.parse(raw) as { id?: unknown; account?: unknown };
    return typeof record.id === 'string' && record.id !== '' && typeof record.account === 'number' ? { id: record.id, account: record.account } : null;
  } catch {
    return null;
  }
}

export function keepPushRegistration(record: PushRecord | null): void {
  try {
    platform.credentials.writePreference(pushRegistrationKey(platform.services.origin()), record === null ? '' : JSON.stringify(record));
  } catch {
    // Storage can be unavailable; the registration then ends with its
    // credential at sign-out.
  }
}

// onPushRegistrationChange calls listener when another tab of this origin
// turns background push on or off, and returns the function that stops it.
export function onPushRegistrationChange(listener: () => void): () => void {
  return platform.credentials.onLastingChange(listener, pushRegistrationKey(platform.services.origin()));
}

// heldPlace is where the credential in use is kept: only a lasting one (a
// member's) is offered background push, since a tab's ends with the tab
// without a sign-out to end the registration.
export function heldPlace(): Place | null {
  return current()?.place ?? null;
}

// pushSignOutWait bounds the push request a sign-out makes: the revoke that
// follows ends the registration anyway.
const pushSignOutWait = 3000;

// abortAfter is a signal that aborts after ms: AbortSignal.timeout where the
// browser has it (Chrome 103), else a controller and a timer.
function abortAfter(ms: number): AbortSignal {
  if (typeof AbortSignal.timeout === 'function') return AbortSignal.timeout(ms);
  const controller = new AbortController();
  setTimeout(() => {
    controller.abort();
  }, ms);
  return controller.signal;
}

// endPush ends this browser's background push for account: the registration
// at the server, then the subscription here. force drops the subscription and
// the record even when the server could not be told, and bounds the request,
// which a sign-out does: the credential the registration belongs to is about
// to end, and with it the registration. It resolves to whether nothing is left
// behind. It makes no request, and drops nothing, for a browser that never
// registered or whose record is another account's.
export async function endPush(account: number, force = false): Promise<boolean> {
  const push = platform.services.push;
  const record = readPushRegistration();
  if (push === undefined || record === null || record.account !== account) return true;
  const ended = await endPushRegistration(record.id, force ? abortAfter(pushSignOutWait) : undefined);
  if (!ended.ok && !force) return false;
  try {
    await push.unsubscribe();
  } catch {
    // The browser refused to drop it; with no registration it wakes nothing.
  }
  keepPushRegistration(null);
  return ended.ok;
}

// forgetPush drops the subscription and the record here, with no request: for
// a credential that is already gone and took its registrations with it. With
// an account it leaves another account's record alone.
export async function forgetPush(account?: number): Promise<void> {
  const record = readPushRegistration();
  if (record === null || (account !== undefined && record.account !== account)) return;
  try {
    await platform.services.push?.unsubscribe();
  } catch {
    // Nothing is registered to wake it.
  }
  // The record is cleared only if it is still the one dropped: a registration
  // another tab (or enable) made in the gap is not this call's to clear.
  const now = readPushRegistration();
  if (now?.id === record.id && now.account === record.account) keepPushRegistration(null);
}

// The approval cards seen in each channel (issue #2688): approval ids only,
// kept in this browser for one account on one server, so that after a reload
// the decided ones are read again by id (GET /v1/approvals/{id}). What a card
// says always comes from the server. This hands back the ids for one channel,
// the most recent last; an unreadable value is none.
const approvalCardsKey = (origin: string, account: number) => `conch.web.approval-cards.v1.${origin}.${String(account)}`;
const approvalCardsMost = 20;

function readApprovalCardsAll(account: number): Record<string, number[]> {
  try {
    const raw: unknown = JSON.parse(platform.credentials.readPreference(approvalCardsKey(platform.services.origin(), account)) ?? 'null');
    if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return {};
    const all: Record<string, number[]> = {};
    for (const [channel, ids] of Object.entries(raw)) {
      if (!Array.isArray(ids)) continue;
      const kept = ids.filter((v): v is number => typeof v === 'number' && Number.isSafeInteger(v) && v > 0).slice(-approvalCardsMost);
      if (kept.length > 0) all[channel] = kept;
    }
    return all;
  } catch {
    return {};
  }
}

export function readApprovalCards(account: number, channelId: number): number[] {
  return readApprovalCardsAll(account)[String(channelId)] ?? [];
}

export function writeApprovalCards(account: number, channelId: number, ids: readonly number[]): void {
  const kept = [...new Set(ids)].slice(-approvalCardsMost);
  const all = Object.fromEntries(Object.entries(readApprovalCardsAll(account)).filter(([channel]) => channel !== String(channelId)));
  if (kept.length > 0) all[String(channelId)] = kept;
  try {
    platform.credentials.writePreference(approvalCardsKey(platform.services.origin(), account), JSON.stringify(all));
  } catch {
    // Storage can be unavailable; the cards last until the page closes.
  }
}

// How a person arranges the channel list (issue #1493): favorites, groups and
// the order in them, kept in this browser for one account on one server. It is
// a view and nothing more; arrangement.ts reads whatever is here defensively,
// so this hands back the raw parsed value (null when none or unreadable).
export const arrangementKey = (origin: string, account: number) => `conch.web.arrangement.v1.${origin}.${String(account)}`;

export function readArrangement(origin: string, account: number): unknown {
  try {
    return JSON.parse(platform.credentials.readPreference(arrangementKey(origin, account)) ?? 'null') as unknown;
  } catch {
    return null;
  }
}

export function writeArrangement(origin: string, account: number, value: unknown): boolean {
  try {
    return platform.credentials.writePreference(arrangementKey(origin, account), JSON.stringify(value));
  } catch {
    // Storage can be unavailable; the arrangement still applies until the page closes.
    return false;
  }
}

const appearancePreferencesKey = (origin: string, account: number) => `conch.web.appearance.v1.${origin}.${String(account)}`;

export function readAppearancePreferences(origin: string, account: number): AppearancePreferences {
  try {
    const raw: unknown = JSON.parse(platform.credentials.readPreference(appearancePreferencesKey(origin, account)) ?? 'null');
    if (typeof raw !== 'object' || raw === null) return defaultAppearance;
    const value = raw as { theme?: unknown; accent?: unknown; density?: unknown };
    return {
      theme: typeof value.theme === 'string' && (appearanceThemes as readonly string[]).includes(value.theme) ? value.theme as AppearancePreferences['theme'] : defaultAppearance.theme,
      accent: typeof value.accent === 'string' && (appearanceAccents as readonly string[]).includes(value.accent) ? value.accent as AppearancePreferences['accent'] : defaultAppearance.accent,
      density: typeof value.density === 'string' && (appearanceDensities as readonly string[]).includes(value.density) ? value.density as AppearancePreferences['density'] : defaultAppearance.density,
    };
  } catch {
    return defaultAppearance;
  }
}

export function writeAppearancePreferences(origin: string, account: number, preferences: AppearancePreferences): void {
  try {
    platform.credentials.writePreference(appearancePreferencesKey(origin, account), JSON.stringify(preferences));
  } catch {
    // Storage can be unavailable; the in-memory preference still applies.
  }
}

// The microphone mode the person chose for voice (issue #1244): a per-browser,
// non-secret preference. Absent, unreadable or anything else is no choice (null),
// and the voice client then starts in open microphone.
// web/e2e/fixtures.ts's rememberPushToTalk writes this key by name: rename both.
const voiceModeKey = 'conch.web.voice.mode.v1';

export function readVoiceMode(): 'ptt' | 'open' | null {
  try {
    const kept = platform.credentials.readPreference(voiceModeKey);
    return kept === 'ptt' || kept === 'open' ? kept : null;
  } catch {
    return null;
  }
}

export function writeVoiceMode(mode: 'ptt' | 'open'): void {
  try {
    platform.credentials.writePreference(voiceModeKey, mode);
  } catch {
    // Storage can be unavailable; the choice lasts until the page reloads.
  }
}

// Whether the call view hides people whose cameras are off (issue #1487): a
// per-browser, non-secret preference. Absent, unreadable or anything else is
// the default, showing everyone.
const hideNonVideoKey = 'conch.web.voice.hide-non-video.v1';

export function readHideNonVideo(): boolean {
  try {
    return platform.credentials.readPreference(hideNonVideoKey) === 'on';
  } catch {
    return false;
  }
}

export function writeHideNonVideo(hide: boolean): void {
  try {
    platform.credentials.writePreference(hideNonVideoKey, hide ? 'on' : 'off');
  } catch {
    // Storage can be unavailable; the choice lasts until the page reloads.
  }
}

// Whether the sharer hid the preview of their own screen (#2197, #2864): a
// non-secret preference, kept like Hide non-video participants.
const sharePreviewHiddenKey = 'conch.web.voice.share-preview-hidden.v1';

export function readSharePreviewHidden(): boolean {
  try {
    return platform.credentials.readPreference(sharePreviewHiddenKey) === 'on';
  } catch {
    return false;
  }
}

export function writeSharePreviewHidden(hidden: boolean): void {
  try {
    platform.credentials.writePreference(sharePreviewHiddenKey, hidden ? 'on' : 'off');
  } catch {
    // Storage can be unavailable; the choice lasts until the page reloads.
  }
}

// The last share quality chosen in this browser: a non-secret preference.
const shareQualityKey = 'conch.web.voice.share-quality.v1';

// keptShareQuality is the quality chosen earlier in this browser, or null if
// none was (or the storage is refused, or what is stored is not a quality):
// the desktop's default differs from the browser's (issue #1581), so it must
// tell a choice from the default. The resolution may be 'auto' (issue #1659),
// which the browser offers and the desktop reads as its own default.
export function keptShareQuality(): ShareQuality | null {
  try {
    const raw: unknown = JSON.parse(platform.credentials.readPreference(shareQualityKey) ?? 'null');
    if (typeof raw !== 'object' || raw === null) return null;
    const kept = raw as { resolution?: unknown; frameRate?: unknown };
    const resolution = kept.resolution === 'auto' || kept.resolution === '480p' || kept.resolution === '720p'
      || kept.resolution === '1080p' || kept.resolution === '1440p' || kept.resolution === 'source' ? kept.resolution : null;
    const frameRate = kept.frameRate === 15 || kept.frameRate === 30 || kept.frameRate === 60 ? kept.frameRate : null;
    // Auto is always 30 fps, whatever rate was stored with it.
    return resolution === null || frameRate === null ? null : { resolution, frameRate: resolution === 'auto' ? 30 : frameRate };
  } catch {
    return null;
  }
}

export function readShareQuality(): ShareQuality {
  return keptShareQuality() ?? defaultShareQuality;
}

export function writeShareQuality(quality: ShareQuality): void {
  try {
    platform.credentials.writePreference(shareQualityKey, JSON.stringify(quality));
  } catch {
    // Storage can be unavailable; the in-memory preference still applies.
  }
}

// The setup card's "Decide later" (ADR-014 design §10.2): a per-browser,
// per-account, non-secret mark that keeps the card from showing again.
const setupCardKey = (origin: string, account: number) => `conch.web.setup-card.v1.${origin}.${String(account)}`;

export function setupCardDismissed(origin: string, account: number): boolean {
  try {
    return platform.credentials.readPreference(setupCardKey(origin, account)) === 'dismissed';
  } catch {
    return false;
  }
}

export function dismissSetupCard(origin: string, account: number): void {
  try {
    platform.credentials.writePreference(setupCardKey(origin, account), 'dismissed');
  } catch {
    // Storage can be unavailable; the card stays dismissed until the page reloads.
  }
}

// requestTicket asks for a single-use ticket to open a socket with.
async function requestTicket(): Promise<ApiResult<WSTicketV1>> {
  const reply = await authedPost(call('wsTicket'));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return { ok: false, failure: 'invalid' };
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(wsTicketV1)(parsed).length === 0) return { ok: true, value: parsed as WSTicketV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// The page's sockets. The occupancy socket (issue #596) is a voice socket to
// the diagnostic ring, whose vocabulary has no word of its own for it, but it
// keeps its own count of tries, so a presence socket's losses are not added
// to it. The person stream (issue #2040) is an events socket to the ring, for
// the same reason, and counts its own tries.
type SocketName = DiagnosticSocket | 'occupancy' | 'person';
const diagnosticOf: Record<SocketName, DiagnosticSocket> = { messages: 'messages', events: 'events', voice: 'voice', occupancy: 'voice', person: 'events' };

// How many times each socket has been tried since it was last open, for the
// diagnostic ring: 0 while it is open or was never lost.
const retries: Record<SocketName, number> = { messages: 0, events: 0, voice: 0, occupancy: 0, person: 0 };
const lost: Record<SocketName, boolean> = { messages: false, events: false, voice: false, occupancy: false, person: false };

type SocketQuery = Readonly<Record<string, string>>;

// connect waits for any credential replacement, resolves the query (probing
// first if needed), asks for a ticket with the credential and opens the socket
// that the query names, with the ticket added. The ticket is single use, so a
// reconnect calls this again. A platform that opens its sockets with the
// credential it holds (the desktop shell's main) is asked for none. The
// diagnostic ring is told of each open, each close with its code and each try
// after a loss, by kind, never by address: the address holds the channel and
// the ticket.
async function connect(name: SocketName, id: OperationId, query: SocketQuery | (() => Promise<ApiResult<SocketQuery>>), events: SocketEvents): Promise<ApiResult<FeedSocket>> {
  const kind = diagnosticOf[name];
  if (lost[name]) record({ kind: 'reconnect', socket: kind, attempt: ++retries[name] });
  // Lost until it opens: a failed probe, a ticket refused or a socket that
  // never opens is followed by another try.
  lost[name] = true;
  await holdSockets();
  let address: SocketQuery;
  if (typeof query === 'function') {
    const resolved = await query();
    if (!resolved.ok) return resolved;
    // A credential replacement may have started while the probe was out.
    await holdSockets();
    address = resolved.value;
  } else {
    address = query;
  }
  // The credential this socket is opened with, which a replacement may end.
  const opened = current();
  if (platform.sockets.ticket) {
    const ticket = await requestTicket();
    if (!ticket.ok) return ticket;
    address = { ...address, ticket: ticket.value.ticket };
  }
  let socket: FeedConnection;
  try {
    socket = platform.sockets.open(id, address);
  } catch {
    return { ok: false, failure: 'network' };
  }
  socket.onopen = () => {
    lost[name] = false;
    retries[name] = 0;
    record({ kind: 'socket_open', socket: kind });
    events.onOpen();
  };
  socket.onmessage = (event: MessageEvent) => {
    if (current() === opened) publishRemoval(event.data);
    events.onFrame(event.data);
  };
  // An error is always followed by a close, which is what the feed acts on.
  socket.onclose = (event: CloseEvent) => {
    lost[name] = true;
    record({ kind: 'socket_close', socket: kind, code: event.code });
    // Closed because its credential was revoked, by a replacement that is out
    // or has been kept: an abnormal close, which the owner opens again after
    // its wait. Any other 1008 (the channel lost, the session ended) keeps
    // its reason, which its owner acts on.
    const replacedMeanwhile = requestHolds.size > 0 || (opened !== null && replaced.has(opened.token));
    if (event.code === 1008 && event.reason === credentialInvalid && replacedMeanwhile) events.onClose(1006, '');
    else events.onClose(event.code, event.reason);
  };
  const handle: FeedSocket = {
    close: () => {
      socket.onopen = null;
      socket.onmessage = null;
      socket.onclose = null;
      socket.close();
    },
  };
  return { ok: true, value: handle };
}

// socketChannel is how a socket's address names its channel.
function socketChannel(channel: ChannelTarget): Readonly<Record<string, string>> {
  return typeof channel === 'string' ? { channel } : { channel: channel.name, channel_id: String(channel.id) };
}

// openSocket opens the message stream, replaying everything after `after`.
// heartbeat=1 asks for the server's heartbeat frames, which the feed's silence
// watchdog lives on; without it /v2/ws sends messages and nothing else.
export const openSocket: OpenSocket = (channel, after, events) =>
  connect('messages', 'messagesSocket', { ...socketChannel(channel), after: String(after), heartbeat: '1' }, events);

// openPersonSocket opens the per-person stream (issue #2040): the signed-in
// person's own DM and private call frames, with no channel. It is not the channel events
// socket and shares nothing with it; the frames are read by
// state/personStream.ts. The address carries no channel and no session: the
// server opens it only for a person's own credential, and tells the socket its
// instance id in its first frame.
export function openPersonSocket(events: SocketEvents): Promise<ApiResult<FeedSocket>> {
  return connect('person', 'personSocket', {}, events);
}

// Reaction consumers share the existing events socket. They do not pass
// through message notifications, message scrolling, or read-state handling.
export type ReactionEvent = { readonly kind: 'summary'; readonly summary: ReactionSummaryV1 } | { readonly kind: 'open' | 'closed' };
const reactionWatchers = new Set<{ readonly channel: string; readonly channelId: number; readonly receive: (event: ReactionEvent) => void }>();
export function watchReactions(channel: string, channelId: number, receive: (event: ReactionEvent) => void): () => void {
  const watcher = { channel, channelId, receive };
  reactionWatchers.add(watcher);
  return () => { reactionWatchers.delete(watcher); };
}
function publishReaction(channel: string, event: ReactionEvent, channelId?: number): void {
  for (const watcher of reactionWatchers) if (event.kind === 'summary' ? watcher.channelId === event.summary.channel_id : watcher.channel === channel || watcher.channelId === channelId) watcher.receive(event);
}

// openEventsSocket opens the events stream of a channel (roster, runs,
// activity, interventions) with the browser's own session, which the server
// then keeps online while the socket is open.
export function openEventsSocket(target: ChannelTarget, session: number, events: SocketEvents): Promise<ApiResult<FeedSocket>> {
  const channel = nameIn(target);
  const owner = current();
  let socketChannelId: number | undefined;
  return connect('events', 'eventsSocket', { ...socketChannel(target), session: String(session) }, {
    ...events,
    onOpen: () => {
      if (current() === owner) publishReaction(channel, { kind: 'open' });
      events.onOpen();
    },
    onClose: (code, why) => {
      if (current() === owner) publishReaction(channel, { kind: 'closed' }, socketChannelId);
      events.onClose(code, why);
    },
    onFrame: (data) => {
      if (current() === owner && typeof data === 'string') {
        try {
          const body: unknown = JSON.parse(data);
          if (fromServer(channelMembersV1)(body).length === 0) socketChannelId = (body as ChannelMembersV1).channel_id;
          if (fromServer(sessionRosterV1)(body).length === 0) socketChannelId = (body as SessionRosterV1).channel_id;
          if (fromServer(channelDocV1)(body).length === 0) socketChannelId = (body as ChannelDocV1).channel_id;
          if (fromServer(reactionSummaryV1)(body).length === 0) {
            socketChannelId = (body as ReactionSummaryV1).channel_id;
            publishReaction(channel, { kind: 'summary', summary: body as ReactionSummaryV1 });
          }
        } catch { /* Ignore unknown or malformed frames, as the events feed does. */ }
      }
      events.onFrame(data);
    },
  });
}

// The browser's own session (UX-18): created after sign-in, ended on sign-out
// and when the page goes away.

// createSession registers the browser as a client of the signed-in principal.
export async function createSession(client: string): Promise<ApiResult<SessionV1>> {
  const request: CreateSessionRequestV1 = { client };
  const reply = await authedPost(call('createSession'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(sessionV1)(parsed).length === 0) return { ok: true, value: parsed as SessionV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// endSession ends the browser's own session. It says nothing about how it
// went: if the request is lost, the server marks the session offline itself.
// It must be called while the credential is still held, and sign-out waits for
// the promise before it revokes: revoking ends the credential's sessions, so a
// request still in flight would find its session gone and be answered 404.
export function endSession(id: number): Promise<void> {
  return authedSend(call('endSession', { id }), undefined, true).then(() => undefined);
}

// Runs, their activity and their interventions.

// listSessionRuns reads the newest runs of one session in a channel, newest
// first, with one request (the server's order=desc, issue #317).
export async function listSessionRuns(channel: ChannelTarget, session: number, limit: number): Promise<ApiResult<RunV1[]>> {
  const query = new URLSearchParams({ channel: nameIn(channel), session: String(session), order: 'desc', limit: String(limit) });
  const result = await authed(call('listRuns', undefined, withId(channel, query.toString())), listRunsResponseV1);
  return result.ok ? { ok: true, value: result.value.runs } : result;
}

// listChannelRuns reads one page of a channel's runs, newest first: without
// `before` the newest, with it the page just below that id (the server's
// order=desc and before, issue #317). Every run the caller may see is listed.
export async function listChannelRuns(channel: ChannelTarget, limit: number, before?: number): Promise<ApiResult<RunV1[]>> {
  const query = new URLSearchParams({ channel: nameIn(channel), order: 'desc', limit: String(limit) });
  if (before !== undefined && before > 0) query.set('before', String(before));
  const result = await authed(call('listRuns', undefined, withId(channel, query.toString())), listRunsResponseV1);
  return result.ok ? { ok: true, value: result.value.runs } : result;
}

export function getRun(id: number): Promise<ApiResult<RunV1>> {
  return authed(call('getRun', { id }), runV1);
}

// The most pages one read follows; past it the newest entries are what is
// missing from the end, and the live frames bring them.
const maxPages = 100;

// listActivity reads a run's activity after the entry `after`, oldest first.
export async function listActivity(run: number, after: number): Promise<ApiResult<AgentActivityV1[]>> {
  const all: AgentActivityV1[] = [];
  let from = after;
  for (let page = 0; page < maxPages; page++) {
    const request = call('listActivity', { id: run }, queryOf({ after: String(from), limit: String(historyLimit) }));
    const result = await authed(request, listActivityResponseV1);
    if (!result.ok) return result;
    all.push(...result.value.activity);
    const next = result.value.next_after ?? 0;
    if (next <= from || result.value.activity.length === 0) break;
    from = next;
  }
  return { ok: true, value: all };
}

// listInterventions reads every intervention of a run, oldest first. The
// response has no cursor: a page as long as the limit may have a successor.
export async function listInterventions(run: number): Promise<ApiResult<InterventionV1[]>> {
  const all: InterventionV1[] = [];
  let after = 0;
  for (let page = 0; page < maxPages; page++) {
    const request = call('listInterventions', { id: run }, queryOf({ after: String(after), limit: String(historyLimit) }));
    const result = await authed(request, listInterventionsResponseV1);
    if (!result.ok) return result;
    all.push(...result.value.interventions);
    const last = result.value.interventions[result.value.interventions.length - 1];
    if (result.value.interventions.length < historyLimit || last === undefined) break;
    after = last.id;
  }
  return { ok: true, value: all };
}

// createIntervention asks a run to take a message or to stop. The answer is
// the intervention as stored, "requested"; it is never repeated here.
export async function createIntervention(run: number, request: CreateInterventionRequestV1): Promise<ApiResult<InterventionV1>> {
  const reply = await authedPost(call('createIntervention', { id: run }), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  try {
    const parsed: unknown = await reply.res.json();
    if (fromServer(interventionV1)(parsed).length === 0) return { ok: true, value: parsed as InterventionV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// Voice (issue #442). The join token in a session is handed to the caller and
// kept nowhere here: not stored, not logged, not put in the DOM.

// A refused session carries the status and the server's code, so the voice
// client can tell "stop" from "try again" (conch-voice.md section 5).
export type VoiceSessionResult =
  | { readonly ok: true; readonly value: VoiceSessionResponseV1 }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string };

// createVoiceSession asks for the session that admits the caller to a
// channel's voice room. It is asked for before every connection attempt. join
// names the press of Join it is for, and says whether this is a rejoin (issue
// #3879): conchd refuses one with 409 voice_session_replaced once the person
// has joined on another device. An older conchd doesn't read it.
export async function createVoiceSession(channel: string, join?: VoiceSessionRequestV1): Promise<VoiceSessionResult> {
  const reply = await authedPost(call('voiceSession', { channel }), join);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const res = reply.res;
  if (!res.ok) {
    const code = await refusalCode(res);
    return code === undefined ? { ok: false, failure: 'invalid', status: res.status } : { ok: false, failure: 'invalid', status: res.status, code };
  }
  try {
    const parsed: unknown = await res.json();
    if (fromServer(voiceSessionResponseV1)(parsed).length === 0) return { ok: true, value: parsed as VoiceSessionResponseV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// What conchd says of a join (issue #3879): it is still the person's current
// one in the channel, they have joined again since, conchd can't tell (it has
// restarted, the last session went to a client that names no join, or it is
// older than the question), or there was no answer.
export type VoiceJoinStanding = 'current' | 'replaced' | 'unknown' | 'none';

export async function voiceJoinStanding(channel: string, join: string, signal?: AbortSignal): Promise<VoiceJoinStanding> {
  const reply = await authedSend(call('voiceSessionCurrent', { channel }, queryOf({ join })), undefined, false, signal);
  if (reply.kind !== 'reply') return 'none';
  const { res } = reply;
  if (res.status === 204) return 'current';
  if (res.status === 409 && (await refusalCode(res)) === 'voice_session_replaced') return 'replaced';
  return res.status === 429 || res.status >= 500 ? 'none' : 'unknown';
}

// The viewer (issue #936, voice-control-plane.md §13). A person whose own
// voice is in another client (the helper, the TUI) watches a share here as
// p<id>.view, which publishes nothing, so the page never takes the person's
// own p<id> from that client. The join token is handed to the caller and kept
// nowhere here.
export type VoiceViewerResult =
  | { readonly ok: true; readonly value: VoiceCompanionResponseV1 }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string };

// createVoiceViewer asks for the viewer grant of a channel's room.
export async function createVoiceViewer(channel: string): Promise<VoiceViewerResult> {
  const request: VoiceCompanionRequestV1 = { publish: 'none', subscribe: true };
  const reply = await authedPost(call('voiceViewer', { channel }), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const res = reply.res;
  if (!res.ok) {
    const code = await refusalCode(res);
    return code === undefined ? { ok: false, failure: 'invalid', status: res.status } : { ok: false, failure: 'invalid', status: res.status, code };
  }
  try {
    const parsed: unknown = await res.json();
    if (fromServer(voiceCompanionResponseV1)(parsed).length === 0) return { ok: true, value: parsed as VoiceCompanionResponseV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// removeVoiceViewer removes the caller's own viewer from the room: 204 whether
// or not one was there, and it never touches the person's own p<id>.
export async function removeVoiceViewer(channel: string): Promise<ApiResult<null>> {
  const reply = await authedSend(call('voiceViewerEnd', { channel }, queryOf({ publish: 'none' })));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  return { ok: true, value: null };
}

// getVoicePresence reads who is in a channel's voice, once. The page keeps
// presence on its socket, joined or not, and reads this only to learn why
// the server closed that socket (1008). Both older and newer servers serve
// v2 for this read, and a live share keeps its negotiated quality. The HTTP
// status lets the caller distinguish a transient failure from a refusal.
export function getVoicePresence(channel: string): Promise<ApiResult<VoicePresenceV2>> {
  return authed(call('voicePresence', { channel }, queryOf({ schema: voicePresenceV2Schema })), voicePresenceV2, true);
}

// How a transmit report was answered. no_session is "go back to conchd" (409
// voice_no_session, or a refusal that says the caller is not entitled any
// more); rate_limited is 429; failed is no answer or a 5xx, which may be
// retried.
export type TransmitAnswer = 'ok' | 'no_session' | 'rate_limited' | 'unauthorized' | 'failed';

// reportVoiceTransmit sends one press or release. It never repeats itself; the
// caller sends reports one at a time and decides about a retry. The signal
// ends a request that has outlived its usefulness, so it cannot be delivered
// late.
export async function reportVoiceTransmit(channel: string, state: VoiceTransmitState, signal: AbortSignal): Promise<TransmitAnswer> {
  const report: VoiceTransmitReportV1 = { state };
  const reply = await authedSend(call('voiceTransmit', { channel }), report, false, signal);
  if (reply.kind === 'none') return 'failed';
  if (reply.kind === 'unauthorized') return 'unauthorized';
  const status = reply.res.status;
  if (status >= 200 && status < 300) return 'ok';
  if (status === 429) return 'rate_limited';
  if (status >= 500) return 'failed';
  return 'no_session';
}

export type VoicePresenceStateAnswer = 'done' | 'retry' | { readonly currentRevision: number };

// Publish the two controls for this connection. Older servers lack this
// endpoint and the controls continue to work locally.
export async function reportVoicePresenceState(channel: string, state: VoicePresenceStateV1): Promise<VoicePresenceStateAnswer> {
  const held = current();
  if (held === null) return 'done';
  const request = call('voicePresenceState', { channel });
  // A report already sent can finish during navigation. Any resend goes
  // through the voice hook, which checks that this connection is still live.
  const reply = await sendAs(held, request, state, true, AbortSignal.timeout(5000));
  if (reply.kind === 'none') return 'retry';
  if (reply.kind !== 'reply') return 'done';
  const { status } = reply.res;
  // 204 was drained by sendAs; the conflict branch reads its error document.
  if (status !== 204 && status !== 409) await discard(reply.res);
  // LiveKit confirmed the connection and the presence poller still needs to see it.
  if (status === 202) return 'retry';
  if (status === 409) {
    const error = await refusal(reply.res);
    // The SDK can finish joining before the poller has observed its local SID.
    // Older presence-state servers use voice_no_session while waiting.
    if (error?.code === 'voice_no_session') return 'retry';
    const current = error?.current_revision;
    if (error?.code === 'voice_presence_state_stale' && current !== undefined &&
        Number.isSafeInteger(current) && current >= state.revision && current < Number.MAX_SAFE_INTEGER) {
      return { currentRevision: current };
    }
  }
  return status === 429 || status >= 500 ? 'retry' : 'done';
}

// Probe on HTTP first so an older server never receives a WebSocket upgrade
// with a version it cannot serve. Only a validated v3 reply enables v3.
//
// v2 is chosen only on the one answer that says "this server is older": an
// alpha.21 server refuses a schema value it does not know with 400
// invalid_request (writeVoicePresenceSchemaInvalid), before it checks
// anything else. A network error, a 5xx, a 429 or a malformed v3 body says
// nothing about the server's version, and picking v2 on one would pin a
// healthy v3 server's socket to v2 (no 480p or 1440p) until some other
// reconnect. Those are handed back as the probe's own failure instead: the
// Feed that calls this goes through its 1 s .. 30 s backoff and calls again,
// which probes again, so a transient failure costs one wait and never a
// downgrade, and it cannot hammer. A 401 comes back as 'unauthorized', which
// authed has already signed out for and the Feed reports as such.
export function openVoiceSocket(channel: string, events: SocketEvents): Promise<ApiResult<FeedSocket>> {
  return connect('voice', 'voiceSocket', async () => {
    const probe = await authed(call('voicePresence', { channel }, queryOf({ schema: voicePresenceV3Schema })), voicePresenceV3, true);
    if (probe.ok) return { ok: true, value: { channel, schema: voicePresenceV3Schema } };
    const legacy = probe.failure === 'invalid' && probe.status === 400 && probe.code === 'invalid_request';
    if (!legacy) return probe;
    return { ok: true, value: { channel, schema: voicePresenceV2Schema } };
  }, events);
}

// Voice occupancy (issue #596): how many are in each channel's voice, for
// every channel the caller may see voice in. Counts only, never names; the
// page holds one socket of it, not one per channel.

// getVoiceOccupancy reads it once. The page keeps it on its socket, and reads
// this only to learn why the server closed that socket (1008).
export function getVoiceOccupancy(): Promise<ApiResult<VoiceOccupancyV1>> {
  return authed(call('voiceOccupancy'), voiceOccupancyV1);
}

// openOccupancySocket opens its stream with a ticket: the whole document on
// connect, and again whenever a count changes.
export function openOccupancySocket(events: SocketEvents): Promise<ApiResult<FeedSocket>> {
  return connect('occupancy', 'occupancySocket', {}, events);
}

// sendReport sends a problem report (issue #446) to the server's operator.
// The answer is its id. A refusal says why as an invite call's does: the
// server's code and line, and for rate_limited the seconds to wait.
export async function sendReport(request: CreateProblemReportRequestV1): Promise<InviteResult<CreateProblemReportResponseV1>> {
  const reply = await authedPost(call('sendReport'), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return inviteRefused(reply.res);
  return readBody(reply.res, createProblemReportResponseV1);
}

// Problem reports, for operators (issue #1029). The server decides who may
// read them (every route is operator-only): a caller who may not gets the
// code "forbidden", which the page says in a line. What a report names is
// shown as the server gave it; nothing here redacts or un-redacts.

// listReports reads the reports, newest first, with no free text.
export async function listReports(): Promise<ApiResult<ProblemReportSummaryV1[]>> {
  const result = await authed(call('listReports'), listProblemReportsResponseV1);
  return result.ok ? { ok: true, value: result.value.reports } : result;
}

// getReport reads one report whole.
export function getReport(id: number): Promise<ApiResult<ProblemReportV1>> {
  return authed(call('getReport', { id }), problemReportV1);
}

// fileReport marks a report filed, with the address of the issue it became.
// A refusal carries the server's code (invalid_request names the rule broken;
// forbidden is a caller who may not).
export async function fileReport(id: number, issue: string): Promise<InviteResult<ProblemReportV1>> {
  const request: UpdateProblemReportRequestV1 = { state: 'filed', issue };
  return readSent(await authedSend(call('fileReport', { id }), request), problemReportV1);
}

// Screen share (issue #444, voice-control-plane.md section 12; multi-share
// voice-multi-share.md §5.1, issue #1509). The page connects to the room first,
// then claims the caller's own share, then publishes: the join token allows the
// microphone alone, and the claim is what lets that connection publish a screen
// and its sound.

// A claim refused carries the status and the server's code, as a session does:
// 409 voice_share_full is a room at its six-stream cap, 409 voice_no_session
// is no connection to grant it to (voice-multi-share.md §4), and 429
// rate_limited a holder's quality change past its bound (#1546), with the
// seconds its Retry-After asks for.
export type ShareClaimResult =
  | { readonly ok: true; readonly value: VoiceShareV1 | VoiceShareV2 | VoiceShareV3 }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string; readonly retryAfter?: number };

// claimVoiceShare claims the caller's own share, or claims it again after a
// reconnect or quality change, which keeps the share as it was. A declared
// quality is sent with the first claim, the post-picker claim and every later
// claim (voice-multi-share.md §3.1, §5.1, issue #1509). It is always a
// concrete resolution: Auto (issue #1659) is a local choice, and the type says
// so.
//
// With startedAt the request names the claim it continues (issue #3876):
// conchd answers with that one, or with its adoption into a renewed room, and
// otherwise 409 voice_share_stale with nothing started. A conchd from before
// the name doesn't take the body (400) and starts nothing either.
//
// join is the person's join on this page (issue #3879): from one they have left
// behind, no share is started or continued (409 voice_share_stale).
export async function claimVoiceShare(channel: string, quality?: SettledQuality, startedAt?: string, join?: string): Promise<ShareClaimResult> {
  const v3 = quality?.resolution === '480p' || quality?.resolution === '1440p';
  const request: VoiceShareRequestV2 | undefined =
    quality === undefined && startedAt === undefined
      ? undefined
      : {
          ...(quality === undefined ? {} : { quality: { resolution: quality.resolution, frame_rate: quality.frameRate } }),
          ...(startedAt === undefined ? {} : { started_at: startedAt }),
        };
  const query = queryOf({ ...(v3 ? { schema: voicePresenceV3Schema } : {}), ...(join === undefined ? {} : { join }) });
  const reply = await authedPost(call('claimShare', { channel }, query), request);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const res = reply.res;
  if (!res.ok) {
    const code = await refusalCode(res);
    const retryAfter = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
    return {
      ok: false,
      failure: 'invalid',
      status: res.status,
      ...(code === undefined ? {} : { code }),
      ...(res.status === 429 && Number.isFinite(retryAfter) && retryAfter >= 0 ? { retryAfter } : {}),
    };
  }
  try {
    const parsed: unknown = await res.json();
    if (v3 && fromServer(voiceShareV3)(parsed).length === 0) return { ok: true, value: parsed as VoiceShareV3 };
    if (!v3 && quality !== undefined && fromServer(voiceShareV2)(parsed).length === 0) return { ok: true, value: parsed as VoiceShareV2 };
    if (quality === undefined && fromServer(voiceShareV1)(parsed).length === 0) return { ok: true, value: parsed as VoiceShareV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// The camera (ADR-015, design docs/design/webcam-video.md §4.2). As for a
// share, the page connects first, then claims, then publishes: the join token
// allows the microphone alone, and the claim is what lets that connection
// publish a camera. A claim refused carries the status and the server's code:
// 403 permission_denied is a person without use_camera, 409
// voice_camera_full a room with all its cameras on, 409 voice_camera_stale a
// named claim the server no longer holds, 409 voice_no_session no connection
// to grant it to, 429 voice_camera_rate_limited too many claims.
export type CameraClaimResult =
  | { readonly ok: true; readonly value: VoiceCameraV1 }
  | { readonly ok: false; readonly failure: ApiFailure; readonly status?: number; readonly code?: string };

// claimVoiceCamera claims the caller's camera. Without startedAt it starts a
// claim, which only the person's camera button asks for. With it, it names
// the claim it continues (schema.VoiceCameraClaimParam): the server answers
// with that claim while it holds it, accepts the adoption of a claim the
// room's rotation ended moments ago, and otherwise answers 409
// voice_camera_stale and changes nothing (S2). join is the person's join on
// this page, as for a share.
export async function claimVoiceCamera(channel: string, startedAt?: string, join?: string): Promise<CameraClaimResult> {
  const query = queryOf({ ...(startedAt === undefined ? {} : { started_at: startedAt }), ...(join === undefined ? {} : { join }) });
  const reply = await authedPost(call('claimCamera', { channel }, query));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const res = reply.res;
  if (!res.ok) {
    const code = await refusalCode(res);
    return code === undefined ? { ok: false, failure: 'invalid', status: res.status } : { ok: false, failure: 'invalid', status: res.status, code };
  }
  try {
    const parsed: unknown = await res.json();
    if (fromServer(voiceCameraV1)(parsed).length === 0) return { ok: true, value: parsed as VoiceCameraV1 };
  } catch {
    // Fall through.
  }
  return { ok: false, failure: 'invalid' };
}

// stopVoiceCamera ends the caller's camera claim, naming it: conchd ends it
// only while it is still the caller's current one, and otherwise answers 409
// voice_camera_stale and changes nothing. No claim at all is 204.
export async function stopVoiceCamera(channel: string, startedAt: string): Promise<ApiResult<null>> {
  const reply = await authedSend(call('stopCamera', { channel }, queryOf({ started_at: startedAt })));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  return { ok: true, value: null };
}

// stopVoiceShare ends the caller's share. A share nobody holds is 204 too, so
// stopping twice is harmless.
//
// startedAt names the share meant (issue #487): the started_at of the
// caller's own claim. conchd then ends it only while it is still the room's
// share and the caller's, and otherwise answers 409 voice_share_stale and
// changes nothing, so a release sent late never ends somebody's newer share.
// The parameter is schema.VoiceShareClaimParam.
export async function stopVoiceShare(channel: string, startedAt?: string): Promise<ApiResult<null>> {
  const query = startedAt === undefined ? '' : queryOf({ started_at: startedAt });
  const reply = await authedSend(call('stopShare', { channel }, query));
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (!reply.res.ok) return refused(reply.res);
  return { ok: true, value: null };
}

export async function listChannelBans(channel: ChannelTarget) {
  return readSent(await authedSend(channelCall('listBans', channel)), listChannelBansResponseV1);
}
// Personal blocks (issue #1832, docs/design/blocks.md): the caller's own list.
// A block is a preference of the caller's, stored on the server so it reaches
// every device and quiets push; it is never shown to the person blocked.
export async function listBlocks(signal?: AbortSignal): Promise<ApiResult<ListBlocksResponseV1>> {
  const reply = await authedSend(call('listBlocks'), undefined, false, signal);
  const result = await readSent(reply, listBlocksResponseV1);
  if (signal?.aborted) return { ok: false, failure: 'network' };
  return !result.ok && reply.kind === 'reply' && !reply.res.ok ? { ...result, status: reply.res.status } : result;
}
// How loud each other person in voice plays for the signed-in person, 0 being a
// mute (issue #3575; voice-control-plane.md §14): their own document, replaced
// whole. A refusal carries its status, and a write's the server's Retry-After.
// The read gives the document's tag, where the server has one; a write that
// names it is refused with 412 when the document has changed since (#3581).
export function readVoicePreferences(): Promise<ApiResult<VoicePreferencesV1>> {
  return authed(call('getVoicePreferences'), voicePreferencesV1, true);
}
export async function writeVoicePreferences(preferences: VoicePreferencesV1, tag?: string): Promise<ApiResult<VoicePreferencesV1>> {
  const reply = await authedSend(ifMatchCall('putVoicePreferences', tag), preferences);
  if (reply.kind === 'none') return { ok: false, failure: 'network' };
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  const { status } = reply.res;
  const result = await readSent(reply, voicePreferencesV1);
  return result.ok ? result : { ...result, status };
}
// Channel notification settings (issue #1831): a level per channel and a
// mute that ends on its own, held by the server for this sign-in, apart from
// the preferences (whose PUT replaces the whole object). The server decides a
// mute's end by its clock.
export async function listChannelNotifications(signal?: AbortSignal): Promise<ApiResult<ListChannelNotificationsResponseV1>> {
  const reply = await authedSend(call('listChannelNotifications'), undefined, false, signal);
  const result = await readSent(reply, listChannelNotificationsResponseV1);
  if (signal?.aborted) return { ok: false, failure: 'network' };
  if (result.ok || reply.kind !== 'reply' || reply.res.ok) return result;
  const { status } = reply.res;
  return { ...result, status, ...(status === 429 ? { code: 'rate_limited' } : {}) };
}
export async function patchChannelNotifications(channel: number, request: PatchChannelNotificationsRequestV1) {
  return readSent(await authedSend(call('patchChannelNotifications', { channel }), request), channelNotificationsV1);
}
export async function clearChannelNotifications(channel: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('clearChannelNotifications', { channel })));
}
export async function blockPrincipal(id: number) {
  return readSent(await authedSend(call('putBlock', { principal: id })), blockV1);
}
export async function unblockPrincipal(id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(call('deleteBlock', { principal: id })));
}
export async function moderate(channel: ChannelTarget, op: 'kickVoice' | 'banMember' | 'unbanMember' | 'removeMessage' | 'removeOwnMessage', id: number): Promise<InviteResult<null>> {
  return readDone(await authedSend(channelCall(op, channel, { principal: id, id })));
}
// muteForEveryone closes the microphone of one person or agent in one
// channel's voice for everybody, or opens it again (issue #3609;
// docs/design/moderation.md §12). Both are safe to repeat.
export async function muteForEveryone(channel: ChannelTarget, principal: number, muted: boolean): Promise<InviteResult<null>> {
  return readDone(await authedSend(channelCall(muted ? 'muteVoice' : 'unmuteVoice', channel, { principal })));
}
// listVoiceMutes is who is muted for everyone in a channel's voice, in the call
// or not, for whoever may mute there. It follows next_after to the last page. A
// server from before the mutes has no such route: a 404 without an error code.
export async function listVoiceMutes(channel: ChannelTarget): Promise<ApiResult<number[]>> {
  const muted: number[] = [];
  let after = 0;
  for (;;) {
    const result = await authed(channelCall('listVoiceMutes', channel, {}, after === 0 ? undefined : queryOf({ after: String(after) })), listChannelVoiceMutesResponseV1, true);
    if (!result.ok) return result;
    muted.push(...result.value.mutes.map((m) => m.principal_id));
    const next = result.value.next_after;
    if (next === undefined || next <= after || result.value.mutes.length === 0) return { ok: true, value: muted };
    after = next;
  }
}
const removalWatchers = new Set<(message: MessageV2) => void>();
export function watchRemovals(receive: (message: MessageV2) => void): () => void {
  removalWatchers.add(receive);
  return () => { removalWatchers.delete(receive); };
}
function publishRemoval(data: unknown) {
  if (typeof data !== 'string') return;
  try {
    const doc: unknown = JSON.parse(data);
    const message = fromServer(messageRemovedV1)(doc).length === 0 ? (doc as MessageRemovedV1).message : fromServer(messageV2)(doc).length === 0 ? doc as MessageV2 : null;
    if (message?.removed === true) for (const receive of removalWatchers) receive(message);
  } catch { /* Unknown frames are ignored. */ }
}

// A file request can retry after a 401 because the refusal precedes any write.
async function authedFile(send: (token: string) => Promise<Response>, signal?: AbortSignal): Promise<PostReply> {
  let held = current();
  if (held === null) return { kind: 'unauthorized' };
  for (let sent = 0; sent < resends; sent++) {
    if (signal?.aborted) return { kind: 'none' };
    let res: Response;
    try {
      res = await send(held.token);
    } catch {
      if (!signal?.aborted) noteNoAnswer();
      return { kind: 'none' };
    }
    if (!res.ok) await noteRefusal(res);
    if (signal?.aborted) return { kind: 'none' };
    if (res.status !== 401) return { kind: 'reply', res };
    await discard(res);
    const next = await settleRefusal(held, true);
    if (next === null) return { kind: 'unauthorized' };
    if (next === 'stale') return { kind: 'none' };
    held = next;
  }
  return { kind: 'none' };
}

// readyToSend settles what a DM request does after a write replacing its
// credential (a password change, issue #2312). It is bound to the sign-in it
// started under: it waits (bounded by replacingWait, and let go at once when
// the pinned credential changes) only for a change of that credential, and
// sends only if the credential now pinned is that one or its rotation. A
// sign-out, or another sign-in meanwhile, is never sent as: 'unauthorized' for
// a page with nobody signed in, 'stale' for one signed in as someone else, or
// when the caller gave up (signal).
export async function readyToSend(signal: AbortSignal): Promise<'ready' | 'unauthorized' | 'stale'> {
  const before = current();
  if (before === null) return 'unauthorized';
  const change = replacing.get(before.token);
  if (change !== undefined && !signal.aborted) {
    let letGo = (): void => undefined;
    const released = new Promise<void>((resolve) => { letGo = resolve; });
    pinWatchers.add(letGo);
    signal.addEventListener('abort', letGo, { once: true });
    try {
      // The bound runs from the start of the change: once it has been out
      // that long, the request goes on with the credential pinned now, which is
      // not known to be revoked (a 401 is settled by settleRefusal), and the check
      // below still refuses a superseded or another sign-in's credential.
      const left = replacingWait - (performance.now() - (replacingSince.get(before.token) ?? performance.now()));
      if (left > 0) await within(Promise.race([change, released]), left);
    } finally {
      pinWatchers.delete(letGo);
      signal.removeEventListener('abort', letGo);
    }
  }
  if (signal.aborted) return 'stale';
  const now = current();
  if (now === null) return 'unauthorized';
  if (now.token !== before.token && !replaced.has(before.token)) return 'stale';
  return 'ready';
}

// DMs and private calls use the same credential and refusal handling as channels.
// Each request first settles with readyToSend, then reads the credential in
// force when it is sent, never one it held before.
export const dmTransport = {
  ready: readyToSend,
  read: async <T>(request: Call, check: Validator<T>, signal: AbortSignal): Promise<ApiResult<T>> => {
    const go = await readyToSend(signal);
    if (go !== 'ready') return { ok: false, failure: go === 'unauthorized' ? 'unauthorized' : 'network' };
    return authed(request, check, true, signal);
  },
  // A write that never went out says so ('unsent'), unlike 'none', which is no
  // answer to one that did: the caller may tell the person it was not sent.
  write: async (request: Call, body: unknown, signal: AbortSignal): Promise<PostReply | { readonly kind: 'unsent' }> => {
    const go = await readyToSend(signal);
    if (go !== 'ready') return go === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'unsent' };
    return authedSend(request, body, false, signal);
  },
  upload: async (request: Call, mediaType: string, bytes: Blob, signal: AbortSignal): Promise<PostReply> => {
    const go = await readyToSend(signal);
    if (go !== 'ready') return go === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'none' };
    return authedFile((token) => platform.http.upload(request, token, mediaType, bytes, signal), signal);
  },
  download: async (request: Call, signal: AbortSignal): Promise<PostReply> => {
    const go = await readyToSend(signal);
    if (go !== 'ready') return go === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'none' };
    return authedFile((token) => platform.http.download(request, token, signal), signal);
  },
} as const;

// The request builders and route availability for DMs and private calls.
// The operation table is read by this module and the platform alone (hygiene.test.ts).
export const dmRequest = { call, queryOf, isOperationServed } as const;
export type DmCall = Call;

// getRandomValues also works on a plain-HTTP LAN origin.
export function newClientNonce(): string {
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('');
}

// permissionWhy asks who can, and why (GET /v1/permissions/why, Permissions
// V2 B7a, issue #3251): whether principal may do action now, in channel for a
// channel act, and the chain of rules behind the answer. principal absent is
// the caller, which needs no permission; anyone else needs manage_members and
// manage_channels. The server audits every answer, so this is called only
// when the person asks. A refusal carries the server's code and permission.
export function permissionWhy(action: PermissionWhyAction, principal?: number, channel?: number): Promise<ApiResult<PermissionWhyResponseV1>> {
  const query: Record<string, string> = { action };
  if (principal !== undefined) query.principal = String(principal);
  if (channel !== undefined) query.channel = String(channel);
  return authed(call('permissionWhy', {}, queryOf(query)), permissionWhyResponseV1);
}
